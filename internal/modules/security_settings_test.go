// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// securityEvents collects the security settings' changes published from
// now on.
func (e *env) securityEvents() func() []events.Event {
	var mu sync.Mutex
	var got []events.Event
	e.bus.Subscribe(func(ev events.Event) {
		if ev.Type == events.SecuritySettingsChanged {
			mu.Lock()
			got = append(got, ev)
			mu.Unlock()
		}
	})
	return func() []events.Event {
		mu.Lock()
		defer mu.Unlock()
		return append([]events.Event(nil), got...)
	}
}

// securityAudit returns the settings.security entries, oldest first, as
// "result params".
func securityAudit(t *testing.T, e *env) []string {
	t.Helper()
	rows, err := e.db.Query(`SELECT result, params FROM audit_log WHERE action = 'settings.security' ORDER BY id`)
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

// securityItem finds a setting in an answer of the security settings.
func securityItem(t *testing.T, r reply, key string) map[string]any {
	t.Helper()
	items, _ := r.body["items"].([]any)
	for _, it := range items {
		if m, _ := it.(map[string]any); m["key"] == key {
			return m
		}
	}
	t.Fatalf("no %s in %v", key, r.body)
	return nil
}

// The security settings: listed with their values, defaults and ranges;
// changed from a re-authenticated browser session only, strictly typed,
// all or none, each change audited and notified with its old and new
// value; null puts a setting back to its default; a request that changes
// nothing is neither audited nor notified.
func TestSecuritySettingsAPI(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	changes := e.securityEvents()

	r := admin.expect(admin.do("GET", "/api/v1/settings/security", nil), 200, "")
	items, _ := r.body["items"].([]any)
	defs := secset.PanelDefs()
	if len(items) != len(defs) {
		t.Fatalf("items %v", r.body)
	}
	for i, d := range defs {
		if it, _ := items[i].(map[string]any); it["key"] != d.Key {
			t.Fatalf("item %d is %v, want %s", i, it["key"], d.Key)
		}
	}
	raw, _ := json.Marshal(items[0])
	if want := `{"changed":false,"default":7200,"group":"sessions","key":"security.session_idle","kind":"duration","max":86400,"maxItems":null,"min":300,"name":"session_idle","options":null,"stricter":"lower","value":7200}`; string(raw) != want {
		t.Fatalf("first item %s, want %s", raw, want)
	}

	// A step-up route: refused without a fresh re-authentication, and
	// always to API tokens.
	idle := map[string]any{"values": map[string]any{secset.SessionIdle: 3600}}
	admin.expect(admin.do("PUT", "/api/v1/settings/security", idle), 403, "auth.step_up_required")
	admin.elevate("")
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"settings.manage", "settings.read"}, "expiresInDays": 1}), 201, "")
	token, _ := created.body["token"].(string)
	bot := e.client()
	bot.expect(bot.do("GET", "/api/v1/settings/security", nil, "Authorization", "Bearer "+token), 200, "")
	bot.expect(bot.do("PUT", "/api/v1/settings/security", idle, "Authorization", "Bearer "+token), 403, "auth.step_up_required")

	for _, tc := range []struct {
		name   string
		values map[string]any
		key    string
		rule   string
		min    float64
		max    float64
		other  string
	}{
		{"unknown key", map[string]any{"security.nope": 1}, "security.nope", secset.RuleUnknown, 0, 0, ""},
		{"short name", map[string]any{"session_idle": 3600}, "session_idle", secset.RuleUnknown, 0, 0, ""},
		{"string", map[string]any{secset.SessionIdle: "3600"}, secset.SessionIdle, secset.RuleType, 0, 0, ""},
		{"fraction", map[string]any{secset.SessionIdle: 3600.5}, secset.SessionIdle, secset.RuleType, 0, 0, ""},
		{"boolean", map[string]any{secset.SessionIdle: true}, secset.SessionIdle, secset.RuleType, 0, 0, ""},
		{"object", map[string]any{secset.SessionIdle: map[string]any{"seconds": 3600}}, secset.SessionIdle, secset.RuleType, 0, 0, ""},
		{"too short", map[string]any{secset.SessionIdle: 299}, secset.SessionIdle, secset.RuleRange, 300, 86400, ""},
		{"too long", map[string]any{secset.StepUpWindow: 3601}, secset.StepUpWindow, secset.RuleRange, 60, 3600, ""},
		{"huge", map[string]any{secset.SessionIdle: 1e300}, secset.SessionIdle, secset.RuleRange, 300, 86400, ""},
		{"negative", map[string]any{secset.SessionIdle: -7200}, secset.SessionIdle, secset.RuleRange, 300, 86400, ""},
		// Each value fits, together they do not: none is stored.
		{"conflict", map[string]any{secset.SessionIdle: 7200, secset.SessionAbsolute: 3600, secset.StepUpWindow: 120},
			secset.SessionIdle, secset.RuleConflict, 0, 0, secset.SessionAbsolute},
		{"conflict with the stored value", map[string]any{secset.SessionIdle: 86400}, secset.SessionIdle, secset.RuleConflict, 0, 0, secset.SessionAbsolute},
	} {
		r := admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": tc.values}), 400, "settings.security_invalid")
		p := r.params()
		if p["key"] != tc.key || p["name"] != strings.TrimPrefix(tc.key, "security.") || p["rule"] != tc.rule ||
			p["min"] != tc.min || p["max"] != tc.max || p["other"] != tc.other {
			t.Errorf("%s: %v", tc.name, p)
		}
	}
	// A conflict names both settings by their full keys (the settings page
	// marks both fields).
	r = admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.SessionAbsolute: 3600}}),
		400, "settings.security_invalid")
	if p := r.params(); p["rule"] != secset.RuleConflict || p["key"] != "security.session_idle" || p["other"] != "security.session_absolute" {
		t.Fatalf("conflict: %v", p)
	}
	for _, body := range []map[string]any{{"values": map[string]any{}}, {"values": nil}, {}} {
		if r := admin.expect(admin.do("PUT", "/api/v1/settings/security", body), 400, "validation.invalid"); r.params()["field"] != "values" {
			t.Errorf("%v: %v", body, r.params())
		}
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.SessionIdle: 3600}, "extra": 1}), 400, "request.invalid_json")
	var n int
	_ = e.db.QueryRow(`SELECT count(*) FROM kv WHERE key LIKE 'security.%' AND key != 'security.step_up'`).Scan(&n)
	if n != 0 || len(changes()) != 0 {
		t.Fatalf("refused values left %d rows, %d events", n, len(changes()))
	}
	refused := securityAudit(t, e)
	if len(refused) != 13 || !strings.HasPrefix(refused[0], `settings.security_invalid {"key":"security.nope","rule":"unknown"}`) {
		t.Fatalf("audit of the refused values: %q", refused)
	}

	// A change: stored, answered, audited, notified.
	r = admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.SessionIdle: 3600, secset.StepUpWindow: nil}}), 200, "")
	if it := securityItem(t, r, secset.SessionIdle); it["value"] != float64(3600) || it["changed"] != true || it["default"] != float64(7200) {
		t.Fatalf("after the change: %v", it)
	}
	if it := securityItem(t, r, secset.StepUpWindow); it["value"] != float64(600) || it["changed"] != false {
		t.Fatalf("the default asked for: %v", it)
	}
	if got := e.settings.Lifetimes(); got.Idle != time.Hour {
		t.Fatalf("lifetimes %+v", got)
	}
	log := securityAudit(t, e)
	if len(log) != 14 || log[13] != `ok {"changes":[{"key":"security.session_idle","kind":"duration","new":3600,"old":7200,"reset":false}]}` {
		t.Fatalf("audit: %q", log)
	}
	ev := changes()
	if len(ev) != 1 || ev[0].Level != events.Warning || ev[0].Params["user"] != "admin" || ev[0].Params["ip"] == "" || ev[0].Params["source"] != "web" {
		t.Fatalf("events: %+v", ev)
	}
	if raw, _ := json.Marshal(ev[0].Params["changes"]); string(raw) != `[{"key":"security.session_idle","kind":"duration","new":3600,"old":7200,"reset":false}]` {
		t.Fatalf("the event's changes: %s", raw)
	}

	// The same values again: nothing changes, nothing is recorded.
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.SessionIdle: 3600}}), 200, "")
	if len(securityAudit(t, e)) != 14 || len(changes()) != 1 {
		t.Fatal("a request that changed nothing was recorded")
	}

	// Back to the default.
	r = admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.SessionIdle: nil}}), 200, "")
	if it := securityItem(t, r, secset.SessionIdle); it["value"] != float64(7200) || it["changed"] != false {
		t.Fatalf("reset: %v", it)
	}
	if log := securityAudit(t, e); log[len(log)-1] != `ok {"changes":[{"key":"security.session_idle","kind":"duration","new":7200,"old":3600,"reset":true}]}` {
		t.Fatalf("audit of the reset: %q", log)
	}
	if ev := changes(); len(ev) != 2 {
		t.Fatalf("events: %+v", ev)
	}
}

