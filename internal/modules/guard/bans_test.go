// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
)

// resolved is a request from remote with an X-Forwarded-For header, as the
// client resolver hands it on when 10.0.0.0/8 are the trusted proxies.
func resolved(t *testing.T, remote, xff string) *http.Request {
	t.Helper()
	proxies, err := api.NewProxies([]string{"10.0.0.0/8"}, api.HeaderXForwardedFor)
	if err != nil {
		t.Fatal(err)
	}
	var res api.ClientResolver
	res.Set(proxies)
	r := httptest.NewRequest(http.MethodGet, "/anything", nil)
	r.RemoteAddr = remote
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	var got *http.Request
	res.Handler(http.HandlerFunc(func(_ http.ResponseWriter, rr *http.Request) { got = rr })).ServeHTTP(httptest.NewRecorder(), r)
	return got
}

func panelBans(now time.Time) helperapi.GuardStatus {
	st := running(4, []guard.Ban{
		{Seq: 1, Key: "198.51.100.20/32", Set: guard.SourcePanel, Source: guard.SourcePanel, Start: now.Unix(), End: now.Add(time.Hour).Unix()},
		{Seq: 2, Key: "198.51.100.21/32", Set: guard.SetAll, Source: guard.SourceManual, Start: now.Unix(), End: now.Add(time.Hour).Unix()},
		{Seq: 3, Key: "198.51.100.22/32", Set: guard.SourceSSH, Source: guard.SourceSSH, Start: now.Unix(), End: now.Add(time.Hour).Unix()},
		{Seq: 4, Key: "2001:db8:1:2::/64", Set: guard.SourcePanel, Source: guard.SourceProbe, Start: now.Unix(), End: now.Add(time.Hour).Unix()},
	}, nil)
	st.Daemon.Exempt = []string{"198.51.100.30/32"}
	st.Daemon.Bans = append(st.Daemon.Bans,
		guard.Ban{Seq: 5, Key: "198.51.100.30/32", Set: guard.SourcePanel, Source: guard.SourcePanel, Start: now.Unix(), End: now.Add(time.Hour).Unix()})
	return st
}

// Behind a trusted proxy, a client banned from the panel (its set or every
// port, a probe's ban among them) is refused; others are not, nor is any
// direct connection, nor an SSH ban, nor an address the daemon exempts.
func TestRefuses(t *testing.T) {
	g := newRig(t)
	now := g.clock.now()
	g.h.set(panelBans(now))
	g.m.Check(context.Background())

	for _, c := range []struct {
		remote, xff string
		want        bool
	}{
		{"10.0.0.5:4000", "198.51.100.20", true},
		{"10.0.0.5:4000", "198.51.100.21", true},
		{"10.0.0.5:4000", "2001:db8:1:2::99", true},
		{"10.0.0.5:4000", "198.51.100.22", false},
		{"10.0.0.5:4000", "198.51.100.23", false},
		{"10.0.0.5:4000", "198.51.100.30", false},
		// Direct: the network's business.
		{"198.51.100.20:4000", "", false},
		{"198.51.100.20:4000", "198.51.100.21", false},
		// A forged entry left of the client the proxy appended: the
		// client is the last address that is not a trusted proxy.
		{"10.0.0.5:4000", "198.51.100.20, 203.0.113.7", false},
		{"10.0.0.5:4000", "203.0.113.7, 198.51.100.20", true},
		// The proxy itself, named by nobody: never banned anyway.
		{"10.0.0.5:4000", "", false},
	} {
		if got := g.m.Refuses(resolved(t, c.remote, c.xff)); got != c.want {
			t.Errorf("%s %q: %v, want %v", c.remote, c.xff, got, c.want)
		}
	}
	banned := func() bool { return g.m.Refuses(resolved(t, "10.0.0.5:4000", "198.51.100.20")) }

	// An administrator the panel exempted lately gets through, for the
	// exemption time.
	g.m.on.Store(true)
	g.m.exemptMu.Lock()
	g.m.exempted = map[netip.Prefix]time.Time{guard.KeyOf(netip.MustParseAddr("198.51.100.20")): now}
	g.m.exemptMu.Unlock()
	if banned() {
		t.Fatal("an exempt administrator was refused")
	}
	g.clock.add(ExemptFor + time.Second)
	g.h.set(panelBans(now))
	g.m.Check(context.Background())
	if !banned() {
		t.Fatal("refused no more after the exemption ended")
	}

	// A ban lifted from the panel: at once.
	g.m.forget([]guard.Ban{{Key: "198.51.100.20/32", Set: guard.SourcePanel}})
	if banned() {
		t.Fatal("still refused after the unban")
	}
	g.m.Check(context.Background())

	// Expired.
	g.clock.add(time.Hour)
	if banned() {
		t.Fatal("refused after the ban's end")
	}
}

