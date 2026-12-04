// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// Switching where the panel listens takes the manage permission, a
// browser session and a step-up, and is audited; API tokens can do none
// of it. The status tells the page whether this request came through the
// tunnel (the test server is on loopback).
func TestPanelListenSwitch(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "all", Port: 28443, SSHPorts: []int{2222}})
	r := admin.expect(admin.do("GET", "/api/v1/settings/panel-listen", nil), 200, "")
	if r.body["scope"] != "all" || r.body["port"] != float64(28443) || r.obj("connection")["tunnel"] != true ||
		r.obj("connection")["outside"] != false || r.obj("connection")["peer"] != "127.0.0.1" {
		t.Fatalf("status %v", r.body)
	}
	// Through a proxy on this machine, the request is no tunnel's.
	r = admin.expect(admin.do("GET", "/api/v1/settings/panel-listen", nil, "X-Forwarded-For", "203.0.113.9"), 200, "")
	if r.obj("connection")["tunnel"] != false {
		t.Fatalf("forwarded: %v", r.body)
	}

	pending := helperapi.PanelListenPending{ID: "l0123456789abcde", From: "all", To: "local", Expires: time.Now().Unix() + 120, User: "admin"}
	e.helper.respond(helperapi.ActionPanelListenSet, pending)
	local := map[string]any{"scope": "local"}
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-listen", local), 403, "auth.step_up_required")
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-listen", map[string]any{"scope": "everywhere"}), 400, "validation.invalid")
	if e.helper.called(helperapi.ActionPanelListenSet) {
		t.Fatal("an invalid request reached the helper")
	}
	r = admin.expect(admin.do("PUT", "/api/v1/settings/panel-listen", local), 200, "")
	if r.body["id"] != pending.ID || r.body["to"] != "local" {
		t.Fatalf("switch %v", r.body)
	}
	if q := sentAs[helperapi.PanelListenRequest](t, e, helperapi.ActionPanelListenSet); q.Scope != "local" {
		t.Fatalf("sent %+v", q)
	}
	if c := e.helper.callerOf(helperapi.ActionPanelListenSet); c.Username != "admin" {
		t.Fatalf("caller %+v", c)
	}
	var params string
	if err := e.db.QueryRow(`SELECT params FROM audit_log WHERE action = 'settings.panel_listen' AND result = 'ok'`).Scan(&params); err != nil ||
		!strings.Contains(params, `"scope":"local"`) || !strings.Contains(params, `"from":"all"`) || !strings.Contains(params, pending.ID) {
		t.Fatalf("audit %q %v", params, err)
	}
	e.helper.fail(helperapi.ActionPanelListenSet, &helperapi.Error{Code: helperapi.CodePanelPortPending, Params: map[string]any{"id": "p0123456789abcde"}})
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-listen", local), 409, helperapi.CodePanelPortPending)

	// API tokens: refused everywhere but the status.
	admin.elevate("")
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci",
		"permissions": []string{"settings.read", "settings.manage"}, "expiresInDays": 30}), 201, "")
	token := created.body["token"].(string)
	if r := e.bearer(token, "GET", "/api/v1/settings/panel-listen", nil); r.status != 200 {
		t.Fatalf("token status: %d %v", r.status, r.body)
	}
	for _, req := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/v1/settings/panel-listen", local},
		{"POST", "/api/v1/settings/panel-listen/confirm", map[string]any{"id": pending.ID}},
	} {
		if r := e.bearer(token, req.method, req.path, req.body); r.status != 403 || r.code() != "auth.forbidden" {
			t.Fatalf("token %s %s: %d %s", req.method, req.path, r.status, r.code())
		}
	}
	// Others than administrators may not switch.
	viewer := e.client()
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "viewer", "password": pw, "role": "operator"}), 201, "")
	viewer.expect(viewer.login("viewer", pw), 200, "")
	viewer.expect(viewer.do("PUT", "/api/v1/settings/panel-listen", local), 403, "auth.forbidden")
	viewer.expect(viewer.do("POST", "/api/v1/settings/panel-listen/confirm", map[string]any{"id": pending.ID}), 403, "auth.forbidden")
}

