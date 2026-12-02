// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Docker. Access to the engine is access to root (a privileged container,
// the host's root mounted in one), so cairn-web never touches its socket:
// everything goes through the typed actions registered here and in the
// docker_*.go files of the later parts (containers and images, Compose
// projects, networks and volumes), each checked again by the helper.
// Installing and removing the engine is the software catalog's (pkg.*);
// this file is the engine itself: its state, its settings in daemon.json,
// its service and the registry logins.
//
// Adding a part: a file docker_<part>.go with its actions (helperapi
// docker_<part>.go) and a register function called from RegisterDocker.

// LockDocker serializes what changes the engine: its settings, its
// service, the packages of its lines, and the operations of the later
// parts that must not overlap a restart of the engine.
const LockDocker = "docker"

// DefaultDockerStateDir keeps the helper's Docker state, root only (0700):
// the registry logins (config.json, in Docker's own format, so that
// "docker compose" runs with DOCKER_CONFIG pointing here) and whether
// daemon.json is the panel's (state.json).
const DefaultDockerStateDir = "/var/lib/cairn-helper/docker"

// DockerProjectsDir holds the panel's Compose projects; on a locked server
// it is the only host directory containers may mount (CheckRootAccess).
const DockerProjectsDir = "/srv/docker"

const (
	daemonJSONPath = "/etc/docker/daemon.json"
	daemonJSONMax  = 1 << 20
	dockerUnit     = "docker.service"
	dockerSocket   = "docker.socket"
	// dockerAskLimit bounds one question to the engine for the status.
	dockerAskLimit = 10 * time.Second
	// dockerStartWait is how long a (re)started engine has to be active
	// and answer: it starts its containers first (slowly on a busy host).
	dockerStartWait = 90 * time.Second
	// dockerLoginLimit bounds a login: the engine asks the registry.
	dockerLoginLimit = 60 * time.Second
)

// defaultDaemonJSON is what the panel writes for an engine it installs:
// container logs rotate (helperapi.DockerLogSizeDefault, ...), or they
// fill the disk; with nft, the engine makes its rules with nftables
// (iptablesCompat).
func defaultDaemonJSON(nft bool) []byte {
	keys := map[string]any{
		"log-driver": "json-file",
		"log-opts":   map[string]string{"max-file": "3", "max-size": "10m"},
	}
	if nft {
		keys["firewall-backend"] = "nftables"
	}
	data, _ := json.MarshalIndent(keys, "", "  ")
	return append(data, '\n')
}

// dockerSysctlConf keeps IPv4 forwarding on for an engine that makes its
// rules with nftables: unlike with iptables, it does not switch
// forwarding on itself, and refuses to start its bridge without it.
const dockerSysctlConf = "/etc/sysctl.d/60-cairn-docker.conf"

// iptablesCompat reports whether the running kernel has the iptables
// extensions Docker's iptables rules use (xt_addrtype stands for them).
// EL 10 moved them into kernel-modules-extra, which is not installed by
// default; installing it would bring a newer kernel along and need a
// reboot, so there the engine makes its rules with nftables instead
// (Docker 29, still marked experimental by Docker). The helper's own
// sandbox hides the module tree (ProtectKernelModules), so modinfo looks
// in a unit of its own. When that cannot tell, Docker's default stays.
func (d *Docker) iptablesCompat(ctx context.Context) bool {
	if _, err := os.Stat(filepath.Join(d.Root, xtAddrtypeLoaded)); err == nil { //nolint:gosec // G703: a fixed path below the test root.
		return true
	}
	if d.Root != "" || !systemdRunning() {
		return iptablesCompatFiles(d.Root)
	}
	modinfo := ""
	for _, p := range modinfoPaths {
		if _, err := os.Stat(p); err == nil {
			modinfo = p
			break
		}
	}
	if modinfo == "" {
		d.Log.Warn("docker: no modinfo to tell whether iptables' extensions are there")
		return true
	}
	// Only what modinfo says counts: systemd-run exits 1 on its own
	// failures as well. Right after the engine's packages are in, systemd
	// may still be reloading (the packages' scriptlets, a new SELinux
	// policy) and drop the request to start the unit: it is tried again.
	var res execx.Result
	var err error
	for try := 0; ; try++ {
		res, err = runInUnit(ctx, unitRun{Cmd: execx.Cmd{Name: modinfo, Args: []string{"-F", "filename", "xt_addrtype"}, Timeout: 30 * time.Second},
			DynamicUser: true, ReadModules: true})
		var ee *execx.ExitError
		if try >= 4 || err == nil || !errors.As(err, &ee) || !strings.Contains(ee.Stderr, "Failed to start transient service unit") {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(unitRetryWait):
		}
	}
	out := strings.TrimSpace(string(res.Stdout))
	stderr := string(res.Stderr)
	var ee *execx.ExitError
	if errors.As(err, &ee) {
		stderr += ee.Stderr
	}
	switch {
	case err == nil && (strings.Contains(out, "xt_addrtype") || strings.Contains(out, "(builtin)")):
		return true
	case strings.Contains(stderr, "moddep"):
		// The module tree could not be read: no answer.
	case strings.Contains(stderr, "xt_addrtype not found"):
		return false
	}
	d.Log.Warn("docker: cannot tell whether iptables' extensions are there", "err", err, "out", out, "stderr", strings.TrimSpace(stderr))
	return true
}

