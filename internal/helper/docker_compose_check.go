// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/sys/unix"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The checks of a Compose project's files before they are saved and
// deployed: on a locked server ([security] root_access = "never"), what
// would give root on the host (owner's decision, 2026-12-02); everywhere,
// the ports it publishes, which the firewall judges (DockerPorts).
//
// They read "docker compose config --format json": the project as Compose
// will run it, with variables, defaults, short syntaxes and relative paths
// resolved. Its fields have changed shape over Compose's versions (a
// device was a string and is an object; a published port was a number and
// is a string), so the ones whose shape varies are read either way, and
// one that is there at all is enough where only its presence matters.

// composeConfig is the part of Compose's resolved configuration the checks
// read.
type composeConfig struct {
	Name     string                    `json:"name"`
	Services map[string]composeService `json:"services"`
	Networks map[string]struct {
		Name   string `json:"name"`
		Driver string `json:"driver"`
	} `json:"networks"`
	Volumes map[string]composeVolume `json:"volumes"`
	// Secrets and configs with a file are bind mounts of that file.
	Secrets map[string]composeFileSource `json:"secrets"`
	Configs map[string]composeFileSource `json:"configs"`
}

type composeFileSource struct {
	File string `json:"file"`
}

type composeVolume struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	DriverOpts map[string]string `json:"driver_opts"`
	External   bool              `json:"external"`
}

type composeService struct {
	Privileged   bool     `json:"privileged"`
	NetworkMode  string   `json:"network_mode"`
	Pid          string   `json:"pid"`
	Ipc          string   `json:"ipc"`
	Uts          string   `json:"uts"`
	UsernsMode   string   `json:"userns_mode"`
	Cgroup       string   `json:"cgroup"`
	CgroupParent string   `json:"cgroup_parent"`
	CapAdd       []string `json:"cap_add"`
	SecurityOpt  []string `json:"security_opt"`
	// Devices are strings ("/dev/sda:/dev/sda") or objects, by version.
	Devices           []json.RawMessage `json:"devices"`
	DeviceCgroupRules []string          `json:"device_cgroup_rules"`
	Gpus              json.RawMessage   `json:"gpus"`
	Deploy            *struct {
		Resources struct {
			Reservations *struct {
				Devices []json.RawMessage `json:"devices"`
			} `json:"reservations"`
		} `json:"resources"`
	} `json:"deploy"`
	Volumes     []composeMount    `json:"volumes"`
	VolumesFrom []string          `json:"volumes_from"`
	Networks    map[string]any    `json:"networks"`
	Ports       []composePort     `json:"ports"`
	EnvFile     []json.RawMessage `json:"env_file"`
	LabelFile   []json.RawMessage `json:"label_file"`
	Build       *composeBuild     `json:"build"`
	// UseAPISocket mounts the engine's socket (Compose 2.37 and later).
	UseAPISocket bool `json:"use_api_socket"`
	// Provider has Compose run a program of the host for the service.
	Provider json.RawMessage `json:"provider"`
	// Lifecycle hooks run commands in the container, privileged perhaps.
	PostStart []composeHook `json:"post_start"`
	PreStop   []composeHook `json:"pre_stop"`
}

type composeMount struct {
	Type   string `json:"type"`
	Source string `json:"source"`
	Target string `json:"target"`
}

type composePort struct {
	HostIP    string          `json:"host_ip"`
	Target    json.RawMessage `json:"target"`
	Published json.RawMessage `json:"published"`
	Protocol  string          `json:"protocol"`
}

type composeBuild struct {
	Context            string            `json:"context"`
	Dockerfile         string            `json:"dockerfile"`
	AdditionalContexts map[string]string `json:"additional_contexts"`
	Network            string            `json:"network"`
	Privileged         bool              `json:"privileged"`
	Entitlements       []string          `json:"entitlements"`
	SSH                json.RawMessage   `json:"ssh"`
}

type composeHook struct {
	Privileged bool `json:"privileged"`
}

