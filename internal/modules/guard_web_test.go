// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	guardmod "github.com/Kobayashi-classmate/Cairn/internal/modules/guard"
)

// newGuardEnv is the panel with the intrusion prevention module.
func newGuardEnv(t *testing.T) (*env, *guardmod.Module) {
	t.Helper()
	m := &guardmod.Module{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	e := newEnv(t, m)
	m.Helper, m.DB, m.Events, m.Modules = e.helper, e.db, e.bus, e.modules
	return e, m
}

func guardStatus() helperapi.GuardStatus {
	now := time.Now().Unix()
	return helperapi.GuardStatus{
		GuardSettings: helperapi.GuardSettings{Enabled: true, SSH: guard.DefaultSource(), Panel: guard.DefaultSource()},
		Configured:    true, Systemd: true, Active: true, Running: true,
		Own:      []helperapi.GuardAllow{{Address: "10.0.2.2", Origin: helperapi.GuardOriginInstall, Added: now}},
		Allow:    []helperapi.GuardAllowed{{Address: "10.0.2.2", From: helperapi.GuardFromGuard}, {Address: "192.0.2.0/24", From: helperapi.GuardFromFirewall}},
		SSHPorts: []int{22}, PanelPorts: []int{8443},
		Daemon: &guard.Status{Enabled: true, Table: true, Seq: 3,
			Bans: []guard.Ban{{Seq: 3, Key: "203.0.113.9/32", Set: "ssh", Source: "ssh", Start: now - 60, End: now + 3540, Offence: 1,
				Reason: "invalid_user", User: "<script>"}},
			History: []guard.Record{{Ban: guard.Ban{Seq: 2, Key: "203.0.113.8/32", Set: "panel", Source: "panel", Start: now - 7200,
				End: now - 3600, Offence: 1, Reason: "credentials", User: "hunter2"}, Ended: now - 3600, EndReason: guard.EndExpired}},
			Exempt: []string{"198.51.100.4/32"}},
	}
}

func (e *env) audited(action string) []map[string]any {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT params, result FROM audit_log WHERE action = ? ORDER BY id`, action)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var params, result string
		if err := rows.Scan(&params, &result); err != nil {
			e.t.Fatal(err)
		}
		m := map[string]any{}
		_ = json.Unmarshal([]byte(params), &m)
		m["_result"] = result
		out = append(out, m)
	}
	return out
}

// Operators and auditors read the guard; only administrators change it,
// after a re-authentication, never with an API token; every change is
// audited with its parameters, refused ones too.
func TestGuardRoutes(t *testing.T) {
	e, _ := newGuardEnv(t)
	e.helper.respond(helperapi.ActionGuardStatus, guardStatus())
	admin := e.setupAdmin("admin")

	got := admin.expect(admin.do("GET", "/api/v1/guard", nil), 200, "")
	daemon := got.obj("daemon")
	if got.body["enabled"] != true || got.body["clientIp"] != "127.0.0.1" || got.body["last24h"] == nil || got.body["proxyEnforced"] != false ||
		len(daemon["bans"].([]any)) != 1 || daemon["history"] != nil || len(got.body["allow"].([]any)) != 2 {
		t.Fatalf("status %v", got.body)
	}
	// Who manages the guard sees the user names tried and the exempt
	// addresses; directly connected, there is no proxy to name.
	if daemon["bans"].([]any)[0].(map[string]any)["user"] != "<script>" || fmt.Sprint(daemon["exempt"]) != "[198.51.100.4/32]" {
		t.Fatalf("admin's status %v", daemon)
	}
	if _, ok := got.body["peer"]; ok {
		t.Fatalf("a peer without a proxy: %v", got.body)
	}
	if q := sentAs[helperapi.GuardStatusRequest](t, e, helperapi.ActionGuardStatus); q.History != 1 {
		t.Fatalf("status asked for %d ended bans", q.History)
	}
	hist := admin.expect(admin.do("GET", "/api/v1/guard/history?limit=50", nil), 200, "")
	if list := hist.body["history"].([]any); len(list) != 1 || list[0].(map[string]any)["end_reason"] != "expired" ||
		list[0].(map[string]any)["user"] != "hunter2" {
		t.Fatalf("history %v", hist.body)
	}
	if q := sentAs[helperapi.GuardStatusRequest](t, e, helperapi.ActionGuardStatus); q.History != 50 {
		t.Fatalf("history asked for %d", q.History)
	}
	for _, bad := range []string{"0", "10001", "x"} {
		admin.expect(admin.do("GET", "/api/v1/guard/history?limit="+bad, nil), 400, "validation.invalid")
	}

	// Roles.
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	op, aud := e.client(), e.client()
	op.expect(op.login("oper", pw), 200, "")
	aud.expect(aud.login("aud", pw), 200, "")
	op.elevate("")
	settings := map[string]any{"enabled": true, "ssh": guard.DefaultSource(), "panel": guard.DefaultSource()}
	changes := []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/v1/guard/settings", settings},
		{"POST", "/api/v1/guard/allow", map[string]any{"address": "198.51.100.0/24", "note": "office"}},
		{"DELETE", "/api/v1/guard/allow?address=" + url.QueryEscape("198.51.100.0/24"), nil},
		{"POST", "/api/v1/guard/unban", map[string]any{"address": "203.0.113.9"}},
		{"POST", "/api/v1/guard/ban", map[string]any{"address": "203.0.113.10", "seconds": 3600}},
	}
	for _, c := range []*client{op, aud} {
		// Without guard.manage: no user names (they may hold a password
		// typed into the name field), no administrators' addresses.
		st := c.expect(c.do("GET", "/api/v1/guard", nil), 200, "")
		d := st.obj("daemon")
		if _, ok := d["exempt"]; ok {
			t.Fatalf("exempt addresses shown: %v", d)
		}
		if b := d["bans"].([]any)[0].(map[string]any); b["user"] != nil || b["key"] != "203.0.113.9/32" {
			t.Fatalf("a ban shown %v", b)
		}
		h := c.expect(c.do("GET", "/api/v1/guard/history", nil), 200, "")
		if r := h.body["history"].([]any)[0].(map[string]any); r["user"] != nil || r["end_reason"] != "expired" {
			t.Fatalf("an ended ban shown %v", r)
		}
		for _, ch := range changes {
			c.expect(c.do(ch.method, ch.path, ch.body), 403, "auth.forbidden")
		}
	}

	// API tokens: read with guard.read; never a change, even with
	// guard.manage in its scopes.
	tok := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"guard.read", "guard.manage"},
		"expiresInDays": 30}), 201, "").body["token"].(string)
	if r := e.bearer(tok, "GET", "/api/v1/guard", nil); r.status != 200 {
		t.Fatalf("token read: %d %v", r.status, r.body)
	}
	for _, ch := range changes {
		if r := e.bearer(tok, ch.method, ch.path, ch.body); r.status != 403 || r.code() != "auth.step_up_required" {
			t.Fatalf("token %s %s: %d %v", ch.method, ch.path, r.status, r.body)
		}
	}

	// Without a recent re-authentication.
	fresh := e.client()
	fresh.expect(fresh.login("admin", pw), 200, "")
	for _, ch := range changes {
		fresh.expect(fresh.do(ch.method, ch.path, ch.body), 403, "auth.step_up_required")
	}
	for _, a := range []string{helperapi.ActionGuardSettings, helperapi.ActionGuardAllowAdd, helperapi.ActionGuardAllowDelete,
		helperapi.ActionGuardUnban, helperapi.ActionGuardBan} {
		if e.helper.called(a) {
			t.Fatalf("%s reached the helper", a)
		}
	}

	// Bad requests stop before the helper.
	for _, ch := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/v1/guard/settings", map[string]any{"enabled": true, "ssh": map[string]any{"max_failures": 1, "window_seconds": 600, "ban_seconds": 3600, "scope": "ports"},
			"panel": guard.DefaultSource()}},
		{"PUT", "/api/v1/guard/settings", map[string]any{"enabled": true, "ssh": guard.DefaultSource(),
			"panel": map[string]any{"max_failures": 5, "window_seconds": 600, "ban_seconds": 3600, "scope": "everything"}}},
		{"POST", "/api/v1/guard/allow", map[string]any{"address": "not an address"}},
		{"POST", "/api/v1/guard/allow", map[string]any{"address": "198.51.100.1", "note": "two\nlines"}},
		{"DELETE", "/api/v1/guard/allow?address=x", nil},
		{"POST", "/api/v1/guard/unban", map[string]any{}},
		{"POST", "/api/v1/guard/unban", map[string]any{"all": true, "address": "203.0.113.9"}},
		{"POST", "/api/v1/guard/ban", map[string]any{"address": "127.0.0.1", "seconds": 3600}},
		{"POST", "/api/v1/guard/ban", map[string]any{"address": "203.0.113.10", "seconds": 1}},
		{"POST", "/api/v1/guard/ban", map[string]any{"address": "203.0.113.10", "seconds": int64(guard.Permanent/time.Second) + 1}},
	} {
		admin.expect(admin.do(ch.method, ch.path, ch.body), 400, "validation.invalid")
	}

	// The changes.
	e.helper.respond(helperapi.ActionGuardAllowAdd, helperapi.GuardAllow{Address: "198.51.100.0/24", Note: "office", Origin: "panel", Added: 1})
	e.helper.respond(helperapi.ActionGuardUnban, helperapi.GuardBans{Bans: []guard.Ban{{Seq: 3, Key: "203.0.113.9/32", Set: "ssh"}}})
	e.helper.respond(helperapi.ActionGuardBan, helperapi.GuardBans{Bans: []guard.Ban{{Seq: 4, Key: "203.0.113.10/32", Set: "all", Source: "manual"}}})
	off := map[string]any{"enabled": false, "ssh": guard.DefaultSource(),
		"panel": map[string]any{"enabled": false, "max_failures": 10, "window_seconds": 300, "ban_seconds": int64(guard.Permanent / time.Second), "scope": "all"}}
	if r := admin.expect(admin.do("PUT", "/api/v1/guard/settings", off), 200, ""); r.body["clientIp"] == nil {
		t.Fatalf("settings answer %v", r.body)
	}
	if q := sentAs[helperapi.GuardSettings](t, e, helperapi.ActionGuardSettings); q.Enabled || q.Panel.Scope != "all" || q.Panel.MaxFailures != 10 || q.Panel.Enabled {
		t.Fatalf("settings sent %+v", q)
	}
	if r := admin.expect(admin.do("POST", "/api/v1/guard/allow", changes[1].body), 200, ""); r.body["origin"] != "panel" {
		t.Fatalf("allow %v", r.body)
	}
	admin.expect(admin.do("DELETE", changes[2].path, nil), 204, "")
	if q := sentAs[helperapi.GuardAllowDeleteRequest](t, e, helperapi.ActionGuardAllowDelete); q.Address != "198.51.100.0/24" {
		t.Fatalf("delete sent %+v", q)
	}
	if r := admin.expect(admin.do("POST", "/api/v1/guard/unban", map[string]any{"address": "203.0.113.9", "set": "ssh"}), 200, ""); len(r.body["bans"].([]any)) != 1 {
		t.Fatalf("unban %v", r.body)
	}
	e.helper.respond(helperapi.ActionGuardUnban, helperapi.GuardBans{})
	if r := admin.expect(admin.do("POST", "/api/v1/guard/unban", map[string]any{"all": true}), 200, ""); r.body["bans"] == nil {
		t.Fatalf("unban all %v", r.body)
	}
	if r := admin.expect(admin.do("POST", "/api/v1/guard/ban", map[string]any{"address": "203.0.113.10", "seconds": int64(guard.Permanent / time.Second)}), 200, ""); len(r.body["bans"].([]any)) != 1 {
		t.Fatalf("ban %v", r.body)
	}

	// The helper's refusals, with their codes.
	for code, status := range map[string]int{
		helperapi.CodeGuardSelfBan: 400, helperapi.CodeGuardAddress: 400, helperapi.CodeGuardNotBanned: 404,
		helperapi.CodeGuardAllowed: 409, helperapi.CodeGuardDisabled: 409, helperapi.CodeGuardNotRunning: 409, helperapi.CodeGuardFailed: 409,
	} {
		e.helper.fail(helperapi.ActionGuardBan, &helperapi.Error{Code: code})
		admin.expect(admin.do("POST", "/api/v1/guard/ban", map[string]any{"address": "203.0.113.11", "seconds": 600}), status, code)
	}
	e.helper.fail(helperapi.ActionGuardAllowAdd, &helperapi.Error{Code: helperapi.CodeGuardAllowExists, Params: map[string]any{"address": "10.0.2.2/32"}})
	admin.expect(admin.do("POST", "/api/v1/guard/allow", map[string]any{"address": "10.0.2.2"}), 409, helperapi.CodeGuardAllowExists)
	e.helper.fail(helperapi.ActionGuardAllowDelete, &helperapi.Error{Code: helperapi.CodeGuardAllowNotFound})
	admin.expect(admin.do("DELETE", "/api/v1/guard/allow?address=10.9.9.9", nil), 404, helperapi.CodeGuardAllowNotFound)

	// The audit log.
	if a := e.audited("guard.settings"); len(a) != 1 || a[0]["enabled"] != false || a[0]["_result"] != "ok" ||
		a[0]["panel"].(map[string]any)["scope"] != "all" {
		t.Fatalf("guard.settings %v", a)
	}
	if a := e.audited("guard.allow.add"); len(a) != 2 || a[0]["address"] != "198.51.100.0/24" || a[0]["note"] != "office" ||
		a[1]["_result"] != helperapi.CodeGuardAllowExists {
		t.Fatalf("guard.allow.add %v", a)
	}
	if a := e.audited("guard.allow.delete"); len(a) != 2 || a[0]["address"] != "198.51.100.0/24" || a[1]["_result"] != helperapi.CodeGuardAllowNotFound {
		t.Fatalf("guard.allow.delete %v", a)
	}
	if a := e.audited("guard.unban"); len(a) != 2 || a[0]["address"] != "203.0.113.9" || a[0]["set"] != "ssh" || a[0]["count"] != float64(1) ||
		a[1]["all"] != true || a[1]["count"] != float64(0) {
		t.Fatalf("guard.unban %v", a)
	}
	if a := e.audited("guard.ban"); len(a) != 8 || a[0]["address"] != "203.0.113.10" || a[0]["_result"] != "ok" || a[1]["_result"] == "ok" {
		t.Fatalf("guard.ban %v", a)
	}
}

// The module switched off: its routes answer module.disabled, and the
// overview has no row of it.
func TestGuardModuleOff(t *testing.T) {
	e, _ := newGuardEnv(t)
	e.helper.respond(helperapi.ActionGuardStatus, guardStatus())
	admin := e.setupAdmin("admin")
	ov := admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, "")
	if !strings.Contains(ov.raw, `"guard.on"`) {
		t.Fatalf("overview %s", ov.raw)
	}
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/modules/guard", map[string]any{"enabled": false}), 200, "")
	admin.expect(admin.do("GET", "/api/v1/guard", nil), 404, "module.disabled")
	ov = admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, "")
	if strings.Contains(ov.raw, `"guard.`) {
		t.Fatalf("overview %s", ov.raw)
	}
}