// unitRetryWait is the pause before starting a unit again that systemd
// refused while it reloaded (tests shorten it).
var unitRetryWait = 3 * time.Second

// xtAddrtypeLoaded is there while the module is loaded (tests replace it).
var xtAddrtypeLoaded = "/sys/module/xt_addrtype"

// modinfoPaths are where modinfo may be (tests replace them).
var modinfoPaths = []string{"/usr/sbin/modinfo", "/sbin/modinfo", "/usr/bin/modinfo", "/bin/modinfo"}

// iptablesCompatFiles is iptablesCompat from the running kernel's module
// lists below root (no module tree to look in, a container: true).
func iptablesCompatFiles(root string) bool {
	rel, err := os.ReadFile(filepath.Join(root, "/proc/sys/kernel/osrelease")) //nolint:gosec // G304: a fixed path.
	if err != nil {
		return true
	}
	dir := filepath.Join(root, "/lib/modules", strings.TrimSpace(string(rel)))
	dep, err := os.ReadFile(filepath.Join(dir, "modules.dep")) //nolint:gosec // G304: the running kernel's module list.
	if err != nil {
		return true
	}
	builtin, _ := os.ReadFile(filepath.Join(dir, "modules.builtin")) //nolint:gosec // G304: the running kernel's module list.
	return bytes.Contains(dep, []byte("/xt_addrtype.ko")) || bytes.Contains(builtin, []byte("/xt_addrtype.ko"))
}

// Docker manages the engine.
type Docker struct {
	// Socket is the engine's socket ("" for docker.DefaultSocket).
	Socket string
	// StateDir is DefaultDockerStateDir unless set (tests).
	StateDir string
	// Root prefixes daemon.json's path ("" means /; tests).
	Root string
	// Software knows the installed engine line and the origin the panel
	// installed it from.
	Software *Software
	// RootAccess is the server's [security] root_access (CheckRootAccess).
	RootAccess string
	// Ports is the firewall's side of published ports (nil: none).
	Ports DockerPorts
	Log   *slog.Logger

	// mu guards the files of StateDir.
	mu         sync.Mutex
	clientOnce sync.Once
	client     *docker.Client
}

// RegisterDocker adds the Docker actions.
func RegisterDocker(r *Registry, o *Ops, d *Docker) {
	Register(r, helperapi.ActionDockerStatus, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerStatus, error) {
		return d.Status(ctx)
	})
	RegisterOp(r, o, helperapi.ActionDockerSettings, OpSpec[helperapi.DockerSettings]{
		Locks: func(helperapi.DockerSettings) []string { return []string{LockDocker} }, Run: d.settings})
	RegisterOp(r, o, helperapi.ActionDockerService, OpSpec[helperapi.DockerServiceRequest]{
		Locks: func(helperapi.DockerServiceRequest) []string { return []string{LockDocker} }, Run: d.service})
	Register(r, helperapi.ActionDockerRegistries, func(_ context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerRegistries, error) {
		return d.Registries()
	})
	Register(r, helperapi.ActionDockerLogin, d.login)
	Register(r, helperapi.ActionDockerLogout, func(_ context.Context, _ helperapi.Caller, q helperapi.DockerLogoutRequest) (helperapi.Empty, error) {
		return helperapi.Empty{}, d.logout(q)
	})
	// The later parts register here: registerDockerContainers(r, o, d), ...
	registerDockerNetworks(r, d)
	registerDockerVolumes(r, d)
	registerDockerCleanup(r, o, d)
	registerDockerCompose(r, o, d)
	registerDockerContainers(r, o, d)
	registerDockerImages(r, o, d)
	registerDockerExec(r, d)
}

