// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/store"
)

// fakeHelper answers guard.status with status and records the
// exemptions asked for.
type fakeHelper struct {
	mu        sync.Mutex
	status    helperapi.GuardStatus
	err       error
	exemptErr error
	calls     map[string]int
	histories []int
	exempts   []helperapi.GuardExemptRequest
	callers   []helperapi.Caller
	tunnels   []helperapi.GuardExemptTunnelsRequest
}

func (f *fakeHelper) Call(_ context.Context, action string, c helperapi.Caller, req, resp any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[action]++
	switch action {
	case helperapi.ActionGuardStatus:
		if f.err != nil {
			return f.err
		}
		// As the helper: up to the history asked for, 200 by default.
		n := req.(helperapi.GuardStatusRequest).History
		f.histories = append(f.histories, n)
		if n == 0 {
			n = 200
		}
		b, _ := json.Marshal(f.status)
		if err := json.Unmarshal(b, resp); err != nil {
			return err
		}
		if st := resp.(*helperapi.GuardStatus); st.Daemon != nil && len(st.Daemon.History) > n {
			st.Daemon.History = st.Daemon.History[:n]
		}
	case helperapi.ActionGuardExempt:
		f.exempts = append(f.exempts, req.(helperapi.GuardExemptRequest))
		f.callers = append(f.callers, c)
		return f.exemptErr
	case helperapi.ActionGuardExemptTunnels:
		f.tunnels = append(f.tunnels, req.(helperapi.GuardExemptTunnelsRequest))
		return f.exemptErr
	}
	return nil
}

func (f *fakeHelper) set(st helperapi.GuardStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = st
}

func (f *fakeHelper) exempted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.exempts {
		out = append(out, e.Address)
	}
	return out
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type rig struct {
	m      *Module
	h      *fakeHelper
	clock  *clock
	mu     sync.Mutex
	events []events.Event
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	g := &rig{h: &fakeHelper{}, clock: &clock{t: time.Unix(1_800_000_000, 0)}}
	bus := &events.Bus{}
	bus.Subscribe(func(e events.Event) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.events = append(g.events, e)
	})
	g.m = &Module{Helper: g.h, DB: db, Events: bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: g.clock.now}
	// Defines the module's permissions, as cairn-web does.
	module.NewRegistry(db).Add(g.m)
	return g
}

// taken returns the events published since the last call.
func (g *rig) taken() []events.Event {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.events
	g.events = nil
	return out
}

func running(seq uint64, bans []guard.Ban, history []guard.Record) helperapi.GuardStatus {
	return helperapi.GuardStatus{
		GuardSettings: helperapi.GuardSettings{Enabled: true}, Configured: true, Systemd: true, Active: true, Running: true,
		SSHPorts: []int{22, 2222}, PanelPorts: []int{8443},
		Daemon: &guard.Status{Enabled: true, Table: true, Seq: seq, Bans: bans, History: history},
	}
}

func ban(seq uint64, source string, offence int) guard.Ban {
	set := source
	if source == guard.SourceManual {
		set = guard.SetAll
	}
	return guard.Ban{Seq: seq, Key: fmt.Sprintf("203.0.113.%d/32", seq%250+1), Set: set, Source: source,
		Start: 1_800_000_000, End: 1_800_003_600, Offence: offence, Reason: "password", User: "<b>root</b>"}
}