// serviceNames are the project's services, sorted.
func (c composeConfig) serviceNames() []string {
	out := make([]string, 0, len(c.Services))
	for name := range c.Services {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// present reports whether a raw JSON value is there and not empty.
func present(raw json.RawMessage) bool {
	v := strings.TrimSpace(string(raw))
	return v != "" && v != "null" && v != "[]" && v != "{}" && v != `""` && v != "false"
}

// lockedErr is the refusal of a service on a locked server.
func lockedErr(service, what string, extra ...any) error {
	params := map[string]any{"service": service, "what": what}
	for i := 0; i+1 < len(extra); i += 2 {
		params[extra[i].(string)] = extra[i+1]
	}
	return dockerErr(helperapi.CodeDockerComposeLocked, params)
}

// asComposeLocked turns CheckRootAccess's refusal into the service's.
func asComposeLocked(service string, err error) error {
	he, ok := helperapi.AsError(err)
	if !ok || he.Code != helperapi.CodeDockerLocked {
		return err
	}
	params := map[string]any{"service": service}
	for k, v := range he.Params {
		params[k] = v
	}
	return dockerErr(helperapi.CodeDockerComposeLocked, params)
}

// judgeCompose checks a project's resolved configuration: every service
// against the locked server's rules, every published port's numbers. It
// returns the ports the project publishes on the host. c, when set, is
// asked about the volumes that exist already (their options are the
// engine's, not the file's).
func (d *Docker) judgeCompose(ctx context.Context, name string, cfg *composeConfig, c *docker.Client) ([]helperapi.DockerPublish, error) {
	var ports []helperapi.DockerPublish
	for _, svc := range cfg.serviceNames() {
		s := cfg.Services[svc]
		if d.Locked() {
			if err := d.judgeService(ctx, name, svc, s, cfg, c); err != nil {
				return nil, err
			}
		}
		p, err := composeServicePorts(svc, s.Ports)
		if err != nil {
			return nil, err
		}
		ports = append(ports, p...)
	}
	if d.Locked() {
		for _, group := range []map[string]composeFileSource{cfg.Secrets, cfg.Configs} {
			for _, key := range sortedKeys(group) {
				if f := group[key].File; f != "" && !d.hostPathAllowed(f) {
					return nil, lockedErr("", "mount", "path", f)
				}
			}
		}
	}
	return ports, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// judgeService checks one service on a locked server: what CheckRootAccess
// judges of any container, and what only Compose can ask for.
func (d *Docker) judgeService(ctx context.Context, project, svc string, s composeService, cfg *composeConfig, c *docker.Client) error {
	a := DockerHostAccess{
		Privileged: s.Privileged, NetworkMode: s.NetworkMode, PidMode: s.Pid, IpcMode: s.Ipc, UsernsMode: s.UsernsMode,
		UTSMode: s.Uts, CgroupnsMode: s.Cgroup, CapAdd: s.CapAdd, CgroupParent: s.CgroupParent, SecurityOpt: s.SecurityOpt,
	}
	for _, dev := range s.Devices {
		a.Devices = append(a.Devices, string(dev))
	}
	if len(s.DeviceCgroupRules) > 0 {
		// Rules let the container make and use device nodes of the host.
		a.Devices = append(a.Devices, s.DeviceCgroupRules...)
	}
	if present(s.Gpus) {
		a.DeviceRequests++
	}
	if s.Deploy != nil && s.Deploy.Resources.Reservations != nil {
		a.DeviceRequests += len(s.Deploy.Resources.Reservations.Devices)
	}
	for _, from := range s.VolumesFrom {
		// Another service of the project is judged itself; a container
		// is anything.
		if strings.HasPrefix(from, "container:") {
			a.VolumesFrom = append(a.VolumesFrom, from)
		}
	}
	// Joining another container's namespaces: a service of the project is
	// judged itself, any other container may be the host's.
	for what, mode := range map[string]string{"network": s.NetworkMode, "pid": s.Pid, "ipc": s.Ipc} {
		if strings.HasPrefix(mode, "container:") {
			return lockedErr(svc, what, "mode", mode)
		}
	}
	// A network named "host" (external), or of the host driver, is the
	// host's network.
	for key := range s.Networks {
		if n, ok := cfg.Networks[key]; ok && (n.Name == "host" || n.Driver == "host") {
			return lockedErr(svc, "network")
		}
	}
	if s.UseAPISocket {
		return lockedErr(svc, "mount", "path", "/var/run/docker.sock")
	}
	if present(s.Provider) {
		return lockedErr(svc, "provider")
	}
	for _, h := range append(append([]composeHook{}, s.PostStart...), s.PreStop...) {
		if h.Privileged {
			return lockedErr(svc, "privileged")
		}
	}
	for _, m := range s.Volumes {
		switch m.Type {
		case "bind":
			a.Mounts = append(a.Mounts, m.Source)
		case "volume":
			if m.Source == "" {
				continue // anonymous
			}
			drv, opts := d.volumeOf(ctx, project, m.Source, cfg, c)
			a.VolumeDrivers = append(a.VolumeDrivers, drv)
			if src, bind := volumeBindSource(opts); src != "" && (bind || strings.HasPrefix(src, "/")) {
				// A bind, or a device of the host mounted as a file system.
				a.Mounts = append(a.Mounts, src)
			}
		case "npipe", "cluster":
			return lockedErr(svc, "mount", "path", m.Source)
		}
	}
	if err := asComposeLocked(svc, d.CheckRootAccess(a)); err != nil {
		return err
	}
	// The paths are inside DockerProjectsDir now; a container that writes
	// there could put a link on the way before the engine follows it.
	for _, m := range a.Mounts {
		if !d.composePathPlain(m) {
			return lockedErr(svc, "mount", "path", m)
		}
	}
	for _, files := range [][]json.RawMessage{s.EnvFile, s.LabelFile} {
		for _, raw := range files {
			if p := fileEntry(raw); p != "" && !d.hostPathAllowed(p) {
				return lockedErr(svc, "env_file", "path", p)
			}
		}
	}
	if b := s.Build; b != nil {
		if err := d.judgeBuild(svc, b); err != nil {
			return err
		}
	}
	return nil
}

// judgeBuild checks an image built for a service on a locked server: its
// context and Dockerfile are read from the host, its steps may ask for
// the host's network or for privileges, and for the host's SSH keys.
func (d *Docker) judgeBuild(svc string, b *composeBuild) error {
	switch {
	case isHostMode(b.Network):
		return lockedErr(svc, "network")
	case b.Privileged || len(b.Entitlements) > 0:
		return lockedErr(svc, "privileged")
	case present(b.SSH):
		return lockedErr(svc, "build_ssh")
	}
	paths := []string{}
	if localContext(b.Context) {
		paths = append(paths, b.Context)
		if filepath.IsAbs(b.Dockerfile) {
			paths = append(paths, b.Dockerfile)
		}
	}
	for _, key := range sortedKeys(b.AdditionalContexts) {
		if v := b.AdditionalContexts[key]; localContext(v) {
			paths = append(paths, v)
		}
	}
	for _, p := range paths {
		if !d.hostPathAllowed(p) {
			return lockedErr(svc, "mount", "path", p)
		}
	}
	return nil
}

// localContext reports a build context that is a path on the host (not a
// URL, another image or another service).
func localContext(s string) bool {
	return s != "" && !strings.Contains(s, "://") && !strings.HasPrefix(s, "git@") && !strings.HasPrefix(s, "service:") &&
		!strings.HasPrefix(s, "docker-image:") && !strings.HasPrefix(s, "oci-layout:")
}

// fileEntry is the path of an env_file or label_file entry: a string, or
// an object with a path.
func fileEntry(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.Path
	}
	return ""
}

// volumeOf is the driver and options of a named volume a service mounts:
// the engine's, when the volume exists already, else the project's
// definition (Compose makes it so).
func (d *Docker) volumeOf(ctx context.Context, project, key string, cfg *composeConfig, c *docker.Client) (string, map[string]string) {
	def, defined := cfg.Volumes[key]
	name := key
	switch {
	case defined && def.Name != "":
		name = def.Name
	case defined && !def.External:
		name = project + "_" + key
	}
	if c != nil {
		var v struct {
			Driver  string            `json:"Driver"`
			Options map[string]string `json:"Options"`
		}
		if err := c.GetJSON(ctx, "/volumes/"+url.PathEscape(name), nil, &v); err == nil {
			return v.Driver, v.Options
		}
	}
	return def.Driver, def.DriverOpts
}

// hostPathAllowed reports whether a path a project reads or mounts from
// the host may be used on a locked server: inside DockerProjectsDir
// (mountAllowed), and through no link there.
func (d *Docker) hostPathAllowed(p string) bool {
	return mountAllowed(d.Root, p) && d.composePathPlain(p)
}

// composePathPlain reports whether p, inside DockerProjectsDir, goes
// through no symbolic link from there on (a part missing ends the walk:
// the engine makes it). A container that writes into the project's
// directory can put a link anywhere below it; what only root can have put
// above it (DockerProjectsDir moved to another disk) is followed as
// configuration paths are.
func (d *Docker) composePathPlain(p string) bool {
	rel, err := filepath.Rel(DockerProjectsDir, filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	dir, err := openConfDir(d.Root, DockerProjectsDir, false)
	if err != nil {
		return false
	}
	fd, err := unix.Dup(int(dir.Fd()))
	_ = dir.Close()
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(fd) }()
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		var st unix.Stat_t
		err := unix.Fstatat(fd, part, &st, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			return true
		}
		if err != nil || st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return false
		}
		if i == len(parts)-1 {
			return true
		}
		next, err := openDirAt(fd, part)
		if err != nil {
			return false
		}
		_ = unix.Close(fd)
		fd = next
	}
	return true
}

