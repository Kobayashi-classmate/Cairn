// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// composeEngine stands in for the engine's side of Compose projects: the
// containers with Compose's labels, their logs, starting and stopping
// them, and volumes.
type composeEngine struct {
	mu         sync.Mutex
	containers []map[string]any
	logs       map[string][]byte
	volumes    map[string]map[string]any
	posts      []string
}

func (e *composeEngine) serve(t *testing.T, sock string) {
	t.Helper()
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		p := r.URL.Path
		switch {
		case p == "/_ping":
			_, _ = io.WriteString(w, "OK")
		case p == "/version":
			_ = json.NewEncoder(w).Encode(map[string]any{"Version": "29.1.3", "ApiVersion": "1.52", "MinAPIVersion": "1.24"})
		case p == "/containers/json":
			var f map[string][]string
			_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &f)
			want := ""
			if len(f["label"]) == 1 {
				_, want, _ = strings.Cut(f["label"][0], "=")
			}
			out := []map[string]any{}
			for _, c := range e.containers {
				labels := c["Labels"].(map[string]string)
				if _, ok := labels[labelComposeProject]; !ok || (want != "" && labels[labelComposeProject] != want) {
					continue
				}
				out = append(out, c)
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/logs"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/logs")
			_, _ = w.Write(e.logs[id])
		case strings.HasPrefix(p, "/containers/") && r.Method == http.MethodPost:
			e.posts = append(e.posts, p+"?"+r.URL.RawQuery)
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(p, "/volumes/"):
			v, ok := e.volumes[strings.TrimPrefix(p, "/volumes/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"no such volume"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(v)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// add puts a container of a project's service on the engine.
func (e *composeEngine) add(id, project, service, state, workdir string, created int64, ports ...map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	labels := map[string]string{labelComposeProject: project, labelComposeService: service}
	if workdir != "" {
		labels[labelComposeWorkingDir] = workdir
		labels[labelComposeConfigFiles] = workdir + "/compose.yaml"
	}
	if ports == nil {
		ports = []map[string]any{}
	}
	e.containers = append(e.containers, map[string]any{"Id": id, "Names": []string{"/" + project + "-" + service + "-1"},
		"Image": "nginx:1.30", "State": state, "Status": state, "Created": created, "Labels": labels, "Ports": ports})
}

func (e *composeEngine) posted() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.posts)
}

// portsFake records what Compose asks of the firewall.
type portsFake struct {
	mu      sync.Mutex
	checked [][]helperapi.DockerPublish
	opened  map[string][]helperapi.DockerPublish
	closed  []string
	refuse  int
}

func (p *portsFake) CheckPublish(_ context.Context, ports []helperapi.DockerPublish) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checked = append(p.checked, ports)
	for _, port := range ports {
		if port.HostPort == p.refuse {
			return &helperapi.Error{Code: "docker.port_taken", Params: map[string]any{"port": port.HostPort}}
		}
	}
	return nil
}

func (p *portsFake) OpenPublished(_ context.Context, owner string, ports []helperapi.DockerPublish) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened[owner] = ports
	return nil
}

func (p *portsFake) ClosePublished(_ context.Context, owner string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.opened, owner)
	p.closed = append(p.closed, owner)
	return nil
}

// composeEnv is a Docker of the helper with Compose replaced: config
// answers with configJSON (or fails with configErr), the other commands
// are recorded (and fail when they start with failCmd).
type composeEnv struct {
	*dockerEnv
	engine     *composeEngine
	ports      *portsFake
	mu         sync.Mutex
	commands   [][]string
	configJSON string
	configErr  string
	failCmd    string
	// staged are the files each config run saw.
	staged []string
}

func newComposeEnv(t *testing.T) *composeEnv {
	t.Helper()
	d := newDockerEnv(t)
	e := &composeEnv{dockerEnv: d, engine: &composeEngine{logs: map[string][]byte{}, volumes: map[string]map[string]any{}},
		ports:      &portsFake{opened: map[string][]helperapi.DockerPublish{}},
		configJSON: `{"name":"x","services":{"web":{"image":"nginx:1.30","ports":[{"target":80,"published":"8080","host_ip":"127.0.0.1","protocol":"tcp"}]}}}`}
	d.d.Ports = e.ports
	d.installed(t, catalog.OriginSystem)
	d.units("active", "active")
	oldFind, oldCmd, oldMounts := findCompose, composeCommand, mountInfo
	t.Cleanup(func() { findCompose, composeCommand, mountInfo = oldFind, oldCmd, oldMounts })
	findCompose = func(context.Context) ([]string, error) { return []string{"docker", "compose"}, nil }
	mountInfo = filepath.Join(t.TempDir(), "mountinfo")
	composeCommand = func(_ context.Context, argv, env []string, _ time.Duration, log io.Writer) ([]byte, []byte, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if !slices.Contains(env, "DOCKER_CONFIG="+d.d.ConfigDir()) {
			t.Errorf("Compose's environment: %v", env)
		}
		e.commands = append(e.commands, argv)
		cmd := composeCommandOf(argv)
		if cmd[0] == "config" {
			f := argv[slices.Index(argv, "-f")+1]
			data, _ := os.ReadFile(f)
			envFile, _ := os.ReadFile(argv[slices.Index(argv, "--env-file")+1])
			e.staged = append(e.staged, string(data)+"|"+string(envFile))
			if e.configErr != "" {
				return nil, []byte("validating " + f + ": " + e.configErr), &execx.ExitError{Name: "docker", ExitCode: 15}
			}
			return []byte(e.configJSON), nil, nil
		}
		if log != nil {
			_, _ = fmt.Fprintf(log, "compose %s done\n", cmd[0])
		}
		if e.failCmd != "" && cmd[0] == e.failCmd {
			return nil, []byte("Error response from daemon: boom"), &execx.ExitError{Name: "docker", ExitCode: 1}
		}
		return nil, nil, nil
	}
	return e
}

// composeCommandOf is the Compose command of a command line: what follows
// the global options.
func composeCommandOf(argv []string) []string {
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case "docker", "compose":
		case "--ansi", "-p", "--project-directory", "-f", "--env-file":
			i++
		default:
			return argv[i:]
		}
	}
	return nil
}

func (e *composeEnv) ran() [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.commands)
}

// ranCommands are the Compose commands run, other than config.
func (e *composeEnv) ranCommands() []string {
	var out []string
	for _, argv := range e.ran() {
		if cmd := composeCommandOf(argv); cmd[0] != "config" {
			out = append(out, strings.Join(cmd, " "))
		}
	}
	return out
}

func (e *composeEnv) create(t *testing.T, name, compose, env string) helperapi.DockerComposeSaveResult {
	t.Helper()
	res, err := call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate,
		helperapi.DockerComposeCreateRequest{Name: name, Compose: compose, Env: env})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return res
}

func (e *composeEnv) get(t *testing.T, name string, withEnv bool) helperapi.DockerComposeFiles {
	t.Helper()
	f, err := call[helperapi.DockerComposeFiles](t, e.r, helperapi.ActionDockerComposeGet, helperapi.DockerComposeGetRequest{Name: name, WithEnv: withEnv})
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return f
}

func (e *composeEnv) save(t *testing.T, name, compose, env, base string) (helperapi.DockerComposeSaveResult, error) {
	t.Helper()
	return call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeSave,
		helperapi.DockerComposeSaveRequest{Name: name, Compose: compose, Env: env, Base: base})
}

