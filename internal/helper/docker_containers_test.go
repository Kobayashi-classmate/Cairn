// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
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

	"golang.org/x/sys/unix"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// ctrEngine is a fake engine for the container and image actions: each
// test serves the paths it needs; /version always answers.
type ctrEngine struct {
	mux    *http.ServeMux
	mu     sync.Mutex
	asked  []string
	bodies map[string]string
	header map[string]http.Header
}

func (e *ctrEngine) handle(pattern string, h http.HandlerFunc) { e.mux.HandleFunc(pattern, h) }

func (e *ctrEngine) requests() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.asked)
}

// body is the last body sent with "METHOD /path".
func (e *ctrEngine) body(key string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.bodies[key]
}

func (e *ctrEngine) asked1(prefix string) bool {
	for _, r := range e.requests() {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

// ctrPorts records the port hook's calls.
type ctrPorts struct {
	mu       sync.Mutex
	checked  [][]helperapi.DockerPublish
	opened   map[string][]helperapi.DockerPublish
	closed   []string
	checkErr error
}

func (p *ctrPorts) CheckPublish(_ context.Context, ports []helperapi.DockerPublish) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checked = append(p.checked, ports)
	return p.checkErr
}

func (p *ctrPorts) OpenPublished(_ context.Context, owner string, ports []helperapi.DockerPublish) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.opened == nil {
		p.opened = map[string][]helperapi.DockerPublish{}
	}
	p.opened[owner] = ports
	return nil
}

func (p *ctrPorts) ClosePublished(_ context.Context, owner string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = append(p.closed, owner)
	return nil
}

type ctrEnv struct {
	e     *ctrEngine
	d     *Docker
	r     *Registry
	o     *Ops
	ports *ctrPorts
	sock  string
}

