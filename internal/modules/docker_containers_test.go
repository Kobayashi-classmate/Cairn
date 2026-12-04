// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// dockerRoles signs in an operator and an auditor next to the
// administrator, each re-authenticated.
func dockerRoles(t *testing.T, e *env, admin *client) (op, aud *client) {
	t.Helper()
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	op, aud = e.client(), e.client()
	op.expect(op.login("oper", pw), 200, "")
	aud.expect(aud.login("aud", pw), 200, "")
	op.elevate("")
	aud.elevate("")
	return op, aud
}

// Containers: auditors and operators see them, but the values of their
// environment variables; operators start and stop them; only
// administrators create (after a re-authentication, which API tokens
// cannot give), rename and remove them. Every change is audited, never
// with an environment variable's value, and bad requests stop here.
func TestDockerContainersAPI(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	op, aud := dockerRoles(t, e, admin)
	e.opsSucceed(helperapi.ActionDockerContainerCreate)
	e.helper.respond(helperapi.ActionDockerContainers, helperapi.DockerContainers{Containers: []helperapi.DockerContainer{{ID: "c0ffee", Name: "web",
		State: "running", Project: "shop"}}})
	e.helper.respond(helperapi.ActionDockerContainerInspect, helperapi.DockerContainerDetail{ID: "c0ffee", Name: "web",
		Env: []string{"PATH=/usr/bin", "DB_PASSWORD=hunter2-secret"}})
	e.helper.respond(helperapi.ActionDockerContainerLogs, helperapi.DockerLogs{Lines: []helperapi.DockerLogLine{{Time: "2026-12-01T10:00:00.000000001Z",
		Stream: "stdout", Text: "ready"}}})
	e.helper.respond(helperapi.ActionDockerContainerStats, helperapi.DockerContainerStats{Running: true, CPUPercent: 12.5})
	e.helper.respond(helperapi.ActionDockerContainerTop, helperapi.DockerContainerTop{Titles: []string{"PID"}, Processes: [][]string{{"1"}}})

	for _, c := range []*client{admin, op, aud} {
		if l := c.expect(c.do("GET", "/api/v1/docker/containers", nil), 200, "").body["containers"].([]any); len(l) != 1 {
			t.Fatalf("list: %v", l)
		}
		c.expect(c.do("GET", "/api/v1/docker/containers/web/logs?tail=50", nil), 200, "")
		c.expect(c.do("GET", "/api/v1/docker/containers/web/stats", nil), 200, "")
		c.expect(c.do("GET", "/api/v1/docker/containers/web/processes", nil), 200, "")
	}
	if q := sentAs[helperapi.DockerLogsRequest](t, e, helperapi.ActionDockerContainerLogs); q.Container != "web" || q.Tail != 50 {
		t.Fatalf("logs: %+v", q)
	}
	// The values of environment variables are for those who may change
	// the container.
	d := aud.expect(aud.do("GET", "/api/v1/docker/containers/web", nil), 200, "")
	if env := strings.Join(toStrings(d.body["env"]), " "); env != "PATH DB_PASSWORD" || d.body["envHidden"] != true {
		t.Fatalf("auditor's environment: %v", d.body)
	}
	if env := strings.Join(toStrings(op.expect(op.do("GET", "/api/v1/docker/containers/web", nil), 200, "").body["env"]), " "); strings.Contains(env, "hunter2") {
		t.Fatalf("operator's environment: %s", env)
	}
	d = admin.expect(admin.do("GET", "/api/v1/docker/containers/web", nil), 200, "")
	if env := strings.Join(toStrings(d.body["env"]), " "); !strings.Contains(env, "DB_PASSWORD=hunter2-secret") || d.body["envHidden"] != nil {
		t.Fatalf("administrator's environment: %v", d.body)
	}

	// Starting and stopping: operators, not auditors.
	aud.expect(aud.do("POST", "/api/v1/docker/containers/web/action", map[string]any{"action": "stop"}), 403, "auth.forbidden")
	op.expect(op.do("POST", "/api/v1/docker/containers/web/action", map[string]any{"action": "stop", "timeout": 30}), 200, "")
	if q := sentAs[helperapi.DockerContainerActionRequest](t, e, helperapi.ActionDockerContainerAction); q.Action != "stop" || q.Container != "web" ||
		q.Timeout == nil || *q.Timeout != 30 {
		t.Fatalf("action: %+v", q)
	}
	if got := dockerAudit(t, e, "docker.container.stop"); len(got) != 1 || !strings.HasPrefix(got[0], "ok ") || !strings.Contains(got[0], `"timeout":30`) {
		t.Fatalf("stop audit: %v", got)
	}
	e.helper.fail(helperapi.ActionDockerContainerAction, &helperapi.Error{Code: helperapi.CodeDockerContainerNotFound, Params: map[string]any{"container": "gone"}})
	op.expect(op.do("POST", "/api/v1/docker/containers/gone/action", map[string]any{"action": "start"}), 404, helperapi.CodeDockerContainerNotFound)
	if got := dockerAudit(t, e, "docker.container.start"); len(got) != 1 || !strings.HasPrefix(got[0], helperapi.CodeDockerContainerNotFound) {
		t.Fatalf("failed start audit: %v", got)
	}
	e.helper.fail(helperapi.ActionDockerContainerAction, nil)

	// Changes are the administrators'.
	spec := map[string]any{"image": "nginx:1.30", "name": "web2", "env": []string{"TZ=UTC", "DB_PASSWORD=hunter2-secret"},
		"ports":  []map[string]any{{"hostIp": "127.0.0.1", "hostPort": 8080, "containerPort": 80, "protocol": "tcp"}, {"hostPort": 8443, "containerPort": 443, "protocol": "tcp", "open": true}},
		"mounts": []map[string]any{{"type": "volume", "source": "data", "target": "/data"}}, "restart": "unless-stopped", "memory": 256 << 20, "cpus": 0.5,
		"labels": map[string]string{"team": "web"}, "start": true,
		"command": []string{"redis-server", "--requirepass", "hunter2-cmd", "--port", "6379", "--db-password=hunter2-flag", "API_TOKEN=hunter2-env"}}
	for _, c := range []*client{op, aud} {
		c.expect(c.do("POST", "/api/v1/docker/containers", spec), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/containers/web/rename", map[string]any{"name": "front"}), 403, "auth.forbidden")
		c.expect(c.do("DELETE", "/api/v1/docker/containers/web?force=1", nil), 403, "auth.forbidden")
	}
	fresh := e.client()
	fresh.expect(fresh.login("admin", pw), 200, "")
	fresh.expect(fresh.do("POST", "/api/v1/docker/containers", spec), 403, "auth.step_up_required")
	bad := map[string]any{"image": "nginx", "ports": []map[string]any{{"hostIp": "127.0.0.1", "hostPort": 8080, "containerPort": 80, "protocol": "tcp", "open": true}}}
	admin.expect(admin.do("POST", "/api/v1/docker/containers", bad), 400, "validation.invalid")
	admin.expect(admin.do("POST", "/api/v1/docker/containers", map[string]any{"image": "nginx", "env": []string{"BROKEN"}}), 400, "validation.invalid")
	if e.helper.called(helperapi.ActionDockerContainerCreate) {
		t.Fatal("a bad container reached the helper")
	}
	job := admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/containers", spec), 202, ""))
	if job["kind"] != "docker.container.create" {
		t.Fatalf("job: %v", job)
	}
	q := sentAs[helperapi.DockerContainerCreate](t, e, helperapi.ActionDockerContainerCreate)
	if q.Image != "nginx:1.30" || len(q.Env) != 2 || q.Env[1] != "DB_PASSWORD=hunter2-secret" || len(q.Ports) != 2 || !q.Ports[1].Open ||
		q.Ports[1].HostIP != "" || q.Memory != 256<<20 || q.CPUs != 0.5 || !q.Start {
		t.Fatalf("create sent: %+v", q)
	}
	got := dockerAudit(t, e, "docker.container.create")
	if len(got) != 1 || !strings.Contains(got[0], `"env":["TZ","DB_PASSWORD"]`) || !strings.Contains(got[0], `"open":["8443:443/tcp"]`) ||
		!strings.Contains(got[0], `"127.0.0.1:8080:80/tcp"`) || !strings.Contains(got[0], `"labels":["team"]`) ||
		!strings.Contains(got[0], `"command":["redis-server","--requirepass","[redacted]","--port","6379","--db-password=[redacted]","API_TOKEN=[redacted]"]`) {
		t.Fatalf("create audit: %v", got)
	}
	var leaks int
	_ = e.db.QueryRow(`SELECT (SELECT count(*) FROM audit_log WHERE params LIKE '%hunter2%') + (SELECT count(*) FROM jobs WHERE params LIKE '%hunter2%')`).Scan(&leaks)
	if leaks != 0 {
		t.Fatal("an environment variable's value or a secret of the command reached the audit log or the jobs")
	}

	admin.expect(admin.do("POST", "/api/v1/docker/containers/web/rename", map[string]any{"name": "bad name"}), 400, "validation.invalid")
	admin.expect(admin.do("POST", "/api/v1/docker/containers/web/rename", map[string]any{"name": "front"}), 200, "")
	if q := sentAs[helperapi.DockerContainerRenameRequest](t, e, helperapi.ActionDockerContainerRename); q.Container != "web" || q.Name != "front" {
		t.Fatalf("rename: %+v", q)
	}
	admin.expect(admin.do("DELETE", "/api/v1/docker/containers/front?force=1&volumes=1", nil), 200, "")
	if q := sentAs[helperapi.DockerContainerRemoveRequest](t, e, helperapi.ActionDockerContainerRemove); q.Container != "front" || !q.Force || !q.Volumes {
		t.Fatalf("remove: %+v", q)
	}
	if got := dockerAudit(t, e, "docker.container.remove"); len(got) != 1 || !strings.Contains(got[0], `"force":true`) || !strings.Contains(got[0], `"volumes":true`) {
		t.Fatalf("remove audit: %v", got)
	}
	if got := dockerAudit(t, e, "docker.container.rename"); len(got) != 1 || !strings.Contains(got[0], `"name":"front"`) {
		t.Fatalf("rename audit: %v", got)
	}

	// Checked here before the helper sees them.
	before := len(e.helper.callsOf())
	admin.expect(admin.do("GET", "/api/v1/docker/containers/..%2Fetc", nil), 400, "validation.invalid")
	admin.expect(admin.do("GET", "/api/v1/docker/containers/web/logs?tail=lots", nil), 400, "validation.invalid")
	admin.expect(admin.do("GET", "/api/v1/docker/containers/web/logs?tail=9999", nil), 400, "validation.invalid")
	admin.expect(admin.do("GET", "/api/v1/docker/containers/web/logs?since=yesterday", nil), 400, "validation.invalid")
	op.expect(op.do("POST", "/api/v1/docker/containers/web/action", map[string]any{"action": "exec"}), 400, "validation.invalid")
	op.expect(op.do("POST", "/api/v1/docker/containers/web/action", map[string]any{"action": "start", "timeout": 5}), 400, "validation.invalid")
	if after := len(e.helper.callsOf()); after != before {
		t.Fatalf("bad requests reached the helper: %v", e.helper.callsOf()[before:])
	}
	e.helper.fail(helperapi.ActionDockerContainerInspect, &helperapi.Error{Code: helperapi.CodeDockerContainerNotFound, Params: map[string]any{"container": "gone"}})
	admin.expect(admin.do("GET", "/api/v1/docker/containers/gone", nil), 404, helperapi.CodeDockerContainerNotFound)

	// An API token sees and starts containers, never creates one.
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"docker.read", "docker.operate", "docker.manage"},
		"expiresInDays": 30}), 201, "")
	token := created.body["token"].(string)
	if r := e.bearer(token, "GET", "/api/v1/docker/containers", nil); r.status != 200 {
		t.Fatalf("token list: %d", r.status)
	}
	if r := e.bearer(token, "POST", "/api/v1/docker/containers/web/action", map[string]any{"action": "restart"}); r.status != 200 {
		t.Fatalf("token restart: %d %v", r.status, r.body)
	}
	if r := e.bearer(token, "POST", "/api/v1/docker/containers", spec); r.status != 403 {
		t.Fatalf("token create: %d %s", r.status, r.code())
	}
}

