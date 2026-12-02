// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// dockerAudit returns the result and parameters of each entry of an audit
// action, oldest first.
func dockerAudit(t *testing.T, e *env, action string) []string {
	t.Helper()
	rows, err := e.db.Query(`SELECT result, params FROM audit_log WHERE action = ? ORDER BY id`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var result, params string
		if err := rows.Scan(&result, &params); err != nil {
			t.Fatal(err)
		}
		out = append(out, result+" "+params)
	}
	return out
}

// The engine page: operators and auditors see the engine; only
// administrators change it, the settings and registry logins after a
// re-authentication (which API tokens cannot give); every change is
// audited, never with a password.
func TestDockerEngineAPI(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.opsSucceed(helperapi.ActionDockerSettings, helperapi.ActionDockerService)
	e.helper.respond(helperapi.ActionDockerStatus, helperapi.DockerStatus{Installed: true, Software: "docker", Line: "29", Origin: "system",
		Service: helperapi.DockerServiceRunning, Reachable: true, Version: "29.1.3", APIVersion: "1.52", MinAPIVersion: "1.44", Supported: true})
	e.helper.respond(helperapi.ActionDockerRegistries, helperapi.DockerRegistries{Registries: []helperapi.DockerRegistry{{Server: "docker.io", Username: "me"}}})
	e.helper.respond(helperapi.ActionDockerLogin, helperapi.DockerRegistry{Server: "ghcr.io", Username: "bot"})

	st := admin.expect(admin.do("GET", "/api/v1/docker/status", nil), 200, "")
	if st.body["origin"] != "system" || st.body["version"] != "29.1.3" || st.body["warnings"] == nil || st.obj("settings")["registryMirrors"] == nil {
		t.Fatalf("status: %v", st.body)
	}

	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	op, aud := e.client(), e.client()
	op.expect(op.login("oper", pw), 200, "")
	aud.expect(aud.login("aud", pw), 200, "")
	op.elevate("")
	settings := map[string]any{"registryMirrors": []string{"https://mirror.example.com"}, "logMaxSize": "10m", "logMaxFiles": 3, "liveRestore": true}
	for _, c := range []*client{op, aud} {
		c.expect(c.do("GET", "/api/v1/docker/status", nil), 200, "")
		c.expect(c.do("PUT", "/api/v1/docker/settings", settings), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/service", map[string]any{"action": "restart"}), 403, "auth.forbidden")
		c.expect(c.do("GET", "/api/v1/docker/registries", nil), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/registries", map[string]any{"server": "ghcr.io", "username": "bot", "password": "pw"}), 403, "auth.forbidden")
		c.expect(c.do("DELETE", "/api/v1/docker/registries/docker.io", nil), 403, "auth.forbidden")
	}
	me := op.expect(op.do("GET", "/api/v1/auth/me", nil), 200, "")
	if perms := strings.Join(toStrings(me.body["permissions"]), " "); !strings.Contains(perms, "docker.read") || !strings.Contains(perms, "docker.operate") ||
		strings.Contains(perms, "docker.manage") {
		t.Fatalf("operator permissions: %s", perms)
	}

	// The settings: checked here first, then a job following the helper.
	fresh := e.client()
	fresh.expect(fresh.login("admin", pw), 200, "")
	fresh.expect(fresh.do("PUT", "/api/v1/docker/settings", settings), 403, "auth.step_up_required")
	admin.expect(admin.do("PUT", "/api/v1/docker/settings", map[string]any{"registryMirrors": []string{"http://mirror.example.com"}}), 400, "validation.invalid")
	admin.expect(admin.do("PUT", "/api/v1/docker/settings", map[string]any{"logMaxSize": "10m"}), 400, "validation.invalid")
	if e.helper.called(helperapi.ActionDockerSettings) {
		t.Fatal("a bad request reached the helper")
	}
	admin.runJob(admin.expect(admin.do("PUT", "/api/v1/docker/settings", settings), 202, ""))
	if q := sentAs[helperapi.DockerSettings](t, e, helperapi.ActionDockerSettings); q.LogMaxSize != "10m" || q.LogMaxFiles != 3 || !q.LiveRestore ||
		strings.Join(q.RegistryMirrors, " ") != "https://mirror.example.com" {
		t.Fatalf("sent: %+v", q)
	}
	if got := dockerAudit(t, e, "docker.settings"); len(got) != 1 || !strings.HasPrefix(got[0], "ok ") || !strings.Contains(got[0], `"logMaxSize":"10m"`) ||
		!strings.Contains(got[0], "mirror.example.com") {
		t.Fatalf("settings audit: %v", got)
	}

	// The service.
	admin.expect(admin.do("POST", "/api/v1/docker/service", map[string]any{"action": "reload"}), 400, "validation.invalid")
	admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/service", map[string]any{"action": "stop"}), 202, ""))
	if q := sentAs[helperapi.DockerServiceRequest](t, e, helperapi.ActionDockerService); q.Action != "stop" {
		t.Fatalf("service: %+v", q)
	}
	if got := dockerAudit(t, e, "docker.service"); len(got) != 1 || !strings.Contains(got[0], `"action":"stop"`) {
		t.Fatalf("service audit: %v", got)
	}

	// Registry logins: listed without passwords; a login needs a recent
	// re-authentication; the password reaches the helper and nothing else.
	list := admin.expect(admin.do("GET", "/api/v1/docker/registries", nil), 200, "")
	if regs := list.body["registries"].([]any); len(regs) != 1 || regs[0].(map[string]any)["server"] != "docker.io" {
		t.Fatalf("registries: %v", list.body)
	}
	login := map[string]any{"server": "ghcr.io", "username": "bot", "password": "ghp-secret-token"}
	fresh.expect(fresh.do("POST", "/api/v1/docker/registries", login), 403, "auth.step_up_required")
	admin.expect(admin.do("POST", "/api/v1/docker/registries", map[string]any{"server": "https://ghcr.io", "username": "bot", "password": "x"}), 400, "validation.invalid")
	r := admin.expect(admin.do("POST", "/api/v1/docker/registries", login), 200, "")
	if r.body["server"] != "ghcr.io" || r.body["username"] != "bot" {
		t.Fatalf("login: %v", r.body)
	}
	if q := sentAs[helperapi.DockerLoginRequest](t, e, helperapi.ActionDockerLogin); q.Password != "ghp-secret-token" {
		t.Fatalf("login sent: %+v", q)
	}
	e.helper.fail(helperapi.ActionDockerLogin, &helperapi.Error{Code: helperapi.CodeDockerLoginFailed, Params: map[string]any{"server": "ghcr.io", "status": 401}})
	admin.expect(admin.do("POST", "/api/v1/docker/registries", login), 400, helperapi.CodeDockerLoginFailed)
	got := dockerAudit(t, e, "docker.registry_login")
	if len(got) != 2 || !strings.HasPrefix(got[0], "ok ") || !strings.HasPrefix(got[1], helperapi.CodeDockerLoginFailed+" ") ||
		!strings.Contains(got[0], `"username":"bot"`) {
		t.Fatalf("login audit: %v", got)
	}
	var leaks int
	_ = e.db.QueryRow(`SELECT count(*) FROM audit_log WHERE params LIKE '%ghp-secret-token%'`).Scan(&leaks)
	if leaks != 0 {
		t.Fatal("the password reached the audit log")
	}

	admin.expect(admin.do("DELETE", "/api/v1/docker/registries/registry.example.com:5000", nil), 200, "")
	if q := sentAs[helperapi.DockerLogoutRequest](t, e, helperapi.ActionDockerLogout); q.Server != "registry.example.com:5000" {
		t.Fatalf("logout: %+v", q)
	}
	e.helper.fail(helperapi.ActionDockerLogout, &helperapi.Error{Code: helperapi.CodeDockerRegistryUnknown, Params: map[string]any{"server": "quay.io"}})
	admin.expect(admin.do("DELETE", "/api/v1/docker/registries/quay.io", nil), 404, helperapi.CodeDockerRegistryUnknown)
	admin.expect(admin.do("DELETE", "/api/v1/docker/registries/Bad%20Host", nil), 400, "validation.invalid")
	if got := dockerAudit(t, e, "docker.registry_logout"); len(got) != 2 || !strings.HasPrefix(got[1], helperapi.CodeDockerRegistryUnknown) {
		t.Fatalf("logout audit: %v", got)
	}

	// API tokens: the engine's state, never a step-up change.
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"docker.read", "docker.manage"},
		"expiresInDays": 30}), 201, "")
	token := created.body["token"].(string)
	if r := e.bearer(token, "GET", "/api/v1/docker/status", nil); r.status != 200 {
		t.Fatalf("token status: %d %v", r.status, r.body)
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{{"PUT", "/api/v1/docker/settings", settings}, {"POST", "/api/v1/docker/registries", login}} {
		if r := e.bearer(token, c.method, c.path, c.body); r.status != 403 {
			t.Fatalf("token on %s %s: %d %s", c.method, c.path, r.status, r.code())
		}
	}
	if r := e.bearer(token, "POST", "/api/v1/docker/service", map[string]any{"action": "restart"}); r.status != 202 {
		t.Fatalf("token service: %d %v", r.status, r.body)
	}

	// The helper unreachable: a plain error, not a crash.
	e.helper.fail(helperapi.ActionDockerStatus, &helperapi.Error{Code: helperapi.CodeUnavailable})
	admin.expect(admin.do("GET", "/api/v1/docker/status", nil), 503, helperapi.CodeUnavailable)
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}
