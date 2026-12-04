// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// findings maps the check-up's answer by id.
func findings(t *testing.T, r reply) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	list, _ := r.body["findings"].([]any)
	for _, f := range list {
		m := f.(map[string]any)
		out[m["id"].(string)] = m
	}
	if len(out) != 10 {
		t.Fatalf("findings %v", r.body)
	}
	return out
}

func statusOf(f map[string]any) string { s, _ := f["status"].(string); return s }

// The check-up through the router, from fake helper answers: each item's
// status, where it is dealt with, unknown where the helper fails or the
// caller may not read it, and its summary on the overview.
func TestSecurityCheckup(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	// The test server listens on the loopback: as a real panel would on
	// every address, so that the firewall decides.
	e.core.SetListening([]net.Addr{&net.TCPAddr{IP: net.IPv4zero, Port: 28443}})
	fw := helperapi.FirewallStatus{Backend: "nftables", Enabled: true, Loaded: true, Systemd: true}
	fw.PanelAccess.Mode = helperapi.SSHAccessOpen
	e.helper.respond(helperapi.ActionFirewallStatus, fw)
	e.helper.respond(helperapi.ActionGuardStatus, helperapi.GuardStatus{GuardSettings: helperapi.GuardSettings{Enabled: true}, Running: true})
	e.helper.respond(helperapi.ActionSSHStatus, helperapi.SSHStatus{Installed: true, PasswordAuthentication: true, PermitRootLogin: helperapi.RootLoginYes})

	f := findings(t, admin.expect(admin.do("GET", "/api/v1/security/checkup", nil), 200, ""))
	want := map[string]string{
		"panel_exposure": "warn", "admins_without_2fa": "warn", "entry_path": "warn", "panel_certificate": "warn",
		"tokens": "ok", "guard": "ok", "ssh": "warn", "proxy": "ok", "basic_auth": "ok", "step_up": "ok",
	}
	for id, status := range want {
		if statusOf(f[id]) != status {
			t.Errorf("%s: %v, want %s", id, f[id], status)
		}
	}
	if a, _ := f["panel_exposure"]["action"].(map[string]any); a["kind"] != "route" || a["to"] != "firewall" {
		t.Errorf("panel_exposure action %v", f["panel_exposure"]["action"])
	}
	if p, _ := f["ssh"]["params"].(map[string]any); p["rootPassword"] != true {
		t.Errorf("ssh params %v", f["ssh"])
	}
	if p, _ := f["admins_without_2fa"]["params"].(map[string]any); p["count"] != float64(1) {
		t.Errorf("admins params %v", f["admins_without_2fa"])
	}

	// Changes show at once: panel access limited, a token that never
	// expires, step-up off, a signed-in request through a proxy that is not
	// trusted; the guard not answering is unknown, not an error.
	fw.PanelAccess = helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"192.0.2.0/24"}}
	e.helper.respond(helperapi.ActionFirewallStatus, fw)
	e.helper.fail(helperapi.ActionGuardStatus, errors.New("helper down"))
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"settings.read"}, "expiresInDays": 0}), 201, "")
	admin.expect(admin.do("PUT", "/api/v1/settings/step-up", map[string]any{"enabled": false}), 200, "")
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil, "X-Forwarded-For", "198.51.100.9"), 200, "")
	f = findings(t, admin.expect(admin.do("GET", "/api/v1/security/checkup", nil), 200, ""))
	for id, status := range map[string]string{"panel_exposure": "ok", "tokens": "warn", "step_up": "warn", "proxy": "warn", "guard": "unknown"} {
		if statusOf(f[id]) != status {
			t.Errorf("after the changes, %s: %v, want %s", id, f[id], status)
		}
	}
	if p, _ := f["tokens"]["params"].(map[string]any); p["never"] != float64(1) || p["unused"] != float64(0) || p["accounts"] != float64(1) ||
		fmt.Sprint(p["names"]) != "[admin]" {
		t.Errorf("tokens params %v", f["tokens"])
	}
	// The caller's own token is among them: the finding links to the
	// tokens page.
	if a, _ := f["tokens"]["action"].(map[string]any); a["to"] != "settings-tokens" {
		t.Errorf("tokens action %v", f["tokens"]["action"])
	}

	// A caller who may read the settings but not the firewall or SSH:
	// those items are unknown, and the helper is not asked for them.
	tok := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ro", "permissions": []string{"settings.read"}, "expiresInDays": 1}), 201, "").body["token"].(string)
	r := e.bearer(tok, "GET", "/api/v1/security/checkup", nil)
	if r.status != 200 {
		t.Fatalf("read-only check-up: %d %s", r.status, r.raw)
	}
	f = findings(t, r)
	// Nor about other accounts (users.manage) or the entry path and Basic
	// Auth (settings.manage), which their pages do not show them either.
	for _, id := range []string{"panel_exposure", "guard", "ssh", "admins_without_2fa", "tokens", "entry_path", "basic_auth"} {
		if statusOf(f[id]) != "unknown" {
			t.Errorf("read-only %s: %v", id, f[id])
		}
	}
	if statusOf(f["step_up"]) != "warn" || statusOf(f["panel_certificate"]) == "unknown" {
		t.Errorf("read-only step_up %v, panel_certificate %v", f["step_up"], f["panel_certificate"])
	}
	// Without settings.read, no check-up.
	ops := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "sys", "permissions": []string{"system.read"}, "expiresInDays": 1}), 201, "").body["token"].(string)
	if r := e.bearer(ops, "GET", "/api/v1/security/checkup", nil); r.status != 403 {
		t.Fatalf("check-up without settings.read: %d", r.status)
	}

	// Listening on this machine only, the port is closed whatever the
	// firewall says; a restart the helper still owes after a switch of
	// where it listens is bad, pointing to Settings > General.
	fw.PanelAccess = helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessOpen}
	e.helper.respond(helperapi.ActionFirewallStatus, fw)
	e.core.SetListening([]net.Addr{&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 28443}})
	f = findings(t, admin.expect(admin.do("GET", "/api/v1/security/checkup?fresh=1", nil), 200, ""))
	if p, _ := f["panel_exposure"]["params"].(map[string]any); statusOf(f["panel_exposure"]) != "ok" || p["mode"] != "local" {
		t.Errorf("listening locally: %v", f["panel_exposure"])
	}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: helperapi.PanelListenLocal, Port: 28443, RestartOwed: true})
	f = findings(t, admin.expect(admin.do("GET", "/api/v1/security/checkup?fresh=1", nil), 200, ""))
	if a, _ := f["panel_exposure"]["action"].(map[string]any); statusOf(f["panel_exposure"]) != "bad" || a["to"] != "settings-panel" {
		t.Errorf("restart owed: %v", f["panel_exposure"])
	}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: helperapi.PanelListenLocal, Port: 28443})
	admin.expect(admin.do("GET", "/api/v1/security/checkup?fresh=1", nil), 200, "")

	// The overview has it in one line.
	ov := admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, "")
	found := false
	for _, c := range ov.body["checks"].([]any) {
		m := c.(map[string]any)
		if m["code"] == "security.checkup_attention" {
			found = true
			if m["route"] != "settings-security" || m["status"] != "warn" || m["params"].(map[string]any)["count"] == nil {
				t.Errorf("overview check %v", m)
			}
		}
	}
	if !found {
		t.Errorf("no check-up line on the overview: %v", ov.body["checks"])
	}
}