// The first check takes note of where the daemon stands; later ones
// report each new ban once (Info), the ended ones too, but not the manual
// ones, with one Warning for the repeat offenders; a restart (a new
// module on the same database) neither repeats nor misses any; a daemon
// whose records were reset is reported once and nothing is replayed.
func TestBanEventsFollowTheSequence(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.h.set(running(5, []guard.Ban{ban(4, guard.SourceSSH, 1), ban(5, guard.SourcePanel, 1)}, nil))
	g.m.Check(ctx)
	if ev := g.taken(); len(ev) != 0 {
		t.Fatalf("first check published %v", ev)
	}
	if !g.m.on.Load() {
		t.Fatal("the guard is on")
	}

	// 6 is in force, 7 ended already, 8 was made by hand.
	g.h.set(running(8, []guard.Ban{ban(5, guard.SourcePanel, 1), ban(6, guard.SourceSSH, 3), ban(8, guard.SourceManual, 1)},
		[]guard.Record{{Ban: ban(7, guard.SourcePanel, 1), EndReason: guard.EndUnbanned}}))
	g.m.Check(ctx)
	ev := g.taken()
	if len(ev) != 3 || ev[0].Type != events.SecurityBan || ev[1].Type != events.SecurityBan || ev[2].Type != events.SecurityBanRepeat {
		t.Fatalf("events %v", ev)
	}
	first, second := ev[0].Params, ev[1].Params
	if first["address"] != "203.0.113.7" || first["source"] != "ssh" || first["ports"] != "22, 2222" || first["offence"] != 3 ||
		first["minutes"] != int64(60) || ev[0].Level != events.Info || ev[0].DedupeKey != "security.ban:6:1800000000" {
		t.Fatalf("first %v %s %s", first, ev[0].Level, ev[0].DedupeKey)
	}
	if _, ok := first["user"]; ok {
		t.Fatal("the user name tried is the attacker's text: not in notifications")
	}
	if second["address"] != "203.0.113.8" || second["ports"] != "8443" || ev[1].Level != events.Info {
		t.Fatalf("second %v %s", second, ev[1].Level)
	}
	if r := ev[2]; r.Level != events.Warning || r.Params["count"] != 1 || r.Params["addresses"] != "203.0.113.7" {
		t.Fatalf("repeat %v %s", r.Params, r.Level)
	}

	g.m.Check(ctx)
	if ev := g.taken(); len(ev) != 0 {
		t.Fatalf("a check without new bans published %v", ev)
	}

	// Restart: bans 9 and 10 came while the panel was away.
	g.h.set(running(10, []guard.Ban{ban(9, guard.SourceSSH, 1), ban(10, guard.SourceSSH, 1)}, nil))
	again := &Module{Helper: g.h, DB: g.m.DB, Events: g.m.Events, Log: g.m.Log, Now: g.clock.now}
	again.Check(ctx)
	ev = g.taken()
	if len(ev) != 2 || ev[0].Params["address"] != "203.0.113.10" || ev[1].Params["address"] != "203.0.113.11" {
		t.Fatalf("after a restart %v", ev)
	}

	// The daemon lost its records: its numbers start again. Reported
	// once, nothing replayed; followed from there.
	g.h.set(running(2, []guard.Ban{ban(1, guard.SourceSSH, 1), ban(2, guard.SourceSSH, 1)}, nil))
	again.Check(ctx)
	if ev := g.taken(); len(ev) != 1 || ev[0].Type != events.SecurityGuardReset || ev[0].Level != events.Warning {
		t.Fatalf("after the daemon started again %v", ev)
	}
	again.Check(ctx)
	if ev := g.taken(); len(ev) != 0 {
		t.Fatalf("the reset reported twice: %v", ev)
	}
	g.h.set(running(3, []guard.Ban{ban(1, guard.SourceSSH, 1), ban(2, guard.SourceSSH, 1), ban(3, guard.SourceSSH, 1)}, nil))
	again.Check(ctx)
	if ev := g.taken(); len(ev) != 1 || ev[0].Params["address"] != "203.0.113.4" {
		t.Fatalf("after the reset %v", ev)
	}
}

// A permanent ban says so; a ban on every port names no ports.
func TestBanParams(t *testing.T) {
	st := running(1, nil, nil)
	b := ban(1, guard.SourceManual, 1)
	b.End = b.Start + int64(guard.Permanent/time.Second)
	p := banParams(b, st)
	if p["permanent"] != true || p["minutes"] != nil || p["ports"] != nil || p["everyPort"] != true || p["ssh"] != false {
		t.Fatalf("%v", p)
	}
	if BanAddress("2001:db8:1:2::/64") != "2001:db8:1:2::/64" || BanAddress("198.51.100.7/32") != "198.51.100.7" {
		t.Fatal("ban addresses")
	}
}