func (e *composeEnv) path(p string) string { return filepath.Join(e.d.Root, p) }

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestComposeArgs(t *testing.T) {
	prog := []string{"docker", "compose"}
	got := composeArgs(prog, "shop", composeFiles{Dir: "/var/lib/cairn-helper/compose/shop/deployed"}, "up", "-d")
	want := "docker compose --ansi never -p shop --project-directory /srv/docker/shop -f /var/lib/cairn-helper/compose/shop/deployed/compose.yaml " +
		"--env-file /var/lib/cairn-helper/compose/shop/deployed/.env up -d"
	if strings.Join(got, " ") != want {
		t.Fatalf("args:\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
	// Without files: the containers' labels name the project.
	if got := composeArgs([]string{"/usr/bin/docker-compose"}, "shop", composeFiles{}, "stop"); strings.Join(got, " ") !=
		"/usr/bin/docker-compose --ansi never -p shop stop" {
		t.Fatalf("by name: %v", got)
	}
	if prog[1] != "compose" || len(prog) != 2 {
		t.Fatal("the program's slice was changed")
	}
	for out, want := range map[string]bool{"2.26.1\n": true, "v2.40.3": true, "1.29.2": false, "": false, "v10.0.0": true, "x": false} {
		if composeV2(out) != want {
			t.Errorf("composeV2(%q) = %v", out, !want)
		}
	}
	if composeLock("shop") != "compose-shop" || composePorts("shop") != "docker:compose:shop" {
		t.Fatal("names")
	}
}

// A new project: its directory and files made by the panel, root's and
// private; a name taken, by the panel or the engine, or a directory that
// is there already, refused; a file Compose refuses leaves nothing behind.
func TestComposeCreate(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	res := e.create(t, "shop", "services:\n  web:\n    image: nginx:1.30\n", "TAG=1.30\n")
	if !res.Changed || len(res.Hash) != 64 || strings.Join(res.Services, ",") != "web" {
		t.Fatalf("create: %+v", res)
	}
	dir := e.path("/srv/docker/shop")
	if mode(t, dir) != 0o750 || mode(t, filepath.Join(dir, "compose.yaml")) != 0o640 || mode(t, filepath.Join(dir, ".env")) != 0o600 {
		t.Fatalf("modes: %v %v %v", mode(t, dir), mode(t, filepath.Join(dir, "compose.yaml")), mode(t, filepath.Join(dir, ".env")))
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".env")); string(b) != "TAG=1.30\n" {
		t.Fatalf(".env: %q", b)
	}
	if mode(t, e.d.composeStateDir()) != 0o700 {
		t.Fatalf("state: %v", mode(t, e.d.composeStateDir()))
	}
	// The check ran on a private copy of the files, gone since.
	if len(e.staged) != 1 || e.staged[0] != "services:\n  web:\n    image: nginx:1.30\n|TAG=1.30\n" {
		t.Fatalf("staged: %q", e.staged)
	}
	argv := e.ran()[0]
	if f := argv[slices.Index(argv, "-f")+1]; !strings.HasPrefix(f, e.d.composeProjectState("shop")+"/stage-") {
		t.Fatalf("checked %s", f)
	}
	if entries, _ := os.ReadDir(e.d.composeProjectState("shop")); len(entries) != 0 {
		t.Fatalf("left in the state: %v", entries)
	}

	_, err := call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate, helperapi.DockerComposeCreateRequest{Name: "shop", Compose: "x: 1"})
	if code(err) != helperapi.CodeDockerComposeExists {
		t.Fatalf("twice: %v", err)
	}
	e.engine.add("abc123abc123", "legacy", "app", "running", "/opt/legacy", 1)
	_, err = call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate, helperapi.DockerComposeCreateRequest{Name: "legacy", Compose: "x: 1"})
	if he, _ := helperapi.AsError(err); code(err) != helperapi.CodeDockerComposeExists || he.Params["external"] != true {
		t.Fatalf("the engine's: %v", err)
	}
	if err := os.MkdirAll(e.path("/srv/docker/mine/data"), 0o750); err != nil {
		t.Fatal(err)
	}
	_, err = call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate, helperapi.DockerComposeCreateRequest{Name: "mine", Compose: "x: 1"})
	if code(err) != helperapi.CodeDockerComposeDirExists {
		t.Fatalf("a directory there: %v", err)
	}
	if _, err := os.Stat(e.path("/srv/docker/mine/data")); err != nil {
		t.Fatal("a directory that was there was touched")
	}

	e.configErr = "services.web.image must be a string"
	_, err = call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate, helperapi.DockerComposeCreateRequest{Name: "bad", Compose: "services: {web: {image: 1}}"})
	he, _ := helperapi.AsError(err)
	if code(err) != helperapi.CodeDockerComposeInvalid || !strings.Contains(fmt.Sprint(he.Params["output"]), "/srv/docker/bad/compose.yaml: services.web.image") {
		t.Fatalf("refused: %v %v", err, he)
	}
	if _, err := os.Stat(e.path("/srv/docker/bad")); !os.IsNotExist(err) {
		t.Fatal("a refused project left its directory")
	}
	if _, ok := e.d.record("bad"); ok {
		t.Fatal("a refused project was recorded")
	}

	// No Compose program.
	findCompose = func(context.Context) ([]string, error) {
		return nil, dockerErr(helperapi.CodeDockerComposeMissing, nil)
	}
	e.configErr = ""
	_, err = call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate, helperapi.DockerComposeCreateRequest{Name: "other", Compose: "x: 1"})
	if code(err) != helperapi.CodeDockerComposeMissing {
		t.Fatalf("no compose: %v", err)
	}
}

