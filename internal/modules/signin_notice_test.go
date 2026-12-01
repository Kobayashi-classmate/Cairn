// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"fmt"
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
		if ev.Type == events.SecurityLogin || ev.Type == events.SecurityLoginNewDevice {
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
	admin.expect(admin.do("POST", "/api/v1/auth/elevate", map[string]any{"password": wrong, "code": totp(t, secret, 0)}), 400, "auth.wrong_password")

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
