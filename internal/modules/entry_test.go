// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// entered is the answer to a visit of the entry path.
type entered struct {
	status   int
	location string
	cookies  []*http.Cookie
}

// enter opens the entry path the way a browser does (the jar keeps the
// cookie), without following the redirect.
func (c *client) enter(path string) entered {
	c.e.t.Helper()
	hc := *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := hc.Get(c.e.srv.URL + path)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return entered{status: res.StatusCode, location: res.Header.Get("Location"), cookies: res.Cookies()}
}

// hidden checks that a request got the gate's plain 404: no JSON, nothing
// that names the panel.
func hidden(t *testing.T, what string, r reply) {
	t.Helper()
	if r.status != http.StatusNotFound || len(r.body) != 0 || strings.Contains(strings.ToLower(r.raw), "cairn") || strings.Contains(r.raw, "{") {
		t.Fatalf("%s: %d %q", what, r.status, r.raw)
	}
}

// entryEvents collects the entry changes published from now on.
func (e *env) entryEvents() func() []events.Event {
	var mu sync.Mutex
	var got []events.Event
	e.bus.Subscribe(func(ev events.Event) {
		if ev.Type == events.SecurityEntryChanged {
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

// With an entry path, the panel answers a browser only once it has been
// there: everything else, the public metadata included, gets a plain 404.
// API tokens pass without it.
func TestEntryGateHidesThePanel(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "script", "permissions": []string{"system.read"}, "expiresInDays": 1}), 201, "")
	token, _ := created.body["token"].(string)
	if token == "" {
		t.Fatalf("token: %v", created.body)
	}
	e.gate.Set("hiddenpanel7")

	anon := e.client()
	for _, p := range []string{"/api/v1/meta", "/api/v1/auth/me", "/", "/login", "/api/v1/nope", "/hiddenpanel", "/hiddenpanel7x", "/Hiddenpanel7"} {
		hidden(t, p, anon.do("GET", p, nil))
	}
	hidden(t, "sign-in", anon.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}))
	// The administrator's session alone does not open it either: its
	// browser has no entry cookie yet.
	hidden(t, "session without the entry", admin.do("GET", "/api/v1/auth/me", nil))

	// A token: the API answers as ever; outside the API, or with a bad
	// token, the gate's 404 (never the API's 401).
	bot := e.client()
	bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+token), 200, "")
	hidden(t, "token outside the API", bot.do("GET", "/", nil, "Authorization", "Bearer "+token))
	hidden(t, "bad token", bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer cairn_nope"))

	// The entry: a cookie and on to the panel, the query kept (the setup
	// link's token).
	for _, p := range []string{"/hiddenpanel7", "/hiddenpanel7/"} {
		res := anon.enter(p + "?token=abc")
		if res.status != http.StatusSeeOther || res.location != "/?token=abc" {
			t.Fatalf("%s: %d %q", p, res.status, res.location)
		}
		var c *http.Cookie
		for _, k := range res.cookies {
			if k.Name == entry.CookieName {
				c = k
			}
		}
		if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge < 86400 {
			t.Fatalf("%s: cookie %+v", p, c)
		}
	}
	if res := anon.enter("/hiddenpanel7"); res.location != "/" {
		t.Fatalf("without a query: %q", res.location)
	}
	if r := anon.do("GET", "/api/v1/meta", nil); r.status != 200 || r.body["version"] == nil {
		t.Fatalf("meta through the entry: %d %v", r.status, r.body)
	}
	// Only GET and HEAD at the entry.
	hidden(t, "POST to the entry", e.client().do("POST", "/hiddenpanel7", nil))

	// The administrator's browser comes through the entry and works on.
	admin.enter("/hiddenpanel7")
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
}