// Saving: against the files as read, checked first, the previous files
// kept as a version (20 of them), a version read and restored (checked as
// a save is).
func TestComposeSaveAndVersions(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	first := e.create(t, "shop", "services: {web: {image: nginx:1.29}}\n", "A=1\n")

	f := e.get(t, "shop", false)
	if f.Hash != first.Hash || f.Env != "" || f.EnvSize != 4 || !f.Project.Panel || f.Project.Dir != "/srv/docker/shop" || len(f.Versions) != 0 {
		t.Fatalf("get: %+v", f)
	}
	if f = e.get(t, "shop", true); f.Env != "A=1\n" {
		t.Fatalf("with .env: %q", f.Env)
	}

	if _, err := e.save(t, "shop", "services: {}\n", "", strings.Repeat("0", 64)); code(err) != helperapi.CodeDockerComposeChanged {
		t.Fatalf("stale base: %v", err)
	}
	checks := len(e.staged)
	res, err := e.save(t, "shop", "services: {web: {image: nginx:1.29}}\n", "A=1\n", first.Hash)
	if err != nil || res.Changed || len(e.staged) != checks {
		t.Fatalf("unchanged: %+v %v (%d checks)", res, err, len(e.staged)-checks)
	}
	// Refused by Compose: nothing changes, no version.
	e.configErr = "yaml: line 1: did not find expected key"
	if _, err := e.save(t, "shop", "services: [\n", "A=2\n", first.Hash); code(err) != helperapi.CodeDockerComposeInvalid {
		t.Fatalf("refused: %v", err)
	}
	e.configErr = ""
	if g := e.get(t, "shop", true); g.Hash != first.Hash || len(g.Versions) != 0 {
		t.Fatalf("after a refused save: %+v", g)
	}

	base := first.Hash
	for i := range 22 {
		res, err := e.save(t, "shop", fmt.Sprintf("services: {web: {image: nginx:1.%d}}\n", i+30), fmt.Sprintf("A=%d\n", i+2), base)
		if err != nil || !res.Changed {
			t.Fatalf("save %d: %+v %v", i, res, err)
		}
		base = res.Hash
	}
	f = e.get(t, "shop", true)
	if len(f.Versions) != helperapi.DockerComposeVersionsKept || f.Hash != base || !strings.Contains(f.Compose, "nginx:1.51") {
		t.Fatalf("versions: %d %+v", len(f.Versions), f.Versions)
	}
	for i := 1; i < len(f.Versions); i++ {
		if versionNumber(f.Versions[i-1].ID) <= versionNumber(f.Versions[i].ID) {
			t.Fatalf("not newest first: %v", f.Versions)
		}
	}
	// The newest version is the files before the last save; the oldest
	// two went.
	v, err := call[helperapi.DockerComposeVersionFiles](t, e.r, helperapi.ActionDockerComposeVersion,
		helperapi.DockerComposeVersionRequest{Name: "shop", Version: f.Versions[0].ID})
	if err != nil || !strings.Contains(v.Compose, "nginx:1.50") || v.Env != "" || v.EnvSize != 5 {
		t.Fatalf("version: %+v %v", v, err)
	}
	v, _ = call[helperapi.DockerComposeVersionFiles](t, e.r, helperapi.ActionDockerComposeVersion,
		helperapi.DockerComposeVersionRequest{Name: "shop", Version: f.Versions[19].ID, WithEnv: true})
	if !strings.Contains(v.Compose, "nginx:1.31") || v.Env != "A=3\n" {
		t.Fatalf("oldest kept: %+v", v)
	}
	if _, err := call[helperapi.DockerComposeVersionFiles](t, e.r, helperapi.ActionDockerComposeVersion,
		helperapi.DockerComposeVersionRequest{Name: "shop", Version: "12345"}); code(err) != helperapi.CodeDockerComposeVersionUnknown {
		t.Fatalf("unknown version: %v", err)
	}

	checks = len(e.staged)
	res, err = call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeRestore,
		helperapi.DockerComposeRestoreRequest{Name: "shop", Version: f.Versions[19].ID, Base: base})
	if err != nil || !res.Changed || len(e.staged) != checks+1 {
		t.Fatalf("restore: %+v %v", res, err)
	}
	if g := e.get(t, "shop", true); !strings.Contains(g.Compose, "nginx:1.31") || g.Env != "A=3\n" || !strings.Contains(g.Versions[0].ID, "") {
		t.Fatalf("restored: %+v", g)
	}
	if _, err := call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeRestore,
		helperapi.DockerComposeRestoreRequest{Name: "shop", Version: f.Versions[0].ID, Base: base}); code(err) != helperapi.CodeDockerComposeChanged {
		t.Fatalf("restore on stale files: %v", err)
	}

	// Projects the panel did not make are not saved.
	e.engine.add("abc123abc123", "legacy", "app", "running", "/opt/legacy", 1)
	if _, err := e.save(t, "legacy", "x: 1", "", base); code(err) != helperapi.CodeDockerComposeExternal {
		t.Fatalf("external: %v", err)
	}
	if _, err := e.save(t, "nothing", "x: 1", "", base); code(err) != helperapi.CodeDockerComposeUnknown {
		t.Fatalf("unknown: %v", err)
	}
	// Another change of the project running: refused at once.
	release, _ := e.o.TryLock(composeLock("shop"), "test")
	if _, err := e.save(t, "shop", "x: 1", "", base); code(err) != helperapi.CodeDockerComposeBusy {
		t.Fatalf("busy: %v", err)
	}
	release()
}

// The project's files are read and written by descriptor: a link a
// container put there is refused, not followed.
func TestComposeFilesRefuseLinks(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	first := e.create(t, "shop", "services: {}\n", "")
	secret := e.path("/etc/secret")
	writeSystemFile(t, e.d.Root, "/etc/secret", "root:x:0:0\n")
	compose := e.path("/srv/docker/shop/compose.yaml")
	_ = os.Remove(compose)
	if err := os.Symlink(secret, compose); err != nil {
		t.Fatal(err)
	}
	_, err := call[helperapi.DockerComposeFiles](t, e.r, helperapi.ActionDockerComposeGet, helperapi.DockerComposeGetRequest{Name: "shop"})
	if he, _ := helperapi.AsError(err); code(err) != helperapi.CodeDockerComposeUnsafe || he.Params["reason"] != "link" {
		t.Fatalf("read through a link: %v", err)
	}
	if _, err := e.save(t, "shop", "services: {}\n", "", first.Hash); code(err) != helperapi.CodeDockerComposeUnsafe {
		t.Fatalf("save through a link: %v", err)
	}
	if b, _ := os.ReadFile(secret); string(b) != "root:x:0:0\n" {
		t.Fatalf("the link's target changed: %q", b)
	}
}

// lockedCase is a service of a resolved configuration and what a locked
// server says of it ("" passes).
type lockedCase struct {
	name, config, what string
}