// It fails open: the module off, the guard off or down, a reading too old.
func TestRefusesFailsOpen(t *testing.T) {
	g := newRig(t)
	now := g.clock.now()
	banned := func() bool { return g.m.Refuses(resolved(t, "10.0.0.5:4000", "198.51.100.20")) }
	if banned() {
		t.Fatal("refused before any status")
	}
	g.h.set(panelBans(now))
	g.m.Check(context.Background())
	if !banned() {
		t.Fatal("not refused")
	}
	// Not read for longer than bansFresh: the helper stopped answering.
	g.h.mu.Lock()
	g.h.err = context.DeadlineExceeded
	g.h.mu.Unlock()
	g.clock.add(bansFresh + time.Second)
	g.m.Check(context.Background())
	if banned() {
		t.Fatal("refused on an old reading")
	}
	g.h.mu.Lock()
	g.h.err = nil
	g.h.mu.Unlock()

	// The daemon does not answer.
	st := panelBans(g.clock.now())
	st.Running = false
	g.h.set(st)
	g.m.Check(context.Background())
	if banned() {
		t.Fatal("refused with the daemon down")
	}
	// The guard off.
	st = panelBans(g.clock.now())
	st.Enabled = false
	g.h.set(st)
	g.m.Check(context.Background())
	if banned() {
		t.Fatal("refused with the guard off")
	}
	// Back on, then the module switched off.
	g.h.set(panelBans(g.clock.now()))
	g.m.Check(context.Background())
	if !banned() {
		t.Fatal("not refused")
	}
	g.m.on.Store(false)
	if banned() {
		t.Fatal("refused with the module's switch off")
	}
}

// The exemption time comes from the guard's setting once a status told it.
func TestExemptTimeFromTheSettings(t *testing.T) {
	g := newRig(t)
	if g.m.exemptFor() != ExemptFor || ExemptFor != 30*time.Minute {
		t.Fatalf("before a status: %v", g.m.exemptFor())
	}
	st := running(0, nil, nil)
	tuning := guard.DefaultTuning()
	tuning.ExemptSeconds = 600
	st.Tuning = &tuning
	g.h.set(st)
	g.m.Check(context.Background())
	admin := &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1", Source: "web"}
	auth := g.m.Authenticator(authenticatorOf(admin))
	if _, err := auth(adminRequest("198.51.100.4:1")); err != nil {
		t.Fatal(err)
	}
	g.m.exempting.Wait()
	g.h.mu.Lock()
	defer g.h.mu.Unlock()
	if len(g.h.exempts) != 1 || g.h.exempts[0].Seconds != 600 {
		t.Fatalf("exempts %+v", g.h.exempts)
	}
}

// The trusted proxies reach the helper: at the first check, whether the
// module is on or not; again when the setting changes, when the helper's
// copy differs, and every proxiesResend.
func TestProxiesSent(t *testing.T) {
	g := newRig(t)
	list := []string{"10.0.0.0/8"}
	g.m.Proxies = func() []string { return slices.Clone(list) }
	sent := func() [][]string {
		g.h.mu.Lock()
		defer g.h.mu.Unlock()
		return slices.Clone(g.h.proxies)
	}
	st := running(0, nil, nil)
	st.Proxies = []string{"10.0.0.0/8"}
	g.h.set(st)
	g.m.Check(context.Background())
	if got := sent(); len(got) != 1 || !slices.Equal(got[0], list) {
		t.Fatalf("sent %v", got)
	}
	// The helper has them: nothing more.
	g.m.Check(context.Background())
	if len(sent()) != 1 {
		t.Fatalf("sent again: %v", sent())
	}
	// The helper lost them.
	st.Proxies = []string{}
	g.h.set(st)
	g.m.Check(context.Background())
	if len(sent()) != 2 {
		t.Fatalf("not sent after the helper lost them: %v", sent())
	}
	st.Proxies = []string{"10.0.0.0/8"}
	g.h.set(st)
	// The setting changed.
	list = []string{}
	g.m.ProxiesChanged()
	deadline := time.Now().Add(5 * time.Second)
	for len(sent()) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := sent(); len(got) != 3 || len(got[2]) != 0 || got[2] == nil {
		t.Fatalf("sent %v", got)
	}
	// Every proxiesResend, the module off too.
	reg := module.NewRegistry(g.m.DB)
	reg.Add(g.m)
	if err := reg.SetEnabled(context.Background(), ID, false); err != nil {
		t.Fatal(err)
	}
	g.m.Modules = reg
	g.clock.add(proxiesResend + time.Second)
	g.m.Check(context.Background())
	if len(sent()) != 4 {
		t.Fatalf("not sent again: %v", sent())
	}
}