// Lowering the idle timeout ends the sessions idle for longer at once,
// not the one that made the change, which was just used.
func TestLoweringTheIdleTimeoutKeepsTheAdministrator(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	other := e.client()
	other.expect(other.login("admin", pw), 200, "")
	other.expect(other.do("GET", "/api/v1/auth/me", nil), 200, "")
	if _, err := e.db.Exec(`UPDATE sessions SET last_seen_at = ? WHERE id != (SELECT id FROM sessions ORDER BY created_at, rowid LIMIT 1)`,
		time.Now().Add(-10*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.SessionIdle: 300}}), 200, "")
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
	admin.expect(admin.do("GET", "/api/v1/me/sessions", nil), 200, "")
	other.expect(other.do("GET", "/api/v1/auth/me", nil), 401, "auth.session_expired")
}

// A sign-in gets the absolute timeout in force: its cookie lasts that
// long, and so does its session, which a longer setting later does not
// extend. A re-authentication lasts the step-up window in force when it
// is granted.
func TestSessionsTakeTheSettingsInForce(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{
		secset.SessionIdle: 1800, secset.SessionAbsolute: 3600, secset.StepUpWindow: 120}}), 200, "")

	c := e.client()
	c.expect(c.login("admin", pw), 200, "")
	var cookie bool
	for _, k := range c.set {
		if k.Name == auth.CookieName {
			cookie = true
			if k.MaxAge != 3600 {
				t.Fatalf("cookie MaxAge %d, want 3600", k.MaxAge)
			}
		}
	}
	if !cookie {
		t.Fatal("no session cookie")
	}
	var created, expires int64
	if err := e.db.QueryRow(`SELECT created_at, expires_at FROM sessions ORDER BY created_at DESC, rowid DESC LIMIT 1`).Scan(&created, &expires); err != nil {
		t.Fatal(err)
	}
	if expires-created != 3600 {
		t.Fatalf("the session was given %ds", expires-created)
	}

	c.elevate("")
	me := c.expect(c.do("GET", "/api/v1/auth/me", nil), 200, "")
	until, _ := me.body["elevatedUntil"].(float64)
	if d := int64(until) - time.Now().Unix(); d < 110 || d > 120 {
		t.Fatalf("step-up for %ds, want 120", d)
	}
	// Longer settings: the re-authentication and the session keep the
	// ends they were given.
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{
		secset.SessionAbsolute: 7 * 24 * 3600, secset.StepUpWindow: 3600}}), 200, "")
	if again := c.expect(c.do("GET", "/api/v1/auth/me", nil), 200, ""); again.body["elevatedUntil"] != until {
		t.Fatalf("elevatedUntil moved from %v to %v", until, again.body["elevatedUntil"])
	}
	if _, err := e.db.Exec(`UPDATE sessions SET created_at = created_at - 3601, last_seen_at = ?, expires_at = expires_at - 3601`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	c.expect(c.do("GET", "/api/v1/auth/me", nil), 401, "auth.session_expired")
}

