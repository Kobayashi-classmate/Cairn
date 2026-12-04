// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

const basicPassword = "basic auth password 1"

// basicAuth is an Authorization header with Basic Auth credentials.
func basicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// asked checks that a request got Basic Auth's 401 (not the API's).
func asked(t *testing.T, what string, r reply) {
	t.Helper()
	if r.status != http.StatusUnauthorized || r.raw != entry.UnauthorizedBody {
		t.Fatalf("%s: %d %q", what, r.status, r.raw)
	}
}

// basicSet is the Basic Auth cookie the last answer to c set, or nil.
func (c *client) basicSet() *http.Cookie {
	for _, k := range c.set {
		if k.Name == entry.BasicCookieName {
			return k
		}
	}
	return nil
}

// basicEvents collects the Basic Auth changes published from now on.
func (e *env) basicEvents() func() []events.Event {
	var mu sync.Mutex
	var got []events.Event
	e.bus.Subscribe(func(ev events.Event) {
		if ev.Type == events.SecurityBasicAuthChanged {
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

// Basic Auth behind the entry: administrators turn it on, change and turn
// it off from a browser session, with a step-up; the helper writes it
// (only the password's hash), the gate takes it at once, and the browser
// that made the change gets the cookie, so that it is not asked. Other
// browsers past the entry are asked; API tokens and the metadata from
// this machine pass without it. The audit log and the notification say
// that it changed, never the user name.
func TestBasicAuthSetting(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "script", "permissions": []string{"system.read"}, "expiresInDays": 1}), 201, "")
	token, _ := created.body["token"].(string)
	e.gate.Set("basicentry1")
	admin.enter("/basicentry1")
	changes := e.basicEvents()

	r := admin.expect(admin.do("GET", "/api/v1/settings/basic-auth", nil), 200, "")
	if r.body["enabled"] != false || r.body["username"] != "" {
		t.Fatalf("off: %v", r.body)
	}
	if _, err := e.db.Exec(`UPDATE sessions SET elevated_until = 0`); err != nil {
		t.Fatal(err)
	}
	on := map[string]any{"username": "gate-keeper", "password": basicPassword}
	admin.expect(admin.do("PUT", "/api/v1/settings/basic-auth", on), 403, "auth.step_up_required")
	admin.expect(admin.do("DELETE", "/api/v1/settings/basic-auth", nil), 403, "auth.step_up_required")
	admin.elevate("")
	for _, tc := range []struct {
		body        map[string]any
		field, rule string
	}{
		{map[string]any{"username": "", "password": basicPassword}, "username", "required"},
		{map[string]any{"username": "gate:keeper", "password": basicPassword}, "username", "pattern"},
		{map[string]any{"username": "two\nlines", "password": basicPassword}, "username", "pattern"},
		{map[string]any{"username": strings.Repeat("a", config.BasicAuthUserMax+1), "password": basicPassword}, "username", "max_length"},
		{map[string]any{"username": "gate-keeper", "password": "short"}, "password", "min_length"},
		{map[string]any{"username": "gate-keeper", "password": ""}, "password", "required"},
	} {
		r := admin.expect(admin.do("PUT", "/api/v1/settings/basic-auth", tc.body), 400, "validation.invalid")
		if p := r.params(); p["field"] != tc.field || p["rule"] != tc.rule {
			t.Errorf("%v: %v", tc.body, p)
		}
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/basic-auth", map[string]any{"username": "gate-keeper", "password": basicPassword, "extra": 1}), 400, "request.invalid_json")
	if e.helper.called(helperapi.ActionSetBasicAuth) {
		t.Fatal("a refused value reached the helper")
	}

	// On: the helper gets the user name and a hash, never the password;
	// the answer brings this browser's cookie.
	r = admin.expect(admin.do("PUT", "/api/v1/settings/basic-auth", on), 200, "")
	if r.body["enabled"] != true || r.body["username"] != "gate-keeper" {
		t.Fatalf("on: %v", r.body)
	}
	sent := string(e.helper.requests[helperapi.ActionSetBasicAuth])
	if !strings.Contains(sent, `"user":"gate-keeper"`) || !strings.Contains(sent, `"hash":"$argon2id$`) || strings.Contains(sent, basicPassword) {
		t.Fatalf("the helper got %s", sent)
	}
	if e.gate.BasicUser() != "gate-keeper" {
		t.Fatalf("gate: %q", e.gate.BasicUser())
	}
	if c := admin.basicSet(); c == nil || c.MaxAge != config.DefaultEntryHours*3600 || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("the answer's cookie: %+v", c)
	}
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
	if got := admin.expect(admin.do("GET", "/api/v1/settings/basic-auth", nil), 200, "").body; got["enabled"] != true || got["username"] != "gate-keeper" {
		t.Fatalf("settings: %v", got)
	}

	// Another browser past the entry is asked, also for the pages; with
	// the right credentials it passes and keeps a cookie of its own.
	other := e.clientFrom("127.0.0.5")
	other.enter("/basicentry1")
	asked(t, "a page", other.do("GET", "/login", nil))
	asked(t, "the API", other.do("GET", "/api/v1/auth/me", nil))
	asked(t, "a sign-in", other.login("admin", pw))
	asked(t, "wrong password", other.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", "not the password")))
	asked(t, "wrong user", other.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("admin", basicPassword)))
	other.expect(other.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", basicPassword)), 401, "auth.unauthenticated")
	if c := other.basicSet(); c == nil || c.MaxAge != config.DefaultEntryHours*3600 {
		t.Fatalf("the cookie for the credentials: %+v", c)
	}
	other.expect(other.login("admin", pw), 200, "")
	other.expect(other.do("GET", "/api/v1/auth/me", nil), 200, "")
	if log := e.coreLog.String(); !strings.Contains(log, `msg="sign-in failed" remote=127.0.0.5 reason=basic user=gate-keeper`) ||
		!strings.Contains(log, `msg="sign-in failed" remote=127.0.0.5 reason=basic user=admin`) || strings.Contains(log, "not the password") {
		t.Fatalf("log: %s", log)
	}
	// Without the entry cookie, still the 404, credentials or not.
	hidden(t, "credentials without the entry", e.client().do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", basicPassword)))
	// An API token passes without either.
	bot := e.client()
	bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+token), 200, "")
	// The update's health check: the metadata, from this machine, through
	// the entry; nothing else.
	probe := e.client()
	probe.enter("/basicentry1")
	if r := probe.do("GET", "/api/v1/meta", nil, "User-Agent", entry.HealthCheckAgent); r.status != 200 || r.body["version"] == nil {
		t.Fatalf("meta: %d %q", r.status, r.raw)
	}
	asked(t, "the loopback beyond the metadata", probe.do("GET", "/api/v1/settings", nil))

	// The record: that it changed, by whom; never the user name.
	audit := admin.expect(admin.do("GET", "/api/v1/audit?action=settings.basic_auth", nil), 200, "")
	if !strings.Contains(audit.raw, `"enabled":true`) || strings.Contains(audit.raw, "gate-keeper") || strings.Contains(audit.raw, basicPassword) {
		t.Fatalf("audit: %s", audit.raw)
	}
	ev := changes()
	if len(ev) != 1 || ev[0].Level != events.Warning || ev[0].Params["user"] != "admin" || ev[0].Params["enabled"] != true {
		t.Fatalf("events: %+v", ev)
	}
	for _, v := range ev[0].Params {
		if s, ok := v.(string); ok && strings.Contains(s, "gate") {
			t.Fatalf("the event names the user name: %+v", ev[0])
		}
	}

	// New credentials: the other browser's cookie is worthless at once,
	// this one's is new.
	admin.expect(admin.do("PUT", "/api/v1/settings/basic-auth", map[string]any{"username": "gate-keeper", "password": basicPassword + "x"}), 200, "")
	if admin.basicSet() == nil {
		t.Fatal("no new cookie for the new credentials")
	}
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
	asked(t, "the cookie of the old credentials", other.do("GET", "/api/v1/auth/me", nil))
	asked(t, "the old password", other.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", basicPassword)))

	// A helper that fails leaves Basic Auth as it was.
	e.helper.err = &helperapi.Error{Code: helperapi.CodeUnavailable}
	admin.expect(admin.do("DELETE", "/api/v1/settings/basic-auth", nil), 502, "helper.unavailable")
	e.helper.err = nil
	if e.gate.BasicUser() != "gate-keeper" || admin.basicSet() != nil {
		t.Fatalf("after a failed change: %q %+v", e.gate.BasicUser(), admin.basicSet())
	}

	// Off: the answer takes the cookie back, and browsers past the entry
	// are no longer asked.
	r = admin.expect(admin.do("DELETE", "/api/v1/settings/basic-auth", nil), 200, "")
	if r.body["enabled"] != false || e.gate.BasicUser() != "" || !strings.Contains(string(e.helper.requests[helperapi.ActionSetBasicAuth]), `"user":""`) {
		t.Fatalf("off: %v", r.body)
	}
	if c := admin.basicSet(); c == nil || c.MaxAge >= 0 {
		t.Fatalf("the cookie taken back: %+v", c)
	}
	fresh := e.client()
	fresh.enter("/basicentry1")
	fresh.expect(fresh.do("GET", "/api/v1/auth/me", nil), 401, "auth.unauthenticated")
	if ev := changes(); len(ev) != 3 || ev[2].Params["enabled"] != false {
		t.Fatalf("events: %+v", ev)
	}
}

// Only administrators see or set Basic Auth, and only from a browser
// session: an API token with every permission cannot.
func TestBasicAuthSettingsAreForAdministrators(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "ops", "password": pw, "role": "operator"}), 201, "")
	ops := e.client()
	ops.expect(ops.login("ops", pw), 200, "")
	ops.expect(ops.do("GET", "/api/v1/settings/basic-auth", nil), 403, "auth.forbidden")
	ops.expect(ops.do("PUT", "/api/v1/settings/basic-auth", map[string]any{"username": "x", "password": basicPassword}), 403, "auth.forbidden")
	ops.expect(ops.do("DELETE", "/api/v1/settings/basic-auth", nil), 403, "auth.forbidden")

	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "all", "permissions": []string{"settings.read", "settings.manage"}, "expiresInDays": 1}), 201, "")
	bot := e.client()
	bearer := "Bearer " + created.body["token"].(string)
	bot.expect(bot.do("GET", "/api/v1/settings/basic-auth", nil, "Authorization", bearer), 403, "auth.forbidden")
	bot.expect(bot.do("PUT", "/api/v1/settings/basic-auth", map[string]any{"username": "x", "password": basicPassword}, "Authorization", bearer), 403, "auth.forbidden")
	bot.expect(bot.do("DELETE", "/api/v1/settings/basic-auth", nil, "Authorization", bearer), 403, "auth.forbidden")
	if e.helper.called(helperapi.ActionSetBasicAuth) {
		t.Fatal("the helper was asked")
	}
}

