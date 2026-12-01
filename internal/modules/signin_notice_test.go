// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
)

// signIns collects the sign-in events published from now on.
func (e *env) signIns() func() []events.Event {
	var mu sync.Mutex
	var got []events.Event
	e.bus.Subscribe(func(ev events.Event) {
		if ev.Type == events.SecurityLogin || ev.Type == events.SecurityLoginNewDevice || ev.Type == events.SecurityLoginNewNetwork {
			mu.Lock()
			got = append(got, ev)
			mu.Unlock()
		}
	})
	return func() []events.Event {
		mu.Lock()
		defer mu.Unlock()
		out := append([]events.Event(nil), got...)
		got = nil
		return out
	}
}

// A sign-in from a browser the account has not signed in from is announced
// at warning level, which channels with the default minimum level receive,
// with the address and the browser; from a known one at info level. The
// browser of first-run setup is known.
func TestSignInFromNewBrowserWarns(t *testing.T) {
	e := newEnv(t)
	admin := e.setup("admin")
	signIns := e.signIns()

	// Back on the browser setup was done in: nothing new.
	admin.expect(admin.do("POST", "/api/v1/auth/logout", nil), 204, "")
	admin.expect(admin.login("admin", pw), 200, "")
	if ev := signIns(); len(ev) != 1 || ev[0].Type != events.SecurityLogin || ev[0].Level != events.Info || ev[0].Params["ip"] != "127.0.0.1" {
		t.Fatalf("after setup: %+v", ev)
	}

	// Another browser: a warning, with where from and which browser.
	const ua = "Mozilla/5.0 (X11; Linux x86_64) TestBrowser/1.0"
	other := e.clientFrom("127.0.4.1")
	other.expect(other.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, "User-Agent", ua), 200, "")
	ev := signIns()
	if len(ev) != 1 || ev[0].Type != events.SecurityLoginNewDevice || ev[0].Level != events.Warning ||
		ev[0].Params["username"] != "admin" || ev[0].Params["ip"] != "127.0.4.1" || ev[0].Params["device"] != ua {
		t.Fatalf("new browser: %+v", ev)
	}
	for _, loc := range []string{"en", "zh-CN"} {
		msg := e.notifier.Render(loc, ev[0])
		if msg.Level != "warning" || !strings.Contains(msg.Body, "127.0.4.1") || !strings.Contains(msg.Body, ua) || !strings.Contains(msg.Body, "admin") {
			t.Errorf("%s message: %+v", loc, msg)
		}
	}
	// Without a User-Agent, the message leaves the browser out.
	bare := events.Event{Type: events.SecurityLoginNewDevice, Level: events.Warning, Params: map[string]any{"username": "admin", "ip": "127.0.4.1", "device": ""}}
	for _, loc := range []string{"en", "zh-CN"} {
		if body := e.notifier.Render(loc, bare).Body; strings.Contains(body, "()") || strings.Contains(body, "\uff08\uff09") || strings.Contains(body, "no value") {
			t.Errorf("%s message without a browser: %s", loc, body)
		}
	}

	// That browser is known now.
	other.expect(other.do("POST", "/api/v1/auth/logout", nil), 204, "")
	other.expect(other.login("admin", pw), 200, "")
	if ev := signIns(); len(ev) != 1 || ev[0].Type != events.SecurityLogin || ev[0].Level != events.Info {
		t.Fatalf("second sign-in: %+v", ev)
	}

	// Known for one account, it is new for another.
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "eve", "password": pw, "role": "auditor"}), 201, "")
	other.expect(other.login("eve", pw), 200, "")
	if ev := signIns(); len(ev) != 1 || ev[0].Type != events.SecurityLoginNewDevice || ev[0].Params["username"] != "eve" {
		t.Fatalf("other account: %+v", ev)
	}

	// The second step of a two-step sign-in announces it the same way.
	admin.elevate("")
	secret, _ := admin.expect(admin.do("POST", "/api/v1/me/totp/begin", nil), 200, "").body["secret"].(string)
	admin.expect(admin.do("POST", "/api/v1/me/totp/confirm", map[string]any{"code": totp(t, secret, 0)}), 200, "")
	signIns()
	third := e.clientFrom("127.0.4.2")
	token := third.expect(third.login("admin", pw), 200, "").body["mfaToken"].(string)
	third.expect(third.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": token, "code": totp(t, secret, 30*time.Second)}), 200, "")
	if ev := signIns(); len(ev) != 1 || ev[0].Type != events.SecurityLoginNewDevice || ev[0].Params["ip"] != "127.0.4.2" {
		t.Fatalf("two-step sign-in: %+v", ev)
	}
}

