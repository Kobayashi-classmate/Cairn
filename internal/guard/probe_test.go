// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The probe line: exactly cairn-web's line, from cairn-web's unit, with
// nothing after the address.
func TestMatchProbe(t *testing.T) {
	tests := []struct {
		msg  string
		ok   bool
		addr string
	}{
		{`time=2026-12-03T10:00:00.000+08:00 level=WARN msg="entry probe" remote=203.0.113.7`, true, "203.0.113.7"},
		{`level=WARN msg="entry probe" remote=2001:db8::5`, true, "2001:db8::5"},
		{`level=WARN msg="entry probe" remote=::ffff:203.0.113.7`, true, "203.0.113.7"},
		// Anything after the address: not the panel's line.
		{`level=WARN msg="entry probe" remote=203.0.113.7 path=/x`, false, ""},
		{`level=WARN msg="entry probe" remote=203.0.113.7 `, false, ""},
		{`level=WARN msg="entry probe" remote=203.0.113.7` + "\n", false, ""},
		// Other levels, other messages, messages that start the same.
		{`level=INFO msg="entry probe" remote=203.0.113.7`, false, ""},
		{`level=WARN msg="entry probes not logged" count=12`, false, ""},
		{`level=WARN msg="entry probe!" remote=203.0.113.7`, false, ""},
		{`level=WARN msg=entry probe remote=203.0.113.7`, false, ""},
		// Not an address.
		{`level=WARN msg="entry probe" remote=localhost`, false, ""},
		{`level=WARN msg="entry probe" remote="203.0.113.7"`, false, ""},
		{`level=WARN msg="entry probe" remote=`, false, ""},
		// The text inside another line's value, quotes escaped: no match.
		{`level=WARN msg="sign-in failed" remote=203.0.113.9 reason=credentials user="x\" level=WARN msg=\"entry probe\" remote=198.51.100.1"`, true, "203.0.113.9"},
		{`level=INFO msg=request note="level=WARN msg=\"entry probe\" remote=198.51.100.1"`, false, ""},
	}
	for _, tc := range tests {
		ev, ok := testRules.Match(panelEntry(tc.msg))
		if ok != tc.ok {
			t.Errorf("%q: matched %v, want %v", tc.msg, ok, tc.ok)
			continue
		}
		if !ok || tc.addr == "203.0.113.9" {
			// The sign-in line above stays the sign-in line of its own
			// address, whatever its user name holds.
			if ok && (ev.Source != SourcePanel || ev.Addr.String() != tc.addr) {
				t.Errorf("%q: got %+v", tc.msg, ev)
			}
			continue
		}
		if ev.Source != SourceProbe || !ev.Failure || ev.Reason != "probe" || ev.User != "" || ev.Addr.String() != tc.addr {
			t.Errorf("%q: got %+v", tc.msg, ev)
		}
	}
	line := `level=WARN msg="entry probe" remote=203.0.113.7`
	for _, e := range []Entry{
		{Unit: "evil.service", UID: "998", Message: line},
		{Unit: "cairn-web.service.evil", UID: "998", Message: line},
		{Unit: "", UID: "998", Message: line},
		{Unit: "sshd.service", UID: "0", Message: line},
	} {
		if _, ok := testRules.Match(e); ok {
			t.Errorf("the probe line matched from unit %q", e.Unit)
		}
	}
}

// API token failures are the sign-in failure line with reason=token: the
// panel source counts them with no rule of their own.
func TestMatchTokenFailure(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		ok   bool
		addr string
	}{
		{`time=x level=WARN msg="sign-in failed" remote=203.0.113.7 reason=token user=""`, true, "203.0.113.7"},
		{`level=WARN msg="sign-in failed" remote=2001:db8::5 reason=token user=""`, true, "2001:db8::5"},
		{`level=WARN msg="sign-in failed" remote=203.0.113.7 reason=locked user=""`, true, "203.0.113.7"},
		{`level=WARN msg="sign-in failed" remote=203.0.113.7 reason=Token user=""`, false, ""},
	} {
		ev, ok := testRules.Match(panelEntry(tc.msg))
		if ok != tc.ok || ok && (ev.Source != SourcePanel || ev.Addr.String() != tc.addr || ev.User != "") {
			t.Errorf("%q: %+v %v", tc.msg, ev, ok)
		}
	}
}