// composeServicePorts reads a service's published ports. A port without a host
// port gets one the engine picks from its ephemeral range, which no port
// of the panel's is in; a range of host ports is each of them.
func composeServicePorts(svc string, ports []composePort) ([]helperapi.DockerPublish, error) {
	var out []helperapi.DockerPublish
	for _, p := range ports {
		published := strings.Trim(strings.TrimSpace(string(p.Published)), `"`)
		if published == "" || published == "null" || published == "0" {
			continue
		}
		proto := strings.ToLower(p.Protocol)
		if proto == "" {
			proto = "tcp"
		}
		target, terr := strconv.Atoi(strings.Trim(strings.TrimSpace(string(p.Target)), `"`))
		lo, hi, rerr := portRange(published)
		if (proto != "tcp" && proto != "udp") || terr != nil || rerr != nil || !helperapi.ValidPort(target) {
			return nil, dockerErr(helperapi.CodeDockerComposePort, map[string]any{"service": svc, "port": published, "protocol": proto})
		}
		for port := lo; port <= hi; port++ {
			out = append(out, helperapi.DockerPublish{HostIP: p.HostIP, HostPort: port, ContainerPort: target, Protocol: proto})
		}
	}
	return out, nil
}

// portRange reads "8080" or "8000-8010".
func portRange(s string) (int, int, error) {
	a, b, isRange := strings.Cut(s, "-")
	lo, err := strconv.Atoi(a)
	if err != nil || !helperapi.ValidPort(lo) {
		return 0, 0, fmt.Errorf("bad port %q", s)
	}
	if !isRange {
		return lo, lo, nil
	}
	hi, err := strconv.Atoi(b)
	if err != nil || !helperapi.ValidPort(hi) || hi < lo {
		return 0, 0, fmt.Errorf("bad port range %q", s)
	}
	return lo, hi, nil
}