func newCtrEnv(t *testing.T) *ctrEnv {
	t.Helper()
	e := &ctrEngine{mux: http.NewServeMux(), bodies: map[string]string{}, header: map[string]http.Header{}}
	e.handle("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Version":"29.1.3","ApiVersion":"1.52"}`)
	})
	sock := filepath.Join(t.TempDir(), "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(data))
		key := r.Method + " " + r.URL.Path
		e.mu.Lock()
		if r.URL.Path != "/version" {
			e.asked = append(e.asked, key+"?"+r.URL.RawQuery)
		}
		e.bodies[key] = string(data)
		e.header[key] = r.Header.Clone()
		e.mu.Unlock()
		e.mux.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	o, err := NewOps(t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ports := &ctrPorts{}
	d := &Docker{Socket: sock, StateDir: t.TempDir(), Root: t.TempDir(), Ports: ports, Log: slog.New(slog.DiscardHandler)}
	r := NewRegistry()
	RegisterDocker(r, o, d)
	return &ctrEnv{e: e, d: d, r: r, o: o, ports: ports, sock: sock}
}

func (c *ctrEnv) runOp(t *testing.T, action string, req any) (helperapi.Op, string) {
	t.Helper()
	ref, err := call[helperapi.OpRef](t, c.r, action, req)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	op := waitOp(t, c.o, ref.ID, helperapi.OpSucceeded, helperapi.OpFailed)
	res, _ := c.o.Get(ref.ID, 0)
	return op, res.Log
}

func codeOf(err error) string {
	if he, ok := helperapi.AsError(err); ok {
		return he.Code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func writeJSON(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

func engineError(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	writeJSON(w, map[string]string{"message": msg})
}

// The list: every container with its name, state, health, published
// ports, Compose project and networks, sorted by name.
func TestDockerContainerList(t *testing.T) {
	c := newCtrEnv(t)
	c.e.handle("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all") != "1" {
			t.Errorf("not every container asked for: %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `[
		 {"Id":"bbb","Names":["/web","/other/web"],"Image":"nginx:1.30","ImageID":"sha256:i1","Command":"nginx -g 'daemon off;'","Created":1700000000,
		  "State":"running","Status":"Up 2 hours (healthy)","Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"IP":"::","PrivatePort":80,"PublicPort":8080,"Type":"tcp"}],
		  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web"},"NetworkSettings":{"Networks":{"shop_default":{},"bridge":{}}}},
		 {"Id":"aaa","Names":["/db"],"Image":"postgres:18","ImageID":"sha256:i2","Created":1700000001,"State":"exited","Status":"Exited (0) 5 minutes ago",
		  "Ports":[],"Labels":null,"NetworkSettings":{"Networks":{}}}]`)
	})
	list, err := call[helperapi.DockerContainers](t, c.r, helperapi.ActionDockerContainers, helperapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Containers) != 2 {
		t.Fatalf("list: %+v", list)
	}
	db, web := list.Containers[0], list.Containers[1]
	if db.Name != "db" || db.State != "exited" || db.Health != "" || db.Labels == nil || len(db.Ports) != 0 || db.Project != "" {
		t.Errorf("db: %+v", db)
	}
	if web.Name != "web" || web.Health != "healthy" || web.Project != "shop" || web.Service != "web" || len(web.Ports) != 2 ||
		web.Ports[0].PublicPort != 8080 || strings.Join(web.Networks, ",") != "bridge,shop_default" || web.ImageID != "sha256:i1" {
		t.Errorf("web: %+v", web)
	}
	if containerHealth("Up 1 second (health: starting)") != "starting" || containerHealth("Up 3 days (unhealthy)") != "unhealthy" {
		t.Error("health")
	}
}

// The details: state, health, command, mounts, networks, published and
// exposed ports, restart policy and limits.
func TestDockerContainerInspect(t *testing.T) {
	c := newCtrEnv(t)
	c.e.handle("GET /containers/{ref}/json", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") != "web" {
			engineError(w, 404, "No such container: "+r.PathValue("ref"))
			return
		}
		_, _ = io.WriteString(w, `{"Id":"bbb","Name":"/web","Created":"2026-12-01T10:00:00Z","Image":"sha256:i1","Platform":"linux","RestartCount":2,
		 "State":{"Status":"running","Running":true,"Pid":4242,"StartedAt":"2026-12-01T10:00:01Z",
		  "Health":{"Status":"healthy","FailingStreak":0,"Log":[{"Output":"old"},{"Output":"ok\n"}]}},
		 "Config":{"Image":"nginx:1.30","Cmd":["nginx","-g","daemon off;"],"Entrypoint":null,"Env":["PATH=/usr/bin","SECRET=x"],"Tty":false,
		  "Labels":{"com.docker.compose.project":"shop"},"ExposedPorts":{"80/tcp":{},"443/tcp":{}}},
		 "HostConfig":{"NetworkMode":"shop_default","RestartPolicy":{"Name":"","MaximumRetryCount":0},"Memory":268435456,"NanoCpus":1500000000,
		  "LogConfig":{"Type":"json-file"}},
		 "Mounts":[{"Type":"volume","Name":"data","Source":"/var/lib/docker/volumes/data/_data","Destination":"/data","Mode":"z","RW":true}],
		 "NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"8080"}],"443/tcp":null},
		  "Networks":{"shop_default":{"IPAddress":"172.18.0.2","Gateway":"172.18.0.1","Aliases":["web"]}}}}`)
	})
	d, err := call[helperapi.DockerContainerDetail](t, c.r, helperapi.ActionDockerContainerInspect, helperapi.DockerContainerRef{Container: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "web" || d.Image != "nginx:1.30" || d.ImageID != "sha256:i1" || !d.State.Running || d.State.Health == nil ||
		d.State.Health.Output != "ok" || d.RestartPolicy != "no" || d.Memory != 256<<20 || d.NanoCPUs != 1500000000 ||
		len(d.Env) != 2 || d.Project != "shop" || len(d.Mounts) != 1 || d.Mounts[0].Name != "data" || len(d.Networks) != 1 ||
		d.Networks[0].IPAddress != "172.18.0.2" || d.Entrypoint == nil || d.LogDriver != "json-file" {
		t.Fatalf("detail: %+v", d)
	}
	if len(d.Ports) != 2 || d.Ports[0] != (helperapi.DockerPort{IP: "127.0.0.1", PrivatePort: 80, PublicPort: 8080, Type: "tcp"}) ||
		d.Ports[1] != (helperapi.DockerPort{PrivatePort: 443, Type: "tcp"}) {
		t.Fatalf("ports: %+v", d.Ports)
	}
	if _, err := call[helperapi.DockerContainerDetail](t, c.r, helperapi.ActionDockerContainerInspect, helperapi.DockerContainerRef{Container: "gone"}); codeOf(err) != helperapi.CodeDockerContainerNotFound {
		t.Fatalf("missing: %v", err)
	}
	if _, err := call[helperapi.DockerContainerDetail](t, c.r, helperapi.ActionDockerContainerInspect, helperapi.DockerContainerRef{Container: "../x"}); codeOf(err) != "validation.invalid" {
		t.Fatalf("bad ref: %v", err)
	}
}

// Start, stop and the rest: one request each; a container already in the
// state asked for is no error; a stop's timeout is passed on.
func TestDockerContainerActions(t *testing.T) {
	c := newCtrEnv(t)
	c.e.handle("POST /containers/{ref}/{action}", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.PathValue("ref") == "gone":
			engineError(w, 404, "No such container: gone")
		case r.PathValue("action") == "start":
			w.WriteHeader(http.StatusNotModified)
		case r.PathValue("action") == "kill":
			engineError(w, 409, "Container web is not running")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	act := func(req helperapi.DockerContainerActionRequest) error {
		_, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerContainerAction, req)
		return err
	}
	five, tooLong := 5, 601
	if err := act(helperapi.DockerContainerActionRequest{Container: "web", Action: "start"}); err != nil {
		t.Fatalf("already running: %v", err)
	}
	if err := act(helperapi.DockerContainerActionRequest{Container: "web", Action: "stop", Timeout: &five}); err != nil {
		t.Fatal(err)
	}
	if err := act(helperapi.DockerContainerActionRequest{Container: "web", Action: "pause"}); err != nil {
		t.Fatal(err)
	}
	if err := act(helperapi.DockerContainerActionRequest{Container: "web", Action: "kill"}); codeOf(err) != helperapi.CodeDockerContainerNotRunning {
		t.Fatalf("kill a stopped one: %v", err)
	}
	if err := act(helperapi.DockerContainerActionRequest{Container: "gone", Action: "restart"}); codeOf(err) != helperapi.CodeDockerContainerNotFound {
		t.Fatalf("missing: %v", err)
	}
	for _, bad := range []helperapi.DockerContainerActionRequest{{Container: "web", Action: "exec"}, {Container: "web", Action: "start", Timeout: &five},
		{Container: "web", Action: "stop", Timeout: &tooLong}, {Container: "", Action: "stop"}} {
		if err := act(bad); codeOf(err) != "validation.invalid" {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	want := []string{"POST /containers/web/start?", "POST /containers/web/stop?t=5", "POST /containers/web/pause?", "POST /containers/web/kill?",
		"POST /containers/gone/restart?"}
	if got := c.e.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests:\n%v\nwant\n%v", got, want)
	}
}

// Renaming closes the firewall rules of the container's ports under the
// old name and opens those it had opened when it was created under the
// new one; removing drops them. A running container is removed only when
// forced.
func TestDockerContainerRenameRemove(t *testing.T) {
	c := newCtrEnv(t)
	running := true
	opened := `[{"hostIp":"","hostPort":8443,"containerPort":443,"protocol":"tcp"},{"hostIp":"127.0.0.1","hostPort":1,"containerPort":1,"protocol":"tcp"}]`
	c.e.handle("GET /containers/{ref}/json", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Id": "c0ffee", "Name": "/web", "State": map[string]any{"Running": running},
			"Config": map[string]any{"Labels": map[string]string{helperapi.DockerOpenedLabel: opened}}})
	})
	c.e.handle("POST /containers/c0ffee/rename", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") == "db" {
			engineError(w, 409, `Conflict. The container name "/db" is already in use`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	c.e.handle("DELETE /containers/c0ffee", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerContainerRename, helperapi.DockerContainerRenameRequest{Container: "web", Name: "db"}); codeOf(err) != helperapi.CodeDockerNameTaken {
		t.Fatalf("taken: %v", err)
	}
	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerContainerRename, helperapi.DockerContainerRenameRequest{Container: "web", Name: "front"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.ports.closed, " ") != "docker:container:web" {
		t.Fatalf("rules closed on rename: %v", c.ports.closed)
	}
	if again := c.ports.opened["docker:container:front"]; len(again) != 1 || again[0].HostPort != 8443 || len(c.ports.opened) != 1 {
		t.Fatalf("rules opened on rename: %+v", c.ports.opened)
	}
	c.ports.closed = nil
	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerContainerRename, helperapi.DockerContainerRenameRequest{Container: "web", Name: "bad name"}); codeOf(err) != "validation.invalid" {
		t.Fatalf("bad name: %v", err)
	}

	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerContainerRemove, helperapi.DockerContainerRemoveRequest{Container: "web"}); codeOf(err) != helperapi.CodeDockerContainerRunning {
		t.Fatalf("running: %v", err)
	}
	if c.e.asked1("DELETE") {
		t.Fatal("a running container was removed without force")
	}
	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerContainerRemove, helperapi.DockerContainerRemoveRequest{Container: "web", Force: true, Volumes: true}); err != nil {
		t.Fatal(err)
	}
	running = false
	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerContainerRemove, helperapi.DockerContainerRemoveRequest{Container: "web"}); err != nil {
		t.Fatal(err)
	}
	var deletes []string
	for _, r := range c.e.requests() {
		if strings.HasPrefix(r, "DELETE") {
			deletes = append(deletes, r)
		}
	}
	if strings.Join(deletes, " ") != "DELETE /containers/c0ffee?force=1&v=1 DELETE /containers/c0ffee?" {
		t.Fatalf("removals: %v", deletes)
	}
	if strings.Join(c.ports.closed, " ") != "docker:container:web docker:container:web" {
		t.Fatalf("rules closed: %v", c.ports.closed)
	}
}

// frame is a frame of the engine's multiplexed stream.
func frame(stream byte, s string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

// Logs: the multiplexed frames of a container without a TTY become lines
// with their stream and time, also where a line spans frames; a TTY's raw
// stream is one stream; a poll from a time does not repeat the line of
// that time; the newest lines are kept within the budget.
func TestDockerContainerLogs(t *testing.T) {
	c := newCtrEnv(t)
	tty := false
	c.e.handle("GET /containers/{ref}/json", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Id": "c0ffee", "Name": "/web", "Config": map[string]any{"Tty": tty}})
	})
	c.e.handle("GET /containers/c0ffee/logs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("timestamps") != "1" || q.Get("stdout") != "1" || q.Get("stderr") != "1" {
			t.Errorf("logs asked as %s", r.URL.RawQuery)
		}
		if tty {
			_, _ = io.WriteString(w, "2026-12-01T10:00:00.000000001Z $ ls\r\n2026-12-01T10:00:00.000000002Z bin  etc\r\n")
			return
		}
		var b bytes.Buffer
		b.Write(frame(1, "2026-12-01T10:00:00.000000001Z starting\n"))
		b.Write(frame(2, "2026-12-01T10:00:00.000000002Z warn: half"))
		b.Write(frame(1, "2026-12-01T10:00:00.000000003Z ready\n"))
		b.Write(frame(2, " a line\n"))
		_, _ = w.Write(b.Bytes())
	})
	logs, err := call[helperapi.DockerLogs](t, c.r, helperapi.ActionDockerContainerLogs, helperapi.DockerLogsRequest{Container: "web", Tail: 50})
	if err != nil {
		t.Fatal(err)
	}
	want := []helperapi.DockerLogLine{
		{Time: "2026-12-01T10:00:00.000000001Z", Stream: "stdout", Text: "starting"},
		{Time: "2026-12-01T10:00:00.000000003Z", Stream: "stdout", Text: "ready"},
		{Time: "2026-12-01T10:00:00.000000002Z", Stream: "stderr", Text: "warn: half a line"},
	}
	if !slices.Equal(logs.Lines, want) || logs.Truncated {
		t.Fatalf("lines: %+v", logs)
	}
	if !c.e.asked1("GET /containers/c0ffee/logs?stderr=1&stdout=1&tail=50&timestamps=1") {
		t.Fatalf("asked: %v", c.e.requests())
	}
	// Following: from the last line's time, without it.
	logs, err = call[helperapi.DockerLogs](t, c.r, helperapi.ActionDockerContainerLogs, helperapi.DockerLogsRequest{Container: "web",
		Since: "2026-12-01T10:00:00.000000002Z"})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.Lines) != 1 || logs.Lines[0].Text != "ready" {
		t.Fatalf("since: %+v", logs.Lines)
	}
	if !c.e.asked1("GET /containers/c0ffee/logs?since=1796119200.000000002&stderr=1&stdout=1&tail=200&timestamps=1") {
		t.Fatalf("asked: %v", c.e.requests())
	}
	tty = true
	logs, err = call[helperapi.DockerLogs](t, c.r, helperapi.ActionDockerContainerLogs, helperapi.DockerLogsRequest{Container: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.Lines) != 2 || logs.Lines[0].Text != "$ ls" || logs.Lines[1].Text != "bin  etc" || logs.Lines[1].Stream != "stdout" {
		t.Fatalf("tty: %+v", logs.Lines)
	}
	for _, bad := range []helperapi.DockerLogsRequest{{Container: "web", Tail: 5001}, {Container: "web", Since: "yesterday"}, {Container: "web", Tail: -1}} {
		if _, err := call[helperapi.DockerLogs](t, c.r, helperapi.ActionDockerContainerLogs, bad); codeOf(err) != "validation.invalid" {
			t.Errorf("%+v: %v", bad, err)
		}
	}

	// The budget keeps the newest lines.
	var b bytes.Buffer
	for i := range 100 {
		b.Write(frame(1, "2026-12-01T10:00:00.000000000Z line "+strings.Repeat("x", 50)+string(rune('a'+i%26))+"\n"))
	}
	lines, truncated, err := containerLogLines(&b, false, 1000)
	if err != nil || !truncated || len(lines) == 0 || len(lines) > 20 || !strings.HasSuffix(lines[len(lines)-1].Text, "v") {
		t.Fatalf("budget: %d lines, truncated %v, %v", len(lines), truncated, err)
	}
	// A frame that claims to be huge is not read.
	if _, _, err := containerLogLines(bytes.NewReader(frame(1, "")[:4]), false, 1000); err != nil {
		t.Fatalf("a short header: %v", err)
	}
	h := frame(1, "")
	binary.BigEndian.PutUint32(h[4:], 1<<30)
	if _, _, err := containerLogLines(bytes.NewReader(h), false, 1000); err == nil {
		t.Fatal("a huge frame was taken")
	}
}

// Resources as docker stats shows them: the CPU between the engine's two
// samples as a share of one CPU, the memory without the page cache.
func TestDockerContainerStats(t *testing.T) {
	var v2 containerStatsEntry
	_ = json.Unmarshal([]byte(`{"cpu_stats":{"cpu_usage":{"total_usage":3000000000},"system_cpu_usage":20000000000,"online_cpus":4},
	 "precpu_stats":{"cpu_usage":{"total_usage":2000000000},"system_cpu_usage":10000000000,"online_cpus":4},
	 "memory_stats":{"usage":209715200,"limit":1073741824,"stats":{"inactive_file":104857600}},
	 "networks":{"eth0":{"rx_bytes":1000,"tx_bytes":2000},"eth1":{"rx_bytes":1,"tx_bytes":2}},
	 "blkio_stats":{"io_service_bytes_recursive":[{"op":"read","value":4096},{"op":"write","value":8192},{"op":"read","value":1}]},
	 "pids_stats":{"current":7}}`), &v2)
	s := containerStatsOf(v2, true)
	if s.CPUPercent != 40 || s.OnlineCPUs != 4 || s.MemoryUsage != 100<<20 || s.MemoryLimit != 1<<30 || s.MemoryPercent != 9.77 ||
		s.NetRx != 1001 || s.NetTx != 2002 || s.BlockRead != 4097 || s.BlockWrite != 8192 || s.PIDs != 7 {
		t.Fatalf("cgroup v2: %+v", s)
	}
	var v1 containerStatsEntry
	_ = json.Unmarshal([]byte(`{"cpu_stats":{"cpu_usage":{"total_usage":500,"percpu_usage":[1,2]},"system_cpu_usage":2000},
	 "precpu_stats":{"cpu_usage":{"total_usage":0},"system_cpu_usage":0},
	 "memory_stats":{"usage":300,"limit":1000,"stats":{"total_inactive_file":100}},
	 "blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":10},{"op":"Write","value":20}]}}`), &v1)
	s = containerStatsOf(v1, true)
	if s.CPUPercent != 50 || s.OnlineCPUs != 2 || s.MemoryUsage != 200 || s.MemoryPercent != 20 || s.BlockRead != 10 || s.BlockWrite != 20 {
		t.Fatalf("cgroup v1: %+v", s)
	}
	// The first sample of a new container has no previous one.
	if s := containerStatsOf(containerStatsEntry{}, true); s.CPUPercent != 0 || s.MemoryPercent != 0 {
		t.Fatalf("empty: %+v", s)
	}

	c := newCtrEnv(t)
	c.e.handle("GET /containers/{ref}/json", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Id": "c0ffee", "Name": "/" + r.PathValue("ref"), "State": map[string]any{"Running": r.PathValue("ref") == "web"}})
	})
	c.e.handle("GET /containers/c0ffee/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("stream") != "false" {
			t.Errorf("stats streamed: %s", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(v2)
	})
	got, err := call[helperapi.DockerContainerStats](t, c.r, helperapi.ActionDockerContainerStats, helperapi.DockerContainerRef{Container: "web"})
	if err != nil || !got.Running || got.CPUPercent != 40 {
		t.Fatalf("stats: %+v %v", got, err)
	}
	got, err = call[helperapi.DockerContainerStats](t, c.r, helperapi.ActionDockerContainerStats, helperapi.DockerContainerRef{Container: "db"})
	if err != nil || got.Running || len(c.e.requests()) != 3 {
		t.Fatalf("a stopped container: %+v %v %v", got, err, c.e.requests())
	}

	c.e.handle("GET /containers/{ref}/top", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") == "db" {
			engineError(w, 409, "Container db is not running")
			return
		}
		_, _ = io.WriteString(w, `{"Titles":["UID","PID","CMD"],"Processes":[["root","4242","nginx: master"],["101","4243","nginx: worker"]]}`)
	})
	top, err := call[helperapi.DockerContainerTop](t, c.r, helperapi.ActionDockerContainerTop, helperapi.DockerContainerRef{Container: "web"})
	if err != nil || len(top.Titles) != 3 || len(top.Processes) != 2 || top.Processes[1][2] != "nginx: worker" {
		t.Fatalf("top: %+v %v", top, err)
	}
	if _, err := call[helperapi.DockerContainerTop](t, c.r, helperapi.ActionDockerContainerTop, helperapi.DockerContainerRef{Container: "db"}); codeOf(err) != helperapi.CodeDockerContainerNotRunning {
		t.Fatalf("top of a stopped container: %v", err)
	}
}

// createEngine serves what a create needs: no container of the name, the
// image missing (pulled), volumes as given, create and start.
func createEngine(c *ctrEnv, volumes map[string]string, startErr string) {
	pulled := false
	c.e.handle("GET /containers/{ref}/json", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") == "f00d" {
			writeJSON(w, map[string]any{"Id": "f00d", "Name": "/web"})
			return
		}
		engineError(w, 404, "No such container")
	})
	c.e.handle("GET /volumes/{name}", func(w http.ResponseWriter, r *http.Request) {
		v, ok := volumes[r.PathValue("name")]
		if !ok {
			engineError(w, 404, "no such volume")
			return
		}
		_, _ = io.WriteString(w, v)
	})
	c.e.handle("GET /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		if !pulled {
			engineError(w, 404, "No such image")
			return
		}
		writeJSON(w, map[string]any{"Id": "sha256:0123456789abcdef"})
	})
	c.e.handle("POST /images/create", func(w http.ResponseWriter, r *http.Request) {
		pulled = true
		for _, m := range []string{`{"status":"Pulling from library/nginx","id":"1.30"}`, `{"status":"Pulling fs layer","id":"aaa"}`,
			`{"status":"Downloading","progressDetail":{"current":100,"total":1000},"id":"aaa"}`,
			`{"status":"Downloading","progressDetail":{"current":200,"total":1000},"id":"aaa"}`,
			`{"status":"Downloading","progressDetail":{"current":600,"total":1000},"id":"aaa"}`,
			`{"status":"Download complete","id":"aaa"}`, `{"status":"Pull complete","id":"aaa"}`,
			`{"status":"Digest: sha256:feedface"}`, `{"status":"Status: Downloaded newer image for nginx:1.30"}`} {
			_, _ = io.WriteString(w, m+"\r\n")
		}
	})
	c.e.handle("POST /containers/create", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Id": "f00d", "Warnings": []string{"Your kernel does not support swap limit capabilities."}})
	})
	c.e.handle("POST /containers/f00d/start", func(w http.ResponseWriter, r *http.Request) {
		if startErr != "" {
			engineError(w, 500, startErr)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	c.e.handle("DELETE /containers/f00d", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
}

// A container with every option of the spec: the engine gets exactly
// these, and nothing that could widen its access; a missing image is
// pulled first, its progress in the log; the ports are checked with the
// firewall, and the one ticked opened.
func TestDockerContainerCreate(t *testing.T) {
	c := newCtrEnv(t)
	createEngine(c, map[string]string{"data": `{"Name":"data","Driver":"local","Options":null}`}, "")
	spec := helperapi.DockerContainerCreate{Image: "nginx:1.30", Name: "web", Command: []string{"nginx", "-g", "daemon off;"},
		Env: []string{"TZ=UTC", "PASSWORD=s3cret=x"},
		Ports: []helperapi.DockerPortSpec{
			{DockerPublish: helperapi.DockerPublish{HostIP: "127.0.0.1", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}},
			{DockerPublish: helperapi.DockerPublish{HostPort: 8443, ContainerPort: 443, Protocol: "tcp"}, Open: true},
			{DockerPublish: helperapi.DockerPublish{HostPort: 5353, ContainerPort: 53, Protocol: "udp"}}},
		Mounts: []helperapi.DockerMountSpec{{Type: "volume", Source: "data", Target: "/data"},
			{Type: "bind", Source: "/srv/docker/web/conf", Target: "/etc/nginx/conf.d", ReadOnly: true}},
		Network: "shop", Restart: "on-failure", RestartRetries: 3, Memory: 512 << 20, CPUs: 1.5,
		Labels: map[string]string{"org.example.team": "web"}, Start: true}
	op, log := c.runOp(t, helperapi.ActionDockerContainerCreate, spec)
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("create: %+v\n%s", op, log)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(c.e.body("POST /containers/create")), &body); err != nil {
		t.Fatal(err)
	}
	want := `{"Cmd":["nginx","-g","daemon off;"],"Env":["TZ=UTC","PASSWORD=s3cret=x"],` +
		`"ExposedPorts":{"443/tcp":{},"53/udp":{},"80/tcp":{}},` +
		`"HostConfig":{"Memory":536870912,"Mounts":[{"Source":"data","Target":"/data","Type":"volume"},` +
		`{"BindOptions":{"CreateMountpoint":true},"ReadOnly":true,"Source":"/srv/docker/web/conf","Target":"/etc/nginx/conf.d","Type":"bind"}],` +
		`"NanoCpus":1500000000,"NetworkMode":"shop",` +
		`"PortBindings":{"443/tcp":[{"HostIp":"","HostPort":"8443"}],"53/udp":[{"HostIp":"","HostPort":"5353"}],"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"8080"}]},` +
		`"RestartPolicy":{"MaximumRetryCount":3,"Name":"on-failure"}},` +
		`"Image":"nginx:1.30","Labels":{"cairn.firewall.opened":` + jsonOf(`[{"hostIp":"","hostPort":8443,"containerPort":443,"protocol":"tcp"}]`) +
		`,"org.example.team":"web"}}`
	if got, _ := json.Marshal(body); string(got) != want {
		t.Fatalf("engine request:\n%s\nwant\n%s", got, want)
	}
	if !c.e.asked1("POST /containers/create?name=web") || !c.e.asked1("POST /containers/f00d/start") {
		t.Fatalf("asked: %v", c.e.requests())
	}
	if !c.e.asked1("POST /images/create?fromImage=nginx&tag=1.30") || c.e.header["POST /images/create"].Get("X-Registry-Auth") != "" {
		t.Fatalf("pull: %v", c.e.requests())
	}
	for _, line := range []string{"Pulling nginx:1.30\n", "aaa: Pulling fs layer\n", "aaa: Downloading 0% of 1.0kB\n", "aaa: Downloading 50% of 1.0kB\n",
		"aaa: Pull complete\n", "Pulled nginx:1.30 (0123456789ab)\n", "Docker: Your kernel does not support swap limit capabilities.\n",
		"Created container web (f00d)\n", "Opening *:8443/tcp in the firewall\n"} {
		if !strings.Contains(log, line) {
			t.Errorf("log without %q:\n%s", line, log)
		}
	}
	if strings.Count(log, "Downloading") != 2 || strings.Contains(log, "s3cret") {
		t.Errorf("log:\n%s", log)
	}
	if len(c.ports.checked) != 1 || len(c.ports.checked[0]) != 3 {
		t.Fatalf("ports checked: %+v", c.ports.checked)
	}
	if opened := c.ports.opened["docker:container:web"]; len(opened) != 1 || opened[0].HostPort != 8443 || len(c.ports.opened) != 1 {
		t.Fatalf("ports opened: %+v", c.ports.opened)
	}
	res, _ := c.o.Get(op.ID, 0)
	var created helperapi.DockerContainerCreated
	_ = json.Unmarshal(res.Op.Result, &created)
	if created.ID != "f00d" || created.Name != "web" || !created.Started || !created.Pulled || len(created.Opened) != 1 {
		t.Fatalf("result: %+v", created)
	}

	// The name is taken: nothing happens.
	c2 := newCtrEnv(t)
	c2.e.handle("GET /containers/{ref}/json", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]any{"Id": "x", "Name": "/web"}) })
	op, _ = c2.runOp(t, helperapi.ActionDockerContainerCreate, helperapi.DockerContainerCreate{Image: "nginx", Name: "web"})
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerNameTaken || c2.e.asked1("POST") {
		t.Fatalf("taken: %+v %v", op, c2.e.requests())
	}
}