func (te *testEngine) probe(addr string, n int) {
	for i := range n {
		te.Handle(context.Background(), Entry{Unit: PanelUnit, UID: "998", Time: te.now.Add(time.Duration(i-n) * time.Second),
			Message: `level=WARN msg="entry probe" remote=` + addr})
	}
}

// Probes ban at their own threshold into the panel's set; an exempt
// administrator's probes do not count; "all" blocks every port.
func TestProbeSource(t *testing.T) {
	cfg := testConfig()
	if s := cfg.Sources[SourceProbe]; s != DefaultProbeSource() || s.MaxFailures != 20 || s.Window() != 10*time.Minute || s.Ban() != time.Hour || !s.Enabled || s.Scope != ScopePorts {
		t.Fatalf("default probe source %+v", s)
	}
	te := newTestEngine(t, cfg, "")
	ctx := context.Background()
	te.probe("203.0.113.7", 19)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("banned after 19 probes: %v", got)
	}
	te.probe("203.0.113.7", 1)
	if got := te.bans(); !slices.Equal(got, []string{"panel 203.0.113.7/32"}) {
		t.Fatalf("bans %v", got)
	}
	b := te.Status(ctx, 0).Bans[0]
	if b.Source != SourceProbe || b.Reason != "probe" || b.User != "" || te.fw.sets["panel 203.0.113.7/32"] != time.Hour {
		t.Fatalf("ban %+v, sets %v", b, te.fw.sets)
	}
	// Panel failures of an address banned for probing make no second ban
	// in the same set.
	te.panelFail("203.0.113.7", 5)
	if got := te.bans(); len(got) != 1 {
		t.Fatalf("bans %v", got)
	}
	// Unbanning the panel's set lifts it.
	if gone, err := te.Unban(ctx, SourcePanel, "203.0.113.7"); err != nil || len(gone) != 1 || gone[0].Source != SourceProbe {
		t.Fatalf("unban %+v %v", gone, err)
	}

	// An administrator at work: exempt, its probes do not count.
	if err := te.Exempt(ctx, "198.51.100.4", DefaultExempt); err != nil {
		t.Fatal(err)
	}
	te.probe("198.51.100.4", 40)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("an exempt address was banned for probing: %v", got)
	}

	// Every port.
	cfg.Sources[SourceProbe] = Source{Enabled: true, MaxFailures: 3, WindowSeconds: 60, BanSeconds: 120, Scope: ScopeAll}
	if err := te.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	te.probe("192.0.2.33", 3)
	if got := te.bans(); !slices.Equal(got, []string{"all 192.0.2.33/32"}) {
		t.Fatalf("bans %v", got)
	}
	// Switched off: its bans end, no new ones.
	cfg.Sources[SourceProbe] = Source{Enabled: false, MaxFailures: 3, WindowSeconds: 60, BanSeconds: 120, Scope: ScopeAll}
	if err := te.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	te.probe("192.0.2.34", 10)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("bans with the source off: %v", got)
	}
	// Without the panel's ports a source of the panel's ports is off.
	cfg.Sources[SourceProbe] = DefaultProbeSource()
	cfg.PanelPorts = nil
	if err := te.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	te.probe("192.0.2.35", 30)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("bans without the panel's ports: %v", got)
	}
}