// ---- The file as written ---------------------------------------------------------

// composeSourceBudget bounds the nodes visited in a file (aliases can make
// a small file a large tree).
const composeSourceBudget = 200000

// composeSourceCheck refuses, on a locked server, what Compose reads from
// elsewhere while it loads a file, before "docker compose config" runs
// (its errors may quote what it read): other files merged in (include,
// extends with a file) and environment or label files outside the
// project's directory. dir is the project's directory, which relative
// paths are relative to.
func (d *Docker) composeSourceCheck(dir string, data []byte) error {
	budget := composeSourceBudget
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return dockerErr(helperapi.CodeDockerComposeInvalid, map[string]any{"output": tailString(err.Error(), 1200)})
		}
		top := &doc
		if top.Kind == yaml.DocumentNode && len(top.Content) > 0 {
			top = top.Content[0]
		}
		for _, kv := range yamlPairs(top, &budget, 0) {
			switch kv.key {
			case "include":
				return lockedErr("", "include")
			case "services":
				for _, svc := range yamlPairs(kv.value, &budget, 0) {
					if err := d.serviceSourceCheck(dir, svc.key, svc.value, &budget); err != nil {
						return err
					}
				}
			}
		}
		if budget <= 0 {
			return dockerErr(helperapi.CodeDockerComposeInvalid, map[string]any{"output": "the file is too complex"})
		}
	}
}

