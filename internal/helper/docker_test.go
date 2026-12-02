// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// engineFake stands in for the Docker engine on a unix socket.
type engineFake struct {
	mu       sync.Mutex
	api      string
	mirrors  []string
	live     bool
	requests []string
	// auth answers POST /auth: the status, and an identity token.
	authStatus int
	authToken  string
	authBody   docker.AuthConfig
}

func (e *engineFake) serve(t *testing.T, sock string) {
	t.Helper()
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.requests = append(e.requests, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/_ping":
			_, _ = io.WriteString(w, "OK")
		case "/version":
			_ = json.NewEncoder(w).Encode(map[string]any{"Version": "29.1.3", "ApiVersion": e.api, "MinAPIVersion": "1.24"})
		case "/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"Containers": 3, "ContainersRunning": 1, "ContainersPaused": 0, "ContainersStopped": 2,
				"Images": 4, "Driver": "overlay2", "DockerRootDir": "/var/lib/docker", "CgroupDriver": "systemd", "CgroupVersion": "2",
				"LoggingDriver": "json-file", "LiveRestoreEnabled": e.live, "RegistryConfig": map[string]any{"Mirrors": e.mirrors},
				"Warnings": []string{"WARNING: No swap limit support"}})
		case "/auth":
			_ = json.NewDecoder(r.Body).Decode(&e.authBody)
			if e.authStatus != 0 && e.authStatus != 200 {
				w.WriteHeader(e.authStatus)
				_, _ = io.WriteString(w, `{"message":"login attempt to https://registry.example.com/v2/ failed with status: 401 Unauthorized"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Status": "Login Succeeded", "IdentityToken": e.authToken})
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func (e *engineFake) asked() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.requests)
}

// dockerEnv is a Docker engine of the helper on a fake system: Ubuntu
// 24.04's packages, systemd's answers and an engine on a socket.
type dockerEnv struct {
	f      *fakeSystem
	s      *Software
	d      *Docker
	o      *Ops
	r      *Registry
	engine *engineFake
	sock   string
	// checks are the dockerd --validate runs, with the file each checked.
	checks []string
	// checkFails makes the check fail with this output.
	checkFails string
}

func newDockerEnv(t *testing.T) *dockerEnv {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	e := &dockerEnv{f: &fakeSystem{systemd: true, isActive: "active"}, engine: &engineFake{api: "1.52"}}
	e.f.use(t)
	e.s, e.o, e.r = softwareFor(t, cat, "ubuntu-24.04", noble, "apt")
	e.sock = filepath.Join(t.TempDir(), "docker.sock")
	e.d = &Docker{Socket: e.sock, StateDir: filepath.Join(t.TempDir(), "docker"), Root: e.s.Root, Software: e.s, Log: slog.New(slog.DiscardHandler)}
	RegisterDocker(e.r, e.o, e.d)
	oldCheck, oldPause := checkCommand, pause
	t.Cleanup(func() { checkCommand, pause = oldCheck, oldPause })
	pause = func(time.Duration) {}
	checkCommand = func(_ context.Context, argv []string) (string, error) {
		if argv[0] != "dockerd" || argv[1] != "--validate" || argv[2] != "--config-file" {
			t.Errorf("unexpected check %v", argv)
		}
		data, err := os.ReadFile(argv[3])
		if err != nil {
			t.Errorf("checked file unreadable: %v", err)
		}
		e.checks = append(e.checks, string(data))
		if e.checkFails != "" {
			return "unable to configure the Docker daemon with file " + argv[3] + ": " + e.checkFails + "\n", &execx.ExitError{Name: "dockerd", ExitCode: 1}
		}
		return "configuration OK\n", nil
	}
	return e
}

// units sets what systemd says of docker.service and docker.socket.
func (e *dockerEnv) units(service, socket string) {
	e.f.systemctlShow = "LoadState=loaded\nActiveState=" + service + "\nCanReload=no\n\nLoadState=loaded\nActiveState=" + socket + "\nCanReload=no\n"
}

// installed makes Ubuntu's docker.io 29 installed, by the panel when
// origin is set.
func (e *dockerEnv) installed(t *testing.T, origin string) {
	t.Helper()
	e.f.installed["docker.io"] = "29.1.3-0ubuntu3~24.04.2"
	if origin != "" {
		if err := e.s.setOrigin("docker", "29", origin); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *dockerEnv) status(t *testing.T) helperapi.DockerStatus {
	t.Helper()
	st, err := call[helperapi.DockerStatus](t, e.r, helperapi.ActionDockerStatus, helperapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (e *dockerEnv) daemonJSON(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.s.Root, daemonJSONPath))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *dockerEnv) runOp(t *testing.T, action string, req any) (helperapi.Op, string) {
	t.Helper()
	ref, err := call[helperapi.OpRef](t, e.r, action, req)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	op := waitOp(t, e.o, ref.ID, helperapi.OpSucceeded, helperapi.OpFailed)
	res, _ := e.o.Get(ref.ID, 0)
	return op, res.Log
}

// The status tells apart no engine, an engine the panel installed, one it
// did not (external), a stopped one, which is not asked (its socket would
// start it), and one too old to manage.
func TestDockerStatus(t *testing.T) {
	e := newDockerEnv(t)

	st := e.status(t)
	if st.Installed || st.Origin != "" || st.Reachable || st.Service != helperapi.DockerServiceNone || st.Systemd || st.MinAPIVersion != "1.44" {
		t.Fatalf("no engine: %+v", st)
	}

	// Installed by the panel, running.
	e.installed(t, catalog.OriginSystem)
	e.units("active", "active")
	e.engine.mirrors, e.engine.live = []string{"https://mirror.example.com/"}, true
	e.engine.serve(t, e.sock)
	writeSystemFile(t, e.s.Root, daemonJSONPath, `{"log-opts":{"max-size":"20m","max-file":"5"},"data-root":"/srv/docker-data"}`)
	if err := e.d.setManaged(); err != nil {
		t.Fatal(err)
	}
	st = e.status(t)
	if !st.Installed || st.Software != "docker" || st.Line != "29" || st.Origin != "system" || !st.Reachable || !st.Supported ||
		st.Service != helperapi.DockerServiceRunning || st.Socket != "active" || !st.Systemd || st.Version != "29.1.3" || st.APIVersion != "1.52" {
		t.Fatalf("installed: %+v", st)
	}
	if st.StorageDriver != "overlay2" || st.RootDir != "/var/lib/docker" || st.CgroupVersion != "2" || st.Containers.Running != 1 ||
		st.Containers.Total != 3 || st.Images != 4 || len(st.Warnings) != 1 || st.LogDriver != "json-file" {
		t.Fatalf("engine facts: %+v", st)
	}
	// The mirrors and live restore the engine runs with; the rotation of
	// daemon.json.
	if s := st.Settings; strings.Join(s.RegistryMirrors, " ") != "https://mirror.example.com" || !s.LiveRestore || s.LogMaxSize != "20m" || s.LogMaxFiles != 5 {
		t.Fatalf("settings: %+v", st.Settings)
	}
	if !st.DaemonJSON.Exists || !st.DaemonJSON.Managed || st.DaemonJSON.Invalid {
		t.Fatalf("daemon.json: %+v", st.DaemonJSON)
	}

	// Not recorded as the panel's: someone else installed it.
	if err := e.s.setOrigin("docker", "29", ""); err != nil {
		t.Fatal(err)
	}
	if st = e.status(t); st.Origin != helperapi.DockerOriginExternal || !st.Installed {
		t.Fatalf("external: %+v", st)
	}
	// An engine answering without catalog packages (a snap, get.docker.com
	// with packages the catalog does not know) is external too.
	delete(e.f.installed, "docker.io")
	if st = e.status(t); st.Origin != helperapi.DockerOriginExternal || st.Installed || !st.Reachable {
		t.Fatalf("external, no packages: %+v", st)
	}

	// Stopped: the engine is not asked.
	e.installed(t, "")
	before := len(e.engine.asked())
	e.units("inactive", "active")
	if st = e.status(t); st.Reachable || st.Service != helperapi.DockerServiceStopped || len(e.engine.asked()) != before {
		t.Fatalf("stopped: %+v %v", st, e.engine.asked()[before:])
	}
	e.units("failed", "inactive")
	if st = e.status(t); st.Reachable || st.Service != helperapi.DockerServiceFailed {
		t.Fatalf("failed: %+v", st)
	}
	// Starting, and answering already: it runs.
	e.units("activating", "active")
	if st = e.status(t); !st.Reachable || st.Service != helperapi.DockerServiceRunning {
		t.Fatalf("activating: %+v", st)
	}

	// Too old: its version only.
	e.units("active", "active")
	e.engine.api = "1.43"
	if st = e.status(t); !st.Reachable || st.Supported || st.Version != "29.1.3" || st.StorageDriver != "" {
		t.Fatalf("unsupported: %+v", st)
	}
	if _, err := e.d.Engine(context.Background()); code(err) != helperapi.CodeDockerUnsupported {
		t.Fatalf("engine of an old one: %v", err)
	}

	// A daemon.json that is not an object is reported, not read.
	writeSystemFile(t, e.s.Root, daemonJSONPath, `["x"]`)
	if st = e.status(t); !st.DaemonJSON.Invalid || st.Settings.LogMaxSize != "" {
		t.Fatalf("invalid daemon.json: %+v", st.DaemonJSON)
	}
}

func TestDockerEngineErrors(t *testing.T) {
	e := newDockerEnv(t)
	ctx := context.Background()
	if _, err := e.d.Engine(ctx); code(err) != helperapi.CodeDockerNotInstalled {
		t.Fatalf("nothing: %v", err)
	}
	e.installed(t, catalog.OriginSystem)
	if _, err := e.d.Engine(ctx); code(err) != helperapi.CodeDockerUnreachable {
		t.Fatalf("stopped: %v", err)
	}
	e.engine.serve(t, e.sock)
	if c, err := e.d.Engine(ctx); err != nil || c == nil {
		t.Fatalf("running: %v", err)
	}
	if err := engineErr(&docker.Error{Status: 409, Message: "in use"}); code(err) != helperapi.CodeDockerEngine {
		t.Fatalf("engine error: %v", err)
	}
}

func TestMergeSettings(t *testing.T) {
	keys, err := parseDaemonJSON([]byte(`{"data-root":"/srv/docker-data","log-opts":{"max-size":"20m","max-file":"5","labels":"app"},
		"registry-mirrors":["https://old.example.com"],"live-restore":true,"features":{"containerd-snapshotter":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeSettings(keys, helperapi.DockerSettings{RegistryMirrors: []string{"https://a.example.com", "https://b.example.com"},
		LogMaxSize: "10m", LogMaxFiles: 3})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := merged.encode()
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	// Every other key stays; live restore off drops its key; the driver
	// is written as json-file; the log options keep their others.
	want := `{"data-root":"/srv/docker-data","features":{"containerd-snapshotter":true},"log-driver":"json-file",` +
		`"log-opts":{"labels":"app","max-file":"3","max-size":"10m"},"registry-mirrors":["https://a.example.com","https://b.example.com"]}`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Fatalf("merged:\n%s\nwant\n%s", b, want)
	}
	if !strings.HasSuffix(string(out), "\n") || !strings.Contains(string(out), "\n  \"data-root\"") {
		t.Fatalf("encoding: %q", out)
	}
	// Nothing set: the panel's keys go, the others stay.
	merged, _ = mergeSettings(keys, helperapi.DockerSettings{})
	if _, ok := merged["registry-mirrors"]; ok || merged["live-restore"] != nil || string(merged["log-opts"]) != `{"labels":"app"}` {
		t.Fatalf("cleared: %s", merged["log-opts"])
	}
	merged, _ = mergeSettings(daemonJSON{"log-opts": json.RawMessage(`{"max-size":"1m"}`)}, helperapi.DockerSettings{LiveRestore: true})
	if _, ok := merged["log-opts"]; ok || string(merged["live-restore"]) != "true" {
		t.Fatalf("empty log options: %v", merged)
	}
	// Rotation keeps the local driver, and refuses one that does not log
	// to files.
	merged, _ = mergeSettings(daemonJSON{"log-driver": json.RawMessage(`"local"`)}, helperapi.DockerSettings{LogMaxSize: "5m", LogMaxFiles: 2})
	if string(merged["log-driver"]) != `"local"` {
		t.Fatalf("local: %s", merged["log-driver"])
	}
	if _, err := mergeSettings(daemonJSON{"log-driver": json.RawMessage(`"journald"`)}, helperapi.DockerSettings{LogMaxSize: "5m", LogMaxFiles: 2}); code(err) != helperapi.CodeDockerLogDriver {
		t.Fatalf("journald: %v", err)
	}
	if _, err := mergeSettings(daemonJSON{"log-driver": json.RawMessage(`"journald"`)}, helperapi.DockerSettings{}); err != nil {
		t.Fatalf("journald without rotation: %v", err)
	}
	if _, err := mergeSettings(daemonJSON{"log-opts": json.RawMessage(`"x"`)}, helperapi.DockerSettings{}); code(err) != helperapi.CodeDockerDaemonJSON {
		t.Fatalf("bad log options: %v", err)
	}
	for _, bad := range []string{`[]`, `"x"`, `{`, `null`} {
		if _, err := parseDaemonJSON([]byte(bad)); err == nil {
			t.Errorf("%s parsed", bad)
		}
	}
	if keys, err := parseDaemonJSON([]byte(" \n")); err != nil || len(keys) != 0 {
		t.Errorf("empty file: %v %v", keys, err)
	}
	s := settingsOf(daemonJSON{"log-opts": json.RawMessage(`{"max-size":"10m","max-file":"x"}`)})
	if s.LogMaxSize != "10m" || s.LogMaxFiles != 0 || s.RegistryMirrors == nil {
		t.Fatalf("settings of a bad max-file: %+v", s)
	}
}

// Settings go into daemon.json only once dockerd --validate accepts the
// whole file, and apply with a restart; an engine that does not start
// with them gets the previous file back.
func TestDockerSettings(t *testing.T) {
	e := newDockerEnv(t)
	req := helperapi.DockerSettings{RegistryMirrors: []string{"https://mirror.example.com"}, LogMaxSize: "10m", LogMaxFiles: 3, LiveRestore: true}

	// No engine at all.
	op, _ := e.runOp(t, helperapi.ActionDockerSettings, req)
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerNotInstalled {
		t.Fatalf("no engine: %+v", op.Error)
	}

	e.installed(t, "")
	e.engine.serve(t, e.sock)
	e.units("active", "active")
	original := `{"data-root": "/srv/docker-data"}`
	writeSystemFile(t, e.s.Root, daemonJSONPath, original)

	// Refused by dockerd: nothing changes.
	e.checkFails = "invalid mirror"
	op, log := e.runOp(t, helperapi.ActionDockerSettings, req)
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerSettingsInvalid || !strings.Contains(op.Error.Params["output"].(string), "invalid mirror") ||
		strings.Contains(op.Error.Params["output"].(string), e.d.StateDir) {
		t.Fatalf("refused: %+v\n%s", op.Error, log)
	}
	if e.daemonJSON(t) != original || e.f.ran("systemctl restart") || e.d.managed() {
		t.Fatalf("changed after a refused check: %s %v", e.daemonJSON(t), e.f.cmds)
	}
	if len(e.checks) != 1 || !strings.Contains(e.checks[0], `"data-root": "/srv/docker-data"`) || !strings.Contains(e.checks[0], `"max-size": "10m"`) {
		t.Fatalf("checked: %v", e.checks)
	}
	if entries, _ := os.ReadDir(e.d.StateDir); len(entries) != 0 {
		t.Fatalf("checked copy left: %v", entries)
	}

	// Accepted: written, the engine restarted, the file the panel's.
	e.checkFails = ""
	op, log = e.runOp(t, helperapi.ActionDockerSettings, req)
	var res helperapi.DockerSettingsResult
	_ = json.Unmarshal(op.Result, &res)
	if op.State != helperapi.OpSucceeded || !res.Changed || !res.Restarted || !e.f.ran("systemctl restart docker.service") {
		t.Fatalf("saved: %+v %+v\n%s", op.Error, res, log)
	}
	got := e.daemonJSON(t)
	if !strings.Contains(got, `"data-root": "/srv/docker-data"`) || !strings.Contains(got, `"registry-mirrors": [`) || !strings.Contains(got, `"live-restore": true`) {
		t.Fatalf("daemon.json:\n%s", got)
	}
	if !e.d.managed() {
		t.Fatal("not recorded as the panel's")
	}
	if info, err := os.Stat(e.d.StateDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("state directory: %v %v", info, err)
	}

	// The same again: nothing to do.
	restarts := strings.Count(strings.Join(e.f.cmds, "\n"), "systemctl restart")
	op, _ = e.runOp(t, helperapi.ActionDockerSettings, req)
	_ = json.Unmarshal(op.Result, &res)
	if op.State != helperapi.OpSucceeded || res.Changed || strings.Count(strings.Join(e.f.cmds, "\n"), "systemctl restart") != restarts {
		t.Fatalf("unchanged: %+v %+v", op.Error, res)
	}

	// The engine does not start with the new file: the previous one comes
	// back, and the engine is started with it.
	e.f.failPrefix = "systemctl restart"
	e.f.journal = "unable to configure the Docker daemon: mirror unreachable"
	before := e.daemonJSON(t)
	op, log = e.runOp(t, helperapi.ActionDockerSettings, helperapi.DockerSettings{})
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerRestartFailed || !strings.Contains(op.Error.Params["output"].(string), "mirror unreachable") {
		t.Fatalf("restart failed: %+v\n%s", op.Error, log)
	}
	if e.daemonJSON(t) != before || !e.f.ran("systemctl start docker.socket docker.service") {
		t.Fatalf("not put back: %s %v", e.daemonJSON(t), e.f.cmds)
	}
	// Not even with the previous file.
	e.f.failPrefix = "systemctl "
	op, _ = e.runOp(t, helperapi.ActionDockerSettings, helperapi.DockerSettings{})
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerNotRunning || e.daemonJSON(t) != before {
		t.Fatalf("not running: %+v", op.Error)
	}
	e.f.failPrefix = ""

	// A stopped engine reads the settings when it starts.
	e.units("inactive", "inactive")
	e.f.isActive = "inactive"
	restarts = strings.Count(strings.Join(e.f.cmds, "\n"), "systemctl restart")
	op, _ = e.runOp(t, helperapi.ActionDockerSettings, helperapi.DockerSettings{LiveRestore: true})
	_ = json.Unmarshal(op.Result, &res)
	if op.State != helperapi.OpSucceeded || !res.Changed || res.Restarted || strings.Count(strings.Join(e.f.cmds, "\n"), "systemctl restart") != restarts {
		t.Fatalf("stopped engine: %+v %+v", op.Error, res)
	}

	// A file the panel cannot read is not changed.
	writeSystemFile(t, e.s.Root, daemonJSONPath, `{"log-opts": `)
	op, _ = e.runOp(t, helperapi.ActionDockerSettings, req)
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerDaemonJSON || e.daemonJSON(t) != `{"log-opts": ` {
		t.Fatalf("broken file: %+v", op.Error)
	}
	// Requests are checked by the helper too.
	if _, err := call[helperapi.OpRef](t, e.r, helperapi.ActionDockerSettings, helperapi.DockerSettings{RegistryMirrors: []string{"http://x"}}); code(err) != "validation.invalid" {
		t.Fatalf("bad mirror: %v", err)
	}
}

// A settings change on an engine without daemon.json creates it; a
// failed restart then removes it again.
func TestDockerSettingsWithoutFile(t *testing.T) {
	e := newDockerEnv(t)
	e.installed(t, "")
	e.engine.serve(t, e.sock)
	e.units("active", "active")
	e.f.failPrefix = "systemctl restart"
	op, _ := e.runOp(t, helperapi.ActionDockerSettings, helperapi.DockerSettings{LiveRestore: true})
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerRestartFailed {
		t.Fatalf("restart failed: %+v", op.Error)
	}
	if _, err := os.Stat(filepath.Join(e.s.Root, daemonJSONPath)); !os.IsNotExist(err) {
		t.Fatalf("daemon.json left: %v", err)
	}
}

// An engine the panel installs gets the default log rotation, unless it
// has a daemon.json already; a running one restarts once to read it.
func TestDockerInstalledHook(t *testing.T) {
	e := newDockerEnv(t)
	var log strings.Builder
	e.d.Installed(context.Background(), &log)
	var keys map[string]any
	if err := json.Unmarshal([]byte(e.daemonJSON(t)), &keys); err != nil || keys["log-driver"] != "json-file" ||
		keys["log-opts"].(map[string]any)["max-size"] != "10m" || keys["log-opts"].(map[string]any)["max-file"] != "3" {
		t.Fatalf("default: %v %v", keys, err)
	}
	if !e.d.managed() || !e.f.ran("systemctl restart docker.service") || !strings.Contains(log.String(), "Wrote /etc/docker/daemon.json") {
		t.Fatalf("hook: %v %s", e.f.cmds, log.String())
	}
	// Existing: left alone, no restart.
	writeSystemFile(t, e.s.Root, daemonJSONPath, `{"debug": true}`)
	e.f.cmds = nil
	log.Reset()
	e.d.Installed(context.Background(), &log)
	if e.daemonJSON(t) != `{"debug": true}` || e.f.ran("systemctl") || !strings.Contains(log.String(), "left as it is") {
		t.Fatalf("existing: %v %s", e.f.cmds, log.String())
	}
	// A stopped engine is not started for it.
	e2 := newDockerEnv(t)
	e2.f.isActive = "inactive"
	e2.d.Installed(context.Background(), io.Discard)
	if e2.f.ran("systemctl restart") || e2.daemonJSON(t) == "" {
		t.Fatalf("stopped: %v", e2.f.cmds)
	}
	if strings.Contains(e2.daemonJSON(t), "firewall-backend") {
		t.Fatal("nftables without a module tree to look in")
	}
}

// On a kernel without iptables' extensions (EL 10 without
// kernel-modules-extra) the engine gets the nftables backend and IPv4
// forwarding, which it does not switch on itself with nftables; removing
// the engine drops the forwarding at boot.
func TestDockerInstalledNftables(t *testing.T) {
	kernel := func(t *testing.T, root string, dep string) {
		t.Helper()
		writeSystemFile(t, root, "/proc/sys/kernel/osrelease", "6.12.0-55.el10_0.x86_64\n")
		writeSystemFile(t, root, "/proc/sys/net/ipv4/ip_forward", "0\n")
		writeSystemFile(t, root, "/lib/modules/6.12.0-55.el10_0.x86_64/modules.dep", dep)
	}
	e := newDockerEnv(t)
	e.f.isActive = "inactive"
	kernel(t, e.s.Root, "kernel/net/netfilter/nf_tables.ko.xz:\nkernel/net/netfilter/nft_nat.ko.xz: kernel/net/netfilter/nf_tables.ko.xz\n")
	var log strings.Builder
	e.d.Installed(context.Background(), &log)
	var keys map[string]any
	if err := json.Unmarshal([]byte(e.daemonJSON(t)), &keys); err != nil || keys["firewall-backend"] != "nftables" || keys["log-driver"] != "json-file" {
		t.Fatalf("daemon.json: %v %v", keys, err)
	}
	conf, err := os.ReadFile(filepath.Join(e.s.Root, dockerSysctlConf))
	if err != nil || !strings.Contains(string(conf), "net.ipv4.ip_forward = 1") {
		t.Fatalf("sysctl: %q %v", conf, err)
	}
	if fw, _ := os.ReadFile(filepath.Join(e.s.Root, ipForwardProc)); strings.TrimSpace(string(fw)) != "1" {
		t.Fatalf("forwarding: %q", fw)
	}
	if !strings.Contains(log.String(), "nftables instead") {
		t.Fatalf("log: %s", log.String())
	}
	e.d.Removed(&log)
	if _, err := os.Stat(filepath.Join(e.s.Root, dockerSysctlConf)); !os.IsNotExist(err) {
		t.Fatalf("sysctl file left: %v", err)
	}
	// The extensions there (a module, or built in): iptables, nothing else.
	for _, f := range []string{"modules.dep", "modules.builtin"} {
		e2 := newDockerEnv(t)
		e2.f.isActive = "inactive"
		kernel(t, e2.s.Root, "kernel/net/netfilter/nf_tables.ko.xz:\n")
		writeSystemFile(t, e2.s.Root, "/lib/modules/6.12.0-55.el10_0.x86_64/"+f, "kernel/net/netfilter/xt_addrtype.ko.xz:\n")
		e2.d.Installed(context.Background(), io.Discard)
		if strings.Contains(e2.daemonJSON(t), "firewall-backend") || fileExists(filepath.Join(e2.s.Root, dockerSysctlConf)) {
			t.Fatalf("%s: %s", f, e2.daemonJSON(t))
		}
	}
	// An existing daemon.json stays, with a hint in the log.
	e3 := newDockerEnv(t)
	kernel(t, e3.s.Root, "")
	writeSystemFile(t, e3.s.Root, daemonJSONPath, `{"debug": true}`)
	log.Reset()
	e3.d.Installed(context.Background(), &log)
	if e3.daemonJSON(t) != `{"debug": true}` || !strings.Contains(log.String(), "firewall-backend") || fileExists(filepath.Join(e3.s.Root, dockerSysctlConf)) {
		t.Fatalf("existing: %s %s", e3.daemonJSON(t), log.String())
	}
}

// Installing an engine line holds the docker lock and calls the hook once
// the packages are in.
func TestDockerInstallCallsTheHook(t *testing.T) {
	e := newDockerEnv(t)
	e.f.madison = strings.Join([]string{
		" docker.io | 29.1.3-0ubuntu3~24.04.2 | http://archive.ubuntu.com/ubuntu noble-updates/universe amd64 Packages",
		" docker-compose-v2 | 2.40.3+ds1-0ubuntu1~24.04.1 | http://archive.ubuntu.com/ubuntu noble-updates/universe amd64 Packages",
		" docker-buildx | 0.30.1-0ubuntu1~24.04.1 | http://archive.ubuntu.com/ubuntu noble-updates/universe amd64 Packages",
	}, "\n")
	e.s.ContainerEngineInstalled = e.d.Installed
	op, log := e.runOp(t, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "docker", Line: "29"})
	if op.State != helperapi.OpSucceeded || !strings.Contains(log, "Wrote /etc/docker/daemon.json") || !e.f.ran("systemctl enable --now docker") {
		t.Fatalf("install: %+v\n%s", op.Error, log)
	}
	// Before the service starts: EL 10's engine would not start without it.
	if w, en := strings.Index(log, "Wrote /etc/docker/daemon.json"), strings.Index(log, "enable --now"); en >= 0 && w > en {
		t.Fatalf("daemon.json written after the service started:\n%s", log)
	}
	if got := engineLocks(e.s.Catalog, "docker"); strings.Join(got, ",") != LockDocker {
		t.Fatalf("locks: %v", got)
	}
	if got := e.s.lineLocks("docker", "29"); strings.Join(got, ",") != LockDocker {
		t.Fatalf("line locks: %v", got)
	}
	if engineLocks(e.s.Catalog, "nginx") != nil {
		t.Fatal("nginx holds the docker lock")
	}
}

// The engine's service stops and starts with its socket, which would
// start it again otherwise.
func TestDockerService(t *testing.T) {
	e := newDockerEnv(t)
	e.installed(t, catalog.OriginSystem)
	e.engine.serve(t, e.sock)
	e.units("active", "active")
	for action, cmd := range map[string]string{
		helperapi.ServiceStop:    "systemctl stop docker.socket docker.service",
		helperapi.ServiceStart:   "systemctl start docker.socket docker.service",
		helperapi.ServiceRestart: "systemctl restart docker.service",
	} {
		op, log := e.runOp(t, helperapi.ActionDockerService, helperapi.DockerServiceRequest{Action: action})
		if op.State != helperapi.OpSucceeded || !e.f.ran(cmd) {
			t.Fatalf("%s: %+v %v\n%s", action, op.Error, e.f.cmds, log)
		}
	}
	e.f.failPrefix = "systemctl restart"
	e.f.journal = "failed to start daemon"
	op, _ := e.runOp(t, helperapi.ActionDockerService, helperapi.DockerServiceRequest{Action: helperapi.ServiceRestart})
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerServiceFailed || op.Error.Params["output"] != "failed to start daemon" {
		t.Fatalf("failed: %+v", op.Error)
	}
	e.f.failPrefix = ""
	// The software page's service buttons do the same.
	if strings.Join(serviceArgs(helperapi.ServiceStop, "docker"), " ") != "stop docker.socket docker" ||
		strings.Join(serviceArgs(helperapi.ServiceRestart, "docker"), " ") != "restart docker" ||
		strings.Join(serviceArgs(helperapi.ServiceStop, "nginx"), " ") != "stop nginx" {
		t.Fatal("software service arguments")
	}
	// No unit (a snap), no systemd.
	e.f.systemctlShow = "LoadState=not-found\nActiveState=inactive\n\nLoadState=not-found\nActiveState=inactive\n"
	if op, _ := e.runOp(t, helperapi.ActionDockerService, helperapi.DockerServiceRequest{Action: helperapi.ServiceStart}); op.Error == nil || op.Error.Code != helperapi.CodeDockerNoService {
		t.Fatalf("no unit: %+v", op.Error)
	}
	e.f.systemd = false
	if op, _ := e.runOp(t, helperapi.ActionDockerService, helperapi.DockerServiceRequest{Action: helperapi.ServiceStart}); op.Error == nil || op.Error.Code != helperapi.CodeDockerNoSystemd {
		t.Fatalf("no systemd: %+v", op.Error)
	}
	if _, err := call[helperapi.OpRef](t, e.r, helperapi.ActionDockerService, helperapi.DockerServiceRequest{Action: "reload"}); code(err) != "validation.invalid" {
		t.Fatalf("reload: %v", err)
	}
}

// Logins are checked by the engine, kept root only in Docker's own
// format, listed without passwords, and used for pulls of their
// registry's images.
func TestDockerRegistryLogins(t *testing.T) {
	e := newDockerEnv(t)
	e.installed(t, catalog.OriginSystem)
	e.units("active", "active")

	login := helperapi.DockerLoginRequest{Server: "registry.example.com:5000", Username: "deploy", Password: "s3cret:pw"}
	if _, err := call[helperapi.DockerRegistry](t, e.r, helperapi.ActionDockerLogin, login); code(err) != helperapi.CodeDockerUnreachable {
		t.Fatalf("engine stopped: %v", err)
	}
	e.engine.serve(t, e.sock)
	e.engine.authStatus = 401
	_, err := call[helperapi.DockerRegistry](t, e.r, helperapi.ActionDockerLogin, login)
	if code(err) != helperapi.CodeDockerLoginFailed || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("refused: %v", err)
	}
	if _, err := os.Stat(e.d.configPath()); !os.IsNotExist(err) {
		t.Fatal("refused login saved")
	}

	e.engine.authStatus = 200
	reg, err := call[helperapi.DockerRegistry](t, e.r, helperapi.ActionDockerLogin, login)
	if err != nil || reg.Server != "registry.example.com:5000" || reg.Username != "deploy" {
		t.Fatalf("login: %+v %v", reg, err)
	}
	if e.engine.authBody.ServerAddress != "registry.example.com:5000" || e.engine.authBody.Password != "s3cret:pw" {
		t.Fatalf("auth request: %+v", e.engine.authBody)
	}
	hub := helperapi.DockerLoginRequest{Server: "docker.io", Username: "me", Password: "hub-token"}
	if _, err := call[helperapi.DockerRegistry](t, e.r, helperapi.ActionDockerLogin, hub); err != nil {
		t.Fatal(err)
	}
	// Docker's own config.json, 0600, under Docker Hub's usual key.
	info, err := os.Stat(e.d.configPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config.json: %v %v", info, err)
	}
	var cfg dockerConfigFile
	data, _ := os.ReadFile(e.d.configPath())
	if err := json.Unmarshal(data, &cfg); err != nil || cfg.Auths[helperapi.DockerHubServer].Auth != base64.StdEncoding.EncodeToString([]byte("me:hub-token")) ||
		cfg.Auths["registry.example.com:5000"].Auth == "" {
		t.Fatalf("config.json: %s", data)
	}

	list, err := call[helperapi.DockerRegistries](t, e.r, helperapi.ActionDockerRegistries, helperapi.Empty{})
	raw, _ := json.Marshal(list)
	if err != nil || len(list.Registries) != 2 || list.Registries[0].Server != "docker.io" || list.Registries[1].Username != "deploy" ||
		strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), "hub-token") {
		t.Fatalf("list: %s %v", raw, err)
	}

	// Pulls of an image get its registry's login.
	for image, want := range map[string]docker.AuthConfig{
		"nginx:1.30":                            {Username: "me", Password: "hub-token", ServerAddress: helperapi.DockerHubServer},
		"registry.example.com:5000/team/app:v2": {Username: "deploy", Password: "s3cret:pw", ServerAddress: "registry.example.com:5000"},
	} {
		h, err := e.d.RegistryAuth(image)
		var got docker.AuthConfig
		b, _ := base64.URLEncoding.DecodeString(h)
		if err != nil || json.Unmarshal(b, &got) != nil || got != want {
			t.Errorf("%s: %+v %v", image, got, err)
		}
	}
	if h, err := e.d.RegistryAuth("ghcr.io/owner/app"); err != nil || h != "" {
		t.Errorf("no login: %q %v", h, err)
	}
	if _, err := e.d.RegistryAuth("Bad Image"); code(err) != "validation.invalid" {
		t.Errorf("bad image: %v", err)
	}

	// A registry answering with an identity token: kept instead of the
	// password.
	e.engine.authToken = "id-token"
	if _, err := call[helperapi.DockerRegistry](t, e.r, helperapi.ActionDockerLogin, helperapi.DockerLoginRequest{Server: "ghcr.io", Username: "bot", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	h, _ := e.d.RegistryAuth("ghcr.io/owner/app")
	var got docker.AuthConfig
	b, _ := base64.URLEncoding.DecodeString(h)
	if json.Unmarshal(b, &got) != nil || got.IdentityToken != "id-token" || got.Password != "" || got.Username != "bot" {
		t.Fatalf("token: %+v", got)
	}

	if _, err := call[helperapi.Empty](t, e.r, helperapi.ActionDockerLogout, helperapi.DockerLogoutRequest{Server: "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call[helperapi.Empty](t, e.r, helperapi.ActionDockerLogout, helperapi.DockerLogoutRequest{Server: "docker.io"}); code(err) != helperapi.CodeDockerRegistryUnknown {
		t.Fatalf("second logout: %v", err)
	}
	if h, _ := e.d.RegistryAuth("nginx"); h != "" {
		t.Fatal("logged out, still used")
	}
	if e.d.ConfigDir() != e.d.StateDir {
		t.Fatal("DOCKER_CONFIG")
	}
}

// On a locked server, what gives root on the host is refused; elsewhere
// everything passes.
func TestDockerRootAccess(t *testing.T) {
	d := &Docker{}
	risky := DockerHostAccess{Privileged: true, Mounts: []string{"/"}}
	if err := d.CheckRootAccess(risky); err != nil {
		t.Fatalf("unlocked: %v", err)
	}
	d.RootAccess = "never"
	for what, a := range map[string]DockerHostAccess{
		"privileged":    {Privileged: true},
		"network":       {NetworkMode: "host"},
		"pid":           {PidMode: "host"},
		"ipc":           {IpcMode: "host"},
		"userns":        {UsernsMode: "host"},
		"uts":           {UTSMode: "host"},
		"cgroupns":      {CgroupnsMode: "host"},
		"capabilities":  {CapAdd: []string{"SYS_ADMIN"}},
		"devices":       {Devices: []string{"/dev/sda"}},
		"volumes_from":  {VolumesFrom: []string{"other"}},
		"cgroup_parent": {CgroupParent: "cairn.slice"},
		"security_opt":  {SecurityOpt: []string{"no-new-privileges", "seccomp=unconfined"}},
		"volume_driver": {VolumeDrivers: []string{"local", "rexray"}},
		"mount":         {Mounts: []string{"/srv/docker/app/data", "/etc"}},
	} {
		err := d.CheckRootAccess(a)
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != helperapi.CodeDockerLocked || he.Params["what"] != what {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := d.CheckRootAccess(DockerHostAccess{DeviceRequests: 1}); err == nil {
		t.Error("a GPU request passes")
	}
	for _, opt := range []string{"apparmor=unconfined", "label=disable", "label:disable", "systempaths=unconfined", "label=type:spc_t",
		"label=type:container_runtime_t", "seccomp=/etc/profile.json", "apparmor=docker-default"} {
		if securityOptAllowed(opt) {
			t.Errorf("%s passes", opt)
		}
	}
	for _, opt := range []string{"no-new-privileges", "no-new-privileges:true", "no-new-privileges=true", "label=level:s0:c100,c200", "label:user:system_u"} {
		if !securityOptAllowed(opt) {
			t.Errorf("%s refused", opt)
		}
	}
	ok := DockerHostAccess{NetworkMode: "bridge", PidMode: "container:db", Mounts: []string{"/srv/docker/app/data"},
		SecurityOpt: []string{"no-new-privileges:true"}, VolumeDrivers: []string{"local", ""}}
	if err := d.CheckRootAccess(ok); err != nil {
		t.Fatalf("plain container: %v", err)
	}
}

// Mount paths are judged with their links followed, also where the path
// does not exist yet and the engine would make it through a link.
func TestDockerMountAllowed(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, DockerProjectsDir, "app")
	if err := os.MkdirAll(filepath.Join(proj, "data"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"abs": "/", "rel": "../../..", "inside": "data", "other": "../other"} {
		if err := os.Symlink(target, filepath.Join(proj, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/srv/docker/app/data", "/srv/docker/app/new/dir", "/srv/docker/app/inside", "/srv/docker/app/inside/x",
		"/srv/docker/app/other/y"} {
		if !mountAllowed(root, p) {
			t.Errorf("%s refused", p)
		}
	}
	for _, p := range []string{"/", "/etc", "/srv/docker", "/srv/docker/../etc", "/run/docker.sock", "/srv/docker/app/docker.sock",
		"relative/path", "/srv/dockerx/a", "/srv/docker/app/abs", "/srv/docker/app/abs/etc", "/srv/docker/app/abs/root/.ssh",
		"/srv/docker/app/rel", "/srv/docker/app/rel/new"} {
		if mountAllowed(root, p) {
			t.Errorf("%s allowed", p)
		}
	}
	if src, ok := volumeBindSource(map[string]string{"type": "none", "o": "bind", "device": "/etc"}); !ok || src != "/etc" {
		t.Errorf("bind volume: %q %v", src, ok)
	}
	if _, ok := volumeBindSource(map[string]string{"type": "nfs", "o": "addr=10.0.0.1,rw", "device": ":/export"}); ok {
		t.Error("an NFS volume binds a host path")
	}
	if src, ok := volumeBindSource(map[string]string{"o": "rbind,ro", "device": "/srv/docker/app/data"}); !ok || src != "/srv/docker/app/data" {
		t.Errorf("rbind volume: %q %v", src, ok)
	}
}

func TestDockerPublishValidate(t *testing.T) {
	for _, p := range []helperapi.DockerPublish{{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"},
		{HostIP: "127.0.0.1", HostPort: 53, ContainerPort: 53, Protocol: "udp"}, {HostIP: "::", HostPort: 1, ContainerPort: 65535, Protocol: "tcp"}} {
		if err := p.Validate(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	for _, p := range []helperapi.DockerPublish{{HostPort: 0, ContainerPort: 80, Protocol: "tcp"}, {HostPort: 80, ContainerPort: 80, Protocol: "sctp"},
		{HostIP: "localhost", HostPort: 80, ContainerPort: 80, Protocol: "tcp"}} {
		if err := p.Validate(); err == nil {
			t.Errorf("%+v passes", p)
		}
	}
	if !(helperapi.DockerPublish{HostIP: "127.0.0.1"}).Local() || !(helperapi.DockerPublish{HostIP: "::1"}).Local() || (helperapi.DockerPublish{}).Local() {
		t.Error("Local")
	}
}
