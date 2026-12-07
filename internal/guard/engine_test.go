// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeFW records what the engine asks of the table.
type fakeFW struct {
	present bool
	loads   int
	spec    TableSpec
	// sets maps "set key" to the time given.
	sets              map[string]time.Duration
	putErr, deleteErr error
}

func newFakeFW() *fakeFW { return &fakeFW{sets: map[string]time.Duration{}} }

func (f *fakeFW) Load(_ context.Context, spec TableSpec) error {
	f.present, f.spec = true, spec
	f.loads++
	f.sets = map[string]time.Duration{}
	for set, elems := range spec.Elements {
		for _, e := range elems {
			f.sets[set+" "+e.Key.String()] = e.TTL
		}
	}
	return nil
}

func (f *fakeFW) Put(_ context.Context, set string, key netip.Prefix, ttl time.Duration) error {
	if f.putErr != nil {
		return f.putErr
	}
	if !f.present {
		return errors.New("no table")
	}
	f.sets[set+" "+key.String()] = ttl
	return nil
}

func (f *fakeFW) Remove(_ context.Context, set string, key netip.Prefix) error {
	delete(f.sets, set+" "+key.String())
	return nil
}

func (f *fakeFW) Present(context.Context) bool { return f.present }

func (f *fakeFW) Delete(context.Context) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.present, f.sets = false, map[string]time.Duration{}
	return nil
}

type testEngine struct {
	*Engine
	fw  *fakeFW
	now time.Time
}

func testConfig() Config {
	c := Default()
	c.SSHPorts, c.PanelPorts = []int{22}, []int{8443}
	return c
}

func newTestEngine(t *testing.T, cfg Config, statePath string) *testEngine {
	t.Helper()
	te := &testEngine{fw: newFakeFW(), now: time.Unix(1_800_000_000, 0)}
	te.Engine = NewEngine(te.fw, testRules, statePath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	te.Engine.now = func() time.Time { return te.now }
	te.saveEvery = 0
	if err := te.SetConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return te
}

// fail feeds n failed SSH passwords from addr, one per second up to now.
func (te *testEngine) fail(addr string, n int) {
	for i := range n {
		te.Handle(context.Background(), Entry{Unit: "ssh.service", UID: "0", Time: te.now.Add(time.Duration(i-n) * time.Second),
			Message: "Failed password for root from " + addr + " port 4000 ssh2"})
	}
}

func (te *testEngine) panelFail(addr string, n int) {
	for i := range n {
		te.Handle(context.Background(), Entry{Unit: PanelUnit, UID: "998", Time: te.now.Add(time.Duration(i-n) * time.Second),
			Message: `level=WARN msg="sign-in failed" remote=` + addr + ` reason=credentials user=admin`})
	}
}

func (te *testEngine) bans() []string {
	out := []string{}
	for _, b := range te.Status(context.Background(), 0).Bans {
		out = append(out, b.Set+" "+b.Key)
	}
	slices.Sort(out)
	return out
}

func TestBanAfterMaxFailures(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	te.fail("203.0.113.7", 4)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("banned after 4 failures: %v", got)
	}
	te.fail("203.0.113.7", 1)
	if got := te.bans(); !slices.Equal(got, []string{"ssh 203.0.113.7/32"}) {
		t.Fatalf("bans = %v", got)
	}
	if ttl := te.fw.sets["ssh 203.0.113.7/32"]; ttl != time.Hour {
		t.Errorf("time in the set = %v, want 1h", ttl)
	}
	b := te.Status(context.Background(), 0).Bans[0]
	if b.Seq != 1 || b.Source != SourceSSH || b.Offence != 1 || b.Reason != "password" || b.User != "root" || b.End-b.Start != 3600 {
		t.Errorf("ban = %+v", b)
	}
	// The panel's failures are another count and another set.
	te.panelFail("203.0.113.7", 5)
	if got := te.bans(); !slices.Equal(got, []string{"panel 203.0.113.7/32", "ssh 203.0.113.7/32"}) {
		t.Errorf("bans = %v", got)
	}
}

func TestWindow(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	te.fail("203.0.113.7", 4)
	te.now = te.now.Add(11 * time.Minute)
	te.fail("203.0.113.7", 4)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("failures outside the window counted: %v", got)
	}
	te.fail("203.0.113.7", 1)
	if got := te.bans(); len(got) != 1 {
		t.Fatalf("bans = %v", got)
	}
}

// A sign-in that works clears nothing: whoever holds one account would
// otherwise buy unlimited guesses at the others.
func TestSuccessDoesNotClear(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	te.fail("203.0.113.7", 4)
	te.Handle(context.Background(), Entry{Unit: "ssh.service", UID: "0", Time: te.now, Message: "Accepted publickey for guest from 203.0.113.7 port 4000 ssh2: ED25519 SHA256:x"})
	te.now = te.now.Add(time.Minute)
	te.fail("203.0.113.7", 1)
	if got := te.bans(); len(got) != 1 {
		t.Fatalf("bans = %v", got)
	}
}

// Entries with times that cannot be right: from before the window they
// mean nothing, from the future they are from now.
func TestEntryTimes(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	old := te.now
	te.now = te.now.Add(time.Hour)
	for range 10 {
		te.Handle(context.Background(), Entry{Unit: "ssh.service", UID: "0", Time: old, Message: "Failed password for root from 203.0.113.7 port 4000 ssh2"})
	}
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("entries from before the window banned: %v", got)
	}
	for range 5 {
		te.Handle(context.Background(), Entry{Unit: "ssh.service", UID: "0", Time: te.now.Add(48 * time.Hour), Message: "Failed password for root from 203.0.113.8 port 4000 ssh2"})
	}
	if got := te.bans(); !slices.Equal(got, []string{"ssh 203.0.113.8/32"}) {
		t.Fatalf("bans = %v", got)
	}
	// Banned as of now: the next real failure after an unban counts.
	if _, err := te.Unban(context.Background(), "", "203.0.113.8"); err != nil {
		t.Fatal(err)
	}
	te.now = te.now.Add(time.Minute)
	te.fail("203.0.113.8", 5)
	if got := te.bans(); len(got) != 1 {
		t.Fatalf("bans after the unban = %v", got)
	}
}