// Images: everyone with docker.read sees them; pulling, removing and
// pruning are the administrators', audited. A reference with slashes
// travels URL-encoded in the path.
func TestDockerImagesAPI(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	op, aud := dockerRoles(t, e, admin)
	e.opsSucceed(helperapi.ActionDockerImagePull, helperapi.ActionDockerImagePrune)
	e.helper.respond(helperapi.ActionDockerImages, helperapi.DockerImages{Images: []helperapi.DockerImage{{ID: "sha256:i1", Tags: []string{"nginx:1.30"}}}})
	e.helper.respond(helperapi.ActionDockerImageInspect, helperapi.DockerImageDetail{ID: "sha256:i1", Env: []string{"TOKEN=abc"}})
	e.helper.respond(helperapi.ActionDockerImageRemove, helperapi.DockerImageRemoved{Untagged: []string{"nginx:1.30"}})
	for _, c := range []*client{op, aud} {
		c.expect(c.do("GET", "/api/v1/docker/images", nil), 200, "")
		d := c.expect(c.do("GET", "/api/v1/docker/images/registry.example.com%2Fteam%2Fapp%3Av2", nil), 200, "")
		if strings.Join(toStrings(d.body["env"]), " ") != "TOKEN" {
			t.Fatalf("image environment: %v", d.body)
		}
		c.expect(c.do("POST", "/api/v1/docker/images/pull", map[string]any{"image": "nginx:1.30"}), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/images/prune", map[string]any{"all": true}), 403, "auth.forbidden")
		c.expect(c.do("DELETE", "/api/v1/docker/images/nginx%3A1.30", nil), 403, "auth.forbidden")
	}
	if q := sentAs[helperapi.DockerImageRef](t, e, helperapi.ActionDockerImageInspect); q.Image != "registry.example.com/team/app:v2" {
		t.Fatalf("inspect: %+v", q)
	}
	admin.expect(admin.do("POST", "/api/v1/docker/images/pull", map[string]any{"image": "Not An Image"}), 400, "validation.invalid")
	admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/images/pull", map[string]any{"image": "ghcr.io/team/app:v2"}), 202, ""))
	if q := sentAs[helperapi.DockerImagePullRequest](t, e, helperapi.ActionDockerImagePull); q.Image != "ghcr.io/team/app:v2" {
		t.Fatalf("pull: %+v", q)
	}
	admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/images/prune", map[string]any{"all": true}), 202, ""))
	if q := sentAs[helperapi.DockerImagePruneRequest](t, e, helperapi.ActionDockerImagePrune); !q.All {
		t.Fatalf("prune: %+v", q)
	}
	r := admin.expect(admin.do("DELETE", "/api/v1/docker/images/sha256:i1?force=1", nil), 200, "")
	if q := sentAs[helperapi.DockerImageRemoveRequest](t, e, helperapi.ActionDockerImageRemove); q.Image != "sha256:i1" || !q.Force {
		t.Fatalf("remove: %+v", q)
	}
	if u := toStrings(r.body["untagged"]); len(u) != 1 || r.body["deleted"] == nil {
		t.Fatalf("removed: %v", r.body)
	}
	e.helper.fail(helperapi.ActionDockerImageRemove, &helperapi.Error{Code: helperapi.CodeDockerImageInUse, Params: map[string]any{"image": "nginx:1.30", "containers": "web"}})
	admin.expect(admin.do("DELETE", "/api/v1/docker/images/nginx%3A1.30", nil), 409, helperapi.CodeDockerImageInUse)
	if got := dockerAudit(t, e, "docker.image.remove"); len(got) != 2 || !strings.HasPrefix(got[1], helperapi.CodeDockerImageInUse) {
		t.Fatalf("remove audit: %v", got)
	}
	for _, kind := range []string{"docker.image.pull", "docker.image.prune"} {
		if got := dockerAudit(t, e, kind); len(got) != 1 || !strings.HasPrefix(got[0], "ok ") {
			t.Fatalf("%s audit: %v", kind, got)
		}
	}
}

// A container terminal: administrators only, after a re-authentication;
// the helper's connection joined to the browser like a login shell's,
// resized and ended through the helper; audited; gone with the account's
// access.
func TestDockerContainerTerminal(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	op, _ := dockerRoles(t, e, admin)
	execID := strings.Repeat("ab", 32)
	e.helper.respond(helperapi.ActionDockerExecOpen, helperapi.DockerExecSession{ExecID: execID, Container: "c0ffee", Name: "web", Shell: "/bin/bash", User: "www-data"})
	var shells []*os.File
	defer func() {
		for _, f := range shells {
			_ = f.Close()
		}
	}()
	e.helper.giveFile(helperapi.ActionDockerExecOpen, func() (*os.File, error) {
		fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if err != nil {
			return nil, err
		}
		_ = syscall.SetNonblock(fds[0], true)
		shells = append(shells, os.NewFile(uintptr(fds[1]), "engine"))
		return os.NewFile(uintptr(fds[0]), "exec"), nil
	})
	open := map[string]any{"shell": "/bin/bash", "user": "www-data", "cols": 80, "rows": 24}
	op.expect(op.do("POST", "/api/v1/docker/containers/web/terminals", open), 403, "auth.forbidden")
	fresh := e.client()
	fresh.expect(fresh.login("admin", pw), 200, "")
	fresh.expect(fresh.do("POST", "/api/v1/docker/containers/web/terminals", open), 403, "auth.step_up_required")
	admin.expect(admin.do("POST", "/api/v1/docker/containers/web/terminals", map[string]any{"shell": "bash", "cols": 80, "rows": 24}), 400, "validation.invalid")
	sess := admin.expect(admin.do("POST", "/api/v1/docker/containers/web/terminals", open), 201, "")
	id := sess.body["id"].(string)
	if sess.body["name"] != "web" || sess.body["shell"] != "/bin/bash" || sess.body["user"] != "www-data" {
		t.Fatalf("session: %v", sess.body)
	}
	if q := sentAs[helperapi.DockerExecOpenRequest](t, e, helperapi.ActionDockerExecOpen); q.Container != "web" || q.Shell != "/bin/bash" || q.User != "www-data" {
		t.Fatalf("exec open: %+v", q)
	}
	if got := dockerAudit(t, e, "docker.container.exec"); len(got) != 1 || !strings.Contains(got[0], `"session":"`+id+`"`) || !strings.Contains(got[0], `"user":"www-data"`) {
		t.Fatalf("exec audit: %v", got)
	}
	if l := admin.expect(admin.do("GET", "/api/v1/docker/terminals", nil), 200, "").body["sessions"].([]any); len(l) != 1 {
		t.Fatalf("sessions: %v", l)
	}
	// Someone else's is not found; an operator has none to list.
	op.expect(op.do("GET", "/api/v1/docker/terminals", nil), 403, "auth.forbidden")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	url := strings.Replace(e.srv.URL, "https://", "wss://", 1) + admin.ticket("/api/v1/docker/terminals/"+id+"/ws")
	c, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: admin.hc})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	engine := shells[0]
	if err := c.Write(ctx, websocket.MessageBinary, []byte("id\n")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if n, err := engine.Read(buf); err != nil || string(buf[:n]) != "id\n" {
		t.Fatalf("input reached the container as %q, %v", buf[:n], err)
	}
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":132,"rows":43}`))
	if _, err := engine.WriteString("uid=33(www-data)\r\n"); err != nil {
		t.Fatal(err)
	}
	if typ, data, err := c.Read(ctx); err != nil || typ != websocket.MessageBinary || string(data) != "uid=33(www-data)\r\n" {
		t.Fatalf("output %v %q %v", typ, data, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.helper.sent(helperapi.ActionDockerExecResize) == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if q := sentAs[helperapi.DockerExecResizeRequest](t, e, helperapi.ActionDockerExecResize); q.ExecID != execID || q.Cols != 132 || q.Rows != 43 {
		t.Fatalf("resize: %+v", q)
	}
	// What runs in it ends: the browser is told.
	_ = engine.Close()
	if typ, data, err := c.Read(ctx); err != nil || typ != websocket.MessageText || !strings.Contains(string(data), "exit") {
		t.Fatalf("end %v %q %v", typ, data, err)
	}
	for e.helper.sent(helperapi.ActionDockerExecClose) == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if q := sentAs[helperapi.DockerExecCloseRequest](t, e, helperapi.ActionDockerExecClose); q.ExecID != execID {
		t.Fatalf("close: %+v", q)
	}

	// Closing one; a role change ends the rest.
	id = admin.expect(admin.do("POST", "/api/v1/docker/containers/web/terminals", open), 201, "").body["id"].(string)
	admin.expect(admin.do("DELETE", "/api/v1/docker/terminals/"+id, nil), 204, "")
	admin.expect(admin.do("DELETE", "/api/v1/docker/terminals/"+id, nil), 404, "docker.terminal_not_found")
	admin.expect(admin.do("POST", "/api/v1/docker/containers/web/terminals", open), 201, "")
	e.docker.RevokeUser(1)
	if l := admin.expect(admin.do("GET", "/api/v1/docker/terminals", nil), 200, "").body["sessions"].([]any); len(l) != 0 {
		t.Fatalf("sessions after the account changed: %v", l)
	}
	// A failed open is audited too.
	e.helper.fail(helperapi.ActionDockerExecOpen, &helperapi.Error{Code: helperapi.CodeDockerContainerNotRunning, Params: map[string]any{"container": "web"}})
	admin.expect(admin.do("POST", "/api/v1/docker/containers/web/terminals", open), 409, helperapi.CodeDockerContainerNotRunning)
	if got := dockerAudit(t, e, "docker.container.exec"); len(got) != 4 || !strings.HasPrefix(got[3], helperapi.CodeDockerContainerNotRunning) {
		t.Fatalf("exec audit: %v", got)
	}
}

// The overview counts the containers while the engine answers.
func TestDockerOverviewCount(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionDockerStatus, helperapi.DockerStatus{Installed: true, Reachable: true, Supported: true,
		Containers: helperapi.DockerContainerCounts{Total: 5, Running: 3}})
	counts := func() []any {
		ov := admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, "")
		l, _ := ov.body["counts"].([]any)
		return l
	}
	l := counts()
	if len(l) != 1 {
		t.Fatalf("counts: %v", l)
	}
	if c := l[0].(map[string]any); c["code"] != "docker.containers" || c["route"] != "docker" ||
		fmt.Sprint(c["params"].(map[string]any)["running"], c["params"].(map[string]any)["count"]) != "3 5" {
		t.Fatalf("count: %v", c)
	}
	e.helper.respond(helperapi.ActionDockerStatus, helperapi.DockerStatus{Installed: true, Service: helperapi.DockerServiceStopped})
	if l := counts(); len(l) != 0 {
		t.Fatalf("counts of a stopped engine: %v", l)
	}
}