func (d *Docker) serviceSourceCheck(dir, svc string, n *yaml.Node, budget *int) error {
	for _, f := range yamlPairs(n, budget, 0) {
		switch f.key {
		case "extends":
			for _, e := range yamlPairs(f.value, budget, 0) {
				if e.key == "file" {
					return lockedErr(svc, "extends")
				}
			}
		case "env_file", "label_file":
			for _, p := range yamlFilePaths(f.value, budget) {
				full := p
				if !filepath.IsAbs(full) {
					full = filepath.Join(dir, full)
				}
				// A variable could name any file; the path must be
				// written out.
				if strings.Contains(p, "$") || strings.HasPrefix(p, "~") || !d.hostPathAllowed(full) {
					return lockedErr(svc, "env_file", "path", p)
				}
			}
		}
	}
	return nil
}

type yamlPair struct {
	key   string
	value *yaml.Node
}

// resolveYAML follows an alias to what it names.
func resolveYAML(n *yaml.Node, budget *int) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 16; i++ {
		*budget--
		n = n.Alias
	}
	return n
}

// yamlPairs are the keys of a mapping and their values, those merged in
// ("<<") included, as Compose reads them.
func yamlPairs(n *yaml.Node, budget *int, depth int) []yamlPair {
	n = resolveYAML(n, budget)
	if n == nil || n.Kind != yaml.MappingNode || depth > 8 || *budget <= 0 {
		return nil
	}
	var out []yamlPair
	for i := 0; i+1 < len(n.Content); i += 2 {
		*budget--
		k, v := resolveYAML(n.Content[i], budget), n.Content[i+1]
		if k == nil {
			continue
		}
		if k.Kind == yaml.ScalarNode && k.Value == "<<" && (k.Tag == "!!merge" || k.Tag == "") {
			merged := resolveYAML(v, budget)
			if merged != nil && merged.Kind == yaml.SequenceNode {
				for _, m := range merged.Content {
					out = append(out, yamlPairs(m, budget, depth+1)...)
				}
			} else {
				out = append(out, yamlPairs(merged, budget, depth+1)...)
			}
			continue
		}
		out = append(out, yamlPair{key: k.Value, value: v})
	}
	return out
}

// yamlFilePaths are the paths of an env_file or label_file value: a
// string, a list of strings, or a list of objects with a path.
func yamlFilePaths(n *yaml.Node, budget *int) []string {
	n = resolveYAML(n, budget)
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return []string{n.Value}
	case yaml.SequenceNode:
		var out []string
		for _, item := range n.Content {
			*budget--
			item = resolveYAML(item, budget)
			if item == nil {
				continue
			}
			if item.Kind == yaml.ScalarNode {
				out = append(out, item.Value)
				continue
			}
			for _, kv := range yamlPairs(item, budget, 0) {
				if kv.key == "path" {
					if v := resolveYAML(kv.value, budget); v != nil {
						out = append(out, v.Value)
					}
				}
			}
		}
		return out
	}
	return nil
}