func dockerErr(code string, params map[string]any) error {
	return &helperapi.Error{Code: code, Params: params}
}

func (d *Docker) stateDir() string {
	if d.StateDir == "" {
		return DefaultDockerStateDir
	}
	return d.StateDir
}

// ConfigDir is the directory "docker compose" and the docker command take
// as DOCKER_CONFIG: the registry logins are there.
func (d *Docker) ConfigDir() string { return d.stateDir() }

// Client is the engine's client.
func (d *Docker) Client() *docker.Client {
	d.clientOnce.Do(func() { d.client = docker.New(d.Socket) })
	return d.client
}

// Locked reports whether the server is locked ([security] root_access =
// "never").
func (d *Docker) Locked() bool { return d.RootAccess == "never" }

// Engine is the client of an engine that answers and is supported, or the
// error the later parts answer with: docker.not_installed,
// docker.unreachable, docker.unsupported.
func (d *Docker) Engine(ctx context.Context) (*docker.Client, error) {
	c := d.Client()
	ask, cancel := context.WithTimeout(ctx, dockerAskLimit)
	defer cancel()
	v, err := c.Version(ask)
	if err != nil {
		if errors.Is(err, docker.ErrUnreachable) {
			if _, installed := d.installedLine(ctx); !installed {
				return nil, dockerErr(helperapi.CodeDockerNotInstalled, nil)
			}
			return nil, dockerErr(helperapi.CodeDockerUnreachable, nil)
		}
		return nil, engineErr(err)
	}
	if !v.Supported() {
		return nil, dockerErr(helperapi.CodeDockerUnsupported, map[string]any{"version": v.Version, "apiVersion": v.APIVersion,
			"minApiVersion": docker.MinAPIVersion})
	}
	return c, nil
}

// engineErr reports an answer of the engine's as docker.engine_error.
func engineErr(err error) error {
	var de *docker.Error
	if errors.As(err, &de) {
		return dockerErr(helperapi.CodeDockerEngine, map[string]any{"status": de.Status, "message": tailString(de.Message, 600)})
	}
	if errors.Is(err, docker.ErrUnreachable) {
		return dockerErr(helperapi.CodeDockerUnreachable, nil)
	}
	return err
}

// engineLine is an installed catalog line of a container engine.
type engineLine struct {
	sw       *catalog.Software
	line     string
	packages []helperapi.InstalledPackage
	origin   string // as recorded by the panel, "" when it did not install it
}

// installedLine finds the installed engine line, whoever installed it.
func (d *Docker) installedLine(ctx context.Context) (engineLine, bool) {
	if d.Software == nil {
		return engineLine{}, false
	}
	st, err := d.Software.installedLines(ctx)
	if err != nil {
		return engineLine{}, false
	}
	for _, sw := range d.Software.Catalog.Providing(catalog.CapContainerEngine) {
		for line, pkgs := range st.Installed[sw.ID] {
			return engineLine{sw: sw, line: line, packages: pkgs, origin: d.Software.recordedOrigin(sw.ID, line)}, true
		}
	}
	return engineLine{}, false
}

// units asks systemd for the state of the engine's service and socket;
// nil without systemd. A unit that is not there is left out.
func (d *Docker) units(ctx context.Context) map[string]string {
	if !systemdRunning() {
		return nil
	}
	out, err := queryCommand(ctx, "systemctl", "show", "--property=LoadState,ActiveState,CanReload", "--", dockerUnit, dockerSocket)
	if err != nil {
		d.Log.Warn("docker units unavailable", "err", err)
		return nil
	}
	states, _ := parseUnitStates(out, []string{dockerUnit, dockerSocket})
	return states
}