// from is a copy of the browser (its cookies and keys as they are now)
// connecting from another address.
func (c *client) from(ip string) *client {
	moved := c.e.clientFrom(ip)
	u, err := url.Parse(c.e.srv.URL)
	if err != nil {
		c.e.t.Fatal(err)
	}
	moved.hc.Jar.SetCookies(u, c.hc.Jar.Cookies(u))
	moved.key, moved.device = c.key, c.device
	return moved
}

// A sign-in from a known browser, but from a network (the /24 of an IPv4
// address, the /64 of an IPv6 one) the account did not sign in from in the
// last 90 days, is announced at warning level with the address and the
// network. First-run setup counts as a sign-in from its network; failed
// sign-ins do not; a new browser is announced as such.
func TestSignInFromNewNetworkWarns(t *testing.T) {
	e := newEnv(t)
	admin := e.setup("admin") // from 127.0.0.1
	signIns := e.signIns()
	only := func(what string, typ string, level events.Level, ip string) events.Event {
		t.Helper()
		ev := signIns()
		if len(ev) != 1 || ev[0].Type != typ || ev[0].Level != level || ev[0].Params["ip"] != ip || ev[0].Params["username"] != "admin" {
			t.Fatalf("%s: %+v", what, ev)
		}
		return ev[0]
	}

	// The first sign-in after setup, where it was done: nothing new.
	admin.expect(admin.do("POST", "/api/v1/auth/logout", nil), 204, "")
	admin.expect(admin.login("admin", pw), 200, "")
	only("after setup", events.SecurityLogin, events.Info, "127.0.0.1")

	// The same browser from another network.
	away := admin.from("127.0.7.9")
	away.expect(away.login("admin", pw), 200, "")
	ev := only("new network", events.SecurityLoginNewNetwork, events.Warning, "127.0.7.9")
	if ev.Params["network"] != "127.0.7.0/24" {
		t.Fatalf("network: %+v", ev.Params)
	}
	for _, loc := range []string{"en", "zh-CN"} {
		msg := e.notifier.Render(loc, ev)
		if msg.Level != "warning" || !strings.Contains(msg.Body, "127.0.7.9") || !strings.Contains(msg.Body, "127.0.7.0/24") ||
			!strings.Contains(msg.Body, "admin") || msg.Title == "" || strings.Contains(msg.Title+msg.Body, "no value") {
			t.Errorf("%s message: %+v", loc, msg)
		}
	}
	// Another address of that network, and that network again: no news.
	near := admin.from("127.0.7.200")
	near.expect(near.login("admin", pw), 200, "")
	only("same network", events.SecurityLogin, events.Info, "127.0.7.200")
	admin.expect(admin.login("admin", pw), 200, "")
	only("back home", events.SecurityLogin, events.Info, "127.0.0.1")

	// A failed sign-in does not make a network known.
	tried := admin.from("127.0.8.1")
	tried.expect(tried.login("admin", "wrong password 1234"), 401, "auth.invalid_credentials")
	tried.expect(tried.login("admin", pw), 200, "")
	only("after a failure", events.SecurityLoginNewNetwork, events.Warning, "127.0.8.1")

	// Sign-ins older than 90 days are not remembered.
	if _, err := e.db.Exec(`UPDATE audit_log SET ts = ts - 91 * 86400 WHERE action LIKE 'auth.%'`); err != nil {
		t.Fatal(err)
	}
	near.expect(near.login("admin", pw), 200, "")
	only("90 days later", events.SecurityLoginNewNetwork, events.Warning, "127.0.7.200")

	// A new browser is announced once, as a new browser.
	other := e.clientFrom("127.0.9.1")
	other.expect(other.login("admin", pw), 200, "")
	only("new browser", events.SecurityLoginNewDevice, events.Warning, "127.0.9.1")

	// The second step of a two-step sign-in compares the same way.
	admin.elevate("")
	secret, _ := admin.expect(admin.do("POST", "/api/v1/me/totp/begin", nil), 200, "").body["secret"].(string)
	admin.expect(admin.do("POST", "/api/v1/me/totp/confirm", map[string]any{"code": totp(t, secret, -30*time.Second)}), 200, "")
	signIns()
	mfa := admin.from("127.0.10.1")
	token := mfa.expect(mfa.login("admin", pw), 200, "").body["mfaToken"].(string)
	mfa.expect(mfa.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": token, "code": totp(t, secret, 0)}), 200, "")
	only("two-step sign-in", events.SecurityLoginNewNetwork, events.Warning, "127.0.10.1")
	token = mfa.expect(mfa.login("admin", pw), 200, "").body["mfaToken"].(string)
	mfa.expect(mfa.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": token, "code": totp(t, secret, 30*time.Second)}), 200, "")
	only("two-step sign-in again", events.SecurityLogin, events.Info, "127.0.10.1")
}

// failedSignIn matches the log line of a failed sign-in as a tool such as
// fail2ban would: the address right after the fixed message.
var failedSignIn = regexp.MustCompile(`(?m)^time=\S+ level=WARN msg="` + regexp.QuoteMeta(core.FailedSignInMessage) + `" remote=(\S+) reason=(\S+) user=(.*)$`)

func failedSignInLines(log string) []string {
	var out []string
	for _, m := range failedSignIn.FindAllStringSubmatch(log, -1) {
		out = append(out, strings.Join(m[1:], " "))
	}
	return out
}

// Every failed sign-in is one line in cairn-web's log with the client's
// address in a fixed place, which nothing the client sends can move;
// never with the password or the code.
func TestFailedSignInsAreLogged(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	// Signing in is not a failed sign-in.
	ok := e.clientFrom("127.0.5.3")
	ok.expect(ok.login("admin", pw), 200, "")
	c := e.clientFrom("127.0.5.1")
	const wrong = "wrong password 1234"
	c.expect(c.login("admin", wrong), 401, "auth.invalid_credentials")
	c.expect(c.login("ghost", wrong), 401, "auth.invalid_credentials")
	c.expect(c.login(`x" remote=10.9.9.9 reason=code user=y`, wrong), 401, "auth.invalid_credentials")
	c.expect(c.login("x\nremote=10.9.9.9", wrong), 401, "auth.invalid_credentials")
	c.expect(c.login("admin", wrong), 401, "auth.invalid_credentials")
	// Five failures lock the address: refused unchecked, logged as such.
	c.expect(c.login("admin", pw), 429, "auth.rate_limited")

	// A wrong second step.
	admin.elevate("")
	secret, _ := admin.expect(admin.do("POST", "/api/v1/me/totp/begin", nil), 200, "").body["secret"].(string)
	admin.expect(admin.do("POST", "/api/v1/me/totp/confirm", map[string]any{"code": totp(t, secret, 0)}), 200, "")
	d := e.clientFrom("127.0.5.2")
	token := d.expect(d.login("admin", pw), 200, "").body["mfaToken"].(string)
	code := totp(t, secret, 10*time.Minute)
	d.expect(d.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": token, "code": code}), 400, "auth.mfa_invalid_code")
	d.expect(d.do("POST", "/api/v1/auth/login/mfa", map[string]any{"mfaToken": token, "recoveryCode": "aaaa-bbbb"}), 400, "auth.mfa_invalid_code")
	// Failing step-up in a signed-in session is not a failed sign-in.
	admin.expect(admin.do("POST", "/api/v1/auth/elevate", map[string]any{"code": code}), 400, "auth.mfa_invalid_code")

	log := e.coreLog.String()
	want := []string{
		"127.0.5.1 credentials admin",
		"127.0.5.1 credentials ghost",
		`127.0.5.1 credentials "x\" remote=10.9.9.9 reason=code user=y"`,
		`127.0.5.1 credentials "xremote=10.9.9.9"`,
		"127.0.5.1 credentials admin",
		"127.0.5.1 locked admin",
		"127.0.5.2 code admin",
		"127.0.5.2 code admin",
	}
	if got := failedSignInLines(log); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("failed sign-ins logged as\n%s\nwant\n%s\nlog:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), log)
	}
	if n := strings.Count(log, core.FailedSignInMessage); n != len(want) {
		t.Fatalf("%d lines name a failed sign-in:\n%s", n, log)
	}
	for _, secret := range []string{wrong, pw, code, "aaaa-bbbb"} {
		if strings.Contains(log, secret) {
			t.Errorf("%q logged:\n%s", secret, log)
		}
	}
}
