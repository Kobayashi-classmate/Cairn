// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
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

// hidden checks that a request got the gate's answer of the default
// style: nginx's 404, no JSON, nothing that names the panel, none of the
// panel's headers and no cookie.
func hidden(t *testing.T, what string, r reply) {
	t.Helper()
	if r.status != http.StatusNotFound || len(r.body) != 0 || strings.Contains(strings.ToLower(r.raw), "cairn") || strings.Contains(r.raw, "{") ||
		r.raw != entry.NginxNotFound || r.header.Get("Server") != "nginx" || r.header.Get("Set-Cookie") != "" {
		t.Fatalf("%s: %d %q %v", what, r.status, r.raw, r.header)
	}
	for _, k := range api.SecurityHeaderNames {
		if r.header.Get(k) != "" {
			t.Fatalf("%s: the panel's %s: %v", what, k, r.header)
		}
	}
}

// panelHeaders checks that an answer past the gate has all of the
// panel's security headers.
func panelHeaders(t *testing.T, what string, r reply) {
	t.Helper()
	for _, k := range api.SecurityHeaderNames {
		if r.header.Get(k) == "" {
			t.Fatalf("%s: no %s: %v", what, k, r.header)
		}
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
// there: everything else, the public metadata included, gets a 404.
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
	for _, p := range []string{"/api/v1/meta", "/api/v1/branding/logo", "/api/v1/auth/me", "/", "/login", "/api/v1/nope", "/hiddenpanel", "/hiddenpanel7x", "/Hiddenpanel7"} {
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
		if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != config.DefaultEntryHours*3600 {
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

// entrySet is the entry cookie the last answer to c set, or nil.
func (c *client) entrySet() *http.Cookie {
	for _, k := range c.set {
		if k.Name == entry.CookieName {
			return k
		}
	}
	return nil
}

// How long a browser keeps access through the entry: administrators set it
// with a step-up, the helper writes it, the gate takes it at once and the
// audit log records it (never the path). The browser that changed it gets
// a cookie for the new time in the same answer, so that a shorter time does
// not shut it out on the spot.
func TestEntryHoursSetting(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.gate.Set("hoursentry1")
	admin.enter("/hoursentry1")
	r := admin.expect(admin.do("GET", "/api/v1/settings/entry", nil), 200, "")
	if r.body["entry"] != "hoursentry1" || r.body["hours"] != float64(config.DefaultEntryHours) {
		t.Fatalf("settings: %v", r.body)
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/entry-hours", map[string]any{"hours": 3}), 403, "auth.step_up_required")
	admin.elevate("")
	for _, h := range []int{0, -1, config.EntryHoursMax + 1, 100000} {
		r := admin.expect(admin.do("PUT", "/api/v1/settings/entry-hours", map[string]any{"hours": h}), 400, "validation.invalid")
		p := r.params()
		if p["field"] != "hours" || p["rule"] != "range" || p["min"] != float64(1) || p["max"] != float64(720) {
			t.Errorf("%d: %v", h, p)
		}
	}
	for _, body := range []map[string]any{{"hours": "3"}, {"hours": 1.5}, {"hours": 3, "entry": "hoursentry1"}} {
		admin.expect(admin.do("PUT", "/api/v1/settings/entry-hours", body), 400, "request.invalid_json")
	}
	if e.helper.called(helperapi.ActionSetEntryHours) {
		t.Fatal("a refused value reached the helper")
	}

	r = admin.expect(admin.do("PUT", "/api/v1/settings/entry-hours", map[string]any{"hours": 3}), 200, "")
	if r.body["hours"] != float64(3) || !strings.Contains(string(e.helper.requests[helperapi.ActionSetEntryHours]), `"hours":3`) {
		t.Fatalf("change: %v, helper got %s", r.body, e.helper.requests[helperapi.ActionSetEntryHours])
	}
	if e.gate.Hours() != 3 || e.gate.Path() != "hoursentry1" {
		t.Fatalf("gate: %q %d", e.gate.Path(), e.gate.Hours())
	}
	if c := admin.entrySet(); c == nil || c.MaxAge != 3*3600 {
		t.Fatalf("the answer's entry cookie: %+v", c)
	}
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
	if admin.entrySet() != nil {
		t.Fatal("an ordinary request renewed the entry cookie")
	}
	if r := admin.expect(admin.do("GET", "/api/v1/settings/entry", nil), 200, ""); r.body["hours"] != float64(3) {
		t.Fatalf("settings after the change: %v", r.body)
	}
	audit := admin.expect(admin.do("GET", "/api/v1/audit?action=settings.entry_hours", nil), 200, "")
	if !strings.Contains(audit.raw, `"hours":3`) || strings.Contains(audit.raw, "hoursentry") {
		t.Fatalf("audit: %s", audit.raw)
	}

	// A new entry path keeps the hours.
	admin.expect(admin.do("PUT", "/api/v1/settings/entry", map[string]any{"entry": "hoursentry2"}), 200, "")
	if c := admin.entrySet(); c == nil || c.MaxAge != 3*3600 || e.gate.Hours() != 3 {
		t.Fatalf("after a new path: %+v, %d hours", c, e.gate.Hours())
	}

	// A helper that fails leaves the hours as they were.
	e.helper.err = &helperapi.Error{Code: helperapi.CodeUnavailable}
	admin.expect(admin.do("PUT", "/api/v1/settings/entry-hours", map[string]any{"hours": 8}), 502, "helper.unavailable")
	e.helper.err = nil
	if e.gate.Hours() != 3 || admin.entrySet() != nil {
		t.Fatalf("after a failed change: %d hours, cookie %+v", e.gate.Hours(), admin.entrySet())
	}

	// Operators and API tokens cannot.
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "ops", "password": pw, "role": "operator"}), 201, "")
	ops := e.client()
	ops.enter("/hoursentry2")
	ops.expect(ops.login("ops", pw), 200, "")
	ops.expect(ops.do("PUT", "/api/v1/settings/entry-hours", map[string]any{"hours": 5}), 403, "auth.forbidden")
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "all", "permissions": []string{"settings.read", "settings.manage"}, "expiresInDays": 1}), 201, "")
	bot := e.client()
	bot.expect(bot.do("PUT", "/api/v1/settings/entry-hours", map[string]any{"hours": 5}, "Authorization", "Bearer "+created.body["token"].(string)), 403, "auth.forbidden")
	if e.gate.Hours() != 3 {
		t.Fatalf("hours: %d", e.gate.Hours())
	}
}