// What the spec cannot ask for is refused by its validation: values out
// of range, secrets kept out of the errors.
func TestDockerContainerCreateValidate(t *testing.T) {
	ok := helperapi.DockerContainerCreate{Image: "alpine"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	port := func(ip string, open bool) helperapi.DockerPortSpec {
		return helperapi.DockerPortSpec{DockerPublish: helperapi.DockerPublish{HostIP: ip, HostPort: 80, ContainerPort: 80, Protocol: "tcp"}, Open: open}
	}
	for name, bad := range map[string]helperapi.DockerContainerCreate{
		"image":       {Image: "UPPER/case"},
		"name":        {Image: "alpine", Name: "-x"},
		"env":         {Image: "alpine", Env: []string{"NOEQUALS"}},
		"envName":     {Image: "alpine", Env: []string{"1A=x"}},
		"envTwice":    {Image: "alpine", Env: []string{"A=1", "A=2"}},
		"envNUL":      {Image: "alpine", Env: []string{"A=x\x00y"}},
		"portOpenLo":  {Image: "alpine", Ports: []helperapi.DockerPortSpec{port("127.0.0.1", true)}},
		"portTwice":   {Image: "alpine", Ports: []helperapi.DockerPortSpec{port("", false), port("", false)}},
		"portProto":   {Image: "alpine", Ports: []helperapi.DockerPortSpec{{DockerPublish: helperapi.DockerPublish{HostPort: 1, ContainerPort: 1, Protocol: "sctp"}}}},
		"mountType":   {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "tmpfs", Source: "x", Target: "/x"}}},
		"mountRel":    {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "bind", Source: "srv/x", Target: "/x"}}},
		"mountDots":   {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "bind", Source: "/srv/docker/../etc", Target: "/x"}}},
		"mountRoot":   {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "volume", Source: "data", Target: "/"}}},
		"mountTwice":  {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "volume", Source: "a1", Target: "/x"}, {Type: "volume", Source: "b1", Target: "/x"}}},
		"network":     {Image: "alpine", Network: "container:db"},
		"restart":     {Image: "alpine", Restart: "sometimes"},
		"retries":     {Image: "alpine", Restart: "always", RestartRetries: 2},
		"memory":      {Image: "alpine", Memory: 1 << 20},
		"cpus":        {Image: "alpine", CPUs: 0.001},
		"labelKey":    {Image: "alpine", Labels: map[string]string{"bad key": "x"}},
		"labelOurs":   {Image: "alpine", Labels: map[string]string{helperapi.DockerOpenedLabel: "[]"}},
		"commandNUL":  {Image: "alpine", Command: []string{"a\x00"}},
		"commandMany": {Image: "alpine", Command: make([]string, 65)},
	} {
		err := bad.Validate()
		he, isAPI := helperapi.AsError(err)
		if !isAPI || he.Code != "validation.invalid" {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(he.Error()+jsonOf(he.Params), "x\x00y") {
			t.Errorf("%s: the value is in the error", name)
		}
	}
	// The host network passes validation; a locked server refuses it.
	if err := (helperapi.DockerContainerCreate{Image: "alpine", Network: "host"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// On a locked server the engine never sees a container that would give
// root on the host: the host network, host directories outside
// /srv/docker, one reached through a link, volumes of another driver or
// binding a host directory.
func TestDockerContainerCreateLocked(t *testing.T) {
	c := newCtrEnv(t)
	c.d.RootAccess = "never"
	createEngine(c, map[string]string{
		"etc":    `{"Name":"etc","Driver":"local","Options":{"type":"none","o":"bind","device":"/etc"}}`,
		"nfs":    `{"Name":"nfs","Driver":"rexray","Options":{}}`,
		"plain":  `{"Name":"plain","Driver":"local","Options":null}`,
		"inside": `{"Name":"inside","Driver":"local","Options":{"type":"none","o":"bind","device":"/srv/docker/app/data"}}`}, "")
	proj := filepath.Join(c.d.Root, DockerProjectsDir, "app")
	if err := os.MkdirAll(filepath.Join(proj, "data"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("data", filepath.Join(proj, "link")); err != nil {
		t.Fatal(err)
	}
	refused := map[string]helperapi.DockerContainerCreate{
		"network":       {Image: "alpine", Network: "host"},
		"mount":         {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "bind", Source: "/etc", Target: "/x"}}},
		"mount_link":    {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "bind", Source: "/srv/docker/app/link/x", Target: "/x"}}},
		"volume_driver": {Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "volume", Source: "nfs", Target: "/x"}}},
	}
	refused["mount "] = helperapi.DockerContainerCreate{Image: "alpine", Mounts: []helperapi.DockerMountSpec{{Type: "volume", Source: "etc", Target: "/x"}}}
	for what, spec := range refused {
		op, _ := c.runOp(t, helperapi.ActionDockerContainerCreate, spec)
		if op.Error == nil || op.Error.Code != helperapi.CodeDockerLocked || op.Error.Params["what"] != strings.TrimSpace(what) {
			t.Errorf("%s: %+v", what, op.Error)
		}
	}
	if c.e.asked1("POST /containers/create") || c.e.asked1("POST /images/create") {
		t.Fatalf("a refused container reached the engine: %v", c.e.requests())
	}
	op, log := c.runOp(t, helperapi.ActionDockerContainerCreate, helperapi.DockerContainerCreate{Image: "alpine", Start: true,
		Mounts: []helperapi.DockerMountSpec{{Type: "bind", Source: "/srv/docker/app/data", Target: "/data"}, {Type: "bind", Source: "/srv/docker/app/new", Target: "/new"},
			{Type: "volume", Source: "plain", Target: "/plain"}, {Type: "volume", Source: "inside", Target: "/inside"}, {Type: "volume", Source: "fresh", Target: "/fresh"}}})
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("a plain container on a locked server: %+v\n%s", op.Error, log)
	}
}