// The check-up reuses the helper's answers for 30 seconds, so that the
// overview, which runs it on every load, does not multiply helper calls;
// ?fresh=1 and a change of the security settings ask anew, and a failed
// answer is not kept.
func TestSecurityCheckupCache(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionFirewallStatus, helperapi.FirewallStatus{Enabled: true, Loaded: true})
	e.helper.fail(helperapi.ActionSSHStatus, errors.New("helper down"))
	calls := func(action string) int { return len(e.helper.sentAll(action)) }
	get := func(path string) map[string]map[string]any {
		t.Helper()
		return findings(t, admin.expect(admin.do("GET", path, nil), 200, ""))
	}
	get("/api/v1/security/checkup")
	fw, ssh := calls(helperapi.ActionFirewallStatus), calls(helperapi.ActionSSHStatus)
	if fw != 1 || ssh != 1 {
		t.Fatalf("first check-up: firewall %d, ssh %d calls", fw, ssh)
	}
	get("/api/v1/security/checkup")
	if calls(helperapi.ActionFirewallStatus) != 1 || calls(helperapi.ActionSSHStatus) != 2 {
		t.Fatalf("second check-up: firewall %d (cached: want 1), ssh %d (failure not kept: want 2)",
			calls(helperapi.ActionFirewallStatus), calls(helperapi.ActionSSHStatus))
	}
	// Asked fresh, the helper is asked again.
	get("/api/v1/security/checkup?fresh=1")
	if calls(helperapi.ActionFirewallStatus) != 2 {
		t.Fatalf("fresh: %d firewall calls", calls(helperapi.ActionFirewallStatus))
	}
	// A change of the security settings drops the cache.
	admin.setSecurity(map[string]any{"security.step_up": false})
	get("/api/v1/security/checkup")
	if calls(helperapi.ActionFirewallStatus) != 3 {
		t.Fatalf("after a settings change: %d firewall calls", calls(helperapi.ActionFirewallStatus))
	}
	// The overview within the 30 seconds: the firewall's status is asked
	// by the firewall module's own check only, not again by the check-up.
	before := calls(helperapi.ActionFirewallStatus)
	admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, "")
	if got := calls(helperapi.ActionFirewallStatus) - before; got != 1 {
		t.Fatalf("overview: %d firewall status calls, want 1 (the firewall module's)", got)
	}
}

// The "untrusted proxy" hint is raised only by an administrator's browser
// session: not by a request nobody signed in to, another role's session or
// an API token, whatever forwarding headers they send.
func TestCheckupProxyFlagOnlyForAdministrators(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	tok := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"settings.read"}, "expiresInDays": 1}), 201, "").body["token"].(string)
	proxy := func() string {
		t.Helper()
		return statusOf(findings(t, admin.expect(admin.do("GET", "/api/v1/security/checkup", nil), 200, ""))["proxy"])
	}
	if got := proxy(); got != "ok" {
		t.Fatalf("at the start: %s", got)
	}
	anon := e.client()
	anon.do("GET", "/api/v1/auth/me", nil, xff, "198.51.100.9")
	anon.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "wrong password!"}, xff, "198.51.100.9")
	op := e.client()
	op.expect(op.login("oper", pw), 200, "")
	op.expect(op.do("GET", "/api/v1/auth/me", nil, xff, "198.51.100.9"), 200, "")
	if r := e.bearer(tok, "GET", "/api/v1/auth/me", nil); r.status != 200 {
		t.Fatalf("token: %d", r.status)
	}
	c := e.client()
	c.hc.Jar = nil
	c.do("GET", "/api/v1/auth/me", nil, "Authorization", "Bearer "+tok, xff, "198.51.100.9")
	if got := proxy(); got != "ok" {
		t.Fatalf("raised by someone other than an administrator's session: %s", got)
	}
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil, xff, "198.51.100.9"), 200, "")
	if got := proxy(); got != "warn" {
		t.Fatalf("an administrator's session through a proxy: %s", got)
	}
}