// Status reports the engine.
func (d *Docker) Status(ctx context.Context) (helperapi.DockerStatus, error) {
	st := helperapi.DockerStatus{MinAPIVersion: docker.MinAPIVersion, Warnings: []string{}, Locked: d.Locked(),
		Settings: helperapi.DockerSettings{RegistryMirrors: []string{}}}
	if l, ok := d.installedLine(ctx); ok {
		st.Installed, st.Software, st.Line, st.Packages = true, l.sw.ID, l.line, l.packages
		st.Origin = l.origin
	}
	units := d.units(ctx)
	st.Service = helperapi.DockerServiceNone
	ask := true
	if service, ok := units[dockerUnit]; ok {
		st.Systemd = true
		st.Socket = units[dockerSocket]
		switch service {
		case "active", "reloading":
			st.Service = helperapi.DockerServiceRunning
		case "failed":
			st.Service, ask = helperapi.DockerServiceFailed, false
		case "activating":
			st.Service = helperapi.DockerServiceStopped
		default:
			// Asking would have the socket start the engine.
			st.Service, ask = helperapi.DockerServiceStopped, false
		}
	}
	daemon, raw := d.readDaemonJSON()
	st.DaemonJSON = daemon
	st.Settings = settingsOf(raw)
	if ask {
		d.ask(ctx, &st)
	}
	if st.Origin == "" && (st.Installed || st.Reachable) {
		st.Origin = helperapi.DockerOriginExternal
	}
	return st, nil
}

// ask fills in what the engine reports, when it answers.
func (d *Docker) ask(ctx context.Context, st *helperapi.DockerStatus) {
	c := d.Client()
	ctx, cancel := context.WithTimeout(ctx, dockerAskLimit)
	defer cancel()
	v, err := c.Version(ctx)
	if err != nil {
		if !errors.Is(err, docker.ErrUnreachable) {
			st.Error = helperapi.CodeDockerEngine
			d.Log.Warn("docker version unavailable", "err", err)
		}
		return
	}
	st.Reachable = true
	st.Version, st.APIVersion, st.Supported = v.Version, v.APIVersion, v.Supported()
	if !st.Supported {
		return
	}
	info, err := c.Info(ctx)
	if err != nil {
		st.Error = helperapi.CodeDockerEngine
		d.Log.Warn("docker info unavailable", "err", err)
		return
	}
	st.StorageDriver, st.RootDir, st.CgroupDriver, st.CgroupVersion = info.Driver, info.DockerRootDir, info.CgroupDriver, info.CgroupVersion
	st.LogDriver, st.OS = info.LoggingDriver, info.OperatingSystem
	st.Containers = helperapi.DockerContainerCounts{Total: info.Containers, Running: info.ContainersRunning,
		Paused: info.ContainersPaused, Stopped: info.ContainersStopped}
	st.Images = info.Images
	if info.Warnings != nil {
		st.Warnings = info.Warnings
	}
	// The engine says which mirrors and live restore it runs with (from
	// daemon.json or its command line). It ends every mirror with a "/",
	// which the form leaves out.
	st.Settings.RegistryMirrors = []string{}
	for _, m := range info.Mirrors() {
		st.Settings.RegistryMirrors = append(st.Settings.RegistryMirrors, strings.TrimSuffix(m, "/"))
	}
	st.Settings.LiveRestore = info.LiveRestoreEnabled
}

// daemonJSON is daemon.json as read: its keys, each kept as it is.
type daemonJSON map[string]json.RawMessage

// readDaemonJSON reads daemon.json for the status: its state, and its keys
// (nil when it is missing or not a JSON object).
func (d *Docker) readDaemonJSON() (helperapi.DockerDaemonJSON, daemonJSON) {
	out := helperapi.DockerDaemonJSON{Path: daemonJSONPath, Managed: d.managed()}
	data, _, err := readConfFile(d.Root, daemonJSONPath, daemonJSONMax)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			out.Exists, out.Invalid = true, true
		}
		return out, nil
	}
	out.Exists = true
	keys, err := parseDaemonJSON(data)
	if err != nil {
		out.Invalid = true
		return out, nil
	}
	return out, keys
}

// parseDaemonJSON reads daemon.json's keys; an empty file has none.
func parseDaemonJSON(data []byte) (daemonJSON, error) {
	keys := daemonJSON{}
	if len(bytes.TrimSpace(data)) == 0 {
		return keys, nil
	}
	if err := json.Unmarshal(data, &keys); err != nil {
		return nil, err
	}
	if keys == nil {
		return nil, errors.New("not a JSON object")
	}
	return keys, nil
}