// What the command line writes to the database reaches the running panel
// with its next read; a stored value that does not fit is ignored.
func TestSecuritySettingsReload(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := e.db.Exec(`INSERT INTO kv(key, value) VALUES('security.session_idle', '900'), ('security.step_up_window', '5')`); err != nil {
		t.Fatal(err)
	}
	if err := e.settings.LoadSecurity(context.Background(), e.db, log); err != nil {
		t.Fatal(err)
	}
	r := admin.expect(admin.do("GET", "/api/v1/settings/security", nil), 200, "")
	if it := securityItem(t, r, secset.SessionIdle); it["value"] != float64(900) || it["changed"] != true {
		t.Fatalf("idle: %v", it)
	}
	if it := securityItem(t, r, secset.StepUpWindow); it["value"] != float64(600) || it["changed"] != false {
		t.Fatalf("an ignored value: %v", it)
	}
	if lt := e.settings.Lifetimes(); lt.Idle != 15*time.Minute || lt.StepUp != 10*time.Minute {
		t.Fatalf("lifetimes %+v", lt)
	}

	// The periodic read, until the context ends.
	if _, err := e.db.Exec(`DELETE FROM kv WHERE key LIKE 'security.%'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.settings.WatchSecurity(ctx, e.db, 10*time.Millisecond, e.bus, log); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for e.settings.Lifetimes().Idle != 2*time.Hour {
		if time.Now().After(deadline) {
			t.Fatal("the periodic read did not take the change")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

// A change made outside the panel (cairn security defaults) is found by
// the periodic read and notified as from the console, without a user or
// an address, and not audited again (the command line audits it). A
// change made through the API is not found again by the next read.
func TestConsoleChangesAreNotified(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	changes := e.securityEvents()
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.SessionIdle: 3600}}), 200, "")

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.settings.WatchSecurity(ctx, e.db, 5*time.Millisecond, e.bus, log); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(200 * time.Millisecond)
	if ev := changes(); len(ev) != 1 {
		t.Fatalf("the API's change was found again: %+v", ev)
	}

	// As cairn security defaults session_idle does it.
	if _, err := e.db.Exec(`DELETE FROM kv WHERE key = 'security.session_idle'`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(changes()) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the console's change was not notified")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	ev := changes()
	if len(ev) != 2 {
		t.Fatalf("events: %+v", ev)
	}
	console := ev[1]
	if console.Level != events.Warning || console.Params["source"] != "console" || console.Params["user"] != nil || console.Params["ip"] != nil {
		t.Fatalf("the console's event: %+v", console)
	}
	if raw, _ := json.Marshal(console.Params["changes"]); string(raw) != `[{"key":"security.session_idle","kind":"duration","new":7200,"old":3600,"reset":false}]` {
		t.Fatalf("its changes: %s", raw)
	}
	if e.settings.Lifetimes().Idle != 2*time.Hour {
		t.Fatal("the panel did not take the change")
	}
	if n := len(securityAudit(t, e)); n != 1 {
		t.Fatalf("%d audit entries, want only the API's", n)
	}

	// The message reads for both origins, in both languages.
	for loc, sec := range map[string]string{"en": "s", "zh-CN": " \u79d2"} {
		web := e.notifier.Render(loc, ev[0]).Body
		cli := e.notifier.Render(loc, console).Body
		if !strings.Contains(web, "admin") || !strings.Contains(web, "security.session_idle 7200"+sec+" -> 3600"+sec) ||
			!strings.Contains(cli, "cairn security defaults") || !strings.Contains(cli, "security.session_idle 3600"+sec+" -> 7200"+sec) ||
			strings.Contains(cli, "admin ") || strings.Contains(web+cli, "<no value>") || web == cli {
			t.Errorf("%s:\n%s\n%s", loc, web, cli)
		}
	}
}