// A source that blocks its service's ports is off while they are unknown.
func TestSourceWithoutPorts(t *testing.T) {
	cfg := testConfig()
	cfg.SSHPorts = nil
	te := newTestEngine(t, cfg, "")
	te.fail("203.0.113.7", 10)
	te.panelFail("203.0.113.8", 5)
	if got := te.bans(); !slices.Equal(got, []string{"panel 203.0.113.8/32"}) {
		t.Fatalf("bans = %v", got)
	}
	s := cfg.Sources[SourceSSH]
	s.Scope = ScopeAll
	cfg.Sources[SourceSSH] = s
	if err := te.SetConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	te.now = te.now.Add(time.Minute)
	te.fail("203.0.113.7", 5)
	if got := te.bans(); !slices.Equal(got, []string{"all 203.0.113.7/32", "panel 203.0.113.8/32"}) {
		t.Fatalf("bans with every port blocked = %v", got)
	}
}

// When nft fails, the table is set right by the next Tick.
func TestTableSetRight(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	ctx := context.Background()
	te.fail("203.0.113.7", 5)
	te.fail("203.0.113.8", 5)

	// A manual ban that fails keeps the one it would have replaced.
	if _, err := te.BanManual(ctx, "203.0.113.9", 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	te.fw.putErr = errors.New("nft failed")
	if _, err := te.BanManual(ctx, "203.0.113.9", time.Hour); err == nil {
		t.Fatal("the ban did not fail")
	}
	te.fw.putErr = nil
	if got := te.bans(); !slices.Contains(got, "all 203.0.113.9/32") || te.fw.sets["all 203.0.113.9/32"] != 2*time.Hour {
		t.Fatalf("the earlier manual ban is gone: %v, %v", got, te.fw.sets)
	}

	// The failure left the table marked: an element put there behind the
	// engine's back is gone after the Tick.
	te.fw.sets["ssh 198.51.100.50/32"] = time.Hour
	te.Tick(ctx)
	if _, ok := te.fw.sets["ssh 198.51.100.50/32"]; ok || len(te.fw.sets) != 3 {
		t.Fatalf("the table was not loaded anew: %v", te.fw.sets)
	}

	// Unban everything: one load, whatever the number.
	loads := te.fw.loads
	if gone, err := te.Unban(ctx, "", ""); err != nil || len(gone) != 3 || te.fw.loads != loads+1 || len(te.fw.sets) != 0 {
		t.Fatalf("unban all: %v %v, loads %d (was %d), table %v", gone, err, te.fw.loads, loads, te.fw.sets)
	}
	// Nothing to unban is no error and no panic.
	if gone, err := te.Unban(ctx, "", ""); err != nil || len(gone) != 0 {
		t.Fatalf("unban all with no bans: %v %v", gone, err)
	}

	// The guard off while the table could not be deleted: Tick deletes it.
	cfg := testConfig()
	cfg.Enabled = false
	te.fw.deleteErr = errors.New("nft failed")
	if err := te.SetConfig(ctx, cfg); err == nil {
		t.Fatal("SetConfig did not report the failed delete")
	}
	if s := te.Status(ctx, 0); !s.Table || s.Enabled {
		t.Fatalf("status with the table left behind = %+v", s)
	}
	te.fw.deleteErr = nil
	te.Tick(ctx)
	if te.fw.present {
		t.Fatal("the table of a guard that is off is still there after a Tick")
	}
}

func TestBanLimit(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	for i := range maxBans {
		te.st.Bans = append(te.st.Bans, Ban{Key: fmt.Sprintf("10.%d.%d.%d/32", i>>16, i>>8&0xff, i&0xff), Set: SourceSSH, Source: SourceSSH, End: te.now.Add(time.Hour).Unix()})
	}
	te.fail("203.0.113.7", 5)
	if len(te.st.Bans) != maxBans {
		t.Fatalf("%d bans, the limit is %d", len(te.st.Bans), maxBans)
	}
	// Offences are bounded too.
	for i := range maxOffences + 10 {
		te.st.Offences[fmt.Sprintf("ssh|x%d", i)] = offence{Count: 1, LastEnd: te.now.Unix() - int64(i)}
	}
	te.Tick(context.Background())
	if n := len(te.st.Offences); n > maxOffences {
		t.Fatalf("%d offences remembered, the limit is %d", n, maxOffences)
	}
	if _, ok := te.st.Offences["ssh|x0"]; !ok {
		t.Error("the most recent offence was forgotten")
	}
}

func TestIPv6BySubnet(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	for i := range 5 {
		te.now = te.now.Add(time.Second)
		te.fail(fmt.Sprintf("2001:db8:1:2::%x", i+1), 1)
	}
	if got := te.bans(); !slices.Equal(got, []string{"ssh 2001:db8:1:2::/64"}) {
		t.Fatalf("bans = %v", got)
	}
}

func TestNeverBanned(t *testing.T) {
	cfg := testConfig()
	cfg.Allow = []string{"198.51.100.0/24", "2001:db8:9::1"}
	te := newTestEngine(t, cfg, "")
	te.fail("198.51.100.20", 10)
	te.fail("127.0.0.1", 10)
	te.fail("::1", 10)
	te.fail("2001:db8:9::1", 10)
	te.panelFail("127.0.0.1", 10)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("bans = %v", got)
	}
	if _, err := te.BanManual(context.Background(), "198.51.100.20", time.Hour); !errors.Is(err, ErrAllowed) {
		t.Errorf("manual ban of an allowed address: %v", err)
	}
	for _, a := range []string{"127.0.0.1", "::1", "0.0.0.0", "x", "203.0.113.0/24", "fe80::1%eth0"} {
		if _, err := te.BanManual(context.Background(), a, time.Hour); !errors.Is(err, ErrAddress) {
			t.Errorf("manual ban of %s: %v", a, err)
		}
	}
	// Its neighbours in the /64 are not allowed with it.
	te.fail("2001:db8:9::2", 5)
	if got := te.bans(); !slices.Equal(got, []string{"ssh 2001:db8:9::/64"}) {
		t.Fatalf("bans = %v", got)
	}
}