// A switch to local is confirmed only through the tunnel: from this
// machine and without forwarding headers (a proxy on the same host makes
// every request look local). It is then announced. A switch back to all
// is confirmed only from another host: never from here.
func TestPanelListenConfirm(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	pending := helperapi.PanelListenPending{ID: "l0123456789abcde", From: "all", To: "local", Expires: time.Now().Unix() + 120, User: "admin"}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "all", Port: 28443, Pending: &pending})
	confirm := map[string]any{"id": pending.ID}

	admin.expect(admin.do("POST", "/api/v1/settings/panel-listen/confirm", map[string]any{"id": "nonsense"}), 409, helperapi.CodePanelListenNoPending)
	admin.expect(admin.do("POST", "/api/v1/settings/panel-listen/confirm", map[string]any{"id": "l000000000000000"}), 409,
		helperapi.CodePanelListenNoPending)
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", "Via"} {
		admin.expect(admin.do("POST", "/api/v1/settings/panel-listen/confirm", confirm, h, "203.0.113.9"), 409, helperapi.CodePanelListenNotTunnel)
	}
	if e.helper.called(helperapi.ActionPanelListenConfirm) {
		t.Fatal("a confirmation that does not count reached the helper")
	}
	listened := e.published(events.SystemPanelListen)
	e.helper.respond(helperapi.ActionPanelListenConfirm, pending)
	admin.expect(admin.do("POST", "/api/v1/settings/panel-listen/confirm", confirm), 200, "")
	if q := sentAs[helperapi.PanelListenConfirmRequest](t, e, helperapi.ActionPanelListenConfirm); q.ID != pending.ID {
		t.Fatalf("sent %+v", q)
	}
	if c := e.helper.callerOf(helperapi.ActionPanelListenConfirm); c.Peer != "127.0.0.1" || c.Username != "admin" {
		t.Fatalf("caller %+v", c)
	}
	var who string
	if err := e.db.QueryRow(`SELECT username FROM audit_log WHERE action = 'settings.panel_listen_confirm'`).Scan(&who); err != nil || who != "admin" {
		t.Fatalf("audit %q %v", who, err)
	}
	if ev := listened(); len(ev) != 1 || ev[0].Params["scope"] != "local" || ev[0].Params["port"] != 28443 || ev[0].Level != events.Warning {
		t.Fatalf("events %+v", ev)
	}

	back := helperapi.PanelListenPending{ID: "l00000000000000f", From: "local", To: "all", Expires: time.Now().Unix() + 120, User: "admin"}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "local", Port: 28443, Pending: &back})
	e.helper.respond(helperapi.ActionPanelListenConfirm, back)
	admin.expect(admin.do("POST", "/api/v1/settings/panel-listen/confirm", map[string]any{"id": back.ID}), 409, helperapi.CodePanelListenNotOutside)
}

// A rolled back switch is reported once, also across restarts of
// cairn-web.
func TestPanelListenRollbackReported(t *testing.T) {
	e := newEnv(t)
	rolled := e.published(events.SystemPanelListenRolledBack)
	rb := &helperapi.PanelListenRollback{ID: "l0123456789abcde", At: time.Now().Unix(), From: "all", To: "local", User: "admin"}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "all", Port: 28443, LastRollback: rb})
	m := &core.Module{DB: e.db, Helper: e.helper, Events: e.bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	m.CheckPanelListen(context.Background())
	// A later process (cairn-web restarted) reports nothing more.
	m = &core.Module{DB: e.db, Helper: e.helper, Events: e.bus, Log: m.Log}
	m.CheckPanelListen(context.Background())
	if ev := rolled(); len(ev) != 1 || ev[0].Params["unconfirmed"] != "local" || ev[0].Params["scope"] != "all" {
		t.Fatalf("events %+v", ev)
	}
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'settings.panel_listen_rollback'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit %d %v", n, err)
	}
}

func tcpAddr(s string) net.Addr {
	ap := netip.MustParseAddrPort(s)
	return &net.TCPAddr{IP: ap.Addr().AsSlice(), Port: int(ap.Port())}
}