// Changing the entry path (administrators, step-up) takes effect at once:
// the old path and every cookie given for it stop working, the browser that
// made the change gets a cookie for the new one in the same answer. The
// audit log and the notification say that it changed, never what to.
func TestEntryChangeInvalidatesOldCookies(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.gate.Set("firstentry1")
	admin.enter("/firstentry1")
	other := e.client()
	other.enter("/firstentry1")
	other.expect(other.do("GET", "/api/v1/meta", nil), 200, "")
	changes := e.entryEvents()

	if got := admin.expect(admin.do("GET", "/api/v1/settings/entry", nil), 200, "").body["entry"]; got != "firstentry1" {
		t.Fatalf("entry: %v", got)
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": "second_Entry-2"}), 403, "auth.step_up_required")
	admin.elevate("")
	for value, rule := range map[string]string{
		"short": "entry", "has space": "entry", "a/b/c/d/e": "entry", "über-entry": "entry", strings.Repeat("x", 65): "entry",
		"settings": "entry_reserved", "Messages": "entry_reserved", "databases": "entry_reserved", "assets": "entry_reserved",
	} {
		r := admin.expect(admin.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": value}), 400, "validation.invalid")
		if r.params()["field"] != "entry" || r.params()["rule"] != rule {
			t.Errorf("%q: %v", value, r.params())
		}
	}
	if e.helper.called(helperapi.ActionSetEntry) {
		t.Fatal("a refused value reached the helper")
	}

	r := admin.expect(admin.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": "second_Entry-2"}), 200, "")
	if r.body["entry"] != "second_Entry-2" || !strings.Contains(string(e.helper.requests[helperapi.ActionSetEntry]), `"second_Entry-2"`) {
		t.Fatalf("change: %v, helper got %s", r.body, e.helper.requests[helperapi.ActionSetEntry])
	}
	// The administrator's browser took the new cookie with the answer.
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
	// The other browser's cookie is worthless now, and so is the old path.
	hidden(t, "old cookie", other.do("GET", "/api/v1/meta", nil))
	if res := e.client().enter("/firstentry1"); res.status != http.StatusNotFound {
		t.Fatalf("old path: %d", res.status)
	}
	other.enter("/second_Entry-2")
	other.expect(other.do("GET", "/api/v1/meta", nil), 200, "")

	// The record: that it changed, by whom, never the path.
	audit := admin.expect(admin.do("GET", "/api/v1/audit?action=settings.entry", nil), 200, "")
	if !strings.Contains(audit.raw, `"enabled":true`) || strings.Contains(audit.raw, "second_Entry") || strings.Contains(audit.raw, "firstentry") {
		t.Fatalf("audit: %s", audit.raw)
	}
	ev := changes()
	if len(ev) != 1 || ev[0].Level != events.Warning || ev[0].Params["user"] != "admin" || ev[0].Params["enabled"] != true {
		t.Fatalf("events: %+v", ev)
	}
	for _, v := range ev[0].Params {
		if s, ok := v.(string); ok && strings.Contains(s, "Entry") {
			t.Fatalf("the event names the path: %+v", ev[0])
		}
	}

	// Removing it opens the panel to everyone again; the answer takes the
	// cookie back.
	r = admin.expect(admin.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": ""}), 200, "")
	if r.body["entry"] != "" || e.gate.Path() != "" {
		t.Fatalf("off: %v", r.body)
	}
	e.client().expect(e.client().do("GET", "/api/v1/meta", nil), 200, "")

	// A helper that fails leaves the entry as it was.
	e.gate.Set("third_entry3")
	admin.enter("/third_entry3")
	admin.elevate("")
	e.helper.err = &helperapi.Error{Code: helperapi.CodeUnavailable}
	admin.expect(admin.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": "fourth_entry4"}), 502, "helper.unavailable")
	e.helper.err = nil
	if e.gate.Path() != "third_entry3" {
		t.Fatalf("after a failed change: %q", e.gate.Path())
	}
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
}

// Only administrators see or set the entry path, and only from a browser
// session: an API token with every permission cannot.
func TestEntrySettingsAreForAdministrators(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "ops", "password": pw, "role": "operator"}), 201, "")
	ops := e.client()
	ops.expect(ops.login("ops", pw), 200, "")
	ops.expect(ops.do("GET", "/api/v1/settings/entry", nil), 403, "auth.forbidden")
	ops.expect(ops.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": "opsentry1"}), 403, "auth.forbidden")

	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "all", "permissions": []string{"settings.read", "settings.manage"}, "expiresInDays": 1}), 201, "")
	bot := e.client()
	auth := "Bearer " + created.body["token"].(string)
	bot.expect(bot.do("GET", "/api/v1/settings/entry", nil, "Authorization", auth), 403, "auth.forbidden")
	bot.expect(bot.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": "botentry1"}, "Authorization", auth), 403, "auth.forbidden")
	if e.helper.called(helperapi.ActionSetEntry) {
		t.Fatal("the helper was asked")
	}
}

// An installation upgraded from a version without the entry path has none:
// it stays open as before, and the overview recommends one to the
// administrators (not to operators).
func TestUpgradeWithoutEntryStaysOpenWithNotice(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	anon := e.client()
	if r := anon.do("GET", "/api/v1/meta", nil); r.status != 200 {
		t.Fatalf("meta without an entry: %d", r.status)
	}
	notices := func(c *client) []any {
		var ov struct {
			Notices []any `json:"notices"`
		}
		r := c.expect(c.do("GET", "/api/v1/overview", nil), 200, "")
		_ = json.Unmarshal([]byte(r.raw), &ov)
		return ov.Notices
	}
	n := findCode(notices(admin), "panel.entry_off")
	if n == nil || n["status"] != "warn" || n["route"] != "settings" {
		t.Fatalf("notice: %v", notices(admin))
	}
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "ops", "password": pw, "role": "operator"}), 201, "")
	ops := e.client()
	ops.expect(ops.login("ops", pw), 200, "")
	if slices.Contains(codesOf(notices(ops)), "panel.entry_off") {
		t.Fatal("an operator is asked to set the entry")
	}
	// With an entry set, no notice.
	e.gate.Set("someentry9")
	admin.enter("/someentry9")
	if slices.Contains(codesOf(notices(admin)), "panel.entry_off") {
		t.Fatal("notice with an entry set")
	}
}