// An exempt address (an administrator at work in the panel) keeps
// reaching the panel: its panel failures do not count, and its count so
// far is forgotten. Its SSH failures count and ban as anyone's: the
// address may be a NAT address or a /64 others share.
func TestExempt(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	ctx := context.Background()
	te.panelFail("203.0.113.7", 4)
	te.fail("203.0.113.7", 4)
	if err := te.Exempt(ctx, "203.0.113.7", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	if ttl := te.fw.sets["exempt 203.0.113.7/32"]; ttl != 30*time.Minute {
		t.Errorf("exempt time = %v", ttl)
	}
	te.panelFail("203.0.113.7", 10)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("an exempt address was banned for its panel failures: %v", got)
	}
	// The fifth SSH failure bans it, exempt or not.
	te.fail("203.0.113.7", 1)
	if got := te.bans(); !slices.Equal(got, []string{"ssh 203.0.113.7/32"}) {
		t.Fatalf("the SSH failures of an exempt address: %v", got)
	}
	// A new table keeps the exemption with the time it has left.
	te.now = te.now.Add(10 * time.Minute)
	if err := te.SetConfig(ctx, testConfig()); err != nil {
		t.Fatal(err)
	}
	if ttl := te.fw.sets["exempt 203.0.113.7/32"]; ttl != 20*time.Minute {
		t.Errorf("exempt time after a reload = %v", ttl)
	}
	// Once it is over, panel failures count again, from nothing.
	te.now = te.now.Add(21 * time.Minute)
	te.panelFail("203.0.113.7", 4)
	if got := te.bans(); len(got) != 1 {
		t.Fatalf("bans = %v", got)
	}
	te.panelFail("203.0.113.7", 1)
	if got := te.bans(); len(got) != 2 {
		t.Fatalf("bans = %v", got)
	}
	if err := te.Exempt(ctx, "127.0.0.1", time.Hour); err != nil {
		t.Errorf("exempting loopback: %v", err)
	}
	if err := te.Exempt(ctx, "203.0.113.7", time.Second); !errors.Is(err, ErrDuration) {
		t.Errorf("a second's exemption: %v", err)
	}
}

// The client of an SSH tunnel to a panel that listens on this machine
// only: its SSH failures do not count, it is listed, its panel failures
// count as anyone's; loopback is not exempted, and the time is bounded.
func TestExemptSSH(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	ctx := context.Background()
	te.fail("203.0.113.7", 4)
	if err := te.ExemptSSH(ctx, "203.0.113.7", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	if ttl := te.fw.sets["exemptssh 203.0.113.7/32"]; ttl != 30*time.Minute {
		t.Errorf("exempt time = %v", ttl)
	}
	te.fail("203.0.113.7", 10)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("a tunnel's client was banned for its SSH failures: %v", got)
	}
	if st := te.Status(ctx, 0); !slices.Equal(st.ExemptSSH, []string{"203.0.113.7/32"}) || len(st.Exempt) != 0 {
		t.Fatalf("status %v %v", st.ExemptSSH, st.Exempt)
	}
	te.panelFail("203.0.113.7", 5)
	if got := te.bans(); len(got) != 1 {
		t.Fatalf("panel failures of a tunnel's client: %v", got)
	}
	// Over: SSH failures count again.
	te.now = te.now.Add(31 * time.Minute)
	te.Tick(ctx)
	te.fail("203.0.113.7", 5)
	if got := te.bans(); len(got) != 2 {
		t.Fatalf("bans after the exemption = %v", got)
	}
	if err := te.ExemptSSH(ctx, "127.0.0.1", time.Hour); err != nil || te.fw.sets["exemptssh 127.0.0.1/32"] != 0 {
		t.Errorf("exempting loopback: %v", err)
	}
	if err := te.ExemptSSH(ctx, "203.0.113.7", time.Second); !errors.Is(err, ErrDuration) {
		t.Errorf("a second's exemption: %v", err)
	}
}

// The tunnels' clients pass for the SSH ports only, before any drop.
func TestRenderExemptSSH(t *testing.T) {
	out := Render(TableSpec{SSHPorts: []int{22, 2222}, PanelPorts: []int{8443}})
	for _, want := range []string{"tcp dport { 22, 2222 } ip saddr @exemptssh4 return", "tcp dport { 22, 2222 } ip6 saddr & ffff:ffff:ffff:ffff:: @exemptssh6 return",
		"set exemptssh4 {", "set exemptssh6 {"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if i, j := strings.Index(out, "@exemptssh4 return"), strings.Index(out, "@all4 counter drop"); i < 0 || j < 0 || i > j {
		t.Errorf("the SSH exemption is not before the drops:\n%s", out)
	}
	if out := Render(TableSpec{PanelPorts: []int{8443}}); strings.Contains(out, "@exemptssh4 return") {
		t.Errorf("SSH exemption rules without SSH ports:\n%s", out)
	}
}

func TestEscalationAndExpiry(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	ctx := context.Background()
	want := []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour}
	for i, d := range want {
		te.fail("203.0.113.7", 5)
		b := te.Status(ctx, 0).Bans
		if len(b) != 1 || b[0].Offence != i+1 || time.Duration(b[0].End-b[0].Start)*time.Second != d {
			t.Fatalf("ban %d = %+v, want %v", i+1, b, d)
		}
		te.now = te.now.Add(d + time.Minute)
		te.Tick(ctx)
		if got := te.bans(); len(got) != 0 {
			t.Fatalf("ban %d did not expire: %v", i+1, got)
		}
	}
	h := te.Status(ctx, 10).History
	if len(h) != 3 || h[0].Offence != 3 || h[0].EndReason != EndExpired {
		t.Fatalf("history = %+v", h)
	}
	// Quiet for longer than the forget time: a first offender again.
	te.now = te.now.Add(DefaultForget + time.Hour)
	te.Tick(ctx)
	te.fail("203.0.113.7", 5)
	if b := te.Status(ctx, 0).Bans; len(b) != 1 || b[0].Offence != 1 {
		t.Fatalf("after the quiet time: %+v", b)
	}
}

