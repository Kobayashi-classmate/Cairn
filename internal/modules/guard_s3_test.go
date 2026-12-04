// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// failedLines are the failed sign-in lines of the log, as the guard reads
// them.
func failedLines(t *testing.T, e *env) []guard.Event {
	t.Helper()
	var out []guard.Event
	for line := range strings.SplitSeq(e.coreLog.String(), "\n") {
		if !strings.Contains(line, `msg="sign-in failed"`) && !strings.Contains(line, `msg="entry probe"`) {
			continue
		}
		ev, ok := guard.Rules{}.Match(guard.Entry{Unit: guard.PanelUnit, UID: "998", Message: line, Time: time.Now()})
		if !ok {
			t.Fatalf("the guard does not read %q", line)
		}
		out = append(out, ev)
	}
	return out
}

// A refused API token writes the failed sign-in line with reason=token
// (nothing of the token in it), counted by the panel's source; once its
// address is throttled, reason=locked. Behind the entry, an invalid token
// on a request that did not come through it is a probe, not both.
func TestTokenFailuresAreLogged(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "far", "permissions": []string{"system.read"},
		"expiresInDays": 1, "allowedIps": []string{"192.0.2.0/24"}}), 201, "")
	elsewhere := created.body["token"].(string)
	e.trust("x-forwarded-for", "127.0.0.1")
	bot := e.client()
	bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer cairn_nope", xff, "203.0.113.70"), 401, "auth.token_invalid")
	bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+elsewhere, xff, "203.0.113.70"), 401, "auth.token_invalid")
	got := failedLines(t, e)
	if len(got) != 2 {
		t.Fatalf("lines %+v\n%s", got, e.coreLog.String())
	}
	for _, ev := range got {
		if ev.Source != guard.SourcePanel || ev.Reason != "token" || ev.User != "" || ev.Addr.String() != "203.0.113.70" {
			t.Errorf("read as %+v", ev)
		}
	}
	if log := e.coreLog.String(); strings.Contains(log, elsewhere[:12]) || strings.Contains(log, "cairn_nope") {
		t.Fatalf("the token is in the log:\n%s", log)
	}
	// Throttled after five: refused unchecked, reason=locked.
	for range 3 {
		bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer cairn_nope", xff, "203.0.113.70"), 401, "auth.token_invalid")
	}
	bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer cairn_nope", xff, "203.0.113.70"), 429, "auth.rate_limited")
	got = failedLines(t, e)
	if len(got) != 6 || got[5].Reason != "locked" || got[4].Reason != "token" {
		t.Fatalf("lines %+v", got)
	}

	// Behind the entry: the gate's 404, one probe line, no sign-in line.
	e.gate.Set("hiddenpanel8")
	before := len(got)
	hidden(t, "a bad token", bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer cairn_other", xff, "203.0.113.71"))
	// The line is written once the handler is done, which with nginx's
	// answer is after the connection closed.
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(e.coreLog.String(), "203.0.113.71") && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	got = failedLines(t, e)
	if len(got) != before+1 || got[before].Source != guard.SourceProbe || got[before].Addr.String() != "203.0.113.71" {
		t.Fatalf("lines %+v", got[before:])
	}
}

// guardBanned is the status of a guard that banned 203.0.113.50 from the
// panel and 203.0.113.52 from SSH.
func guardBanned(extra ...guard.Ban) helperapi.GuardStatus {
	st := guardStatus()
	now := time.Now().Unix()
	st.Daemon.Bans = append([]guard.Ban{
		{Seq: 10, Key: "203.0.113.50/32", Set: guard.SourcePanel, Source: guard.SourceProbe, Start: now, End: now + 3600, Offence: 1, Reason: "probe"},
		{Seq: 11, Key: "203.0.113.52/32", Set: guard.SourceSSH, Source: guard.SourceSSH, Start: now, End: now + 3600, Offence: 1, Reason: "password"},
	}, extra...)
	st.Daemon.Seq = 20
	return st
}