// More new bans than one check reports: the first ones each (Info), the
// rest in one event, counted exactly; one Warning names up to five
// repeat offenders.
func TestBanEventsAreLimited(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.h.set(running(0, nil, nil))
	g.m.Check(ctx)
	var bans []guard.Ban
	for i := uint64(1); i <= maxBanEvents+5; i++ {
		offence := 1
		if i%3 == 0 {
			offence = 4
		}
		bans = append(bans, ban(i, guard.SourceSSH, offence))
	}
	g.h.set(running(uint64(len(bans)), bans, nil))
	g.m.Check(ctx)
	ev := g.taken()
	if len(ev) != maxBanEvents+2 {
		t.Fatalf("%d events", len(ev))
	}
	for _, e := range ev[:maxBanEvents+1] {
		if e.Type != events.SecurityBan || e.Level != events.Info {
			t.Fatalf("a ban event %s %s", e.Type, e.Level)
		}
	}
	if last := ev[maxBanEvents]; last.Params["more"] != uint64(5) || last.Params["address"] != nil {
		t.Fatalf("summary %v", last.Params)
	}
	r := ev[maxBanEvents+1]
	if r.Type != events.SecurityBanRepeat || r.Level != events.Warning || r.Params["count"] != 8 ||
		r.Params["addresses"] != "203.0.113.4, 203.0.113.7, 203.0.113.10, 203.0.113.13, 203.0.113.16" {
		t.Fatalf("repeat %s %v", r.Type, r.Params)
	}
}

// Over 200 bans ended between two checks (more than one status shows):
// the status is read again with as many ended bans as were made, and the
// summary counts every ban made, also those the daemon no longer keeps.
func TestBanEventsAcrossAGap(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.h.set(running(10, nil, nil))
	g.m.Check(ctx)
	// 500 bans made since, all ended; the daemon still keeps the last 450.
	var history []guard.Record
	for seq := uint64(510); seq > 60; seq-- {
		history = append(history, guard.Record{Ban: ban(seq, guard.SourcePanel, 1), EndReason: guard.EndExpired})
	}
	g.h.set(running(510, nil, history))
	g.m.Check(ctx)
	if got := g.h.histories[len(g.h.histories)-1]; got != 500 {
		t.Fatalf("asked again for %d ended bans", got)
	}
	ev := g.taken()
	if len(ev) != maxBanEvents+1 || ev[0].Params["address"] != "203.0.113.62" {
		t.Fatalf("%d events, first %v", len(ev), ev[0].Params)
	}
	if more := ev[maxBanEvents].Params["more"]; more != uint64(500-maxBanEvents) {
		t.Fatalf("summary %v", more)
	}
	if g.m.lastSeq != 510 {
		t.Fatalf("last seq %d", g.m.lastSeq)
	}
}

// Down for two checks in a row is reported once, up again once; the
// guard switched off, or a check the helper does not answer, says
// nothing.
func TestGuardDownAndUp(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	up := running(0, nil, nil)
	g.h.set(up)
	g.m.Check(ctx)

	noTable := running(0, nil, nil)
	noTable.Daemon.Table = false
	g.h.set(noTable)
	g.m.Check(ctx)
	if ev := g.taken(); len(ev) != 0 {
		t.Fatalf("one check down already reported: %v", ev)
	}
	g.m.Check(ctx)
	ev := g.taken()
	if len(ev) != 1 || ev[0].Type != events.SecurityGuardDown || ev[0].Level != events.Warning || ev[0].Params["table"] != false {
		t.Fatalf("down: %v", ev)
	}
	// Still down: no more words; the helper away: nothing changes.
	stopped := up
	stopped.Active, stopped.Running, stopped.Daemon = false, false, nil
	g.h.set(stopped)
	g.m.Check(ctx)
	g.h.err = errors.New("helper away")
	g.m.Check(ctx)
	g.h.err = nil
	if ev := g.taken(); len(ev) != 0 {
		t.Fatalf("still down: %v", ev)
	}
	g.h.set(up)
	g.m.Check(ctx)
	if ev := g.taken(); len(ev) != 1 || ev[0].Type != events.SecurityGuardUp {
		t.Fatalf("up: %v", ev)
	}

	// Down, then switched off: no "up", and no "down" either.
	g.h.set(stopped)
	g.m.Check(ctx)
	g.m.Check(ctx)
	if ev := g.taken(); len(ev) != 1 || ev[0].Type != events.SecurityGuardDown {
		t.Fatalf("down again: %v", ev)
	}
	off := stopped
	off.Enabled = false
	g.h.set(off)
	g.m.Check(ctx)
	g.m.Check(ctx)
	if ev := g.taken(); len(ev) != 0 {
		t.Fatalf("switched off: %v", ev)
	}
	if g.m.on.Load() {
		t.Fatal("the guard is off")
	}

	// Without systemd (a container) the unit's state does not count.
	noSystemd := up
	noSystemd.Systemd, noSystemd.Active = false, false
	g.h.set(noSystemd)
	g.m.Check(ctx)
	g.m.Check(ctx)
	if ev := g.taken(); len(ev) != 0 {
		t.Fatalf("without systemd: %v", ev)
	}
}