// settingsOf reads the managed settings from daemon.json's keys.
func settingsOf(keys daemonJSON) helperapi.DockerSettings {
	s := helperapi.DockerSettings{RegistryMirrors: []string{}}
	var mirrors []string
	if json.Unmarshal(keys["registry-mirrors"], &mirrors) == nil && mirrors != nil {
		s.RegistryMirrors = mirrors
	}
	_ = json.Unmarshal(keys["live-restore"], &s.LiveRestore)
	var opts map[string]string
	if json.Unmarshal(keys["log-opts"], &opts) == nil {
		s.LogMaxSize = opts["max-size"]
		if n, err := fmt.Sscanf(opts["max-file"], "%d", &s.LogMaxFiles); n != 1 || err != nil {
			s.LogMaxFiles = 0
		}
	}
	return s
}

// mergeSettings writes the managed settings into daemon.json's keys,
// keeping every other key as it is. An empty mirror list, live restore
// off and no rotation drop their keys (the engine's defaults). Rotation
// needs a driver that logs to files: json-file (written when no driver is
// set) or local.
func mergeSettings(keys daemonJSON, s helperapi.DockerSettings) (daemonJSON, error) {
	out := daemonJSON{}
	for k, v := range keys {
		out[k] = v
	}
	set := func(k string, v any) {
		b, _ := json.Marshal(v)
		out[k] = b
	}
	if len(s.RegistryMirrors) > 0 {
		set("registry-mirrors", s.RegistryMirrors)
	} else {
		delete(out, "registry-mirrors")
	}
	if s.LiveRestore {
		set("live-restore", true)
	} else {
		delete(out, "live-restore")
	}
	var driver string
	if raw, ok := out["log-driver"]; ok {
		if err := json.Unmarshal(raw, &driver); err != nil {
			return nil, dockerErr(helperapi.CodeDockerDaemonJSON, map[string]any{"path": daemonJSONPath, "detail": "log-driver"})
		}
	}
	opts := map[string]json.RawMessage{}
	if raw, ok := out["log-opts"]; ok {
		if err := json.Unmarshal(raw, &opts); err != nil || opts == nil {
			return nil, dockerErr(helperapi.CodeDockerDaemonJSON, map[string]any{"path": daemonJSONPath, "detail": "log-opts"})
		}
	}
	if s.LogMaxSize != "" {
		switch driver {
		case "":
			set("log-driver", "json-file")
		case "json-file", "local":
		default:
			return nil, dockerErr(helperapi.CodeDockerLogDriver, map[string]any{"driver": driver})
		}
		opts["max-size"], _ = json.Marshal(s.LogMaxSize)
		opts["max-file"], _ = json.Marshal(fmt.Sprint(s.LogMaxFiles))
	} else {
		delete(opts, "max-size")
		delete(opts, "max-file")
	}
	if len(opts) > 0 {
		set("log-opts", opts)
	} else {
		delete(out, "log-opts")
	}
	return out, nil
}

// encode writes daemon.json's keys as the file's content: indented, keys
// sorted, ending in a newline.
func (k daemonJSON) encode() ([]byte, error) {
	b, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// dockerState is what the helper records about the engine (state.json).
type dockerState struct {
	// DaemonJSONManaged: the panel wrote daemon.json (it installed the
	// engine, or an administrator saved the settings).
	DaemonJSONManaged bool `json:"daemonJsonManaged"`
}

func (d *Docker) readState() dockerState {
	var st dockerState
	data, err := os.ReadFile(filepath.Join(d.stateDir(), "state.json"))
	if err == nil {
		_ = json.Unmarshal(data, &st)
	}
	return st
}

func (d *Docker) managed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.readState().DaemonJSONManaged
}

func (d *Docker) setManaged() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.readState()
	if st.DaemonJSONManaged {
		return nil
	}
	st.DaemonJSONManaged = true
	data, _ := json.Marshal(st)
	if err := privateDir(d.stateDir()); err != nil {
		return err
	}
	return writeFileAs(filepath.Join(d.stateDir(), "state.json"), data, 0o600)
}