// The locked server's rules over "docker compose config --format json"
// outputs, the tricky ones included; on a server that is not locked every
// one of them passes.
func TestComposeLockedRules(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	// A volume made outside the project that binds the host's root.
	e.engine.volumes["rootfs"] = map[string]any{"Driver": "local", "Options": map[string]string{"type": "none", "o": "bind", "device": "/"}}
	e.engine.volumes["shop_cache"] = map[string]any{"Driver": "local", "Options": map[string]string{}}
	if err := os.MkdirAll(e.path("/srv/docker/shop/data"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/", e.path("/srv/docker/shop/data/up")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", e.path("/srv/docker/shop/etc")); err != nil {
		t.Fatal(err)
	}
	// A link that stays inside: as written and resolved the path is in
	// the projects' directory, but a container could turn it elsewhere.
	if err := os.Symlink("data", e.path("/srv/docker/shop/inner")); err != nil {
		t.Fatal(err)
	}
	svc := func(body string) string { return `{"name":"shop","services":{"app":{"image":"busybox",` + body + `}}}` }
	cases := []lockedCase{
		{"plain", svc(`"command":["sleep","1d"]`), ""},
		{"privileged", svc(`"privileged":true`), "privileged"},
		{"network host", svc(`"network_mode":"host"`), "network"},
		{"network of a service", `{"services":{"app":{"image":"busybox","network_mode":"service:db"},"db":{"image":"busybox"}}}`, ""},
		{"network of a container", svc(`"network_mode":"container:other"`), "network"},
		{"pid host", svc(`"pid":"host"`), "pid"},
		{"pid of a container", svc(`"pid":"container:other"`), "pid"},
		{"ipc host", svc(`"ipc":"host"`), "ipc"},
		{"ipc shareable", svc(`"ipc":"shareable"`), ""},
		{"uts host", svc(`"uts":"host"`), "uts"},
		{"userns host", svc(`"userns_mode":"host"`), "userns"},
		{"cgroup host", svc(`"cgroup":"host"`), "cgroupns"},
		{"cgroup parent", svc(`"cgroup_parent":"system.slice"`), "cgroup_parent"},
		{"cap_add", svc(`"cap_add":["SYS_ADMIN"]`), "capabilities"},
		{"cap_drop", svc(`"cap_drop":["ALL"]`), ""},
		{"devices as strings", svc(`"devices":["/dev/sda:/dev/sda:rwm"]`), "devices"},
		{"devices as objects", svc(`"devices":[{"source":"/dev/fuse","target":"/dev/fuse","permissions":"rwm"}]`), "devices"},
		{"device cgroup rules", svc(`"device_cgroup_rules":["c *:* rmw"]`), "devices"},
		{"gpus", svc(`"gpus":[{"driver":"nvidia","count":-1}]`), "devices"},
		{"deploy devices", svc(`"deploy":{"resources":{"reservations":{"devices":[{"capabilities":["gpu"]}]}}}`), "devices"},
		{"no-new-privileges", svc(`"security_opt":["no-new-privileges:true"]`), ""},
		{"seccomp unconfined", svc(`"security_opt":["seccomp:unconfined"]`), "security_opt"},
		{"apparmor unconfined", svc(`"security_opt":["apparmor=unconfined"]`), "security_opt"},
		{"label disable", svc(`"security_opt":["label:disable"]`), "security_opt"},
		{"bind in the project", svc(`"volumes":[{"type":"bind","source":"/srv/docker/shop/data","target":"/data","bind":{"create_host_path":true}}]`), ""},
		{"bind not made yet", svc(`"volumes":[{"type":"bind","source":"/srv/docker/shop/new/sub","target":"/data"}]`), ""},
		{"bind of the root", svc(`"volumes":[{"type":"bind","source":"/","target":"/host"}]`), "mount"},
		{"bind of /etc", svc(`"volumes":[{"type":"bind","source":"/etc","target":"/etc2","read_only":true}]`), "mount"},
		{"bind of the docker socket", svc(`"volumes":[{"type":"bind","source":"/var/run/docker.sock","target":"/var/run/docker.sock"}]`), "mount"},
		{"a socket in the project", svc(`"volumes":[{"type":"bind","source":"/srv/docker/shop/docker.sock","target":"/s"}]`), "mount"},
		{"bind through a link", svc(`"volumes":[{"type":"bind","source":"/srv/docker/shop/data/up/etc","target":"/x"}]`), "mount"},
		{"bind of a link", svc(`"volumes":[{"type":"bind","source":"/srv/docker/shop/etc","target":"/x"}]`), "mount"},
		{"bind of a link inside", svc(`"volumes":[{"type":"bind","source":"/srv/docker/shop/inner","target":"/x"}]`), "mount"},
		{"bind under a link inside", svc(`"volumes":[{"type":"bind","source":"/srv/docker/shop/inner/db","target":"/x"}]`), "mount"},
		{"bind out with ..", svc(`"volumes":[{"type":"bind","source":"/srv/docker/../../etc","target":"/x"}]`), "mount"},
		{"bind of the projects", svc(`"volumes":[{"type":"bind","source":"/srv/docker","target":"/x"}]`), "mount"},
		{"named volume", `{"name":"shop","services":{"app":{"image":"busybox","volumes":[{"type":"volume","source":"cache","target":"/c"}]}},` +
			`"volumes":{"cache":{"name":"shop_cache"}}}`, ""},
		{"anonymous volume", svc(`"volumes":[{"type":"volume","target":"/c"}]`), ""},
		{"tmpfs", svc(`"volumes":[{"type":"tmpfs","target":"/t"}]`), ""},
		{"volume binding the root", `{"name":"shop","services":{"app":{"image":"busybox","volumes":[{"type":"volume","source":"root","target":"/h"}]}},` +
			`"volumes":{"root":{"name":"shop_root","driver":"local","driver_opts":{"type":"none","o":"bind","device":"/"}}}}`, "mount"},
		{"volume binding the project", `{"name":"shop","services":{"app":{"image":"busybox","volumes":[{"type":"volume","source":"d","target":"/h"}]}},` +
			`"volumes":{"d":{"name":"shop_d","driver":"local","driver_opts":{"type":"none","o":"bind","device":"/srv/docker/shop/data"}}}}`, ""},
		{"volume of a disk", `{"name":"shop","services":{"app":{"image":"busybox","volumes":[{"type":"volume","source":"d","target":"/h"}]}},` +
			`"volumes":{"d":{"driver":"local","driver_opts":{"type":"ext4","device":"/dev/sda1"}}}}`, "mount"},
		{"external volume binding the root", `{"name":"shop","services":{"app":{"image":"busybox","volumes":[{"type":"volume","source":"rootfs","target":"/h"}]}},` +
			`"volumes":{"rootfs":{"name":"rootfs","external":true}}}`, "mount"},
		{"volume plugin", `{"name":"shop","services":{"app":{"image":"busybox","volumes":[{"type":"volume","source":"p","target":"/h"}]}},` +
			`"volumes":{"p":{"name":"shop_p","driver":"rexray/ebs"}}}`, "volume_driver"},
		{"volumes from a service", `{"services":{"app":{"image":"busybox","volumes_from":["db"]},"db":{"image":"busybox"}}}`, ""},
		{"volumes from a container", svc(`"volumes_from":["container:other"]`), "volumes_from"},
		{"network named host", `{"name":"shop","services":{"app":{"image":"busybox","networks":{"outside":null}}},"networks":{"outside":{"name":"host","external":true}}}`, "network"},
		{"network of the host driver", `{"name":"shop","services":{"app":{"image":"busybox","networks":{"h":{}}}},"networks":{"h":{"name":"shop_h","driver":"host"}}}`, "network"},
		{"default network", `{"name":"shop","services":{"app":{"image":"busybox","networks":{"default":null}}},"networks":{"default":{"name":"shop_default"}}}`, ""},
		{"secret file outside", `{"name":"shop","services":{"app":{"image":"busybox","secrets":[{"source":"pw"}]}},"secrets":{"pw":{"name":"shop_pw","file":"/etc/shadow"}}}`, "mount"},
		{"config file inside", `{"name":"shop","services":{"app":{"image":"busybox"}},"configs":{"c":{"name":"shop_c","file":"/srv/docker/shop/app.conf"}}}`, ""},
		{"env file outside", svc(`"env_file":[{"path":"/etc/cairn/cairn.toml","required":true}]`), "env_file"},
		{"env file inside", svc(`"env_file":["/srv/docker/shop/app.env"]`), ""},
		{"api socket", svc(`"use_api_socket":true`), "mount"},
		{"provider", svc(`"provider":{"type":"model","options":{"model":"ai/x"}}`), "provider"},
		{"privileged hook", svc(`"post_start":[{"command":["sh"],"privileged":true}]`), "privileged"},
		{"build in the project", svc(`"build":{"context":"/srv/docker/shop","dockerfile":"Dockerfile"}`), ""},
		{"build from a URL", svc(`"build":{"context":"https://github.com/example/app.git"}`), ""},
		{"build of the root", svc(`"build":{"context":"/","dockerfile":"Dockerfile"}`), "mount"},
		{"build with a Dockerfile outside", svc(`"build":{"context":"/srv/docker/shop","dockerfile":"/root/Dockerfile"}`), "mount"},
		{"build with the host network", svc(`"build":{"context":"/srv/docker/shop","network":"host"}`), "network"},
		{"build privileged", svc(`"build":{"context":"/srv/docker/shop","entitlements":["security.insecure"]}`), "privileged"},
		{"build with SSH", svc(`"build":{"context":"/srv/docker/shop","ssh":["default"]}`), "build_ssh"},
		{"build context outside", svc(`"build":{"context":"/srv/docker/shop","additional_contexts":{"etc":"/etc"}}`), "mount"},
	}
	ctx := context.Background()
	c, err := e.d.Engine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, locked := range []bool{true, false} {
		e.d.RootAccess = ""
		if locked {
			e.d.RootAccess = "never"
		}
		for _, tc := range cases {
			var cfg composeConfig
			if err := json.Unmarshal([]byte(tc.config), &cfg); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			_, err := e.d.judgeCompose(ctx, "shop", &cfg, c)
			want := tc.what
			if !locked {
				want = ""
			}
			he, _ := helperapi.AsError(err)
			switch {
			case want == "" && err != nil:
				t.Errorf("locked=%v %s: refused: %v %v", locked, tc.name, err, he)
			case want != "" && (code(err) != helperapi.CodeDockerComposeLocked || he.Params["what"] != want):
				t.Errorf("locked=%v %s: %v %v, want %s", locked, tc.name, err, he, want)
			case want != "" && tc.name != "secret file outside" && he.Params["service"] != "app":
				t.Errorf("%s: service %v", tc.name, he.Params["service"])
			}
		}
	}
}

// The ports a project publishes: ranges of host ports, host addresses,
// UDP; a port without a host port is the engine's to pick; one the panel
// cannot judge is refused.
func TestComposePorts(t *testing.T) {
	ports, err := composeServicePorts("web", []composePort{
		{HostIP: "127.0.0.1", Target: json.RawMessage(`80`), Published: json.RawMessage(`"8080"`), Protocol: "tcp"},
		{Target: json.RawMessage(`53`), Published: json.RawMessage(`"5353"`), Protocol: "udp"},
		{HostIP: "::", Target: json.RawMessage(`443`), Published: json.RawMessage(`8443`)},
		{HostIP: "0.0.0.0", Target: json.RawMessage(`9000`), Published: json.RawMessage(`"9000-9002"`), Protocol: "tcp"},
		{Target: json.RawMessage(`3000`), Protocol: "tcp"},
		{Target: json.RawMessage(`3001`), Published: json.RawMessage(`""`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range ports {
		got = append(got, fmt.Sprintf("%s:%d->%d/%s", p.HostIP, p.HostPort, p.ContainerPort, p.Protocol))
	}
	want := "127.0.0.1:8080->80/tcp :5353->53/udp :::8443->443/tcp 0.0.0.0:9000->9000/tcp 0.0.0.0:9001->9000/tcp 0.0.0.0:9002->9000/tcp"
	if strings.Join(got, " ") != want {
		t.Fatalf("ports:\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
	for _, bad := range []composePort{
		{Target: json.RawMessage(`132`), Published: json.RawMessage(`"132"`), Protocol: "sctp"},
		{Target: json.RawMessage(`80`), Published: json.RawMessage(`"70000"`)},
		{Target: json.RawMessage(`80`), Published: json.RawMessage(`"90-80"`)},
		{Target: json.RawMessage(`0`), Published: json.RawMessage(`"80"`)},
	} {
		if _, err := composeServicePorts("web", []composePort{bad}); code(err) != helperapi.CodeDockerComposePort {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	published := []helperapi.DockerPublish{{HostPort: 8080, Protocol: "tcp"}, {HostPort: 5353, Protocol: "tcp"}}
	if n := newPorts(ports, published); len(n) != 5 || n[0].HostPort != 5353 || n[0].Protocol != "udp" {
		t.Fatalf("new ports: %+v", n)
	}
}

// What Compose would read from elsewhere while it loads the file is
// refused on a locked server before Compose runs.
func TestComposeSourceCheck(t *testing.T) {
	e := newComposeEnv(t)
	e.d.RootAccess = "never"
	if err := os.MkdirAll(e.path("/srv/docker/shop"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/cairn/cairn.toml", e.path("/srv/docker/shop/linked.env")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, yaml, what string }{
		{"plain", "services:\n  web:\n    image: nginx\n    env_file: app.env\n", ""},
		{"env list", "services:\n  web:\n    env_file:\n      - ./a.env\n      - path: ./b.env\n        required: false\n", ""},
		{"include", "include:\n  - /etc/other/compose.yaml\nservices: {}\n", "include"},
		{"include in flow style", "{include: [x.yaml], services: {}}", "include"},
		{"include by escape", "\"\\x69nclude\": [x.yaml]\n", "include"},
		{"include merged in", "x-base: &base\n  include: [/etc/x.yaml]\n<<: *base\nservices: {}\n", "include"},
		{"extends a file", "services:\n  web:\n    extends:\n      file: /etc/other.yaml\n      service: web\n", "extends"},
		{"extends a service", "services:\n  base: {image: nginx}\n  web:\n    extends: base\n", ""},
		{"extends by anchor", "x-e: &e\n  file: ../other/compose.yaml\n  service: web\nservices:\n  web:\n    extends: *e\n", "extends"},
		{"env file outside", "services:\n  web:\n    env_file: /etc/cairn/cairn.toml\n", "env_file"},
		{"env file up", "services:\n  web:\n    env_file: ../../../etc/shadow\n", "env_file"},
		{"env file of a variable", "services:\n  web:\n    env_file: ${SECRETS}/x.env\n", "env_file"},
		{"env file through a link", "services:\n  web:\n    env_file: linked.env\n", "env_file"},
		{"env file object outside", "services:\n  web:\n    env_file:\n      - path: /root/.env\n", "env_file"},
		{"label file outside", "services:\n  web:\n    label_file: /etc/shadow\n", "env_file"},
		{"service merged in", "x-s: &s\n  env_file: /etc/shadow\nservices:\n  web:\n    <<: *s\n    image: nginx\n", "env_file"},
		{"second document", "services: {}\n---\ninclude: [/etc/x.yaml]\n", "include"},
	} {
		err := e.d.composeSourceCheck("/srv/docker/shop", []byte(tc.yaml))
		he, _ := helperapi.AsError(err)
		switch {
		case tc.what == "" && err != nil:
			t.Errorf("%s: %v %v", tc.name, err, he)
		case tc.what != "" && (code(err) != helperapi.CodeDockerComposeLocked || he.Params["what"] != tc.what):
			t.Errorf("%s: %v %v, want %s", tc.name, err, he, tc.what)
		}
	}
	if err := e.d.composeSourceCheck("/srv/docker/shop", []byte("services: [\n")); code(err) != helperapi.CodeDockerComposeInvalid {
		t.Fatalf("bad YAML: %v", err)
	}
	// Aliases cannot make it walk forever.
	bomb := "a: &a [x, x, x, x, x, x, x, x, x]\nb: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a]\nc: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b]\n" +
		"services:\n  web:\n    env_file: [*c, *c, *c, *c, *c, *c, *c, *c, *c]\n"
	_ = e.d.composeSourceCheck("/srv/docker/shop", []byte(bomb))

	// Compose itself never sees such a file on a locked server.
	e.engine.serve(t, e.sock)
	_, err := call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate,
		helperapi.DockerComposeCreateRequest{Name: "leak", Compose: "services:\n  web:\n    env_file: /etc/shadow\n"})
	if code(err) != helperapi.CodeDockerComposeLocked || len(e.ran()) != 0 {
		t.Fatalf("create: %v, ran %v", err, e.ran())
	}
}

// A deployment: checked again from a private copy (the copy it then runs
// from), the ports asked of the firewall and opened when asked for,
// pulled first and recreated when asked for, recorded.
func TestComposeDeploy(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	e.configJSON = `{"name":"shop","services":{"web":{"image":"nginx","ports":[` +
		`{"target":80,"published":"8080","host_ip":"127.0.0.1","protocol":"tcp"},{"target":443,"published":"8443","protocol":"tcp"}]}}}`
	e.create(t, "shop", "services:\n  web:\n    image: nginx\n", "TAG=1\n")

	op, log := e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop", Pull: true, OpenPorts: true})
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("deploy: %+v\n%s", op, log)
	}
	if got := strings.Join(e.ranCommands(), "; "); got != "pull; up -d --remove-orphans" {
		t.Fatalf("commands: %s", got)
	}
	// The images are pulled from the checked copy, before it becomes the
	// deployed one.
	pullArgv := e.ran()[len(e.ran())-2]
	if f := pullArgv[slices.Index(pullArgv, "-f")+1]; !strings.Contains(f, "/stage-") {
		t.Fatalf("pulled from %s", f)
	}
	argv := e.ran()[len(e.ran())-1]
	deployed := filepath.Join(e.d.composeProjectState("shop"), "deployed")
	if argv[slices.Index(argv, "-f")+1] != deployed+"/compose.yaml" || argv[slices.Index(argv, "--project-directory")+1] != "/srv/docker/shop" ||
		argv[slices.Index(argv, "--env-file")+1] != deployed+"/.env" {
		t.Fatalf("up: %v", argv)
	}
	if b, _ := os.ReadFile(deployed + "/.env"); string(b) != "TAG=1\n" || mode(t, deployed+"/.env") != 0o600 {
		t.Fatalf("deployed copy: %q", b)
	}
	if !strings.Contains(log, "Checking /srv/docker/shop/compose.yaml") || !strings.Contains(log, "$ docker compose -p shop up -d --remove-orphans") ||
		!strings.Contains(log, "compose up done") {
		t.Fatalf("log:\n%s", log)
	}
	// Both ports were checked (nothing was published yet); only the one
	// on all addresses was opened.
	if n := len(e.ports.checked); n == 0 || len(e.ports.checked[n-1]) != 2 {
		t.Fatalf("checked: %+v", e.ports.checked)
	}
	if o := e.ports.opened["docker:compose:shop"]; len(o) != 1 || o[0].HostPort != 8443 {
		t.Fatalf("opened: %+v", e.ports.opened)
	}
	rec, _ := e.d.record("shop")
	if rec.DeployedAt == 0 || rec.DeployedHash != composeHash([]byte("services:\n  web:\n    image: nginx\n"), []byte("TAG=1\n")) || !rec.OpenPorts {
		t.Fatalf("record: %+v", rec)
	}

	// Redeployed without opening: the project's ports published already
	// are not new; the firewall's rules go.
	e.engine.add("aaa111aaa111", "shop", "web", "running", "/srv/docker/shop", 1,
		map[string]any{"IP": "127.0.0.1", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"})
	e.ports.refuse = 8080
	op, log = e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop", Recreate: true})
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("redeploy: %+v\n%s", op, log)
	}
	if got := e.ranCommands(); got[len(got)-1] != "up -d --remove-orphans --force-recreate" {
		t.Fatalf("recreate: %v", got)
	}
	if n := len(e.ports.checked); len(e.ports.checked[n-1]) != 1 || e.ports.checked[n-1][0].HostPort != 8443 {
		t.Fatalf("checked again: %+v", e.ports.checked[n-1])
	}
	if _, ok := e.ports.opened["docker:compose:shop"]; ok {
		t.Fatalf("still open: %+v", e.ports.opened)
	}
	// A port the firewall refuses stops the deployment before Compose.
	e.ports.refuse = 8443
	before := len(e.ranCommands())
	op, _ = e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop"})
	if op.State != helperapi.OpFailed || op.Error == nil || op.Error.Code != "docker.port_taken" || len(e.ranCommands()) != before {
		t.Fatalf("refused port: %+v", op)
	}
	e.ports.refuse = 0

	// The files changed since the deployment.
	f := e.get(t, "shop", false)
	if f.Project.Changed || f.Project.DeployedAt == 0 || f.Project.State != helperapi.ComposeStateRunning {
		t.Fatalf("deployed: %+v", f.Project)
	}
	if _, err := e.save(t, "shop", "services:\n  web:\n    image: nginx:2\n", "TAG=2\n", f.Hash); err != nil {
		t.Fatal(err)
	}
	if f = e.get(t, "shop", false); !f.Project.Changed {
		t.Fatalf("changed: %+v", f.Project)
	}

	// A failed pull leaves the deployed files as they were.
	deployedBefore, _ := os.ReadFile(deployed + "/compose.yaml")
	e.failCmd = "pull"
	op, _ = e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop", Pull: true})
	if after, _ := os.ReadFile(deployed + "/compose.yaml"); op.State != helperapi.OpFailed || string(after) != string(deployedBefore) {
		t.Fatalf("failed pull: %+v, deployed %q, was %q", op, after, deployedBefore)
	}

	// Compose failing is the operation's error, its output kept.
	e.failCmd = "up"
	op, log = e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeDockerComposeFailed || !strings.Contains(fmt.Sprint(op.Error.Params["output"]), "boom") {
		t.Fatalf("failed up: %+v\n%s", op, log)
	}
	e.failCmd = ""

	// Locked: a privileged service is not deployed.
	e.d.RootAccess = "never"
	e.configJSON = `{"name":"shop","services":{"web":{"image":"nginx","privileged":true}}}`
	before = len(e.ranCommands())
	op, _ = e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeDockerComposeLocked || len(e.ranCommands()) != before {
		t.Fatalf("locked deploy: %+v", op)
	}
	e.d.RootAccess = ""

	// Containers of that name from another directory are another
	// project's.
	e.engine.add("bbb222bbb222", "shop", "old", "running", "/opt/shop", 2)
	op, _ = e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeDockerComposeExists {
		t.Fatalf("taken over: %+v", op)
	}

	// A pull checks the files as they are and pulls from a copy.
	e.engine.containers = e.engine.containers[:1]
	op, _ = e.runOp(t, helperapi.ActionDockerComposePull, helperapi.DockerComposeName{Name: "shop"})
	if got := e.ranCommands(); op.State != helperapi.OpSucceeded || got[len(got)-1] != "pull" {
		t.Fatalf("pull: %+v %v", op, got)
	}
	if entries, _ := filepath.Glob(filepath.Join(e.d.composeProjectState("shop"), "stage-*")); len(entries) != 0 {
		t.Fatalf("copies left: %v", entries)
	}
}

// Starting, stopping and restarting: the panel's projects through Compose
// (their deployed files), the others through the engine, container by
// container.
func TestComposeControl(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	e.create(t, "shop", "services: {web: {image: nginx}}\n", "")
	op, _ := e.runOp(t, helperapi.ActionDockerComposeControl, helperapi.DockerComposeControlRequest{Name: "shop", Action: "start"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeDockerComposeNotDeployed {
		t.Fatalf("never deployed: %+v", op)
	}
	if op, log := e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop"}); op.State != helperapi.OpSucceeded {
		t.Fatalf("deploy: %s", log)
	}
	e.engine.add("aaa111aaa111", "shop", "web", "running", "/srv/docker/shop", 1)
	for _, action := range []string{"stop", "start", "restart"} {
		op, log := e.runOp(t, helperapi.ActionDockerComposeControl, helperapi.DockerComposeControlRequest{Name: "shop", Action: action})
		if got := e.ranCommands(); op.State != helperapi.OpSucceeded || got[len(got)-1] != action {
			t.Fatalf("%s: %+v %v\n%s", action, op, got, log)
		}
		argv := e.ran()[len(e.ran())-1]
		if !strings.HasSuffix(argv[slices.Index(argv, "-f")+1], "/deployed/compose.yaml") {
			t.Fatalf("%s from %v", action, argv)
		}
	}

	// Another project: its containers through the engine, stopped in the
	// reverse order they were made.
	e.engine.add("ccc333ccc333", "legacy", "db", "running", "/opt/legacy", 10)
	e.engine.add("ddd444ddd444", "legacy", "app", "running", "/opt/legacy", 20)
	commands := len(e.ran())
	op, log := e.runOp(t, helperapi.ActionDockerComposeControl, helperapi.DockerComposeControlRequest{Name: "legacy", Action: "stop"})
	if op.State != helperapi.OpSucceeded || len(e.ran()) != commands {
		t.Fatalf("external stop: %+v\n%s", op, log)
	}
	if got := strings.Join(e.engine.posted(), " "); got != "/containers/ddd444ddd444/stop?t=10 /containers/ccc333ccc333/stop?t=10" {
		t.Fatalf("posted: %s", got)
	}
	e.runOp(t, helperapi.ActionDockerComposeControl, helperapi.DockerComposeControlRequest{Name: "legacy", Action: "start"})
	if got := e.engine.posted(); got[2] != "/containers/ccc333ccc333/start?" || got[3] != "/containers/ddd444ddd444/start?" {
		t.Fatalf("start order: %v", got)
	}
	// Nothing else is done to them.
	for _, action := range []string{helperapi.ActionDockerComposeDown, helperapi.ActionDockerComposePull} {
		op, _ := e.runOp(t, action, map[string]any{"name": "legacy"})
		if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeDockerComposeExternal {
			t.Fatalf("%s of another project: %+v", action, op)
		}
	}
	op, _ = e.runOp(t, helperapi.ActionDockerComposeControl, helperapi.DockerComposeControlRequest{Name: "nothing", Action: "stop"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeDockerComposeUnknown {
		t.Fatalf("unknown: %+v", op)
	}
}

// Down and delete: Compose takes the containers and networks down
// (volumes when asked); a delete then removes the directory, unless it is
// kept, never through a link, never with a file system mounted in it.
func TestComposeDownAndDelete(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	e.create(t, "shop", "services: {web: {image: nginx}}\n", "")
	e.runOp(t, helperapi.ActionDockerComposeDeploy, helperapi.DockerComposeDeployRequest{Name: "shop", OpenPorts: true})
	e.engine.add("aaa111aaa111", "shop", "web", "running", "/srv/docker/shop", 1)

	op, log := e.runOp(t, helperapi.ActionDockerComposeDown, helperapi.DockerComposeDownRequest{Name: "shop", Volumes: true})
	if got := e.ranCommands(); op.State != helperapi.OpSucceeded || got[len(got)-1] != "down --remove-orphans --volumes" {
		t.Fatalf("down: %+v %v\n%s", op, got, log)
	}
	if !slices.Contains(e.ports.closed, "docker:compose:shop") {
		t.Fatalf("ports not closed: %v", e.ports.closed)
	}

	// Data of the project, and a link out of it.
	writeSystemFile(t, e.d.Root, "/srv/docker/shop/data/db/file", "data")
	writeSystemFile(t, e.d.Root, "/etc/keep", "keep")
	if err := os.Symlink(e.path("/etc"), e.path("/srv/docker/shop/data/etc")); err != nil {
		t.Fatal(err)
	}
	// A file system mounted in it: refused.
	if err := os.WriteFile(mountInfo, []byte("36 35 98:0 / "+strings.ReplaceAll(e.path("/srv/docker/shop/data/nfs"), " ", `\040`)+" rw - nfs host:/x rw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	op, _ = e.runOp(t, helperapi.ActionDockerComposeDelete, helperapi.DockerComposeDeleteRequest{Name: "shop"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeDockerComposeDirBusy {
		t.Fatalf("mounted: %+v", op)
	}
	_ = os.WriteFile(mountInfo, []byte("36 35 98:0 / /srv rw - ext4 /dev/sda1 rw\n"), 0o600)
	op, log = e.runOp(t, helperapi.ActionDockerComposeDelete, helperapi.DockerComposeDeleteRequest{Name: "shop"})
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("delete: %+v\n%s", op, log)
	}
	if _, err := os.Stat(e.path("/srv/docker/shop")); !os.IsNotExist(err) {
		t.Fatal("the directory is still there")
	}
	if b, _ := os.ReadFile(e.path("/etc/keep")); string(b) != "keep" {
		t.Fatal("the delete went through the link")
	}
	if _, err := os.Stat(e.d.composeProjectState("shop")); !os.IsNotExist(err) {
		t.Fatal("the versions are still there")
	}
	if _, ok := e.d.record("shop"); ok {
		t.Fatal("still recorded")
	}

	// Kept files: the directory stays, the project goes; the name cannot
	// be used again while the directory is there.
	e.create(t, "blog", "services: {web: {image: nginx}}\n", "")
	op, log = e.runOp(t, helperapi.ActionDockerComposeDelete, helperapi.DockerComposeDeleteRequest{Name: "blog", KeepFiles: true})
	if op.State != helperapi.OpSucceeded || !strings.Contains(log, "has no containers") {
		t.Fatalf("delete keeping files: %+v\n%s", op, log)
	}
	if _, err := os.Stat(e.path("/srv/docker/blog/compose.yaml")); err != nil {
		t.Fatal("the kept files went")
	}
	if _, err := call[helperapi.DockerComposeSaveResult](t, e.r, helperapi.ActionDockerComposeCreate,
		helperapi.DockerComposeCreateRequest{Name: "blog", Compose: "x: 1"}); code(err) != helperapi.CodeDockerComposeDirExists {
		t.Fatalf("again: %v", err)
	}
}

// The list: the panel's projects with their containers, the engine's
// others by their labels; without an engine, the panel's alone.
func TestComposeList(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	e.configJSON = `{"name":"shop","services":{"web":{"image":"nginx"},"db":{"image":"mariadb"}}}`
	e.create(t, "shop", "services: {web: {image: nginx}, db: {image: mariadb}}\n", "")
	e.create(t, "blog", "services: {web: {image: nginx}}\n", "")
	e.engine.add("aaa111aaa111", "shop", "web", "running", "/srv/docker/shop", 1,
		map[string]any{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"}, map[string]any{"PrivatePort": 9000, "Type": "tcp"})
	e.engine.add("bbb222bbb222", "shop", "db", "exited", "/srv/docker/shop", 1)
	e.engine.add("ccc333ccc333", "legacy", "app", "running", "/opt/legacy", 1)
	e.engine.mu.Lock()
	e.engine.containers = append(e.engine.containers, map[string]any{"Id": "ddd444ddd444", "Names": []string{"/legacy-app-run-1"},
		"State": "running", "Labels": map[string]string{labelComposeProject: "legacy", labelComposeService: "app", labelComposeOneoff: "True"}})
	e.engine.mu.Unlock()

	list, err := call[helperapi.DockerComposeProjects](t, e.r, helperapi.ActionDockerComposeList, helperapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list.Projects {
		names = append(names, fmt.Sprintf("%s:%v:%s:%d/%d", p.Name, p.Panel, p.State, p.Running, p.Total))
	}
	if strings.Join(names, " ") != "blog:true:none:0/0 shop:true:partial:1/2 legacy:false:running:1/1" || list.Engine != "" {
		t.Fatalf("list: %s %s", strings.Join(names, " "), list.Engine)
	}
	shop, legacy := list.Projects[1], list.Projects[2]
	if len(shop.Services) != 2 || shop.Services[0].Name != "db" || shop.Services[1].Containers[0].Name != "shop-web-1" ||
		len(shop.Services[1].Containers[0].Ports) != 1 || shop.Services[1].Containers[0].Ports[0].HostPort != 8080 {
		t.Fatalf("shop: %+v", shop)
	}
	if legacy.Dir != "/opt/legacy" || strings.Join(legacy.ConfigFiles, ",") != "/opt/legacy/compose.yaml" {
		t.Fatalf("legacy: %+v", legacy)
	}
	g := e.get(t, "legacy", true)
	if g.Project.Panel || g.Compose != "" || g.Hash != "" || len(g.Versions) != 0 {
		t.Fatalf("get of another project: %+v", g)
	}

	// The engine stopped: the panel's projects, without containers.
	e.units("inactive", "inactive")
	e.d.Socket = filepath.Join(t.TempDir(), "gone.sock")
	e.d.clientOnce = sync.Once{}
	list, _ = call[helperapi.DockerComposeProjects](t, e.r, helperapi.ActionDockerComposeList, helperapi.Empty{})
	if len(list.Projects) != 2 || list.Engine != helperapi.CodeDockerUnreachable || list.Projects[1].Total != 0 {
		t.Fatalf("engine stopped: %+v", list)
	}
	// A project whose files are gone.
	_ = os.Remove(e.path("/srv/docker/blog/compose.yaml"))
	if g := e.get(t, "blog", false); !g.Project.Missing {
		t.Fatalf("missing: %+v", g.Project)
	}
}

// logFrame is a frame of a log in stdout and stderr frames.
func logFrame(stream byte, text string) []byte {
	b := make([]byte, 8, 8+len(text))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(text)))
	return append(b, text...)
}

// A project's logs: every container's last lines, in frames or as a TTY
// writes them, merged in time order, the last N kept; following gives
// the lines after the last one seen.
func TestComposeLogs(t *testing.T) {
	e := newComposeEnv(t)
	e.engine.serve(t, e.sock)
	e.create(t, "shop", "services: {web: {image: nginx}}\n", "")
	e.engine.add("aaa111aaa111", "shop", "web", "running", "/srv/docker/shop", 1)
	e.engine.add("bbb222bbb222", "shop", "db", "running", "/srv/docker/shop", 1)
	var web []byte
	web = append(web, logFrame(1, "2026-12-02T10:00:01.000000001Z GET / 200\n")...)
	web = append(web, logFrame(2, "2026-12-02T10:00:03.5Z \x1b[31merror\x1b[0m: upstream\r\n")...)
	e.engine.logs["aaa111aaa111"] = web
	e.engine.logs["bbb222bbb222"] = []byte("2026-12-02T10:00:02Z ready for connections\r\n2026-12-02T10:00:04Z checkpoint\n")

	get := func(q helperapi.DockerComposeLogsRequest) helperapi.DockerComposeLogs {
		t.Helper()
		q.Name = "shop"
		l, err := call[helperapi.DockerComposeLogs](t, e.r, helperapi.ActionDockerComposeLogs, q)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := get(helperapi.DockerComposeLogsRequest{})
	var got []string
	for _, line := range l.Lines {
		got = append(got, line.Service+"/"+line.Stream+": "+line.Text)
	}
	want := "web/stdout: GET / 200|db/: ready for connections|web/stderr: error: upstream|db/: checkpoint"
	if strings.Join(got, "|") != want {
		t.Fatalf("logs:\n%s\nwant\n%s", strings.Join(got, "|"), want)
	}
	if l.Lines[0].Container != "shop-web-1" || l.Lines[0].Time != "2026-12-02T10:00:01.000000001Z" {
		t.Fatalf("line: %+v", l.Lines[0])
	}
	if l = get(helperapi.DockerComposeLogsRequest{Tail: 2}); len(l.Lines) != 2 || l.Lines[0].Text != "error: upstream" {
		t.Fatalf("tail: %+v", l.Lines)
	}
	if l = get(helperapi.DockerComposeLogsRequest{Since: "2026-12-02T10:00:02Z"}); len(l.Lines) != 2 || l.Lines[0].Text != "error: upstream" {
		t.Fatalf("since: %+v", l.Lines)
	}
	if l = get(helperapi.DockerComposeLogsRequest{Service: "db"}); len(l.Lines) != 2 || l.Lines[0].Service != "db" {
		t.Fatalf("service: %+v", l.Lines)
	}
	if _, err := call[helperapi.DockerComposeLogs](t, e.r, helperapi.ActionDockerComposeLogs, helperapi.DockerComposeLogsRequest{Name: "nothing"}); code(err) != helperapi.CodeDockerComposeUnknown {
		t.Fatalf("unknown: %v", err)
	}
}

func TestComposeRequestsValidate(t *testing.T) {
	long := strings.Repeat("a", 64)
	for _, bad := range []interface{ Validate() error }{
		helperapi.DockerComposeName{Name: "Shop"},
		helperapi.DockerComposeName{Name: "-shop"},
		helperapi.DockerComposeName{Name: long},
		helperapi.DockerComposeName{Name: "../etc"},
		helperapi.DockerComposeCreateRequest{Name: "shop"},
		helperapi.DockerComposeCreateRequest{Name: "shop", Compose: strings.Repeat("x", helperapi.DockerComposeMax+1)},
		helperapi.DockerComposeCreateRequest{Name: "shop", Compose: "a: 1", Env: "A=\x00"},
		helperapi.DockerComposeCreateRequest{Name: "shop", Compose: "a: 1", Env: strings.Repeat("x", helperapi.DockerEnvMax+1)},
		helperapi.DockerComposeSaveRequest{Name: "shop", Compose: "a: 1", Base: "x"},
		helperapi.DockerComposeVersionRequest{Name: "shop", Version: "../1"},
		helperapi.DockerComposeRestoreRequest{Name: "shop", Version: "1"},
		helperapi.DockerComposeControlRequest{Name: "shop", Action: "kill"},
		helperapi.DockerComposeLogsRequest{Name: "shop", Tail: helperapi.DockerComposeLogsMax + 1},
		helperapi.DockerComposeLogsRequest{Name: "shop", Since: "yesterday"},
		helperapi.DockerComposeLogsRequest{Name: "shop", Service: "a b"},
	} {
		if err := bad.Validate(); code(err) != "validation.invalid" {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	for _, good := range []interface{ Validate() error }{
		helperapi.DockerComposeName{Name: "shop_2-a"},
		helperapi.DockerComposeCreateRequest{Name: "0shop", Compose: "services: {}"},
		helperapi.DockerComposeSaveRequest{Name: "shop", Compose: "a: 1", Base: strings.Repeat("a", 64)},
		helperapi.DockerComposeControlRequest{Name: "shop", Action: "restart"},
		helperapi.DockerComposeLogsRequest{Name: "shop", Tail: 10, Since: "2026-12-02T10:00:00.5Z", Service: "web.1"},
	} {
		if err := good.Validate(); err != nil {
			t.Errorf("%+v: %v", good, err)
		}
	}
}