// Behind a trusted proxy the panel enforces the guard's bans of the panel
// itself: a banned client gets the unentered answer on every path, the
// entry and the API with a valid token included, and writes no line;
// another client behind the same proxy, a client banned from SSH only and
// a direct connection are served; a forged X-Forwarded-For gets nobody
// else refused; an administrator the panel exempted gets through; with the
// module off nothing is refused.
func TestGuardBansBehindProxy(t *testing.T) {
	e, m := newGuardEnv(t)
	e.helper.respond(helperapi.ActionGuardStatus, guardBanned())
	admin := e.setupAdmin("admin")
	admin.elevate("")
	created := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "script", "permissions": []string{"system.read"}, "expiresInDays": 1}), 201, "")
	token := created.body["token"].(string)
	e.trust("x-forwarded-for", "127.0.0.1")
	e.gate.Set("hiddenpanel9")
	m.Check(context.Background())

	entered := func(c *client, from string) bool {
		t.Helper()
		r := c.do("GET", "/hiddenpanel9", nil, xff, from)
		// The client follows the redirect to "/", which the test server
		// does not serve: what matters is the cookie.
		for _, ck := range c.hc.Jar.Cookies(mustURL(t, e.srv.URL)) {
			if strings.HasPrefix(ck.Name, "__Host-cairn_entry") {
				return true
			}
		}
		_ = r
		return false
	}
	logBefore := e.coreLog.String()

	banned := e.client()
	for _, p := range []string{"/", "/api/v1/meta", "/api/v1/auth/me", "/hiddenpanel9", "/hiddenpanel9/"} {
		hidden(t, p, banned.do("GET", p, nil, xff, "203.0.113.50"))
	}
	hidden(t, "a valid token", banned.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+token, xff, "203.0.113.50"))
	hidden(t, "a sign-in", banned.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "203.0.113.50"))
	// The proxy appended the client last: what the client wrote before
	// it changes nothing.
	hidden(t, "a forged entry first", banned.do("GET", "/hiddenpanel9", nil, xff, "203.0.113.51, 203.0.113.50"))
	if entered(banned, "203.0.113.50") {
		t.Fatal("a banned client got the entry cookie")
	}
	if strings.TrimPrefix(e.coreLog.String(), logBefore) != "" {
		t.Fatalf("a refused request wrote:\n%s", strings.TrimPrefix(e.coreLog.String(), logBefore))
	}

	// Others behind the same proxy: served, even naming the banned
	// address left of their own.
	other := e.client()
	if !entered(other, "203.0.113.50, 203.0.113.51") {
		t.Fatal("another client was refused")
	}
	other.expect(other.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+token, xff, "203.0.113.51"), 200, "")
	if !entered(e.client(), "203.0.113.52") {
		t.Fatal("a client banned from SSH only was refused")
	}
	// Directly: the network's business, not the panel's.
	direct := e.client()
	direct.expect(direct.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+token), 200, "")

	// An administrator at work from an address that is then banned: the
	// panel exempted it, as the network lets it through to the panel.
	if !entered(admin, "203.0.113.60") {
		t.Fatal("the administrator was refused before any ban")
	}
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil, xff, "203.0.113.60"), 200, "")
	waitExempt(t, e, "203.0.113.60")
	now := time.Now().Unix()
	e.helper.respond(helperapi.ActionGuardStatus, guardBanned(guard.Ban{Seq: 12, Key: "203.0.113.60/32", Set: guard.SetAll,
		Source: guard.SourceManual, Start: now, End: now + 3600, Offence: 1}))
	m.Check(context.Background())
	admin.expect(admin.do("GET", "/api/v1/auth/me", nil, xff, "203.0.113.60"), 200, "")
	hidden(t, "still banned", banned.do("GET", "/hiddenpanel9", nil, xff, "203.0.113.50"))

	// The module switched off: nothing refused (the network still bans).
	if err := e.modules.SetEnabled(context.Background(), "guard", false); err != nil {
		t.Fatal(err)
	}
	if !entered(banned, "203.0.113.50") {
		t.Fatal("refused with the module off")
	}
}