// The check-up's question and the status come from what this process
// really listens on: local only when every listener is loopback; a status
// that says local while a public listener is still open says a restart
// is needed, and so does a restart the helper still owes.
func TestPanelListensLocalOnly(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	m := &core.Module{DB: e.db, Helper: e.helper, Events: e.bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()
	if m.PanelListensLocalOnly(ctx) {
		t.Fatal("listeners not known yet")
	}
	m.SetListening([]net.Addr{tcpAddr("127.0.0.1:28443"), tcpAddr("[::1]:28443")})
	if !m.PanelListensLocalOnly(ctx) || !m.Listening().Loopback {
		t.Fatal("loopback only")
	}
	m.SetListening([]net.Addr{tcpAddr("203.0.113.5:28443"), tcpAddr("127.0.0.1:28443")})
	if m.PanelListensLocalOnly(ctx) {
		t.Fatal("with an outside listener")
	}
	m.SetListening([]net.Addr{tcpAddr("203.0.113.5:28443")})
	if l := m.Listening(); l.Loopback || l.LocalOnly {
		t.Fatalf("a specific address: %+v", l)
	}
	m.SetListening([]net.Addr{tcpAddr("[::]:28443")})
	if l := m.Listening(); !l.Loopback || l.LocalOnly {
		t.Fatalf("wildcard: %+v", l)
	}
	// Configured local, listening outside: restart needed.
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "local", Port: 28443})
	if !m.PanelListenRestartNeeded(ctx) || m.PanelListensLocalOnly(ctx) {
		t.Fatal("configured local, listening outside")
	}
	// Through the router: the env's process listens on 127.0.0.1 only.
	r := admin.expect(admin.do("GET", "/api/v1/settings/panel-listen", nil), 200, "")
	if eff := r.obj("effective"); eff["localOnly"] != true || eff["loopback"] != true || r.body["restartNeeded"] != false {
		t.Fatalf("status %v", r.body)
	}
	// Scope all with loopback listeners (a listen address set to
	// 127.0.0.1 by hand): no mismatch.
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "all", Port: 28443})
	if r := admin.expect(admin.do("GET", "/api/v1/settings/panel-listen", nil), 200, ""); r.body["restartNeeded"] != false {
		t.Fatalf("configured all, listening locally: %v", r.body)
	}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "local", Port: 28443, RestartOwed: true})
	if r := admin.expect(admin.do("GET", "/api/v1/settings/panel-listen", nil), 200, ""); r.body["restartNeeded"] != true {
		t.Fatalf("restart owed: %v", r.body)
	}
	// The overview warns of it.
	if r := admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, ""); !strings.Contains(r.raw, `"panel.listen_restart"`) {
		t.Fatalf("overview %s", r.raw)
	}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "local", Port: 28443})
	if r := admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, ""); strings.Contains(r.raw, `"panel.listen_restart"`) {
		t.Fatalf("overview without a restart owed %s", r.raw)
	}
}

// A confirmation whose restart failed: the switch is kept, audited and
// announced, and the page hears it (panel.listen_restart_failed).
func TestPanelListenConfirmRestartFailed(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	pending := helperapi.PanelListenPending{ID: "l0123456789abcde", From: "all", To: "local", Expires: time.Now().Unix() + 120, User: "admin"}
	e.helper.respond(helperapi.ActionPanelListenStatus, helperapi.PanelListenStatus{Scope: "all", Port: 28443, Pending: &pending})
	e.helper.fail(helperapi.ActionPanelListenConfirm, &helperapi.Error{Code: helperapi.CodePanelListenRestartFailed,
		Params: map[string]any{"detail": "systemd is not running"}})
	listened := e.published(events.SystemPanelListen)
	admin.expect(admin.do("POST", "/api/v1/settings/panel-listen/confirm", map[string]any{"id": pending.ID}), 409,
		helperapi.CodePanelListenRestartFailed)
	if q := sentAs[helperapi.PanelListenConfirmRequest](t, e, helperapi.ActionPanelListenConfirm); !strings.HasPrefix(q.Client, "127.0.0.1:") {
		t.Fatalf("the connection was not passed on: %+v", q)
	}
	var result string
	if err := e.db.QueryRow(`SELECT result FROM audit_log WHERE action = 'settings.panel_listen_confirm'`).Scan(&result); err != nil ||
		result != helperapi.CodePanelListenRestartFailed {
		t.Fatalf("audit %q %v", result, err)
	}
	if len(listened()) != 1 {
		t.Fatal("not announced")
	}
}