func adminRequest(remote string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/system", nil)
	r.RemoteAddr = remote
	return r
}

func authenticatorOf(p *api.Principal) api.Authenticator {
	return func(*http.Request) (*api.Principal, error) { return p, nil }
}

// Requests of an administrator at a browser exempt their address, once a
// minute per address (an IPv6 /64 counts as one), only while the guard is
// on, never for other roles, API tokens or loopback.
// Reached through SSH tunnels (every administrator is 127.0.0.1), an
// administrator's request asks the helper to exempt the tunnels' clients
// from the SSH bans, naming no address, at most once a minute; the panel
// exemption is not asked for. Others than administrators ask nothing.
func TestTunnelExemption(t *testing.T) {
	g := newRig(t)
	tunnels := true
	g.m.TunnelScope = func() bool { return tunnels }
	admin := &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1", Source: "web"}
	call := func(p *api.Principal) {
		t.Helper()
		if _, err := g.m.Authenticator(authenticatorOf(p))(adminRequest("127.0.0.1:41000")); err != nil {
			t.Fatal(err)
		}
		g.m.exempting.Wait()
	}
	g.h.set(running(0, nil, nil))
	g.m.Check(context.Background())
	call(admin)
	call(admin)
	call(&api.Principal{UserID: 2, Username: "op", Role: "operator", SessionID: "s2"})
	if len(g.h.tunnels) != 1 || g.h.tunnels[0].Seconds != int(ExemptFor/time.Second) || len(g.h.exempted()) != 0 {
		t.Fatalf("tunnels %v, exempted %v", g.h.tunnels, g.h.exempted())
	}
	g.clock.add(exemptEvery)
	call(admin)
	if len(g.h.tunnels) != 2 {
		t.Fatalf("after a minute: %v", g.h.tunnels)
	}
	// Outside that scope: the administrator's own address, as before.
	tunnels = false
	if _, err := g.m.Authenticator(authenticatorOf(admin))(adminRequest("198.51.100.4:5000")); err != nil {
		t.Fatal(err)
	}
	g.m.exempting.Wait()
	if len(g.h.tunnels) != 2 || fmt.Sprint(g.h.exempted()) != "[198.51.100.4]" {
		t.Fatalf("scope all: %v %v", g.h.tunnels, g.h.exempted())
	}
}