// Every route of the module is documented, with its body.
func TestGuardRoutesDocumented(t *testing.T) {
	e, _ := newGuardEnv(t)
	n := 0
	for _, r := range e.router.Routes() {
		if r.Module != "guard" {
			continue
		}
		n++
		if r.Summary == "" || r.Tag != "guard" {
			t.Errorf("%s %s is not documented", r.Method, r.Path)
		}
		if r.Method != "GET" && r.Method != "DELETE" && r.Request == nil && !r.NoBody && r.RawBody == "" {
			t.Errorf("%s %s documents no body", r.Method, r.Path)
		}
		if r.Method != "GET" && (!r.StepUp || r.Permission != guardmod.Manage) {
			t.Errorf("%s %s: a change needs guard.manage and a re-authentication", r.Method, r.Path)
		}
	}
	if n != 7 {
		t.Fatalf("%d routes", n)
	}
}

// Behind a trusted proxy, the guard's helper calls carry both addresses,
// and so does a firewall block of a banned address ("block in the
// firewall"): the helpers refuse a rule against either.
func TestGuardCallerBehindProxy(t *testing.T) {
	e, _ := newGuardEnv(t)
	e.helper.respond(helperapi.ActionGuardStatus, guardStatus())
	admin := e.setupAdmin("admin")
	e.trust("x-forwarded-for", "127.0.0.1")
	admin.elevate("")
	st := admin.expect(admin.do("GET", "/api/v1/guard", nil, xff, "203.0.113.30"), 200, "")
	if st.body["clientIp"] != "203.0.113.30" || st.body["peer"] != "127.0.0.1" {
		t.Fatalf("status %v", st.body)
	}
	if c := e.helper.callerOf(helperapi.ActionGuardStatus); c.Remote != "203.0.113.30" || c.Peer != "127.0.0.1" {
		t.Fatalf("status caller %+v", c)
	}
	// The client's own address: refused before the helper.
	admin.expect(admin.do("POST", "/api/v1/guard/ban", map[string]any{"address": "203.0.113.30", "seconds": 600}, xff, "203.0.113.30"), 400,
		helperapi.CodeGuardSelfBan)
	if e.helper.called(helperapi.ActionGuardBan) {
		t.Fatal("the helper was asked to ban the client")
	}
	admin.expect(admin.do("POST", "/api/v1/guard/ban", map[string]any{"address": "203.0.113.31", "seconds": 600}, xff, "203.0.113.30"), 200, "")
	if c := e.helper.callerOf(helperapi.ActionGuardBan); c.Remote != "203.0.113.30" || c.Peer != "127.0.0.1" {
		t.Fatalf("ban caller %+v", c)
	}
	pending := helperapi.FirewallPending{ID: "x0123456789abcd2", Expires: time.Now().Unix() + 60, Kind: "address.set"}
	e.helper.respond(helperapi.ActionFirewallAddressSet, helperapi.FirewallChange{Pending: &pending})
	admin.expect(admin.do("POST", "/api/v1/firewall/addresses", map[string]any{"address": "203.0.113.31", "action": "deny"}, xff, "203.0.113.30"), 200, "")
	if c := e.helper.callerOf(helperapi.ActionFirewallAddressSet); c.Remote != "203.0.113.30" || c.Peer != "127.0.0.1" {
		t.Fatalf("firewall caller %+v", c)
	}
}