// A status read while an unban was under way does not put the lifted ban
// back (review L4); a ban made after the unban is enforced.
func TestUnbanRace(t *testing.T) {
	g := newRig(t)
	now := g.clock.now()
	g.h.set(panelBans(now))
	g.m.Check(context.Background())
	banned := func() bool { return g.m.Refuses(resolved(t, "10.0.0.5:4000", "198.51.100.20")) }
	if !banned() {
		t.Fatal("not refused")
	}
	g.clock.add(time.Second)
	g.m.forget([]guard.Ban{{Key: "198.51.100.20/32", Set: guard.SourcePanel}})
	// The check that began before the unban returns now, ban and all.
	g.m.Check(context.Background())
	if banned() {
		t.Fatal("a stale status put the lifted ban back")
	}
	// Banned again after the unban.
	g.clock.add(time.Second)
	st := panelBans(g.clock.now())
	g.h.set(st)
	g.m.Check(context.Background())
	if !banned() {
		t.Fatal("a new ban after the unban is not enforced")
	}
	// Refused requests are counted, nothing else (review L5).
	if n := g.m.refusedLast24h(); n < 2 {
		t.Fatalf("refused %d", n)
	}
	g.clock.add(25 * time.Hour)
	if n := g.m.refusedLast24h(); n != 0 {
		t.Fatalf("refused a day later %d", n)
	}
}

// The addresses administrators work from: noted on their requests and
// sign-ins, seeded from the database, for AdminProbeDays (review H1).
func TestQuietProbe(t *testing.T) {
	g := newRig(t)
	now := g.clock.now()
	db := g.m.DB
	for _, q := range []string{
		`INSERT INTO users(id, username, password_hash, created_at, updated_at, role) VALUES (1, 'root', 'x', 0, 0, 'admin'), (2, 'op', 'x', 0, 0, 'operator')`,
		`INSERT INTO audit_log(ts, user_id, username, action, result, remote_addr) VALUES
			(?, 1, 'root', 'auth.login', 'ok', '198.51.100.1'),
			(?, 1, 'root', 'auth.login', 'auth.invalid_credentials', '198.51.100.2'),
			(?, 2, 'op', 'auth.login', 'ok', '198.51.100.3'),
			(?, 1, 'root', 'auth.login', 'ok', '198.51.100.4')`,
		`INSERT INTO sessions(id, user_id, created_at, last_seen_at, expires_at, remote_addr) VALUES ('s', 1, ?, ?, ?, '2001:db8:1:2::9')`,
	} {
		var args []any
		switch strings.Count(q, "?") {
		case 4:
			args = []any{now.Add(-time.Hour).Unix(), now.Unix(), now.Unix(), now.Add(-100 * 24 * time.Hour).Unix()}
		case 3:
			args = []any{now.Unix(), now.Unix(), now.Add(time.Hour).Unix()}
		}
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	g.m.seedAdmins(context.Background())
	for addr, want := range map[string]bool{
		"198.51.100.1": true, "198.51.100.2": false, "198.51.100.3": false, "198.51.100.4": false,
		"2001:db8:1:2::77": true, "203.0.113.1": false,
	} {
		if got := g.m.QuietProbe(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
	// An administrator's request notes its address.
	admin := &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1", Source: "web"}
	if _, err := g.m.Authenticator(authenticatorOf(admin))(adminRequest("203.0.113.9:1")); err != nil {
		t.Fatal(err)
	}
	if !g.m.QuietProbe(netip.MustParseAddr("203.0.113.9")) {
		t.Fatal("an administrator's request was not noted")
	}
	// An operator's is not.
	op := &api.Principal{UserID: 2, Username: "op", Role: "operator", SessionID: "s2", Source: "web"}
	if _, err := g.m.Authenticator(authenticatorOf(op))(adminRequest("203.0.113.10:1")); err != nil {
		t.Fatal(err)
	}
	if g.m.QuietProbe(netip.MustParseAddr("203.0.113.10")) {
		t.Fatal("an operator's address was noted")
	}
	// Seven days by default; the setting changes it, 0 turns it off.
	g.clock.add(8 * 24 * time.Hour)
	if g.m.QuietProbe(netip.MustParseAddr("203.0.113.9")) {
		t.Fatal("still quiet after 7 days")
	}
	st := running(0, nil, nil)
	tuning := guard.DefaultTuning()
	days := 30
	tuning.AdminProbeDays = &days
	st.Tuning = &tuning
	g.h.set(st)
	g.m.Check(context.Background())
	if !g.m.QuietProbe(netip.MustParseAddr("203.0.113.9")) {
		t.Fatal("not quiet with 30 days")
	}
	days = 0
	g.m.Check(context.Background())
	if g.m.QuietProbe(netip.MustParseAddr("203.0.113.9")) {
		t.Fatal("quiet with the setting off")
	}
	// Bounded.
	for i := range adminsMax + 10 {
		g.m.noteAdminKey(guard.KeyOf(netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1})), g.clock.now().Add(time.Duration(i)*time.Minute))
	}
	if len(g.m.admins) != adminsMax {
		t.Fatalf("%d remembered", len(g.m.admins))
	}
}