// Installed is the software's hook for an engine line the panel has just
// installed, called before its service is started: without a daemon.json
// yet, it writes the default log rotation, and on a kernel without
// iptables' extensions (iptablesCompat) the nftables backend and IPv4
// forwarding for it; then it restarts the engine once if it runs already
// (Debian's and Ubuntu's packages start it themselves). An existing
// daemon.json was there before the panel and stays as it is.
func (d *Docker) Installed(ctx context.Context, log io.Writer) {
	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(log, format, a...) }
	nft := !d.iptablesCompat(ctx)
	_, _, err := readConfFile(d.Root, daemonJSONPath, daemonJSONMax)
	switch {
	case err == nil:
		logf("%s exists already; it is left as it is.\n", daemonJSONPath)
		if nft {
			logf("This kernel lacks the iptables extensions Docker uses by default (xt_addrtype): unless %s sets \"firewall-backend\": \"nftables\", Docker may not start.\n", daemonJSONPath)
		}
		return
	case !errors.Is(err, fs.ErrNotExist):
		logf("%s cannot be read (%v); it is left as it is.\n", daemonJSONPath, err)
		return
	}
	if nft {
		if err := d.forwardForNftables(log); err != nil {
			logf("Switching on IPv4 forwarding failed: %v\n", err)
			d.Log.Warn("docker: IPv4 forwarding not switched on", "err", err)
		}
	}
	if err := writeConfFile(d.Root, daemonJSONPath, defaultDaemonJSON(nft), confWrite{Create: true, Mode: 0o644, MkdirAll: true}); err != nil {
		logf("Writing %s failed: %v\n", daemonJSONPath, err)
		d.Log.Warn("docker default daemon.json not written", "err", err)
		return
	}
	if err := d.setManaged(); err != nil {
		d.Log.Warn("docker state not recorded", "err", err)
	}
	logf("Wrote %s: container logs rotate at %s, %d files kept.\n", daemonJSONPath, helperapi.DockerLogSizeDefault, helperapi.DockerLogFilesDefault)
	if nft {
		logf("This kernel lacks the iptables extensions Docker uses by default (xt_addrtype, in kernel-modules-extra on EL 10): Docker makes its firewall rules with nftables instead.\n")
	}
	if !systemdRunning() || unitActive(ctx, dockerUnit) != "active" {
		return
	}
	logf("Restarting Docker so that it reads %s.\n", daemonJSONPath)
	if err := runCommand(ctx, log, "systemctl", "restart", dockerUnit); err != nil || !waitActiveFor(ctx, dockerUnit, dockerStartWait) {
		logf("Docker did not restart; it reads %s when it starts next.\n", daemonJSONPath)
		d.Log.Warn("docker restart after install failed", "err", err)
	}
}

// forwardForNftables switches IPv4 forwarding on, now and at boot, for an
// engine with nftables rules (dockerSysctlConf). IPv6 forwarding stays as
// it is: switched on, it would stop the host from taking its IPv6 address
// from router advertisements.
func (d *Docker) forwardForNftables(log io.Writer) error {
	conf := filepath.Join(d.Root, dockerSysctlConf)
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil { //nolint:gosec // G301: /etc/sysctl.d is world-readable.
		return err
	}
	body := "# Managed by Cairn: Docker makes its rules with nftables here and needs IPv4 forwarding.\nnet.ipv4.ip_forward = 1\n"
	if err := writeFileMode(conf, []byte(body), 0o644); err != nil {
		return err
	}
	proc := filepath.Join(d.Root, ipForwardProc)
	if cur, err := os.ReadFile(proc); err == nil && strings.TrimSpace(string(cur)) == "1" { //nolint:gosec // G304: a fixed path.
		return nil
	}
	if err := os.WriteFile(proc, []byte("1\n"), 0o644); err != nil { //nolint:gosec // G306: a kernel setting.
		return err
	}
	_, _ = fmt.Fprintln(log, "IPv4 forwarding switched on for Docker.")
	return nil
}

// Removed is the software's hook for an engine line the panel has just
// removed: IPv4 forwarding is no longer kept on at boot for it. It stays
// on until then, as an engine with iptables rules leaves it.
func (d *Docker) Removed(log io.Writer) {
	err := os.Remove(filepath.Join(d.Root, dockerSysctlConf))
	switch {
	case err == nil:
		_, _ = fmt.Fprintf(log, "Removed %s: IPv4 forwarding is no longer switched on at boot for Docker.\n", dockerSysctlConf)
	case !errors.Is(err, fs.ErrNotExist):
		d.Log.Warn("docker sysctl file not removed", "err", err)
	}
}

