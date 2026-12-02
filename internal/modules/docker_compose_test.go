// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Compose projects: everyone with docker.read sees them, .env only those
// who may change them; operators start and stop them; administrators
// make, edit, deploy and restore them after a re-authentication (which
// API tokens cannot give), and take them down and delete them. Every
// change is audited by name, never with the files' contents.
func TestDockerComposeAPI(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	jobs := []string{helperapi.ActionDockerComposeDeploy, helperapi.ActionDockerComposePull, helperapi.ActionDockerComposeControl,
		helperapi.ActionDockerComposeDown, helperapi.ActionDockerComposeDelete}
	e.opsSucceed(jobs...)
	e.helper.respond(helperapi.ActionDockerComposeList, helperapi.DockerComposeProjects{Projects: []helperapi.DockerComposeProject{
		{Name: "shop", Panel: true, Dir: "/srv/docker/shop", State: helperapi.ComposeStateRunning, Running: 1, Total: 1}}})
	files := helperapi.DockerComposeFiles{Project: helperapi.DockerComposeProject{Name: "shop", Panel: true}, Compose: "services: {}\n",
		Env: "DB_PASSWORD=hunter2-secret\n", EnvSize: 27, Hash: strings.Repeat("a", 64)}
	e.helper.respond(helperapi.ActionDockerComposeGet, files)
	saved := helperapi.DockerComposeSaveResult{Hash: strings.Repeat("b", 64), Changed: true, Services: []string{"web"}}
	for _, a := range []string{helperapi.ActionDockerComposeCreate, helperapi.ActionDockerComposeSave, helperapi.ActionDockerComposeRestore} {
		e.helper.respond(a, saved)
	}
	e.helper.respond(helperapi.ActionDockerComposeVersion, helperapi.DockerComposeVersionFiles{Compose: "services: {}\n", Env: "OLD=secret-old\n"})
	e.helper.respond(helperapi.ActionDockerComposeLogs, helperapi.DockerComposeLogs{Lines: []helperapi.DockerComposeLogLine{{Service: "web", Text: "up"}}})

	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	op, aud := e.client(), e.client()
	op.expect(op.login("oper", pw), 200, "")
	aud.expect(aud.login("aud", pw), 200, "")
	op.elevate("")

	create := map[string]any{"name": "shop", "compose": "services:\n  web:\n    image: nginx\n", "env": "DB_PASSWORD=hunter2-secret\n"}
	save := map[string]any{"compose": "services: {}\n", "env": "DB_PASSWORD=hunter2-secret\n", "base": strings.Repeat("a", 64)}
	for _, c := range []*client{op, aud} {
		if r := c.expect(c.do("GET", "/api/v1/docker/compose", nil), 200, ""); len(r.body["projects"].([]any)) != 1 {
			t.Fatalf("list: %v", r.body)
		}
		g := c.expect(c.do("GET", "/api/v1/docker/compose/shop", nil), 200, "")
		if q := sentAs[helperapi.DockerComposeGetRequest](t, e, helperapi.ActionDockerComposeGet); q.WithEnv {
			t.Fatal(".env asked for without docker.manage")
		}
		_ = g
		c.expect(c.do("GET", "/api/v1/docker/compose/shop/versions/123", nil), 200, "")
		if q := sentAs[helperapi.DockerComposeVersionRequest](t, e, helperapi.ActionDockerComposeVersion); q.WithEnv || q.Version != "123" {
			t.Fatalf("version without docker.manage: %+v", q)
		}
		c.expect(c.do("GET", "/api/v1/docker/compose/shop/logs?tail=50&service=web", nil), 200, "")
		c.expect(c.do("POST", "/api/v1/docker/compose", create), 403, "auth.forbidden")
		c.expect(c.do("PUT", "/api/v1/docker/compose/shop", save), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/compose/shop/deploy", map[string]any{}), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/compose/shop/pull", nil), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/compose/shop/down", map[string]any{}), 403, "auth.forbidden")
		c.expect(c.do("DELETE", "/api/v1/docker/compose/shop", nil), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/compose/shop/versions/123/restore", map[string]any{"base": strings.Repeat("a", 64)}), 403, "auth.forbidden")
	}
	if q := sentAs[helperapi.DockerComposeLogsRequest](t, e, helperapi.ActionDockerComposeLogs); q.Tail != 50 || q.Service != "web" || q.Name != "shop" {
		t.Fatalf("logs: %+v", q)
	}
	// Operators start, stop and restart; auditors do not.
	aud.expect(aud.do("POST", "/api/v1/docker/compose/shop/control", map[string]any{"action": "stop"}), 403, "auth.forbidden")
	op.runJob(op.expect(op.do("POST", "/api/v1/docker/compose/shop/control", map[string]any{"action": "stop"}), 202, ""))
	if q := sentAs[helperapi.DockerComposeControlRequest](t, e, helperapi.ActionDockerComposeControl); q.Name != "shop" || q.Action != "stop" {
		t.Fatalf("control: %+v", q)
	}
	op.expect(op.do("POST", "/api/v1/docker/compose/shop/control", map[string]any{"action": "kill"}), 400, "validation.invalid")
	if got := dockerAudit(t, e, "docker.compose.control"); len(got) != 1 || !strings.Contains(got[0], `"action":"stop"`) || !strings.Contains(got[0], `"name":"shop"`) {
		t.Fatalf("control audit: %v", got)
	}

	// Administrators: .env is theirs to see.
	g := admin.expect(admin.do("GET", "/api/v1/docker/compose/shop", nil), 200, "")
	if q := sentAs[helperapi.DockerComposeGetRequest](t, e, helperapi.ActionDockerComposeGet); !q.WithEnv || g.body["env"] != "DB_PASSWORD=hunter2-secret\n" {
		t.Fatalf("admin get: %+v %v", q, g.body)
	}
	admin.expect(admin.do("GET", "/api/v1/docker/compose/Bad_Name", nil), 400, "validation.invalid")

	// Making, saving, deploying, pulling and restoring need a recent
	// re-authentication.
	fresh := e.client()
	fresh.expect(fresh.login("admin", pw), 200, "")
	fresh.expect(fresh.do("POST", "/api/v1/docker/compose", create), 403, "auth.step_up_required")
	fresh.expect(fresh.do("PUT", "/api/v1/docker/compose/shop", save), 403, "auth.step_up_required")
	fresh.expect(fresh.do("POST", "/api/v1/docker/compose/shop/deploy", map[string]any{}), 403, "auth.step_up_required")
	fresh.expect(fresh.do("POST", "/api/v1/docker/compose/shop/pull", nil), 403, "auth.step_up_required")
	fresh.expect(fresh.do("POST", "/api/v1/docker/compose/shop/versions/123/restore", map[string]any{"base": strings.Repeat("a", 64)}), 403, "auth.step_up_required")

	// Bad requests stop here.
	admin.expect(admin.do("POST", "/api/v1/docker/compose", map[string]any{"name": "Shop", "compose": "x: 1"}), 400, "validation.invalid")
	admin.expect(admin.do("POST", "/api/v1/docker/compose", map[string]any{"name": "shop", "compose": ""}), 400, "validation.invalid")
	admin.expect(admin.do("PUT", "/api/v1/docker/compose/shop", map[string]any{"compose": "x: 1", "base": "nope"}), 400, "validation.invalid")
	if e.helper.called(helperapi.ActionDockerComposeCreate) || e.helper.called(helperapi.ActionDockerComposeSave) {
		t.Fatal("a bad request reached the helper")
	}

	r := admin.expect(admin.do("POST", "/api/v1/docker/compose", create), 201, "")
	if r.body["hash"] != strings.Repeat("b", 64) {
		t.Fatalf("create: %v", r.body)
	}
	if q := sentAs[helperapi.DockerComposeCreateRequest](t, e, helperapi.ActionDockerComposeCreate); q.Name != "shop" || q.Env != "DB_PASSWORD=hunter2-secret\n" {
		t.Fatalf("create sent: %+v", q)
	}
	admin.expect(admin.do("PUT", "/api/v1/docker/compose/shop", save), 200, "")
	if q := sentAs[helperapi.DockerComposeSaveRequest](t, e, helperapi.ActionDockerComposeSave); q.Name != "shop" || q.Base != strings.Repeat("a", 64) {
		t.Fatalf("save sent: %+v", q)
	}
	e.helper.fail(helperapi.ActionDockerComposeSave, &helperapi.Error{Code: helperapi.CodeDockerComposeLocked,
		Params: map[string]any{"service": "web", "what": "privileged"}})
	admin.expect(admin.do("PUT", "/api/v1/docker/compose/shop", save), 400, helperapi.CodeDockerComposeLocked)
	e.helper.fail(helperapi.ActionDockerComposeSave, &helperapi.Error{Code: helperapi.CodeDockerComposeUnknown, Params: map[string]any{"name": "shop"}})
	admin.expect(admin.do("PUT", "/api/v1/docker/compose/shop", save), 404, helperapi.CodeDockerComposeUnknown)
	admin.expect(admin.do("POST", "/api/v1/docker/compose/shop/versions/123/restore", map[string]any{"base": strings.Repeat("a", 64)}), 200, "")
	if q := sentAs[helperapi.DockerComposeRestoreRequest](t, e, helperapi.ActionDockerComposeRestore); q.Version != "123" {
		t.Fatalf("restore: %+v", q)
	}
	v := admin.expect(admin.do("GET", "/api/v1/docker/compose/shop/versions/123", nil), 200, "")
	if q := sentAs[helperapi.DockerComposeVersionRequest](t, e, helperapi.ActionDockerComposeVersion); !q.WithEnv || v.body["env"] != "OLD=secret-old\n" {
		t.Fatalf("version for an administrator: %+v", q)
	}

	admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/compose/shop/deploy", map[string]any{"pull": true, "openPorts": true}), 202, ""))
	if q := sentAs[helperapi.DockerComposeDeployRequest](t, e, helperapi.ActionDockerComposeDeploy); !q.Pull || q.Recreate || !q.OpenPorts || q.Name != "shop" {
		t.Fatalf("deploy: %+v", q)
	}
	admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/compose/shop/pull", nil), 202, ""))
	admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/compose/shop/down", map[string]any{"volumes": true}), 202, ""))
	if q := sentAs[helperapi.DockerComposeDownRequest](t, e, helperapi.ActionDockerComposeDown); !q.Volumes {
		t.Fatalf("down: %+v", q)
	}
	admin.runJob(admin.expect(admin.do("DELETE", "/api/v1/docker/compose/shop?volumes=true&keepFiles=true", nil), 202, ""))
	if q := sentAs[helperapi.DockerComposeDeleteRequest](t, e, helperapi.ActionDockerComposeDelete); !q.Volumes || !q.KeepFiles || q.Name != "shop" {
		t.Fatalf("delete: %+v", q)
	}

	// The audit log: every change by name and what was asked, never a
	// file's content.
	for action, want := range map[string]string{
		"docker.compose.create":  `"name":"shop"`,
		"docker.compose.save":    `"name":"shop"`,
		"docker.compose.restore": `"version":"123"`,
		"docker.compose.deploy":  `"openPorts":true`,
		"docker.compose.pull":    `"name":"shop"`,
		"docker.compose.down":    `"volumes":true`,
		"docker.compose.delete":  `"keepFiles":true`,
	} {
		got := dockerAudit(t, e, action)
		if len(got) == 0 || !strings.Contains(got[0], want) {
			t.Errorf("%s audit: %v", action, got)
		}
	}
	if got := dockerAudit(t, e, "docker.compose.save"); len(got) != 3 || !strings.HasPrefix(got[1], helperapi.CodeDockerComposeLocked+" ") {
		t.Errorf("failed saves audited: %v", got)
	}
	var leaks int
	_ = e.db.QueryRow(`SELECT count(*) FROM audit_log WHERE params LIKE '%hunter2%' OR params LIKE '%image: nginx%' OR params LIKE '%secret-old%'`).Scan(&leaks)
	if leaks != 0 {
		t.Fatal("a file's content reached the audit log")
	}

	// API tokens: the projects and their control, never a step-up route.
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"docker.read", "docker.operate", "docker.manage"},
		"expiresInDays": 30}), 201, "")
	token := created.body["token"].(string)
	if r := e.bearer(token, "GET", "/api/v1/docker/compose", nil); r.status != 200 {
		t.Fatalf("token list: %d %v", r.status, r.body)
	}
	if r := e.bearer(token, "POST", "/api/v1/docker/compose/shop/control", map[string]any{"action": "restart"}); r.status != 202 {
		t.Fatalf("token control: %d %v", r.status, r.body)
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/docker/compose", create}, {"PUT", "/api/v1/docker/compose/shop", save},
		{"POST", "/api/v1/docker/compose/shop/deploy", map[string]any{}}, {"POST", "/api/v1/docker/compose/shop/pull", nil},
		{"POST", "/api/v1/docker/compose/shop/versions/123/restore", map[string]any{"base": strings.Repeat("a", 64)}},
	} {
		if r := e.bearer(token, c.method, c.path, c.body); r.status != 403 {
			t.Fatalf("token on %s %s: %d %s", c.method, c.path, r.status, r.code())
		}
	}
}