// waitExempt waits for the exemption of an address to reach the helper.
func waitExempt(t *testing.T, e *env, address string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, raw := range e.helper.sentAll(helperapi.ActionGuardExempt) {
			var r helperapi.GuardExemptRequest
			if json.Unmarshal(raw, &r) == nil && r.Address == address {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s was not exempted", address)
}

// probeLinesOf counts the entry probe lines of an address in the log.
func probeLinesOf(e *env, address string) int {
	return strings.Count(e.coreLog.String(), `msg="entry probe" remote=`+address+"\n")
}

// waitLog gives the server's handlers time to write what they write once
// the answer is done (the nginx answer closes the connection first).
func waitLog() { time.Sleep(200 * time.Millisecond) }

// Review H1 as a regression test: a web page the administrator opens can
// make their browser send requests to the panel's port without the entry
// cookie (images, scripts, frames: cross-site, SameSite=Lax keeps the
// cookie off them). None of them is written as a probe, so none can get
// the administrator banned; a page their own browser opens by hand is.
// For a browser that says nothing (older Safari), an address an
// administrator signed in from lately writes nothing either.
func TestProbesFromOtherPagesBanNobody(t *testing.T) {
	e, m := newGuardEnv(t)
	e.helper.respond(helperapi.ActionGuardStatus, guardStatus())
	admin := e.setupAdmin("admin")
	e.trust("x-forwarded-for", "127.0.0.1")
	e.gate.Set("hiddenpanel5")
	m.Check(context.Background())
	page := e.client()
	for i := range 25 {
		hidden(t, "a cross-site image", page.do("GET", fmt.Sprintf("/x.png?%d", i), nil, xff, "203.0.113.80",
			"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Dest", "image"))
		hidden(t, "a same-origin fetch", page.do("GET", "/api/v1/auth/me", nil, xff, "203.0.113.80",
			"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty"))
		hidden(t, "the favicon", page.do("GET", "/favicon.ico", nil, xff, "203.0.113.80",
			"Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "image"))
	}
	waitLog()
	if n := probeLinesOf(e, "203.0.113.80"); n != 0 {
		t.Fatalf("%d probe lines for requests other pages made", n)
	}
	// Typed into the address bar, or a scanner without the header: counted.
	hidden(t, "typed", page.do("GET", "/wp-login.php", nil, xff, "203.0.113.81", "Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "document"))
	hidden(t, "a scanner", page.do("GET", "/.env", nil, xff, "203.0.113.82"))
	waitLog()
	if probeLinesOf(e, "203.0.113.81") != 1 || probeLinesOf(e, "203.0.113.82") != 1 {
		t.Fatalf("log:\n%s", e.coreLog.String())
	}
	// An administrator signs in from 203.0.113.83 (through the entry):
	// that address writes no probe line any more, a browser without the
	// header or not.
	if r := admin.do("GET", "/hiddenpanel5", nil, xff, "203.0.113.83"); r.status == 0 {
		t.Fatal("entry")
	}
	admin.expect(admin.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "203.0.113.83"), 200, "")
	stranger := e.client()
	for i := range 25 {
		hidden(t, "after the sign-in", stranger.do("GET", fmt.Sprintf("/x%d", i), nil, xff, "203.0.113.83"))
	}
	waitLog()
	if n := probeLinesOf(e, "203.0.113.83"); n != 0 {
		t.Fatalf("%d probe lines from an administrator's address", n)
	}
}

// A token refused for going unused too long (S4's idle policy) is the
// right secret from its owner's automation, not a guess: it writes no
// failed sign-in line and, behind the entry, no probe line either, so the
// owner's host is not banned for a policy the administrator set.
func TestIdleTokenWritesNoLine(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	tok := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "idle", "permissions": []string{"system.read"}, "expiresInDays": 0}), 201, "").body["token"].(string)
	admin.setSecurity(map[string]any{secset.TokenIdleDays: 30})
	if _, err := e.db.Exec(`UPDATE api_tokens SET created_at = ?, last_used_at = ? WHERE name = 'idle'`,
		time.Now().AddDate(0, 0, -100).Unix(), time.Now().AddDate(0, 0, -31).Unix()); err != nil {
		t.Fatal(err)
	}
	e.trust("x-forwarded-for", "127.0.0.1")
	bot := e.client()
	for range 6 {
		bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+tok, xff, "203.0.113.90"), 401, "auth.token_idle")
	}
	// A dead token, for contrast: its line is written.
	bot.expect(bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer cairn_gone", xff, "203.0.113.91"), 401, "auth.token_invalid")
	e.gate.Set("hiddenpanel6")
	for range 6 {
		hidden(t, "an idle token behind the entry", bot.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+tok, xff, "203.0.113.90"))
	}
	waitLog()
	log := e.coreLog.String()
	if strings.Contains(log, "203.0.113.90") {
		t.Fatalf("an idle token wrote a line:\n%s", log)
	}
	if !strings.Contains(log, `msg="sign-in failed" remote=203.0.113.91 reason=token`) {
		t.Fatalf("no line for a dead token:\n%s", log)
	}
}