// Through the real router: an administrator's sign-in exempts their
// address, and so do their requests; a right password without the second
// step exempts nothing, nor do an operator's sign-in and requests.
func TestGuardExemptsAdministratorsSignIn(t *testing.T) {
	e, m := newGuardEnv(t)
	e.helper.respond(helperapi.ActionGuardStatus, guardStatus())
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	e.trust("x-forwarded-for", "127.0.0.1")
	m.Check(context.Background())
	exempted := func() []string {
		var out []string
		for _, req := range e.helper.sentAll(helperapi.ActionGuardExempt) {
			var q helperapi.GuardExemptRequest
			_ = json.Unmarshal(req, &q)
			out = append(out, q.Address)
		}
		return out
	}
	wait := func(want int) []string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(exempted()) < want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		// Long enough for one that should not come.
		time.Sleep(50 * time.Millisecond)
		return exempted()
	}

	// An operator: neither the sign-in nor a request.
	op := e.client()
	op.expect(op.do("POST", "/api/v1/auth/login", map[string]any{"username": "oper", "password": pw}, xff, "198.51.100.61"), 200, "")
	op.expect(op.do("GET", "/api/v1/guard", nil, xff, "198.51.100.61"), 200, "")
	if got := wait(0); len(got) != 0 {
		t.Fatalf("an operator exempted %v", got)
	}

	// The administrator's sign-in.
	c := e.client()
	c.expect(c.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "198.51.100.62"), 200, "")
	if got := wait(1); fmt.Sprint(got) != "[198.51.100.62]" {
		t.Fatalf("after the sign-in %v", got)
	}
	// A request from another address of theirs.
	c.expect(c.do("GET", "/api/v1/guard", nil, xff, "198.51.100.63"), 200, "")
	if got := wait(2); fmt.Sprint(got) != "[198.51.100.62 198.51.100.63]" {
		t.Fatalf("after a request %v", got)
	}

	// Two-step sign-in: the right password alone exempts nothing.
	begin := admin.expect(admin.do("POST", "/api/v1/me/totp/begin", nil), 200, "")
	secret := begin.body["secret"].(string)
	admin.expect(admin.do("POST", "/api/v1/me/totp/confirm", map[string]any{"code": totp(t, secret, -30*time.Second)}), 200, "")
	d := e.client()
	r := d.expect(d.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "198.51.100.64"), 200, "")
	if r.body["mfaRequired"] != true {
		t.Fatalf("no second step: %v", r.body)
	}
	if got := wait(3); len(got) != 2 {
		t.Fatalf("the password alone exempted %v", got)
	}
	d.expect(d.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": r.body["mfaToken"], "code": totp(t, secret, 0)}, xff, "198.51.100.64"), 200, "")
	if got := wait(3); fmt.Sprint(got) != "[198.51.100.62 198.51.100.63 198.51.100.64]" {
		t.Fatalf("after the second step %v", got)
	}
}