// A container that does not start is removed again; a port the firewall
// refuses stops the create before anything is made.
func TestDockerContainerCreateFails(t *testing.T) {
	c := newCtrEnv(t)
	createEngine(c, nil, "driver failed programming external connectivity: Bind for 0.0.0.0:8080 failed: port is already allocated")
	op, log := c.runOp(t, helperapi.ActionDockerContainerCreate, helperapi.DockerContainerCreate{Image: "nginx", Name: "web", Start: true,
		Ports: []helperapi.DockerPortSpec{{DockerPublish: helperapi.DockerPublish{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}, Open: true}}})
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerContainerStartFailed || !strings.Contains(op.Error.Params["message"].(string), "already allocated") {
		t.Fatalf("start failed: %+v", op.Error)
	}
	if !c.e.asked1("DELETE /containers/f00d?force=1&v=1") || !strings.Contains(log, "Removing it again") || len(c.ports.opened) != 0 {
		t.Fatalf("not removed: %v\n%s", c.e.requests(), log)
	}
	if !c.e.asked1("POST /images/create?fromImage=nginx&tag=latest") {
		t.Fatalf("an image without a tag is pulled as latest: %v", c.e.requests())
	}

	c = newCtrEnv(t)
	createEngine(c, nil, "")
	c.ports.checkErr = &helperapi.Error{Code: "firewall.port_reserved", Params: map[string]any{"port": 22}}
	op, _ = c.runOp(t, helperapi.ActionDockerContainerCreate, helperapi.DockerContainerCreate{Image: "nginx", Start: true,
		Ports: []helperapi.DockerPortSpec{{DockerPublish: helperapi.DockerPublish{HostPort: 22, ContainerPort: 22, Protocol: "tcp"}}}})
	if op.Error == nil || op.Error.Code != "firewall.port_reserved" || c.e.asked1("POST") {
		t.Fatalf("a refused port: %+v %v", op.Error, c.e.requests())
	}
}