// The defaults of the tuning are the constants the guard had before:
// doubling up to 7 days, 7 days to be forgotten, 30 days of history, 30
// minutes of exemption.
func TestTuningDefaults(t *testing.T) {
	d := DefaultTuning()
	if d.Escalated() != 7*24*time.Hour || d.Forget() != 7*24*time.Hour || d.History() != 30*24*time.Hour || d.Exempt() != 30*time.Minute {
		t.Fatalf("defaults %+v", d)
	}
	if !(Tuning{}).Filled().Equal(d) || (Tuning{}).Escalated() != d.Escalated() {
		t.Fatal("a zero tuning is not the defaults")
	}
	if err := d.Check(true); err != nil {
		t.Fatal(err)
	}
	if err := (Tuning{}).Check(false); err != nil {
		t.Fatal(err)
	}
	var te *TuningError
	if err := (Tuning{}).Check(true); !errors.As(err, &te) || te.Field != "max_escalated_seconds" {
		t.Fatalf("explicit zero: %v", err)
	}
	for _, bad := range []Tuning{
		{MaxEscalatedSeconds: 3599},
		{MaxEscalatedSeconds: int(Permanent/time.Second) + 1},
		{ForgetSeconds: 3599},
		{ForgetSeconds: 91 * 86400},
		{HistoryDays: 366},
		{HistoryDays: -1},
		{ExemptSeconds: 119},
		{AdminProbeDays: ptr(-1)},
		{AdminProbeDays: ptr(91)},
		{ExemptSeconds: 86401},
	} {
		if err := bad.Check(false); err == nil {
			t.Errorf("%+v accepted", bad)
		}
		c := testConfig()
		c.Tuning = bad
		if err := c.Validate(); err == nil {
			t.Errorf("config with %+v accepted", bad)
		}
	}
	for _, good := range []Tuning{
		{MaxEscalatedSeconds: 3600, ForgetSeconds: 3600, HistoryDays: 1, ExemptSeconds: 120, AdminProbeDays: ptr(0)},
		{MaxEscalatedSeconds: int(Permanent / time.Second), ForgetSeconds: 90 * 86400, HistoryDays: 365, ExemptSeconds: 86400, AdminProbeDays: ptr(90)},
	} {
		if err := good.Check(true); err != nil {
			t.Errorf("%+v: %v", good, err)
		}
	}
}

