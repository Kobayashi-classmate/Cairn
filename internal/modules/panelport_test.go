// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
)

// Panel access is a firewall change like SSH access: step-up protected,
// checked before it reaches the helper, audited, and announced to every
// administrator once it is confirmed.
func TestFirewallPanelAccess(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	pending := helperapi.FirewallPending{ID: "x0123456789abcde", Expires: time.Now().Add(-time.Second).Unix() + helperapi.FirewallConfirmSeconds,
		Kind: "panel.access"}
	e.helper.respond(helperapi.ActionFirewallPanelAccess, helperapi.FirewallChange{Pending: &pending})
	closed := map[string]any{"mode": "closed"}
	admin.expect(admin.do("PUT", "/api/v1/firewall/panel-access", closed), 403, "auth.step_up_required")
	admin.elevate("")
	for _, bad := range []map[string]any{
		{"mode": "nobody"},
		{"mode": "sources"},
		{"mode": "sources", "sources": []string{"not an address"}},
		{"mode": "closed", "sources": []string{"203.0.113.9"}},
	} {
		admin.expect(admin.do("PUT", "/api/v1/firewall/panel-access", bad), 400, "validation.invalid")
	}
	if e.helper.called(helperapi.ActionFirewallPanelAccess) {
		t.Fatal("an invalid request reached the helper")
	}
	res := admin.expect(admin.do("PUT", "/api/v1/firewall/panel-access",
		map[string]any{"mode": "sources", "sources": []string{" 203.0.113.9 ", "198.51.100.0/24"}}), 200, "")
	if res.obj("pending")["id"] != pending.ID {
		t.Fatalf("change %v", res.body)
	}
	if q := sentAs[helperapi.FirewallPanelAccess](t, e, helperapi.ActionFirewallPanelAccess); q.Mode != "sources" ||
		len(q.Sources) != 2 || q.Sources[0] != "203.0.113.9" {
		t.Fatalf("sent %+v", q)
	}
	var params string
	if err := e.db.QueryRow(`SELECT params FROM audit_log WHERE action = 'firewall.panel_access'`).Scan(&params); err != nil ||
		!strings.Contains(params, `"mode":"sources"`) || !strings.Contains(params, "203.0.113.9, 198.51.100.0/24") {
		t.Fatalf("audit %q %v", params, err)
	}
	// The helper refuses a setting that keeps this browser out.
	e.helper.fail(helperapi.ActionFirewallPanelAccess, &helperapi.Error{Code: helperapi.CodeFirewallPanelSelf, Params: map[string]any{"address": "127.0.0.1"}})
	admin.expect(admin.do("PUT", "/api/v1/firewall/panel-access", closed), 400, helperapi.CodeFirewallPanelSelf)

	// Confirmed: announced, with who may reach the panel now.
	limited, opened := e.published(events.FirewallPanelLimited), e.published(events.FirewallPanelOpened)
	e.helper.respond(helperapi.ActionFirewallStatus, helperapi.FirewallStatus{Enabled: true, Pending: &pending, PanelPort: 28443,
		PanelPorts: []int{28443}, PanelAccess: helperapi.FirewallPanelAccess{Mode: "sources", Sources: []string{"203.0.113.9"}}})
	admin.expect(admin.do("POST", "/api/v1/firewall/confirm", map[string]any{"id": pending.ID}), 200, "")
	if ev := limited(); len(ev) != 1 || ev[0].Level != events.Warning || ev[0].Params["user"] != "admin" ||
		ev[0].Params["ports"] != "28443" || ev[0].Params["sources"] != "203.0.113.9" {
		t.Fatalf("events %+v", ev)
	}
	if len(opened()) != 0 {
		t.Fatal("opened announced")
	}
}