func TestBanDuration(t *testing.T) {
	for _, tc := range []struct {
		base    time.Duration
		offence int
		want    time.Duration
	}{
		{time.Hour, 1, time.Hour},
		{time.Hour, 4, 8 * time.Hour},
		{time.Hour, 50, DefaultEscalated},
		{time.Hour, 1 << 30, DefaultEscalated},
		{5 * 24 * time.Hour, 2, DefaultEscalated},
		{Permanent, 3, Permanent},
	} {
		if got := banDuration(tc.base, tc.offence, DefaultTuning().Escalated()); got != tc.want {
			t.Errorf("banDuration(%v, %d) = %v, want %v", tc.base, tc.offence, got, tc.want)
		}
	}
}

func TestScopeAll(t *testing.T) {
	cfg := testConfig()
	s := cfg.Sources[SourceSSH]
	s.Scope = ScopeAll
	cfg.Sources[SourceSSH] = s
	te := newTestEngine(t, cfg, "")
	te.fail("203.0.113.7", 5)
	if got := te.bans(); !slices.Equal(got, []string{"all 203.0.113.7/32"}) {
		t.Fatalf("bans = %v", got)
	}
}

// Switching the guard off lifts every ban, and it does so although the
// daemon is stopped for it and never told: what was banned before the
// guard was last switched on is gone when it comes back.
func TestBansFromBeforeTheSwitchAreGone(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFile)
	te := newTestEngine(t, testConfig(), path)
	ctx := context.Background()
	te.fail("203.0.113.7", 5)
	if _, err := te.BanManual(ctx, "203.0.113.9", Permanent); err != nil {
		t.Fatal(err)
	}
	te.Flush()
	off := te.now

	// The daemon was stopped; a new one starts after the guard was
	// switched on again a minute later.
	cfg := testConfig()
	cfg.EnabledSince = off.Add(time.Minute).Unix()
	te2 := newTestEngine(t, cfg, path)
	te2.now = off.Add(2 * time.Minute)
	if err := te2.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := te2.bans(); len(got) != 0 || len(te2.fw.sets) != 0 {
		t.Fatalf("bans from before the switch: %v, table %v", got, te2.fw.sets)
	}
	if h := te2.Status(ctx, 10).History; len(h) != 2 || h[0].EndReason != EndUnbanned {
		t.Fatalf("history = %+v", h)
	}
	// What is banned from then on stays through a reload and a restart.
	te2.now = te2.now.Add(time.Minute)
	te2.fail("203.0.113.8", 5)
	if err := te2.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	te2.Flush()
	te3 := newTestEngine(t, cfg, path)
	te3.now = te2.now.Add(time.Minute)
	if err := te3.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := te3.bans(); !slices.Equal(got, []string{"ssh 203.0.113.8/32"}) {
		t.Fatalf("bans made since the switch: %v", got)
	}
	// A configuration without the time (an older helper's) lifts nothing,
	// and the same time again does not either.
	old := testConfig()
	if err := te3.SetConfig(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := te3.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := te3.bans(); len(got) != 1 {
		t.Fatalf("bans with no time recorded, then the same time: %v", got)
	}
	// A clock set back after the switch changes nothing: the bans' own
	// times are not what is compared.
	te3.now = te3.now.Add(-24 * time.Hour)
	if err := te3.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := te3.bans(); len(got) != 1 {
		t.Fatalf("bans after the clock was set back: %v", got)
	}
}

// The journal is read again after a restart. What did not count the first
// time must not count the second: failures from before the guard was
// switched on, and those of an address that was exempt when it made them.
func TestJournalReadAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFile)
	ctx := context.Background()
	cfg := testConfig()
	te := newTestEngine(t, cfg, path)
	start := te.now

	// An administrator at work fails panel sign-ins: not counted.
	if err := te.Exempt(ctx, "203.0.113.7", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	te.now = start.Add(time.Minute)
	te.panelFail("203.0.113.7", 7)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("an exempt address banned: %v", got)
	}
	te.Flush()

	// The daemon restarts and reads the same lines again, two minutes on.
	te2 := newTestEngine(t, cfg, path)
	te2.now = start.Add(time.Minute)
	replay := func(e *testEngine, addr string, n int) {
		at := e.now
		e.now = start.Add(3 * time.Minute)
		for i := range n {
			e.Handle(ctx, Entry{Unit: PanelUnit, UID: "998", Time: at.Add(time.Duration(i-n) * time.Second),
				Message: `level=WARN msg="sign-in failed" remote=` + addr + ` reason=credentials user=admin`})
		}
	}
	replay(te2, "203.0.113.7", 7)
	if got := te2.bans(); len(got) != 0 {
		t.Fatalf("read again after a restart, the exempt address's failures banned it: %v", got)
	}
	if s := te2.Status(ctx, 0); !slices.Equal(s.Exempt, []string{"203.0.113.7/32"}) {
		t.Fatalf("the exemption after a restart: %v", s.Exempt)
	}
	if ttl := te2.fw.sets["exempt 203.0.113.7/32"]; ttl <= 0 || ttl > 30*time.Minute {
		t.Errorf("the exemption in the table after a restart: %v", ttl)
	}
	// Another address's failures in the same lines do count.
	te2.now = start.Add(time.Minute)
	replay(te2, "203.0.113.8", 5)
	if got := te2.bans(); !slices.Equal(got, []string{"panel 203.0.113.8/32"}) {
		t.Fatalf("bans = %v", got)
	}

	// The exemption has run out: failures made while it held still do
	// not count when the lines come by once more; later ones do.
	te3 := newTestEngine(t, cfg, path)
	te3.now = start.Add(32 * time.Minute)
	cfg3 := cfg
	s := cfg3.Sources[SourcePanel]
	s.WindowSeconds = 3600
	cfg3.Sources = map[string]Source{SourceSSH: cfg.Sources[SourceSSH], SourcePanel: s}
	if err := te3.SetConfig(ctx, cfg3); err != nil {
		t.Fatal(err)
	}
	te3.Tick(ctx)
	for i := range 7 {
		te3.Handle(ctx, Entry{Unit: PanelUnit, UID: "998", Time: start.Add(time.Minute + time.Duration(i)*time.Second),
			Message: `level=WARN msg="sign-in failed" remote=203.0.113.7 reason=credentials user=admin`})
	}
	if got := te3.bans(); slices.Contains(got, "panel 203.0.113.7/32") {
		t.Fatalf("failures from the time of an exemption that ran out counted: %v", got)
	}
	te3.panelFail("203.0.113.7", 5)
	if got := te3.bans(); !slices.Contains(got, "panel 203.0.113.7/32") {
		t.Fatalf("failures after the exemption ran out did not count: %v", got)
	}

	// An address taken off the list of those never banned: what it did
	// while on it does not count, live or read again; what it does after
	// does.
	listed := cfg
	listed.Allow = []string{"198.51.100.0/24"}
	tl := newTestEngine(t, listed, filepath.Join(t.TempDir(), stateFile))
	tl.fail("198.51.100.20", 6)
	tl.now = tl.now.Add(time.Minute)
	if err := tl.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	tl.Flush()
	again := func(e *testEngine) {
		for i := range 6 {
			e.Handle(ctx, Entry{Unit: "ssh.service", UID: "0", Time: start.Add(time.Duration(i-6) * time.Second),
				Message: "Failed password for root from 198.51.100.20 port 4000 ssh2"})
		}
	}
	again(tl)
	tl2 := newTestEngine(t, cfg, tl.statePath)
	tl2.now = tl.now.Add(time.Minute)
	again(tl2)
	if got := append(tl.bans(), tl2.bans()...); len(got) != 0 {
		t.Fatalf("failures from the time on the list banned once it was off it: %v", got)
	}
	tl2.fail("198.51.100.20", 5)
	if got := tl2.bans(); !slices.Equal(got, []string{"ssh 198.51.100.20/32"}) {
		t.Fatalf("failures after leaving the list: %v", got)
	}

	// Switched off and on: nothing from before counts, whoever made it.
	on := cfg
	on.EnabledSince = start.Add(40 * time.Minute).Unix()
	te4 := newTestEngine(t, on, path)
	te4.now = start.Add(41 * time.Minute)
	if err := te4.SetConfig(ctx, on); err != nil {
		t.Fatal(err)
	}
	if !te4.Since().Equal(time.Unix(on.EnabledSince, 0)) {
		t.Errorf("the journal is read from %v, want from when the guard was switched on", te4.Since())
	}
	for i := range 10 {
		te4.Handle(ctx, Entry{Unit: "ssh.service", UID: "0", Time: start.Add(39*time.Minute + time.Duration(i)*time.Second),
			Message: "Failed password for root from 203.0.113.30 port 4000 ssh2"})
	}
	if got := te4.bans(); len(got) != 0 {
		t.Fatalf("failures from before the guard was switched on banned: %v", got)
	}
	te4.fail("203.0.113.30", 5)
	if got := te4.bans(); !slices.Equal(got, []string{"ssh 203.0.113.30/32"}) {
		t.Fatalf("failures since it was switched on: %v", got)
	}
}