func TestAdministratorExemption(t *testing.T) {
	g := newRig(t)
	admin := &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1", Source: "web"}
	auth := g.m.Authenticator(authenticatorOf(admin))
	call := func(remote string, p *api.Principal) {
		t.Helper()
		got, err := g.m.Authenticator(authenticatorOf(p))(adminRequest(remote))
		if err != nil || got != p {
			t.Fatalf("the authenticator's answer changed: %v %v", got, err)
		}
		g.m.exempting.Wait()
	}

	// Off: nothing, and the helper is not even asked whether it is on.
	call("198.51.100.4:5000", admin)
	if len(g.h.exempted()) != 0 || g.h.calls[helperapi.ActionGuardStatus] != 0 {
		t.Fatalf("guard off: %v %v", g.h.exempted(), g.h.calls)
	}

	g.h.set(running(0, nil, nil))
	g.m.Check(context.Background())
	if _, err := auth(adminRequest("198.51.100.4:5000")); err != nil {
		t.Fatal(err)
	}
	g.m.exempting.Wait()
	call("198.51.100.4:5001", admin)
	call("[2001:db8:1:2::5]:443", admin)
	call("[2001:db8:1:2::6]:443", admin)
	call("[::ffff:192.0.2.9]:443", admin)
	if got := g.h.exempted(); fmt.Sprint(got) != "[198.51.100.4 2001:db8:1:2::5 192.0.2.9]" {
		t.Fatalf("exempted %v", got)
	}
	if c := g.h.callers[0]; c.Username != "root" || c.Remote != "198.51.100.4" || c.Source != "web" ||
		g.h.exempts[0].Seconds != int(ExemptFor/time.Second) {
		t.Fatalf("caller %+v request %+v", c, g.h.exempts[0])
	}

	// Not for these.
	call("203.0.113.5:1", &api.Principal{UserID: 2, Username: "op", Role: "operator", SessionID: "s2"})
	call("203.0.113.6:1", &api.Principal{UserID: 1, Username: "root", Role: "admin", Scopes: []string{"guard.manage"}, Token: "t", Source: "api"})
	call("127.0.0.1:1", admin)
	call("[::1]:1", admin)
	if n := len(g.h.exempted()); n != 3 {
		t.Fatalf("exempted %v", g.h.exempted())
	}
	// A refused sign-in exempts nobody.
	failing := g.m.Authenticator(func(*http.Request) (*api.Principal, error) { return nil, api.ErrUnauthenticated })
	if _, err := failing(adminRequest("203.0.113.7:1")); err == nil {
		t.Fatal("the error must pass through")
	}

	// A minute later: again.
	g.clock.add(exemptEvery)
	call("198.51.100.4:5000", admin)
	if n := len(g.h.exempted()); n != 4 {
		t.Fatalf("after a minute %v", g.h.exempted())
	}

	// A sign-in: administrators only.
	g.clock.add(exemptEvery)
	g.m.SignedIn(adminRequest("203.0.113.8:1"), "op", "operator")
	g.m.SignedIn(adminRequest("203.0.113.9:1"), "root", "admin")
	g.m.exempting.Wait()
	if got := g.h.exempted(); got[len(got)-1] != "203.0.113.9" || len(got) != 5 {
		t.Fatalf("sign-ins %v", got)
	}

	// The guard switched off: no more exemptions.
	g.h.set(helperapi.GuardStatus{Configured: true})
	g.m.Check(context.Background())
	g.clock.add(exemptEvery)
	call("198.51.100.4:5000", admin)
	if n := len(g.h.exempted()); n != 5 {
		t.Fatalf("guard off again %v", g.h.exempted())
	}

	// On again, but the module switched off: neither checks nor
	// exemptions.
	g.h.set(running(0, nil, nil))
	g.m.Check(context.Background())
	reg := module.NewRegistry(g.m.DB)
	reg.Add(g.m)
	if err := reg.SetEnabled(context.Background(), ID, false); err != nil {
		t.Fatal(err)
	}
	g.m.Modules = reg
	// At once, not with the next check: the cached state still says on.
	if !g.m.on.Load() {
		t.Fatal("the cached state")
	}
	g.clock.add(exemptEvery)
	call("198.51.100.4:5000", admin)
	if n := len(g.h.exempted()); n != 5 {
		t.Fatalf("module off before a check: %v", g.h.exempted())
	}
	before := g.h.calls[helperapi.ActionGuardStatus]
	g.m.Check(context.Background())
	g.clock.add(exemptEvery)
	call("198.51.100.4:5000", admin)
	if n := len(g.h.exempted()); n != 5 || g.h.calls[helperapi.ActionGuardStatus] != before {
		t.Fatalf("module off: %v %v", g.h.exempted(), g.h.calls)
	}
}