// testPort is the port the test server takes connections on.
func testPort(t *testing.T, e *env) int {
	t.Helper()
	u, err := url.Parse(e.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// Moving the panel takes the manage permission and a step-up, is audited,
// and answers with the token; the token confirms the move without a
// session, but only over the new port, and the move is announced then.
func TestPanelPortMove(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	here := testPort(t, e)
	e.helper.respond(helperapi.ActionPanelPortStatus, helperapi.PanelPortStatus{Port: 28443})
	if r := admin.expect(admin.do("GET", "/api/v1/settings/panel-port", nil), 200, ""); r.body["port"] != float64(28443) || r.body["pending"] != nil {
		t.Fatalf("status %v", r.body)
	}
	e.helper.respond(helperapi.ActionPanelPortRandom, helperapi.PanelPortRandom{Port: 31234})
	if r := admin.expect(admin.do("GET", "/api/v1/settings/panel-port/random", nil), 200, ""); r.body["port"] != float64(31234) {
		t.Fatalf("random %v", r.body)
	}

	token := strings.Repeat("t", 43)
	pending := helperapi.PanelPortPending{ID: "p0123456789abcde", OldPort: 28443, NewPort: here, Expires: time.Now().Unix() + 120, User: "admin"}
	e.helper.respond(helperapi.ActionPanelPortSet, helperapi.PanelPortChange{Pending: pending, Token: token})
	move := map[string]any{"port": here}
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-port", move), 403, "auth.step_up_required")
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-port", map[string]any{"port": 80}), 400, helperapi.CodePanelPortInvalid)
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-port", map[string]any{"port": 0}), 400, "validation.invalid")
	if e.helper.called(helperapi.ActionPanelPortSet) {
		t.Fatal("an invalid request reached the helper")
	}
	r := admin.expect(admin.do("PUT", "/api/v1/settings/panel-port", move), 200, "")
	if r.body["token"] != token || r.obj("pending")["id"] != pending.ID {
		t.Fatalf("move %v", r.body)
	}
	if q := sentAs[helperapi.PanelPortRequest](t, e, helperapi.ActionPanelPortSet); q.Port != here {
		t.Fatalf("sent %+v", q)
	}
	var params string
	if err := e.db.QueryRow(`SELECT params FROM audit_log WHERE action = 'settings.panel_port' AND result = 'ok'`).Scan(&params); err != nil ||
		!strings.Contains(params, `"port":`+strconv.Itoa(here)) || !strings.Contains(params, `"old":28443`) || strings.Contains(params, token) {
		t.Fatalf("audit %q %v", params, err)
	}
	e.helper.fail(helperapi.ActionPanelPortSet, &helperapi.Error{Code: helperapi.CodePanelPortInUse, Params: map[string]any{"port": 31000, "by": "listener"}})
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-port", map[string]any{"port": 31000}), 409, helperapi.CodePanelPortInUse)

	// The confirmation: a page without a session at the new address.
	moved := e.client()
	confirm := map[string]any{"id": pending.ID, "token": token}
	e.helper.respond(helperapi.ActionPanelPortStatus, helperapi.PanelPortStatus{Port: here, Pending: &pending})
	moved.expect(moved.do("POST", "/api/v1/settings/panel-port/confirm", confirm, "X-Cairn-Request", ""), 403, "request.csrf_failed")
	moved.expect(moved.do("POST", "/api/v1/settings/panel-port/confirm", map[string]any{"id": pending.ID, "token": "short"}), 409,
		helperapi.CodePanelPortNoPending)
	moved.expect(moved.do("POST", "/api/v1/settings/panel-port/confirm", map[string]any{"id": "p000000000000000", "token": token}), 409,
		helperapi.CodePanelPortNoPending)
	// Not over the new port.
	elsewhere := pending
	elsewhere.NewPort = here + 1
	e.helper.respond(helperapi.ActionPanelPortStatus, helperapi.PanelPortStatus{Port: here, Pending: &elsewhere})
	moved.expect(moved.do("POST", "/api/v1/settings/panel-port/confirm", confirm), 409, helperapi.CodePanelPortElsewhere)
	if e.helper.called(helperapi.ActionPanelPortConfirm) {
		t.Fatal("a confirmation reached the helper")
	}
	changed := e.published(events.SystemPanelPort)
	e.helper.respond(helperapi.ActionPanelPortStatus, helperapi.PanelPortStatus{Port: here, Pending: &pending})
	e.helper.respond(helperapi.ActionPanelPortConfirm, pending)
	moved.expect(moved.do("POST", "/api/v1/settings/panel-port/confirm", confirm), 200, "")
	if q := sentAs[helperapi.PanelPortConfirmRequest](t, e, helperapi.ActionPanelPortConfirm); q.ID != pending.ID || q.Token != token {
		t.Fatalf("sent %+v", q)
	}
	if ev := changed(); len(ev) != 1 || ev[0].Level != events.Warning || ev[0].Params["user"] != "admin" || ev[0].Params["port"] != here ||
		ev[0].Params["old"] != 28443 {
		t.Fatalf("events %+v", ev)
	}
	var who string
	if err := e.db.QueryRow(`SELECT username FROM audit_log WHERE action = 'settings.panel_port_confirm'`).Scan(&who); err != nil || who != "admin" {
		t.Fatalf("audit %q %v", who, err)
	}
	// Gone (confirmed, or rolled back meanwhile).
	e.helper.fail(helperapi.ActionPanelPortConfirm, &helperapi.Error{Code: helperapi.CodePanelPortNoPending})
	moved.expect(moved.do("POST", "/api/v1/settings/panel-port/confirm", confirm), 409, helperapi.CodePanelPortNoPending)

	// Others may look, not move.
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	op := e.client()
	op.expect(op.login("oper", pw), 200, "")
	op.expect(op.do("GET", "/api/v1/settings/panel-port/random", nil), 403, "auth.forbidden")
	op.expect(op.do("PUT", "/api/v1/settings/panel-port", move), 403, "auth.forbidden")
}

// A move that was rolled back is reported once, by the process that runs
// after it (a rollback restarts cairn-web): announced and audited as the
// system's; one from long ago (the first start after an upgrade) is not.
func TestPanelPortRollbackReported(t *testing.T) {
	e := newEnv(t)
	m := &core.Module{DB: e.db, Helper: e.helper, Events: e.bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rolled := e.published(events.SystemPanelPortRolledBack)
	ctx := context.Background()
	old := helperapi.PanelPortRollback{ID: "p00000000000000a", At: time.Now().Add(-time.Hour).Unix(), OldPort: 28443, NewPort: 31000}
	e.helper.respond(helperapi.ActionPanelPortStatus, helperapi.PanelPortStatus{Port: 28443, LastRollback: &old})
	m.CheckPanelPort(ctx)
	if n := len(rolled()); n != 0 {
		t.Fatalf("an old rollback was announced: %d", n)
	}
	recent := helperapi.PanelPortRollback{ID: "p00000000000000b", At: time.Now().Unix(), OldPort: 28443, NewPort: 31500, User: "admin"}
	e.helper.respond(helperapi.ActionPanelPortStatus, helperapi.PanelPortStatus{Port: 28443, LastRollback: &recent})
	for range 3 {
		m.CheckPanelPort(ctx)
		// A later process (cairn-web restarted again) reports nothing more.
		m = &core.Module{DB: e.db, Helper: e.helper, Events: e.bus, Log: m.Log}
	}
	if ev := rolled(); len(ev) != 1 || ev[0].Level != events.Warning || ev[0].Params["port"] != 28443 || ev[0].Params["unconfirmed"] != 31500 {
		t.Fatalf("events %+v", ev)
	}
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'settings.panel_port_rollback' AND source = 'system'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit %d %v", n, err)
	}
}