func TestSourceOff(t *testing.T) {
	cfg := testConfig()
	te := newTestEngine(t, cfg, "")
	ctx := context.Background()
	te.fail("203.0.113.7", 5)
	te.panelFail("203.0.113.8", 5)
	if _, err := te.BanManual(ctx, "203.0.113.9", time.Hour); err != nil {
		t.Fatal(err)
	}
	s := cfg.Sources[SourceSSH]
	s.Enabled = false
	cfg.Sources = map[string]Source{SourceSSH: s, SourcePanel: cfg.Sources[SourcePanel]}
	if err := te.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := te.bans(); !slices.Equal(got, []string{"all 203.0.113.9/32", "panel 203.0.113.8/32"}) {
		t.Fatalf("bans = %v", got)
	}
	if _, ok := te.fw.sets["ssh 203.0.113.7/32"]; ok {
		t.Error("the ban of a source switched off is still in the table")
	}
	te.fail("203.0.113.10", 10)
	if got := te.bans(); len(got) != 2 {
		t.Fatalf("a source that is off banned: %v", got)
	}
	// Newly allowed addresses are let go.
	cfg.Allow = []string{"203.0.113.8"}
	if err := te.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := te.bans(); !slices.Equal(got, []string{"all 203.0.113.9/32"}) {
		t.Fatalf("bans = %v", got)
	}
	// The guard off: no table, no bans.
	cfg.Enabled = false
	if err := te.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if te.fw.present || len(te.bans()) != 0 {
		t.Fatalf("off: table %v, bans %v", te.fw.present, te.bans())
	}
	if _, err := te.BanManual(ctx, "203.0.113.9", time.Hour); !errors.Is(err, ErrDisabled) {
		t.Errorf("manual ban while off: %v", err)
	}
	te.fail("203.0.113.11", 10)
	if len(te.bans()) != 0 {
		t.Error("banned while off")
	}
}

func TestUnban(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	ctx := context.Background()
	te.fail("203.0.113.7", 5)
	te.panelFail("203.0.113.7", 5)
	te.fail("203.0.113.8", 5)
	if _, err := te.Unban(ctx, "", "203.0.113.99"); !errors.Is(err, ErrNotBanned) {
		t.Errorf("unban of an address not banned: %v", err)
	}
	if _, err := te.Unban(ctx, "nope", ""); !errors.Is(err, ErrUnknownSet) {
		t.Errorf("unknown set: %v", err)
	}
	gone, err := te.Unban(ctx, SourceSSH, "203.0.113.7")
	if err != nil || len(gone) != 1 {
		t.Fatalf("unban: %v %v", gone, err)
	}
	if got := te.bans(); !slices.Equal(got, []string{"panel 203.0.113.7/32", "ssh 203.0.113.8/32"}) {
		t.Fatalf("bans = %v", got)
	}
	if _, ok := te.fw.sets["ssh 203.0.113.7/32"]; ok {
		t.Error("still in the table")
	}
	// The failures behind the lifted ban do not ban again when the journal
	// is read again, and the next ban is a first one.
	te.fail("203.0.113.7", 5)
	if got := te.bans(); len(got) != 2 {
		t.Fatalf("old failures banned again: %v", got)
	}
	te.now = te.now.Add(time.Minute)
	te.fail("203.0.113.7", 5)
	var again Ban
	for _, b := range te.Status(ctx, 0).Bans {
		if b.Set == SourceSSH && b.Key == "203.0.113.7/32" {
			again = b
		}
	}
	if again.Offence != 1 || again.End-again.Start != 3600 {
		t.Errorf("ban after an unban = %+v", again)
	}
	gone, err = te.Unban(ctx, "", "")
	if err != nil || len(gone) != 3 || len(te.bans()) != 0 || len(te.fw.sets) != 0 {
		t.Fatalf("unban all: %v %v, left %v, table %v", gone, err, te.bans(), te.fw.sets)
	}
	if h := te.Status(ctx, 2).History; len(h) != 2 || h[0].EndReason != EndUnbanned {
		t.Errorf("history = %+v", h)
	}
}