// A failed exemption (the administrator's protection is not in force) is
// a warning at most once every ten minutes, debug otherwise.
func TestExemptionFailureIsWarned(t *testing.T) {
	g := newRig(t)
	var logs syncBuf
	g.m.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g.h.set(running(0, nil, nil))
	g.m.Check(context.Background())
	g.h.exemptErr = errors.New("daemon away")
	admin := &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1"}
	auth := g.m.Authenticator(authenticatorOf(admin))
	for i := range 3 {
		if _, err := auth(adminRequest(fmt.Sprintf("198.51.100.%d:1", i+1))); err != nil {
			t.Fatal(err)
		}
		g.m.exempting.Wait()
	}
	if w, d := strings.Count(logs.String(), "level=WARN"), strings.Count(logs.String(), "level=DEBUG msg=\"keeping"); w != 1 || d != 2 {
		t.Fatalf("%d warnings, %d debug lines:\n%s", w, d, logs.String())
	}
	g.clock.add(exemptWarnEvery)
	if _, err := auth(adminRequest("198.51.100.9:1")); err != nil {
		t.Fatal(err)
	}
	g.m.exempting.Wait()
	if w := strings.Count(logs.String(), "level=WARN"); w != 2 {
		t.Fatalf("%d warnings after ten minutes", w)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The status route and the overview's check at once (run with -race):
// neither writes what the other reads.
func TestStatusAndOverviewConcurrently(t *testing.T) {
	g := newRig(t)
	st := running(0, nil, nil)
	st.Daemon.Bans, st.Daemon.Exempt = nil, nil
	g.h.set(st)
	admin := &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1", Source: "web"}
	req := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/guard", nil)
		return r.WithContext(api.WithPrincipal(r.Context(), admin))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for range 100 {
				if _, err := g.m.view(req()); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 100 {
				if _, err := g.m.Summarize(req(), func(authz.Permission) bool { return true }); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 20 {
				g.m.Check(context.Background())
			}
		}()
	}
	wg.Wait()
}

// The addresses remembered are bounded; the oldest goes first.
func TestExemptionMemoryIsBounded(t *testing.T) {
	g := newRig(t)
	g.h.set(running(0, nil, nil))
	g.m.Check(context.Background())
	admin := &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1"}
	auth := g.m.Authenticator(authenticatorOf(admin))
	for i := 0; i < exemptMax+10; i++ {
		g.clock.add(time.Millisecond)
		if _, err := auth(adminRequest(fmt.Sprintf("10.%d.%d.1:1", i/250, i%250))); err != nil {
			t.Fatal(err)
		}
	}
	g.m.exempting.Wait()
	if n := len(g.m.exempted); n != exemptMax {
		t.Fatalf("%d remembered", n)
	}
	// The first ones were forgotten: they are exempted again at once.
	before := len(g.h.exempted())
	if _, err := auth(adminRequest("10.0.0.1:1")); err != nil {
		t.Fatal(err)
	}
	g.m.exempting.Wait()
	if len(g.h.exempted()) != before+1 {
		t.Fatal("the oldest address was not forgotten")
	}
}

// Bans of today count from local midnight, current and ended.
func TestBansToday(t *testing.T) {
	loc := time.FixedZone("x", 8*3600)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, loc)
	midnight := time.Date(2026, 12, 3, 0, 0, 0, 0, loc).Unix()
	d := &guard.Status{
		Bans:    []guard.Ban{{Start: midnight}, {Start: midnight - 1}},
		History: []guard.Record{{Ban: guard.Ban{Start: midnight + 5}}, {Ban: guard.Ban{Start: midnight - 3600}}},
	}
	if n := bansToday(d, now); n != 2 {
		t.Fatalf("%d", n)
	}
	if bansToday(nil, now) != 0 {
		t.Fatal("no daemon, no bans")
	}
}

// The caller's own addresses (the client and the trusted proxy), the
// way the guard bans: the same IPv4 address, the same IPv6 /64, a mapped
// address as the plain one; which one matched.
func TestSelfBan(t *testing.T) {
	for _, c := range []struct {
		address string
		own     []string
		want    string
	}{
		{"198.51.100.4", []string{"198.51.100.4", ""}, "198.51.100.4"},
		{"198.51.100.4", []string{"::ffff:198.51.100.4"}, "::ffff:198.51.100.4"},
		{"2001:db8:1:2::99", []string{"2001:db8:1:2::5"}, "2001:db8:1:2::5"},
		{"10.0.0.5", []string{"198.51.100.20", "10.0.0.5"}, "10.0.0.5"},
		{"198.51.100.5", []string{"198.51.100.4", "10.0.0.5"}, ""},
		{"2001:db8:1:3::5", []string{"2001:db8:1:2::5"}, ""},
		{"198.51.100.4", []string{"", ""}, ""},
	} {
		if got := selfBan(c.address, c.own...); got != c.want {
			t.Errorf("%s %v: %q", c.address, c.own, got)
		}
	}
}