// The first-run setup and every sign-in renew the entry cookie of the
// browser that came through the entry: its access starts anew with the
// session. A failed sign-in, the first of two steps and ordinary requests
// set none, and with no entry path there is none to set.
func TestSignInRenewsTheEntryCookie(t *testing.T) {
	e := newEnv(t)
	e.gate.Set("signinentry1")
	e.gate.SetHours(5)
	token, err := auth.CreateSetupToken(context.Background(), e.db, auth.SetupTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	admin := e.client()
	admin.enter("/signinentry1?token=" + token)
	admin.expect(admin.do("POST", "/api/v1/setup", map[string]any{"token": token, "username": "admin", "password": pw, "locale": "en"}), 200, "")
	if c := admin.entrySet(); c == nil || c.MaxAge != 5*3600 {
		t.Fatalf("setup: %+v", c)
	}
	admin.expect(admin.do("GET", "/api/v1/overview", nil), 200, "")
	if admin.entrySet() != nil {
		t.Fatal("an ordinary request renewed the entry cookie")
	}

	c := e.client()
	c.enter("/signinentry1")
	c.expect(c.login("admin", "not the password"), 401, "auth.invalid_credentials")
	if c.entrySet() != nil {
		t.Fatal("a failed sign-in renewed the entry cookie")
	}
	c.expect(c.login("admin", pw), 200, "")
	if k := c.entrySet(); k == nil || k.MaxAge != 5*3600 {
		t.Fatalf("sign-in: %+v", k)
	}

	// Two steps: the cookie comes with the second.
	admin.elevate("")
	begin := admin.expect(admin.do("POST", "/api/v1/me/totp/begin", nil), 200, "")
	conf := admin.expect(admin.do("POST", "/api/v1/me/totp/confirm", map[string]any{"code": totp(t, begin.body["secret"].(string), -30*time.Second)}), 200, "")
	codes, _ := conf.body["recoveryCodes"].([]any)
	d := e.client()
	d.enter("/signinentry1")
	first := d.expect(d.login("admin", pw), 200, "")
	if first.body["mfaRequired"] != true || d.entrySet() != nil {
		t.Fatalf("first step: %v %+v", first.body, d.entrySet())
	}
	d.expect(d.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": first.body["mfaToken"], "recoveryCode": codes[0]}), 200, "")
	if k := d.entrySet(); k == nil || k.MaxAge != 5*3600 {
		t.Fatalf("second step: %+v", k)
	}

	// Without an entry path, no entry cookie at all.
	e.gate.Set("")
	plain := e.client()
	first = plain.expect(plain.login("admin", pw), 200, "")
	plain.expect(plain.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": first.body["mfaToken"], "recoveryCode": codes[1]}), 200, "")
	if plain.entrySet() != nil {
		t.Fatalf("sign-in without an entry: %+v", plain.entrySet())
	}
}

// The answer to whoever did not come through the entry is the security
// setting security.unentered_response, followed from the next request on
// without a restart; the answers past the gate keep the panel's headers
// whatever it is. Plain HTTP to the panel's port gets nothing.
func TestUnenteredAnswerFollowsTheSetting(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.gate.Set("hiddenpanel7")
	admin.enter("/hiddenpanel7")
	anon := e.client()
	hidden(t, "default", anon.do("GET", "/api/v1/meta", nil))
	panelHeaders(t, "the administrator", admin.expect(admin.do("GET", "/api/v1/settings/security", nil), 200, ""))

	set := func(style string) {
		t.Helper()
		admin.elevate("")
		r := admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.UnenteredResponse: style}}), 200, "")
		panelHeaders(t, "the change", r)
	}
	set(entry.StylePlain)
	if r := anon.do("GET", "/api/v1/meta", nil); r.status != 404 || r.raw != entry.PlainNotFound || r.header.Get("Server") != "" ||
		r.header.Get("Content-Security-Policy") != "" || r.header.Get("Strict-Transport-Security") != "" {
		t.Fatalf("plain: %d %q %v", r.status, r.raw, r.header)
	}
	set(entry.StyleClose)
	res, err := anon.hc.Get(e.srv.URL + "/api/v1/meta")
	if err == nil {
		_ = res.Body.Close()
		t.Fatalf("close: answered %s", res.Status)
	}
	// The panel itself goes on as ever.
	panelHeaders(t, "past the gate", admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, ""))
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.UnenteredResponse: nil}}), 200, "")
	hidden(t, "back to the default", anon.do("GET", "/api/v1/meta", nil))
	// An option the setting does not have is refused.
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.UnenteredResponse: "apache"}}), 400, "settings.security_invalid")

	// Plain HTTP to the TLS port: closed without a byte.
	conn, err := net.Dial("tcp", e.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\n\r\n")
	got, err := io.ReadAll(conn)
	var ne net.Error
	if len(got) != 0 || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("plain HTTP: %q %v", got, err)
	}
}