func TestManualBan(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	ctx := context.Background()
	b, err := te.BanManual(ctx, "2001:db8::7", 2*time.Hour)
	if err != nil || b.Set != SetAll || b.Key != "2001:db8::/64" || b.Source != SourceManual || b.End-b.Start != 7200 {
		t.Fatalf("ban = %+v, %v", b, err)
	}
	// Again: replaced, not doubled.
	b, err = te.BanManual(ctx, "2001:db8::/64", time.Hour)
	if err != nil || b.End-b.Start != 3600 || len(te.bans()) != 1 {
		t.Fatalf("second ban = %+v, %v, bans %v", b, err, te.bans())
	}
	if ttl := te.fw.sets["all 2001:db8::/64"]; ttl != time.Hour {
		t.Errorf("time in the set = %v", ttl)
	}
	for _, d := range []time.Duration{time.Second, Permanent + time.Second} {
		if _, err := te.BanManual(ctx, "203.0.113.7", d); !errors.Is(err, ErrDuration) {
			t.Errorf("ban for %v: %v", d, err)
		}
	}
}

// A failed Put keeps the count, and the next failure tries again.
func TestBanRetried(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	te.fw.putErr = errors.New("nft failed")
	te.fail("203.0.113.7", 5)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("recorded a ban that was not made: %v", got)
	}
	te.fw.putErr = nil
	te.now = te.now.Add(time.Second)
	te.fail("203.0.113.7", 1)
	if got := te.bans(); len(got) != 1 {
		t.Fatalf("bans = %v", got)
	}
}

// What a restart keeps: the bans with the time they have left, and no
// second ban for the failures the journal shows again.
func TestRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFile)
	te := newTestEngine(t, testConfig(), path)
	te.fail("203.0.113.7", 5)
	te.fail("203.0.113.8", 5)
	start := te.now

	te2 := newTestEngine(t, testConfig(), path)
	te2.now = start.Add(20 * time.Minute)
	if err := te2.SetConfig(context.Background(), testConfig()); err != nil {
		t.Fatal(err)
	}
	if got := te2.bans(); len(got) != 2 {
		t.Fatalf("bans after a restart = %v", got)
	}
	if ttl := te2.fw.sets["ssh 203.0.113.7/32"]; ttl != 40*time.Minute {
		t.Errorf("time left in the table = %v, want 40m", ttl)
	}
	// The journal again, from before the ban.
	te2.now = start
	te2.fail("203.0.113.7", 5)
	te2.now = start.Add(20 * time.Minute)
	if b := te2.Status(context.Background(), 0); len(b.Bans) != 2 || b.Seq != 2 {
		t.Fatalf("after reading the journal again: %+v", b)
	}

	// Started after the bans ran out: nothing in the table, both in the
	// history.
	te3 := newTestEngine(t, testConfig(), path)
	te3.now = start.Add(2 * time.Hour)
	if err := te3.SetConfig(context.Background(), testConfig()); err != nil {
		t.Fatal(err)
	}
	if s := te3.Status(context.Background(), 10); len(s.Bans) != 0 || len(s.History) != 2 || len(te3.fw.sets) != 0 {
		t.Fatalf("after the bans ran out: %+v, table %v", s, te3.fw.sets)
	}
}

func TestTableComesBack(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	te.fail("203.0.113.7", 5)
	te.fw.present, te.fw.sets = false, map[string]time.Duration{}
	te.now = te.now.Add(10 * time.Minute)
	te.Tick(context.Background())
	if !te.fw.present || te.fw.sets["ssh 203.0.113.7/32"] != 50*time.Minute {
		t.Fatalf("table %v, sets %v", te.fw.present, te.fw.sets)
	}
}

