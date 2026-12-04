// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The panel's trusted proxies join the addresses never banned, from
// "proxy"; an empty list takes them out. Sending them neither marks the
// guard as set up nor touches its unit while it is off.
func TestGuardProxies(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	system := helperapi.Caller{Source: "system", Username: "cairn"}

	// Not set up yet: kept, nothing else.
	if _, err := gt.setProxies(ctx, system, helperapi.GuardProxiesRequest{Proxies: []string{"10.1.2.3/8", "::ffff:192.0.2.10", "10.0.0.0/8"}}); err != nil {
		t.Fatal(err)
	}
	if _, configured, _ := gt.load(); configured {
		t.Fatal("sending the proxies set the guard up")
	}
	if got := gt.ran(); len(got) != 0 {
		t.Fatalf("commands %v", got)
	}
	if _, err := os.Stat(gt.configPath()); !os.IsNotExist(err) {
		t.Fatalf("configuration written while the guard is not set up: %v", err)
	}
	st := gt.Status(ctx, 0)
	if !slices.Equal(st.Proxies, []string{"10.0.0.0/8", "192.0.2.10"}) {
		t.Fatalf("proxies %v", st.Proxies)
	}
	var from []string
	for _, a := range st.Allow {
		from = append(from, a.From+" "+a.Address)
	}
	if !slices.Equal(from, []string{"proxy 10.0.0.0/8", "proxy 192.0.2.10"}) {
		t.Fatalf("allow %v", from)
	}

	// Switched on: in the daemon's configuration.
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	// Never blocked from the panel only: a field of their own, not Allow.
	if cfg := gt.config(t); !slices.Equal(cfg.Proxies, []string{"10.0.0.0/8", "192.0.2.10/32"}) || len(cfg.Allow) != 0 {
		t.Fatalf("proxies %v allow %v", cfg.Proxies, cfg.Allow)
	}
	reloads := gt.reloadCount()
	// The same list again: nothing to do.
	if _, err := gt.setProxies(ctx, system, helperapi.GuardProxiesRequest{Proxies: []string{"10.0.0.0/8", "192.0.2.10"}}); err != nil {
		t.Fatal(err)
	}
	if gt.reloadCount() != reloads {
		t.Fatal("the same list reloaded the daemon")
	}
	// Empty: gone from the configuration, which is reloaded.
	if _, err := gt.setProxies(ctx, system, helperapi.GuardProxiesRequest{}); err != nil {
		t.Fatal(err)
	}
	if cfg := gt.config(t); len(cfg.Proxies) != 0 {
		t.Fatalf("proxies %v", cfg.Proxies)
	}
	if gt.reloadCount() == reloads {
		t.Fatal("the daemon was not told")
	}
	if st := gt.Status(ctx, 0); len(st.Proxies) != 0 || st.Proxies == nil {
		t.Fatalf("proxies %v", st.Proxies)
	}

	// What the setting refuses, the helper refuses.
	for _, bad := range [][]string{{"0.0.0.0/0"}, {"10.0.0.0/7"}, {"2002::/16"}, {"example.org"}, {"fe80::1%eth0"}, make([]string, 65)} {
		if _, err := gt.setProxies(ctx, system, helperapi.GuardProxiesRequest{Proxies: bad}); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// The proxies have a place of their own in the daemon's configuration:
// a full never-block list leaves room for all 64 of them.
func TestGuardProxiesBesideAFullAllowList(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	var addrs []helperapi.FirewallAddress
	for i := range 1000 {
		addrs = append(addrs, helperapi.FirewallAddress{ID: fmt.Sprintf("a%015x", i), Address: fmt.Sprintf("100.64.%d.%d", i/200, i%200),
			Action: helperapi.FirewallAllow})
	}
	gt.firewallAddresses(t, addrs...)
	var proxies []string
	for i := range 64 {
		proxies = append(proxies, fmt.Sprintf("198.18.%d.1", i))
	}
	if _, err := gt.setProxies(ctx, guardAdmin, helperapi.GuardProxiesRequest{Proxies: proxies}); err != nil {
		t.Fatal(err)
	}
	if cfg := gt.config(t); len(cfg.Proxies) != 64 || len(cfg.Allow) != 1000 {
		t.Fatalf("proxies %d allow %d", len(cfg.Proxies), len(cfg.Allow))
	}
}

// The probe source and the tuning go through the settings action; a
// request without them (a client from before them) keeps what is stored,
// and the status always has them.
func TestGuardProbeAndTuningSettings(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	st := gt.Status(ctx, 0)
	if st.Probe == nil || *st.Probe != guard.DefaultProbeSource() || st.Tuning == nil || !st.Tuning.Equal(guard.DefaultTuning()) {
		t.Fatalf("defaults %+v %+v", st.Probe, st.Tuning)
	}
	on := guardOn()
	probe := guard.Source{Enabled: true, MaxFailures: 30, WindowSeconds: 300, BanSeconds: 7200, Scope: guard.ScopeAll}
	tuning := guard.Tuning{MaxEscalatedSeconds: 86400, ForgetSeconds: 3600, HistoryDays: 90, ExemptSeconds: 3600, AdminProbeDays: new(int)}
	on.Probe, on.Tuning = &probe, &tuning
	if _, err := gt.setSettings(ctx, guardAdmin, on); err != nil {
		t.Fatal(err)
	}
	cfg := gt.config(t)
	if cfg.Sources[guard.SourceProbe] != probe || !cfg.Tuning.Equal(tuning) {
		t.Fatalf("configuration %+v", cfg)
	}
	// An older client: only the switch and the two sources.
	old := guardOn()
	old.SSH.MaxFailures = 7
	if _, err := gt.setSettings(ctx, guardAdmin, old); err != nil {
		t.Fatal(err)
	}
	cfg = gt.config(t)
	if cfg.Sources[guard.SourceProbe] != probe || !cfg.Tuning.Equal(tuning) || cfg.Sources[guard.SourceSSH].MaxFailures != 7 {
		t.Fatalf("configuration after an older client %+v", cfg)
	}
	st = gt.Status(ctx, 0)
	if *st.Probe != probe || !st.Tuning.Equal(tuning) {
		t.Fatalf("status %+v %+v", st.Probe, st.Tuning)
	}
	// The command line's "off" builds its request from the status: the
	// probe source and the tuning stay.
	off := st.GuardSettings
	off.Enabled = false
	if _, err := gt.setSettings(ctx, guardAdmin, off); err != nil {
		t.Fatal(err)
	}
	if st := gt.Status(ctx, 0); st.Enabled || *st.Probe != probe || !st.Tuning.Equal(tuning) {
		t.Fatalf("after off %+v", st.GuardSettings)
	}

	// Out of range: refused with the field.
	for _, c := range []struct {
		change func(*helperapi.GuardSettings)
		field  string
	}{
		{func(s *helperapi.GuardSettings) { p := probe; p.MaxFailures = 1; s.Probe = &p }, "probe.max_failures"},
		{func(s *helperapi.GuardSettings) { t := tuning; t.ForgetSeconds = 60; s.Tuning = &t }, "tuning.forget_seconds"},
		{func(s *helperapi.GuardSettings) { t := tuning; t.HistoryDays = 0; s.Tuning = &t }, "tuning.history_days"},
		{func(s *helperapi.GuardSettings) { t := tuning; t.ExemptSeconds = 86401; s.Tuning = &t }, "tuning.exempt_seconds"},
		{func(s *helperapi.GuardSettings) { t := tuning; t.MaxEscalatedSeconds = 60; s.Tuning = &t }, "tuning.max_escalated_seconds"},
	} {
		req := guardOn()
		c.change(&req)
		_, err := gt.setSettings(ctx, guardAdmin, req)
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != "validation.invalid" || he.Params["field"] != c.field {
			t.Errorf("%s: %v", c.field, err)
		}
	}
}

// Settings saved before the probe source existed: it has its defaults.
func TestGuardOldSettingsGetTheProbeSource(t *testing.T) {
	gt := newTestGuard(t)
	if err := os.MkdirAll(gt.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"enabled":true,"sources":{"ssh":{"enabled":true,"max_failures":5,"window_seconds":600,"ban_seconds":3600,"scope":"ports"},` +
		`"panel":{"enabled":false,"max_failures":5,"window_seconds":600,"ban_seconds":3600,"scope":"ports"}},"allow":[]}`
	if err := os.WriteFile(gt.dir(guardSettingsFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := gt.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg := gt.config(t)
	if cfg.Sources[guard.SourceProbe] != guard.DefaultProbeSource() || cfg.Sources[guard.SourcePanel].Enabled || !cfg.Tuning.Equal(guard.DefaultTuning()) {
		t.Fatalf("configuration %+v", cfg)
	}
}