// settings changes the managed settings in daemon.json: merged into the
// file as it is, checked with dockerd --validate before anything is
// replaced, written as configuration files are (conffile.go), and applied
// by restarting the engine. An engine that does not start with the new
// file gets the previous one back and is started with it.
func (d *Docker) settings(ctx context.Context, _ helperapi.Caller, req helperapi.DockerSettings, log io.Writer) (any, error) {
	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(log, format, a...) }
	if _, installed := d.installedLine(ctx); !installed {
		if err := d.Client().Ping(ctx); err != nil {
			return nil, dockerErr(helperapi.CodeDockerNotInstalled, nil)
		}
	}
	cur, _, err := readConfFile(d.Root, daemonJSONPath, daemonJSONMax)
	existed := err == nil
	switch {
	case errors.Is(err, fs.ErrNotExist):
		cur = nil
	case errors.Is(err, errConfTooLarge):
		return nil, dockerErr(helperapi.CodeDockerDaemonJSON, map[string]any{"path": daemonJSONPath, "detail": "size"})
	case err != nil:
		return nil, confPkgErr(err)
	}
	keys, err := parseDaemonJSON(cur)
	if err != nil {
		return nil, dockerErr(helperapi.CodeDockerDaemonJSON, map[string]any{"path": daemonJSONPath, "detail": tailString(err.Error(), 300)})
	}
	merged, err := mergeSettings(keys, req)
	if err != nil {
		return nil, err
	}
	next, err := merged.encode()
	if err != nil {
		return nil, err
	}
	res := helperapi.DockerSettingsResult{}
	if existed && bytes.Equal(bytes.TrimSpace(cur), bytes.TrimSpace(next)) {
		logf("%s has these settings already.\n", daemonJSONPath)
		return res, d.setManaged()
	}
	if err := d.validate(ctx, log, next); err != nil {
		return nil, err
	}
	wasActive := systemdRunning() && unitActive(ctx, dockerUnit) == "active"
	if err := writeConfFile(d.Root, daemonJSONPath, next, confWrite{Create: true, Mode: 0o644, MkdirAll: true}); err != nil {
		return nil, confPkgErr(err)
	}
	res.Changed = true
	logf("Wrote %s.\n", daemonJSONPath)
	if err := d.setManaged(); err != nil {
		d.Log.Warn("docker state not recorded", "err", err)
	}
	if !wasActive {
		logf("Docker is not running; it reads the new settings when it starts.\n")
		return res, nil
	}
	started := time.Now()
	logf("Restarting Docker to apply them.\n")
	if err := d.restart(ctx, log); err == nil {
		res.Restarted = true
		d.Log.Info("docker settings changed", "mirrors", len(req.RegistryMirrors), "logMaxSize", req.LogMaxSize, "liveRestore", req.LiveRestore)
		return res, nil
	}
	why := journalTail(ctx, dockerUnit, started)
	logf("Docker did not start with the new settings; putting the previous %s back.\n%s\n", daemonJSONPath, why)
	var rerr error
	if existed {
		rerr = writeConfFile(d.Root, daemonJSONPath, cur, confWrite{})
	} else {
		rerr = removeConfFile(d.Root, daemonJSONPath)
	}
	if rerr != nil {
		d.Log.Error("restoring daemon.json failed", "err", rerr)
		return nil, dockerErr(helperapi.CodeDockerRestoreFailed, map[string]any{"path": daemonJSONPath,
			"output": tailString(strings.TrimSpace(why+"\n"+rerr.Error()), 1200)})
	}
	back := time.Now()
	if err := d.start(ctx, log); err != nil {
		return nil, dockerErr(helperapi.CodeDockerNotRunning, map[string]any{
			"output": tailString(strings.TrimSpace(why+"\n"+journalTail(ctx, dockerUnit, back)), 1200)})
	}
	logf("Docker runs again with the previous settings.\n")
	return nil, dockerErr(helperapi.CodeDockerRestartFailed, map[string]any{"output": why})
}