func TestConfigValidate(t *testing.T) {
	ok := testConfig()
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := func(name string, change func(*Config)) {
		c := testConfig()
		c.Sources = map[string]Source{SourceSSH: DefaultSource(), SourcePanel: DefaultSource()}
		change(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	src := func(change func(*Source)) func(*Config) {
		return func(c *Config) {
			s := c.Sources[SourceSSH]
			change(&s)
			c.Sources[SourceSSH] = s
		}
	}
	bad("unknown source", func(c *Config) { c.Sources["ftp"] = DefaultSource() })
	bad("one failure", src(func(s *Source) { s.MaxFailures = 1 }))
	bad("short window", src(func(s *Source) { s.WindowSeconds = 5 }))
	bad("long window", src(func(s *Source) { s.WindowSeconds = 100000 }))
	bad("short ban", src(func(s *Source) { s.BanSeconds = 0 }))
	bad("scope", src(func(s *Source) { s.Scope = "some" }))
	bad("port", func(c *Config) { c.SSHPorts = []int{0} })
	bad("allow", func(c *Config) { c.Allow = []string{"example.org"} })
	bad("allow zone", func(c *Config) { c.Allow = []string{"fe80::1%eth0"} })
	bad("window wraps", src(func(s *Source) { s.WindowSeconds = 1 << 62 }))
	bad("ban wraps", src(func(s *Source) { s.BanSeconds = -1 << 62 }))
	for _, a := range []string{"::ffff:0:0/80", "::ffff:10.0.0.0/104", "0.0.0.0/0", "::/0"} {
		if p, err := ParseAllow(a); err != nil || !p.IsValid() {
			t.Errorf("ParseAllow(%s) = %v, %v", a, p, err)
		}
	}

	if p, err := ParseAllow("10.1.2.3/8"); err != nil || p.String() != "10.0.0.0/8" {
		t.Errorf("ParseAllow masks: %v %v", p, err)
	}
	if p, err := ParseAllow("::ffff:10.1.2.3"); err != nil || p.String() != "10.1.2.3/32" {
		t.Errorf("ParseAllow unmaps: %v %v", p, err)
	}

	// No file: the guard is off.
	c, err := LoadConfig(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || c.Enabled {
		t.Errorf("missing file: %+v, %v", c, err)
	}
}

func TestTracker(t *testing.T) {
	tr := newTracker(10)
	base := time.Unix(1000, 0)
	for i := range 30 {
		k := trackKey{SourceSSH, netip.MustParsePrefix(fmt.Sprintf("10.0.0.%d/32", i))}
		tr.add(k, base.Add(time.Duration(i)*time.Second), time.Hour, 5)
		if len(tr.hits) > 10 {
			t.Fatalf("%d keys tracked, the limit is 10", len(tr.hits))
		}
	}
	// Outside the window everything goes.
	tr.sweep(base.Add(2*time.Hour), time.Hour)
	if len(tr.hits) != 0 {
		t.Errorf("%d keys left after the window", len(tr.hits))
	}
	k := trackKey{SourceSSH, netip.MustParsePrefix("10.0.0.1/32")}
	for i := range 20 {
		if n := tr.add(k, base.Add(time.Duration(i)*time.Second), time.Hour, 5); n > 5 {
			t.Fatalf("kept %d times, asked for 5", n)
		}
	}
}

func TestRender(t *testing.T) {
	spec := TableSpec{
		SSHPorts: []int{2222, 22, 22}, PanelPorts: []int{8443},
		Allow: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8:9::1/128")},
		Elements: map[string][]Element{
			SourceSSH: {{netip.MustParsePrefix("203.0.113.7/32"), 90 * time.Minute}, {netip.MustParsePrefix("2001:db8:1:2::/64"), 30 * time.Second}},
			setExempt: {{netip.MustParsePrefix("198.51.100.1/32"), time.Minute}},
		},
	}
	out := Render(spec)
	for _, want := range []string{
		"table inet cairn_guard\ndelete table inet cairn_guard\ntable inet cairn_guard {\n",
		"type filter hook prerouting priority -350; policy accept;",
		"icmpv6 type { nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } return",
		"elements = { 10.0.0.0/8 }",
		"elements = { 2001:db8:9::1/128 }",
		"set ssh4 {\n\t\ttype ipv4_addr\n\t\tflags timeout\n\t\tsize 65536\n\t\telements = { 203.0.113.7 timeout 5400s }\n",
		"elements = { 2001:db8:1:2:: timeout 30s }",
		"elements = { 198.51.100.1 timeout 60s }",
		"tcp dport { 22, 2222 } ip saddr @ssh4 counter drop",
		"tcp dport { 22, 2222 } ip6 saddr & ffff:ffff:ffff:ffff:: @ssh6 counter drop",
		"tcp dport { 8443 } ip saddr @panel4 counter drop",
		"ip6 saddr & ffff:ffff:ffff:ffff:: @all6 counter drop",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the table lacks %q:\n%s", want, out)
		}
	}
	// The exempt addresses pass for the panel's ports only, never for
	// everything.
	for _, want := range []string{"tcp dport { 8443 } ip saddr @exempt4 return", "tcp dport { 8443 } ip6 saddr & ffff:ffff:ffff:ffff:: @exempt6 return"} {
		if !strings.Contains(out, want) {
			t.Errorf("the table lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\t\tip saddr @exempt4 return") || strings.Contains(out, "\t\tip6 saddr & ffff:ffff:ffff:ffff:: @exempt6 return") {
		t.Errorf("an exempt address passes on every port:\n%s", out)
	}
	// The order decides: never banned and exempt before any drop.
	order := []string{`iifname "lo" return`, "@allow4 return", "@allow6 return", "@exempt4 return", "@exempt6 return", "@all4 counter drop", "@ssh4 counter drop", "@panel4 counter drop"}
	at := -1
	for _, s := range order {
		i := strings.Index(out, s)
		if i < 0 || i < at {
			t.Fatalf("%q out of order (at %d, after %d):\n%s", s, i, at, out)
		}
		at = i
	}
	// A service without ports has no rule (and its bans no effect).
	if out := Render(TableSpec{PanelPorts: []int{8443}}); strings.Contains(out, "@ssh4") || !strings.Contains(out, "@panel4") {
		t.Errorf("rules without ports:\n%s", out)
	}
	// Without the panel's ports the exempt addresses pass nowhere.
	if out := Render(TableSpec{SSHPorts: []int{22}}); strings.Contains(out, "@exempt4 return") || strings.Contains(out, "@exempt6 return") {
		t.Errorf("exempt rules without the panel's ports:\n%s", out)
	}

	key := netip.MustParsePrefix("2001:db8:1:2::/64")
	if got, want := putScript(SetAll, key, time.Hour), "add element inet cairn_guard all6 { 2001:db8:1:2:: timeout 3600s }\ndelete element inet cairn_guard all6 { 2001:db8:1:2:: }\nadd element inet cairn_guard all6 { 2001:db8:1:2:: timeout 3600s }\n"; got != want {
		t.Errorf("putScript = %q", got)
	}
	if got, want := removeScript(SourceSSH, netip.MustParsePrefix("203.0.113.7/32")), "add element inet cairn_guard ssh4 { 203.0.113.7 timeout 1s }\ndelete element inet cairn_guard ssh4 { 203.0.113.7 }\n"; got != want {
		t.Errorf("removeScript = %q", got)
	}
}

func TestJournal(t *testing.T) {
	args := strings.Join(journalArgs(time.Unix(1700000000, 0), ""), " ")
	if !strings.Contains(args, "--since=@1700000000") || !strings.HasSuffix(args, "SYSLOG_IDENTIFIER=sshd SYSLOG_IDENTIFIER=sshd-session SYSLOG_IDENTIFIER=sshd-auth + _SYSTEMD_UNIT=cairn-web.service") {
		t.Errorf("args = %s", args)
	}
	if args := strings.Join(journalArgs(time.Unix(1700000000, 0), "s=abc"), " "); !strings.Contains(args, "--after-cursor=s=abc") || strings.Contains(args, "--since") {
		t.Errorf("args with a cursor = %s", args)
	}

	lines := `{"__CURSOR":"c1","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"one","_SYSTEMD_UNIT":"ssh.service","_UID":"0"}
not json
{"__CURSOR":"c2","__REALTIME_TIMESTAMP":"1700000001000000","MESSAGE":[116,119,111],"_SYSTEMD_UNIT":"ssh.service","_UID":"0"}
{"__CURSOR":"c3","__REALTIME_TIMESTAMP":"1700000002000000","MESSAGE":"` + strings.Repeat("x", lineMax) + `","_SYSTEMD_UNIT":"ssh.service","_UID":"0"}
{"__CURSOR":"c4","__REALTIME_TIMESTAMP":"1700000003000000","MESSAGE":"four","_SYSTEMD_UNIT":"cairn-web.service","_UID":"998"}`
	var got []string
	pos := readEntries(strings.NewReader(lines), position{}, func(e Entry) { got = append(got, e.Message+"@"+e.Unit) })
	if !slices.Equal(got, []string{"one@ssh.service", "two@ssh.service", "four@cairn-web.service"}) {
		t.Errorf("entries = %v", got)
	}
	if pos.cursor != "c4" || !pos.last.Equal(time.Unix(1700000003, 0)) {
		t.Errorf("position = %+v", pos)
	}
	// Without a cursor to go on from, what was handled is skipped.
	got = nil
	readEntries(strings.NewReader(lines), position{last: time.Unix(1700000001, 0)}, func(e Entry) { got = append(got, e.Message) })
	if !slices.Equal(got, []string{"four"}) {
		t.Errorf("entries after the last one handled = %v", got)
	}
}

func TestControl(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	reloads := 0
	srv := &Server{Engine: te.Engine, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Reload: func(context.Context) error { reloads++; return nil }}
	ctx := context.Background()
	te.fail("203.0.113.7", 5)

	r := srv.handle(ctx, Request{Op: OpStatus})
	if r.Code != "" || r.Status == nil || len(r.Status.Bans) != 1 || !r.Status.Enabled || !r.Status.Table {
		t.Fatalf("status = %+v", r)
	}
	if r := srv.handle(ctx, Request{Op: OpBan, Address: "203.0.113.8", Seconds: 600}); r.Code != "" || len(r.Bans) != 1 || r.Bans[0].Set != SetAll {
		t.Errorf("ban = %+v", r)
	}
	for req, code := range map[Request]string{
		{Op: OpBan, Address: "127.0.0.1", Seconds: 600}:      CodeAddress,
		{Op: OpBan, Address: "203.0.113.9", Seconds: 1}:      CodeDuration,
		{Op: OpUnban, Address: "203.0.113.99"}:               CodeNotBanned,
		{Op: OpUnban, Set: "x"}:                              CodeBadRequest,
		{Op: OpExempt, Address: "nope", Seconds: 600}:        CodeAddress,
		{Op: "shutdown"}:                                     CodeBadRequest,
		{Op: OpExempt, Address: "203.0.113.9", Seconds: 600}: "",
		{Op: OpReload}:                                       "",
	} {
		if r := srv.handle(ctx, req); r.Code != code {
			t.Errorf("%+v: code %q, want %q", req, r.Code, code)
		}
	}
	if reloads != 1 {
		t.Errorf("reloads = %d", reloads)
	}
	if r := srv.handle(ctx, Request{Op: OpUnban}); r.Code != "" || len(r.Bans) != 2 {
		t.Errorf("unban all = %+v", r)
	}

	// Over the socket.
	path := filepath.Join(t.TempDir(), "guard.sock")
	if err := srv.Listen(path); err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ctx)
	defer func() { _ = srv.Close() }()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the socket's mode: %v, %v", info, err)
	}
	resp, err := Call(ctx, path, Request{Op: OpStatus})
	if os.Geteuid() != 0 {
		// Only root is answered: the server hangs up on anyone else.
		if err == nil {
			t.Fatalf("answered a peer that is not root: %+v", resp)
		}
		return
	}
	if err != nil || resp.Status == nil || !resp.Status.Enabled {
		t.Fatalf("status over the socket = %+v, %v", resp, err)
	}
	var refused *Error
	if _, err := Call(ctx, path, Request{Op: OpBan, Address: "::1", Seconds: 600}); !errors.As(err, &refused) || refused.Code != CodeAddress {
		t.Errorf("refusal over the socket: %v", err)
	}
}

func TestSSHDUIDs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "passwd")
	if err := os.WriteFile(p, []byte("root:x:0:0:root:/root:/bin/bash\nsshd:x:105:65534::/run/sshd:/usr/sbin/nologin\nbroken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sshdUIDs(p); !slices.Equal(got, []string{"0", "105"}) {
		t.Errorf("sshdUIDs = %v", got)
	}
	if got := sshdUIDs(filepath.Join(dir, "none")); !slices.Equal(got, []string{"0"}) {
		t.Errorf("sshdUIDs without the file = %v", got)
	}
}

// A flush of the whole ruleset takes the table away: Check, which the
// daemon runs more often than Tick, puts it back with the bans' remaining
// times, and does nothing while it is there.
func TestCheckPutsTheTableBack(t *testing.T) {
	te := newTestEngine(t, testConfig(), "")
	ctx := context.Background()
	te.fail("203.0.113.7", 5)
	loads := te.fw.loads
	te.Check(ctx)
	if te.fw.loads != loads {
		t.Fatalf("Check loaded a table that was there: %d loads, was %d", te.fw.loads, loads)
	}
	te.fw.present, te.fw.sets = false, map[string]time.Duration{}
	te.now = te.now.Add(20 * time.Minute)
	te.Check(ctx)
	if !te.fw.present || te.fw.loads != loads+1 {
		t.Fatalf("the table is not back: present %v, %d loads", te.fw.present, te.fw.loads)
	}
	if ttl := te.fw.sets["ssh 203.0.113.7/32"]; ttl != 40*time.Minute {
		t.Errorf("time left in the set = %v, want 40m", ttl)
	}
}