// Reached through SSH tunnels, every administrator is 127.0.0.1: failures
// from a loopback connection without forwarding headers neither count
// toward nor are refused by the address throttle, so a local process
// cannot keep everyone from signing in. The user's own lock still
// engages. With a forwarding header, or outside that scope, the address
// counts as before.
func TestTunnelScopeThrottle(t *testing.T) {
	e := newEnv(t)
	e.setupAdmin("admin")
	core.SetTunnelScope(true)
	t.Cleanup(func() { core.SetTunnelScope(false) })
	local := e.client()
	for i := range 50 {
		if r := e.bearer("cairn_not-a-token", "GET", "/api/v1/system/overview", nil); r.status != 401 {
			t.Fatalf("bad token: %d %s", r.status, r.code())
		}
		// A new name each time: only the address could add them up.
		local.expect(local.login(fmt.Sprintf("ghost%d", i), "definitely wrong"), 401, "auth.invalid_credentials")
	}
	c := e.client()
	c.expect(c.login("admin", pw), 200, "")
	// The user's lock: wrong passwords for admin from a browser it never
	// signed in from.
	other := e.client()
	for range 5 {
		other.expect(other.login("admin", "definitely wrong"), 401, "auth.invalid_credentials")
	}
	other.expect(other.login("admin", pw), 429, "auth.rate_limited")
	// Forwarded through a proxy on this machine: the address counts.
	fw := e.client()
	for i := range 5 {
		fw.expect(fw.do("POST", "/api/v1/auth/login", map[string]any{"username": fmt.Sprintf("fwd%d", i), "password": "x"},
			"X-Forwarded-For", "203.0.113.9"), 401, "auth.invalid_credentials")
	}
	fw.expect(fw.do("POST", "/api/v1/auth/login", map[string]any{"username": "fwd9", "password": "x"}, "X-Forwarded-For", "203.0.113.9"), 429,
		"auth.rate_limited")

	// Scope all: as before, the address locks.
	core.SetTunnelScope(false)
	for range 5 {
		e.bearer("cairn_not-a-token", "GET", "/api/v1/system/overview", nil)
	}
	late := e.client()
	late.expect(late.login("admin", pw), 429, "auth.rate_limited")
}

// The address throttle of tunnel scope (none for the loopback) holds
// together with sign-in limits from the security settings: with 3 free
// failures and a first wait of 10 minutes, the loopback is still never
// locked as an address, while a user name locks after 3 failures for 10
// minutes, and an address forwarded by a proxy after 3.
func TestTunnelScopeThrottleWithSettings(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.setSecurity(map[string]any{secset.SignInFreeFailures: 3, secset.SignInLockBase: 600})
	core.SetTunnelScope(true)
	t.Cleanup(func() { core.SetTunnelScope(false) })
	local := e.client()
	for i := range 20 {
		local.expect(local.login(fmt.Sprintf("ghost%d", i), "definitely wrong"), 401, "auth.invalid_credentials")
	}
	other := e.client()
	for range 3 {
		other.expect(other.login("admin", "definitely wrong"), 401, "auth.invalid_credentials")
	}
	r := other.expect(other.login("admin", pw), 429, "auth.rate_limited")
	if s, _ := r.params()["retryAfterSeconds"].(float64); s < 590 || s > 600 {
		t.Fatalf("the user name's wait: %v", r.params())
	}
	fw := e.client()
	for i := range 3 {
		fw.expect(fw.do("POST", "/api/v1/auth/login", map[string]any{"username": fmt.Sprintf("fwd%d", i), "password": "x"},
			"X-Forwarded-For", "203.0.113.9"), 401, "auth.invalid_credentials")
	}
	fw.expect(fw.do("POST", "/api/v1/auth/login", map[string]any{"username": "fwd9", "password": "x"}, "X-Forwarded-For", "203.0.113.9"), 429,
		"auth.rate_limited")
}