// A configuration written by a helper from before the probe source and
// the tuning loads, with the guard doing what it did.
func TestOldConfigLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := `{"enabled":true,"sources":{"ssh":{"enabled":true,"max_failures":5,"window_seconds":600,"ban_seconds":3600,"scope":"ports"},` +
		`"panel":{"enabled":true,"max_failures":5,"window_seconds":600,"ban_seconds":3600,"scope":"ports"}},"allow":[],"ssh_ports":[22],"panel_ports":[8443]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tuning.Filled().Equal(DefaultTuning()) || cfg.Tuning.AdminProbeDays != nil || cfg.Tuning.MaxEscalatedSeconds != 0 {
		t.Fatalf("tuning %+v", cfg.Tuning)
	}
	// No probe source in it: probes ban nobody until the helper writes one.
	if _, on := cfg.source(SourceProbe); on {
		t.Fatal("the probe source is on in an old configuration")
	}
	te := newTestEngine(t, cfg, "")
	ctx := context.Background()
	want := []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 32 * time.Hour, 64 * time.Hour, 128 * time.Hour, 7 * 24 * time.Hour, 7 * 24 * time.Hour}
	for i, d := range want {
		te.fail("203.0.113.7", 5)
		b := te.Status(ctx, 0).Bans
		if len(b) != 1 || time.Duration(b[0].End-b[0].Start)*time.Second != d {
			t.Fatalf("ban %d = %+v, want %v", i+1, b, d)
		}
		te.now = te.now.Add(d + time.Minute)
		te.Tick(ctx)
	}
	// Ended bans stay for 30 days.
	te.now = te.now.Add(29 * 24 * time.Hour)
	te.Tick(ctx)
	if h := te.Status(ctx, 100).History; len(h) == 0 {
		t.Fatal("history gone before 30 days")
	}
	te.now = te.now.Add(30 * 24 * time.Hour)
	te.Tick(ctx)
	if h := te.Status(ctx, 100).History; len(h) != 0 {
		t.Fatalf("history after 30 days: %d", len(h))
	}

	// The configuration as the helper writes it now round-trips.
	cur := Default()
	data, err := json.Marshal(cur)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadConfig(path); err != nil || !got.Tuning.Equal(DefaultTuning()) || got.Sources[SourceProbe] != DefaultProbeSource() {
		t.Fatalf("%+v %v", got, err)
	}
}

// The tuning applies: a lower cap, a shorter forget time, fewer days of
// history.
func TestTuningApplies(t *testing.T) {
	cfg := testConfig()
	cfg.Tuning = Tuning{MaxEscalatedSeconds: 3 * 3600, ForgetSeconds: 2 * 3600, HistoryDays: 1, ExemptSeconds: 600}
	te := newTestEngine(t, cfg, "")
	ctx := context.Background()
	for i, d := range []time.Duration{time.Hour, 2 * time.Hour, 3 * time.Hour, 3 * time.Hour} {
		te.fail("203.0.113.7", 5)
		b := te.Status(ctx, 0).Bans
		if len(b) != 1 || time.Duration(b[0].End-b[0].Start)*time.Second != d {
			t.Fatalf("ban %d = %+v, want %v", i+1, b, d)
		}
		te.now = te.now.Add(d + time.Minute)
		te.Tick(ctx)
	}
	// Quiet for longer than two hours: a first offender again.
	te.now = te.now.Add(2*time.Hour + time.Minute)
	te.Tick(ctx)
	te.fail("203.0.113.7", 5)
	if b := te.Status(ctx, 0).Bans; len(b) != 1 || b[0].Offence != 1 {
		t.Fatalf("after the forget time: %+v", b)
	}
	// One day of history.
	te.now = te.now.Add(25 * time.Hour)
	te.Tick(ctx)
	if h := te.Status(ctx, 100).History; len(h) != 1 {
		t.Fatalf("history kept %d", len(h))
	}
}

// The count of bans made: the last 24 hours in whole hours, and per UTC
// day, across midnight (UTC and the local time zone alike: the count
// knows only Unix time) and kept with the state.
func TestBansMadeCount(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	te := newTestEngine(t, testConfig(), path)
	ctx := context.Background()
	// 23:30 UTC, then 00:30 UTC the next day.
	te.now = time.Date(2027, 1, 14, 23, 30, 0, 0, time.UTC)
	te.fail("203.0.113.1", 5)
	te.fail("203.0.113.2", 5)
	if _, err := te.BanManual(ctx, "203.0.113.3", time.Hour); err != nil {
		t.Fatal(err)
	}
	te.now = time.Date(2027, 1, 15, 0, 30, 0, 0, time.UTC)
	te.Tick(ctx)
	te.fail("203.0.113.4", 5)
	st := te.Status(ctx, 0)
	if st.Last24h != 4 {
		t.Fatalf("last 24 hours: %d", st.Last24h)
	}
	if want := []DayCount{{"2027-01-14", 3}, {"2027-01-15", 1}}; !slices.Equal(st.Daily, want) {
		t.Fatalf("daily %v", st.Daily)
	}
	// In a time zone ahead of UTC the same moments count the same.
	loc := time.FixedZone("UTC+8", 8*3600)
	te.now = te.now.In(loc)
	if st := te.Status(ctx, 0); st.Last24h != 4 || len(st.Daily) != 2 {
		t.Fatalf("in UTC+8: %+v", st)
	}
	// 23 hours later the first three are out of the last 24 hours.
	te.now = time.Date(2027, 1, 15, 23, 40, 0, 0, time.UTC)
	te.Tick(ctx)
	if st := te.Status(ctx, 0); st.Last24h != 1 {
		t.Fatalf("a day later: %d", st.Last24h)
	}
	te.Flush()
	// Kept across a restart.
	again := newTestEngine(t, testConfig(), path)
	again.now = te.now
	if st := again.Status(ctx, 0); st.Last24h != 1 || len(st.Daily) != 2 {
		t.Fatalf("after a restart: %+v", st)
	}
	// After 30 days nothing is left.
	again.now = again.now.Add(31 * 24 * time.Hour)
	again.Tick(ctx)
	if st := again.Status(ctx, 0); st.Last24h != 0 || len(st.Daily) != 0 || len(again.st.Made) != 0 {
		t.Fatalf("after 30 days: %+v %v", st, again.st.Made)
	}
}

func ptr(n int) *int { return &n }

// Old tunings without the administrator days, and explicit ones.
func TestAdminProbeDays(t *testing.T) {
	if (Tuning{}).AdminDays() != DefaultAdminProbeDays || DefaultAdminProbeDays != 7 {
		t.Fatal("default")
	}
	if (Tuning{AdminProbeDays: ptr(0)}).AdminDays() != 0 || *(Tuning{AdminProbeDays: ptr(0)}).Filled().AdminProbeDays != 0 {
		t.Fatal("0 is off, not the default")
	}
	var te *TuningError
	full := DefaultTuning()
	full.AdminProbeDays = nil
	if err := full.Check(true); !errors.As(err, &te) || te.Field != "admin_probe_days" {
		t.Fatalf("explicit without it: %v", err)
	}
}

// Trusted proxies: never blocked from the panel's ports, their panel and
// probe failures never count, but their SSH failures ban them as anyone's
// (L7 of the review); a panel ban made before they were listed ends.
func TestProxiesReachOnlyThePanel(t *testing.T) {
	cfg := testConfig()
	te := newTestEngine(t, cfg, "")
	ctx := context.Background()
	te.panelFail("192.0.2.10", 5)
	if got := te.bans(); !slices.Equal(got, []string{"panel 192.0.2.10/32"}) {
		t.Fatalf("bans %v", got)
	}
	cfg.Proxies = []string{"192.0.2.0/24"}
	if err := te.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("the panel ban of a proxy stayed: %v", got)
	}
	te.panelFail("192.0.2.10", 10)
	te.probe("192.0.2.10", 40)
	if got := te.bans(); len(got) != 0 {
		t.Fatalf("a proxy was banned for the panel: %v", got)
	}
	te.fail("192.0.2.10", 5)
	if got := te.bans(); !slices.Equal(got, []string{"ssh 192.0.2.10/32"}) {
		t.Fatalf("a proxy's SSH failures: %v", got)
	}
	if spec := te.fw.spec; len(spec.Proxies) != 1 || len(spec.Allow) != 0 {
		t.Fatalf("table spec %+v", spec)
	}
	r := Render(TableSpec{PanelPorts: []int{8443}, SSHPorts: []int{22}, Proxies: cfg.proxies()})
	for _, want := range []string{"set proxy4 {", "elements = { 192.0.2.0/24 }", "tcp dport { 8443 } ip saddr @proxy4 return", "tcp dport { 8443 } ip6 saddr @proxy6 return"} {
		if !strings.Contains(r, want) {
			t.Errorf("render lacks %q:\n%s", want, r)
		}
	}
	// Before every drop.
	if strings.Index(r, "@proxy4 return") > strings.Index(r, "counter drop") {
		t.Error("the proxy rule comes after a drop")
	}
	if r := Render(TableSpec{SSHPorts: []int{22}, Proxies: cfg.proxies()}); strings.Contains(r, "@proxy4 return") {
		t.Error("a proxy rule without the panel's ports")
	}
	cfg.Proxies = make([]string, 65)
	for i := range cfg.Proxies {
		cfg.Proxies[i] = "192.0.2." + strconv.Itoa(i)
	}
	if err := cfg.Validate(); err == nil {
		t.Error("65 proxies accepted")
	}
}