// A container terminal: the exec is created with a TTY, its connection
// hijacked without reading past the answer's head, and handed over as a
// file whose stream is complete; resize and close reach the engine; a
// shell that ignores the hang-up is killed.
func TestDockerExec(t *testing.T) {
	c := newCtrEnv(t)
	running := true
	c.e.handle("GET /containers/{ref}/json", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Id": "c0ffee", "Name": "/web", "State": map[string]any{"Running": running}})
	})
	execID := strings.Repeat("ab", 32)
	c.e.handle("POST /containers/c0ffee/exec", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Id": execID})
	})
	c.e.handle("POST /exec/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n$ ")
		_ = buf.Flush()
		line, _ := buf.ReadString('\n')
		_, _ = conn.Write([]byte("you typed " + line))
	})
	c.e.handle("POST /exec/{id}/resize", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusCreated) })
	c.e.handle("GET /exec/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Running": true, "Pid": 4242})
	})

	sess, f, err := c.d.execOpen(context.Background(), helperapi.Caller{Username: "admin"},
		helperapi.DockerExecOpenRequest{Container: "web", Shell: "/bin/bash", User: "1000:1000", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if sess.ExecID != execID || sess.Container != "c0ffee" || sess.Name != "web" || sess.Shell != "/bin/bash" || sess.User != "1000:1000" {
		t.Fatalf("session: %+v", sess)
	}
	if _, err := f.Write([]byte("ls\n")); err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(f)
	_ = f.Close()
	if string(out) != "$ you typed ls\n" {
		t.Fatalf("stream: %q", out)
	}
	var create struct {
		AttachStdin, Tty bool
		Cmd, Env         []string
		User             string
		ConsoleSize      []int
	}
	_ = json.Unmarshal([]byte(c.e.body("POST /containers/c0ffee/exec")), &create)
	if !create.AttachStdin || !create.Tty || strings.Join(create.Cmd, " ") != "/bin/bash" || create.User != "1000:1000" ||
		len(create.ConsoleSize) != 2 || create.ConsoleSize[0] != 24 || create.ConsoleSize[1] != 80 || !slices.Contains(create.Env, "TERM=xterm-256color") {
		t.Fatalf("exec create: %s", c.e.body("POST /containers/c0ffee/exec"))
	}
	// The default shell.
	sess, f, err = c.d.execOpen(context.Background(), helperapi.Caller{}, helperapi.DockerExecOpenRequest{Container: "web", Cols: 80, Rows: 24})
	if err != nil || sess.Shell != "/bin/sh" {
		t.Fatalf("default shell: %+v %v", sess, err)
	}
	_ = f.Close()

	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerExecResize, helperapi.DockerExecResizeRequest{ExecID: execID, Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	if !c.e.asked1("POST /exec/" + execID + "/resize?h=40&w=120") {
		t.Fatalf("resize: %v", c.e.requests())
	}
	var signals []unix.Signal
	oldKill, oldGrace := killExecProcess, execGrace
	t.Cleanup(func() { killExecProcess, execGrace = oldKill, oldGrace })
	killExecProcess = func(pid int, sig unix.Signal) error {
		if pid != 4242 {
			t.Errorf("signalled %d", pid)
		}
		signals = append(signals, sig)
		return nil
	}
	execGrace = 50 * time.Millisecond
	if _, err := call[helperapi.Empty](t, c.r, helperapi.ActionDockerExecClose, helperapi.DockerExecCloseRequest{ExecID: execID}); err != nil {
		t.Fatal(err)
	}
	if len(signals) != 2 || signals[0] != unix.SIGHUP || signals[1] != unix.SIGKILL {
		t.Fatalf("signals: %v", signals)
	}

	for _, bad := range []helperapi.DockerExecOpenRequest{{Container: "web", Shell: "bash", Cols: 80, Rows: 24},
		{Container: "web", Shell: "/bin/../bin/sh", Cols: 80, Rows: 24}, {Container: "web", User: "root;id", Cols: 80, Rows: 24},
		{Container: "web", Cols: 5, Rows: 24}} {
		if err := bad.Validate(); codeOf(err) != "validation.invalid" {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if err := (helperapi.DockerExecResizeRequest{ExecID: "abc", Cols: 80, Rows: 24}).Validate(); err == nil {
		t.Error("a bad exec ID passes")
	}
	running = false
	if _, _, err := c.d.execOpen(context.Background(), helperapi.Caller{}, helperapi.DockerExecOpenRequest{Container: "web", Cols: 80, Rows: 24}); codeOf(err) != helperapi.CodeDockerContainerNotRunning {
		t.Fatalf("a stopped container: %v", err)
	}
}

// Images: the list with the containers using each, details with history,
// a pull with the saved login, removal refused while in use unless
// forced, and pruning the dangling or all unused images.
func TestDockerImages(t *testing.T) {
	c := newCtrEnv(t)
	c.e.handle("GET /images/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"Id":"sha256:i1","RepoTags":["nginx:1.30","nginx:latest"],"RepoDigests":["nginx@sha256:d1"],"Created":1700000000,"Size":190000000},
		 {"Id":"sha256:i2","RepoTags":["<none>:<none>"],"RepoDigests":[],"Created":1600000000,"Size":5000},
		 {"Id":"sha256:i3","RepoTags":["alpine:3.23"],"Created":1700000002,"Size":8000000}]`)
	})
	c.e.handle("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"Id":"c1","Names":["/web"],"ImageID":"sha256:i1"},{"Id":"c2","Names":["/web2"],"ImageID":"sha256:i1"}]`)
	})
	list, err := call[helperapi.DockerImages](t, c.r, helperapi.ActionDockerImages, helperapi.Empty{})
	if err != nil || len(list.Images) != 3 {
		t.Fatalf("images: %+v %v", list, err)
	}
	if a, n, none := list.Images[0], list.Images[1], list.Images[2]; a.Tags[0] != "alpine:3.23" || a.Containers != 0 || n.Containers != 2 ||
		len(n.Digests) != 1 || !none.Dangling || len(none.Tags) != 0 || none.Digests == nil {
		t.Fatalf("images: %+v", list.Images)
	}

	c.e.handle("GET /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		ref := r.PathValue("ref")
		switch {
		case strings.HasSuffix(ref, "/history"):
			_, _ = io.WriteString(w, `[{"Id":"sha256:i1","Created":1700000000,"CreatedBy":"CMD [\"nginx\"]","Size":0,"Tags":["nginx:1.30"]},
			 {"Id":"<missing>","Created":1690000000,"CreatedBy":"ADD file:abc in /","Size":75000000}]`)
		case ref == "nginx:1.30/json" || ref == "sha256:i1/json" || ref == "registry.example.com/team/app:v2/json":
			_, _ = io.WriteString(w, `{"Id":"sha256:i1","RepoTags":["nginx:1.30"],"Created":"2026-01-01T00:00:00Z","Size":190000000,"Architecture":"arm64","Variant":"v8",
			 "Os":"linux","Config":{"Cmd":["nginx"],"Env":["PATH=/usr/bin"],"ExposedPorts":{"80/tcp":{}},"Volumes":{"/data":{}},"Labels":null}}`)
		default:
			engineError(w, 404, "No such image: "+ref)
		}
	})
	detail, err := call[helperapi.DockerImageDetail](t, c.r, helperapi.ActionDockerImageInspect, helperapi.DockerImageRef{Image: "nginx:1.30"})
	if err != nil || detail.Architecture != "arm64/v8" || len(detail.History) != 2 || detail.History[1].ID != "" || detail.History[0].Tags[0] != "nginx:1.30" ||
		strings.Join(detail.Containers, ",") != "web,web2" || strings.Join(detail.ExposedPorts, ",") != "80/tcp" || detail.Labels == nil {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	if _, err := call[helperapi.DockerImageDetail](t, c.r, helperapi.ActionDockerImageInspect, helperapi.DockerImageRef{Image: "missing:1"}); codeOf(err) != helperapi.CodeDockerImageNotFound {
		t.Fatalf("missing: %v", err)
	}

	c.e.handle("DELETE /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"Untagged":"nginx:1.30"},{"Deleted":"sha256:i1"}]`)
	})
	if _, err := call[helperapi.DockerImageRemoved](t, c.r, helperapi.ActionDockerImageRemove, helperapi.DockerImageRemoveRequest{Image: "nginx:1.30"}); codeOf(err) != helperapi.CodeDockerImageInUse {
		t.Fatalf("in use: %v", err)
	}
	if c.e.asked1("DELETE") {
		t.Fatal("an image in use was removed")
	}
	gone, err := call[helperapi.DockerImageRemoved](t, c.r, helperapi.ActionDockerImageRemove, helperapi.DockerImageRemoveRequest{Image: "sha256:i1", Force: true})
	if err != nil || len(gone.Untagged) != 1 || len(gone.Deleted) != 1 || !c.e.asked1("DELETE /images/sha256:i1?force=1") {
		t.Fatalf("forced: %+v %v %v", gone, err, c.e.requests())
	}

	// A pull with the login saved for its registry.
	cfg := `{"auths":{"registry.example.com":{"auth":"` + base64.StdEncoding.EncodeToString([]byte("bot:tok")) + `"}}}`
	if err := os.WriteFile(filepath.Join(c.d.StateDir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	pullAnswer := `{"status":"Pulling from team/app","id":"v2"}` + "\n" + `{"status":"Digest: sha256:beef"}` + "\n"
	c.e.handle("POST /images/create", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, pullAnswer) })
	op, log := c.runOp(t, helperapi.ActionDockerImagePull, helperapi.DockerImagePullRequest{Image: "registry.example.com/team/app:v2"})
	if op.State != helperapi.OpSucceeded || !strings.Contains(log, "with the saved login for registry.example.com") {
		t.Fatalf("pull: %+v\n%s", op.Error, log)
	}
	raw, _ := base64.URLEncoding.DecodeString(c.e.header["POST /images/create"].Get("X-Registry-Auth"))
	if !strings.Contains(string(raw), `"username":"bot"`) || !c.e.asked1("POST /images/create?fromImage=registry.example.com%2Fteam%2Fapp&tag=v2") {
		t.Fatalf("pull request: %s %v", raw, c.e.requests())
	}
	var pulled helperapi.DockerImagePulled
	res, _ := c.o.Get(op.ID, 0)
	_ = json.Unmarshal(res.Op.Result, &pulled)
	if pulled.Image != "registry.example.com/team/app:v2" || pulled.ID != "sha256:i1" || pulled.Digest != "sha256:beef" {
		t.Fatalf("pulled: %+v", pulled)
	}
	// A pull the registry refuses fails with its message.
	pullAnswer = `{"status":"Pulling from library/nope"}` + "\n" + `{"errorDetail":{"message":"pull access denied for nope"},"error":"pull access denied for nope"}` + "\n"
	op, _ = c.runOp(t, helperapi.ActionDockerImagePull, helperapi.DockerImagePullRequest{Image: "nope"})
	if op.Error == nil || op.Error.Code != helperapi.CodeDockerPullFailed || op.Error.Params["image"] != "nope:latest" ||
		!strings.Contains(op.Error.Params["message"].(string), "access denied") {
		t.Fatalf("refused pull: %+v", op.Error)
	}

	c.e.handle("POST /images/prune", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ImagesDeleted":[{"Untagged":"alpine:3.23"},{"Deleted":"sha256:i3"},{"Deleted":"sha256:l1"}],"SpaceReclaimed":8000000}`)
	})
	op, log = c.runOp(t, helperapi.ActionDockerImagePrune, helperapi.DockerImagePruneRequest{All: true})
	if op.State != helperapi.OpSucceeded || !strings.Contains(log, "Untagged alpine:3.23\n") || !strings.Contains(log, "Reclaimed 8.0MB") {
		t.Fatalf("prune: %+v\n%s", op.Error, log)
	}
	if !c.e.asked1(`POST /images/prune?filters=%7B%22dangling%22%3A%5B%22false%22%5D%7D`) {
		t.Fatalf("prune all: %v", c.e.requests())
	}
	c.runOp(t, helperapi.ActionDockerImagePrune, helperapi.DockerImagePruneRequest{})
	if !c.e.asked1(`POST /images/prune?filters=%7B%22dangling%22%3A%5B%22true%22%5D%7D`) {
		t.Fatalf("prune dangling: %v", c.e.requests())
	}
	for _, ref := range []string{"nginx", "nginx:1.30", "registry.example.com:5000/a/b:v1", "nginx@sha256:" + strings.Repeat("a", 64)} {
		from, tag := imagePullRef(ref)
		if want := map[string][2]string{"nginx": {"nginx", "latest"}, "nginx:1.30": {"nginx", "1.30"},
			"registry.example.com:5000/a/b:v1": {"registry.example.com:5000/a/b", "v1"}}[ref]; want[0] != "" && (from != want[0] || tag != want[1]) {
			t.Errorf("%s: %s %s", ref, from, tag)
		}
		if strings.Contains(ref, "@") && (from != ref || tag != "") {
			t.Errorf("%s: %s %s", ref, from, tag)
		}
	}
}