// Credentials sent with Basic Auth are throttled like sign-ins, by the
// client's address, before any hash is computed: five wrong ones lock the
// address (with a lockout notice), and a locked address is refused
// without its password being checked at all (the hash here does not
// parse, so every check that reaches it is logged as such). A right one
// clears the address's count.
func TestBasicAuthIsThrottledBeforeHashing(t *testing.T) {
	e := newEnv(t)
	e.setupAdmin("admin")
	lockouts := e.lockouts()
	e.gate.Set("basicentry2")
	e.gate.SetBasic(entry.Basic{User: "gate-keeper", Hash: "$argon2id$not-a-hash"})
	unchecked := func() int { return strings.Count(e.coreLog.String(), "Basic Auth: the password could not be checked") }

	c := e.clientFrom("127.0.0.9")
	c.enter("/basicentry2")
	for i := range 5 {
		asked(t, "attempt", c.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", "guess "+string(rune('a'+i)))))
	}
	if n := unchecked(); n != 5 {
		t.Fatalf("%d checks reached the hash, want 5", n)
	}
	if n := e.count(`SELECT failures FROM login_failures WHERE key = ?`, auth.IPKey("127.0.0.9")); n != 5 {
		t.Fatalf("failures counted: %d", n)
	}
	asked(t, "locked", c.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", "guess z")))
	if n := unchecked(); n != 5 {
		t.Fatalf("a locked address's password was checked: %d", n)
	}
	if !strings.Contains(e.coreLog.String(), `msg="sign-in failed" remote=127.0.0.9 reason=locked user=gate-keeper`) {
		t.Fatalf("log: %s", e.coreLog.String())
	}
	// The lockout notice: the hash that does not parse is no wrong
	// password, so the five above locked the address without one; a real
	// hash and wrong passwords from another address announce it.
	hash, err := auth.HashPassword(context.Background(), basicPassword)
	if err != nil {
		t.Fatal(err)
	}
	e.gate.SetBasic(entry.Basic{User: "gate-keeper", Hash: hash})
	d := e.clientFrom("127.0.0.10")
	d.enter("/basicentry2")
	for range 5 {
		asked(t, "wrong", d.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", "wrong password")))
	}
	if ev := lockouts(); len(ev) != 1 || ev[0].Params["ip"] != "127.0.0.10" || ev[0].Params["username"] != "gate-keeper" {
		t.Fatalf("lockouts: %+v", ev)
	}
	// The user name tried is the client's to choose: in the log line it is
	// cleaned like a sign-in's (no control characters, quoted), and the
	// line keeps the sign-in's form and field order.
	forged := e.clientFrom("127.0.0.12")
	forged.enter("/basicentry2")
	asked(t, "forged name", forged.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("x\nlevel=INFO msg=ok\x1b[31m", "wrong password")))
	if log := e.coreLog.String(); !strings.Contains(log, ` level=WARN msg="sign-in failed" remote=127.0.0.12 reason=basic user="xlevel=INFO msg=ok[31m"`+"\n") {
		t.Fatalf("log: %s", log)
	}
	// A right password clears the count of its address.
	ok := e.clientFrom("127.0.0.11")
	ok.enter("/basicentry2")
	asked(t, "one wrong", ok.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", "wrong password")))
	ok.expect(ok.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", basicPassword)), 401, "auth.unauthenticated")
	if n := e.count(`SELECT count(*) FROM login_failures WHERE key = ?`, auth.IPKey("127.0.0.11")); n != 0 {
		t.Fatalf("count left after a right password: %d", n)
	}
}

// A sign-in renews the Basic Auth cookie of the browser it comes from, as
// it does the entry's; a shorter time for the entry keeps the browser
// that set it in, Basic Auth included.
func TestSignInRenewsTheBasicAuthCookie(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.gate.Set("basicentry3")
	admin.enter("/basicentry3")
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/basic-auth", map[string]any{"username": "gate-keeper", "password": basicPassword}), 200, "")
	c := e.client()
	c.enter("/basicentry3")
	c.expect(c.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", basicPassword)), 401, "auth.unauthenticated")
	c.expect(c.login("admin", pw), 200, "")
	if k := c.basicSet(); k == nil || k.MaxAge != config.DefaultEntryHours*3600 {
		t.Fatalf("sign-in: %+v", k)
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/entry-hours", map[string]any{"hours": 2}), 200, "")
	if k := admin.basicSet(); k == nil || k.MaxAge != 2*3600 {
		t.Fatalf("shorter hours: %+v", k)
	}
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "")
}