// validate checks a daemon.json with the engine's own "dockerd --validate"
// (Docker 23 and later), from a private copy, before it replaces the file.
func (d *Docker) validate(ctx context.Context, log io.Writer, data []byte) error {
	if err := privateDir(d.stateDir()); err != nil {
		return err
	}
	f, err := os.CreateTemp(d.stateDir(), "daemon-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, werr := f.Write(data)
	if cerr := f.Close(); werr != nil || cerr != nil {
		return errors.Join(werr, cerr)
	}
	argv := []string{"dockerd", "--validate", "--config-file", f.Name()}
	_, _ = fmt.Fprintf(log, "$ dockerd --validate --config-file %s\n", daemonJSONPath)
	out, err := checkCommand(ctx, argv)
	_, _ = io.WriteString(log, tailLines(out, 20))
	if err != nil {
		if strings.TrimSpace(out) == "" {
			if errors.Is(err, execx.ErrNotFound) {
				return dockerErr(helperapi.CodeDockerNoDockerd, nil)
			}
			out = err.Error()
		}
		// A temporary file's name means nothing to the reader.
		out = strings.ReplaceAll(out, f.Name(), daemonJSONPath)
		return dockerErr(helperapi.CodeDockerSettingsInvalid, map[string]any{"output": tailString(strings.TrimSpace(out), 1200)})
	}
	return nil
}

// restart restarts the engine and waits until it answers.
func (d *Docker) restart(ctx context.Context, log io.Writer) error {
	if err := runCommand(ctx, log, "systemctl", "restart", dockerUnit); err != nil {
		return err
	}
	return d.waitEngine(ctx)
}

// start starts the engine with its socket (after a failure systemd may
// refuse until told) and waits until it answers.
func (d *Docker) start(ctx context.Context, log io.Writer) error {
	_ = runCommand(ctx, io.Discard, "systemctl", "reset-failed", dockerUnit, dockerSocket)
	if err := runCommand(ctx, log, "systemctl", d.withSocket(ctx, "start")...); err != nil {
		return err
	}
	return d.waitEngine(ctx)
}

// withSocket is the systemctl command line of an action on the engine
// with its socket, when there is one: stopping the service alone would
// leave the socket to start it again at the next connection, and the
// service takes its listening socket from it.
func (d *Docker) withSocket(ctx context.Context, action string) []string {
	if _, ok := d.units(ctx)[dockerSocket]; ok {
		return []string{action, dockerSocket, dockerUnit}
	}
	return []string{action, dockerUnit}
}

// waitEngine waits until the engine's service is active and the engine
// answers.
func (d *Docker) waitEngine(ctx context.Context) error {
	if !waitActiveFor(ctx, dockerUnit, dockerStartWait) {
		return fmt.Errorf("%s did not start", dockerUnit)
	}
	deadline := time.Now().Add(dockerStartWait)
	for {
		ask, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := d.Client().Ping(ask)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("the engine does not answer: %w", err)
		}
		pause(time.Second)
	}
}

// service starts, stops or restarts the engine (docker.service, with
// docker.socket).
func (d *Docker) service(ctx context.Context, _ helperapi.Caller, req helperapi.DockerServiceRequest, log io.Writer) (any, error) {
	if !systemdRunning() {
		return nil, dockerErr(helperapi.CodeDockerNoSystemd, nil)
	}
	if _, ok := d.units(ctx)[dockerUnit]; !ok {
		return nil, dockerErr(helperapi.CodeDockerNoService, nil)
	}
	started := time.Now()
	var err error
	switch req.Action {
	case helperapi.ServiceStart:
		_, _ = fmt.Fprintf(log, "Starting Docker.\n")
		err = d.start(ctx, log)
	case helperapi.ServiceStop:
		_, _ = fmt.Fprintf(log, "Stopping Docker; its containers stop with it.\n")
		err = runCommand(ctx, log, "systemctl", d.withSocket(ctx, "stop")...)
	case helperapi.ServiceRestart:
		_, _ = fmt.Fprintf(log, "Restarting Docker.\n")
		err = d.restart(ctx, log)
	}
	if err != nil {
		return nil, dockerErr(helperapi.CodeDockerServiceFailed, map[string]any{"unit": dockerUnit, "output": journalTail(ctx, dockerUnit, started)})
	}
	d.Log.Info("docker service action", "action", req.Action)
	return nil, nil
}
