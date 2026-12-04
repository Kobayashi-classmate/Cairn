// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helper"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/i18n"
	"github.com/Kobayashi-classmate/Cairn/internal/store"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// reset-panel-cert makes a new self-signed certificate only when --name is
// given, even empty (the host name).
func TestNameFlag(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		name  string
		renew bool
	}{
		{nil, "", false},
		{[]string{"--lang", "en"}, "", false},
		{[]string{"--name", "panel.example.com"}, "panel.example.com", true},
		{[]string{"--name=My server"}, "My server", true},
		{[]string{"--name="}, "", true},
		{[]string{"-name", ""}, "", true},
	} {
		f := flag.NewFlagSet("cairn reset-panel-cert", flag.ContinueOnError)
		f.String("lang", "", "")
		var name string
		var renew bool
		nameFlag(f, &name, &renew)
		if err := f.Parse(tc.args); err != nil {
			t.Fatalf("%q: %v", tc.args, err)
		}
		if name != tc.name || renew != tc.renew {
			t.Errorf("%q: name %q renew %v, want %q %v", tc.args, name, renew, tc.name, tc.renew)
		}
	}
}

// A refused name is explained in the console's language.
func TestNameErrorIsTranslated(t *testing.T) {
	catalog, err := i18n.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	_, long := tlsutil.CleanName(strings.Repeat("a", tlsutil.MaxNameLength+1))
	_, control := tlsutil.CleanName("two\nlines")
	for _, locale := range []string{"en", "zh-CN"} {
		c := &cli{catalog: catalog, locale: locale}
		if got := c.nameError(long).Error(); !strings.Contains(got, "64") || strings.HasPrefix(got, "cli.") {
			t.Errorf("%s, too long: %q", locale, got)
		}
		if got := c.nameError(control).Error(); strings.HasPrefix(got, "cli.") || got == c.nameError(long).Error() {
			t.Errorf("%s, not printable: %q", locale, got)
		}
	}
}

func TestColonHex(t *testing.T) {
	if got := colonHex([]byte{0xab, 0x01, 0xff}); got != "AB:01:FF" {
		t.Fatalf("colonHex: %q", got)
	}
}

// stdout runs fn and returns what it printed.
func stdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = saved }()
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	_ = w.Close()
	return <-done
}

// basicAuthCLI is the command line against a helper of its own, which
// writes the configuration file at cfgPath, and a database of its own.
func basicAuthCLI(t *testing.T, locale string) (*cli, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cfg := config.Default()
	cfg.Security.Entry = "keep-this-entry"
	cfg.Security.BasicAuthUser = "gate-keeper"
	cfg.Security.BasicAuthHash = "$argon2id$v=19$m=65536,t=3,p=1$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"
	cfg.Paths.HelperSocket = filepath.Join(dir, "helper.sock")
	if err := config.Save(cfgPath, cfg, 0o640, -1, -1); err != nil {
		t.Fatal(err)
	}
	l, err := helper.Listen(cfg.Paths.HelperSocket, -1)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := helper.NewRegistry()
	helper.RegisterCore(reg, helper.Deps{ConfigPath: cfgPath, ConfigGID: -1, Log: log})
	srv := &helper.Server{Registry: reg, Allowed: func(uint32) bool { return true }, Log: log}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	db, err := store.Open(filepath.Join(dir, "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return &cli{cfg: cfg, catalog: catalog, locale: locale, db: db}, cfgPath
}

// cairn basic-auth tells whether Basic Auth is on, for which user name;
// cairn basic-auth off turns it off through the helper (the rest of the
// configuration kept), audits it as from the command line without the
// user name, and says so in the console's language. cairn panel-url
// mentions it while it is on.
func TestBasicAuthCommands(t *testing.T) {
	for _, locale := range []string{"en", "zh-CN"} {
		c, cfgPath := basicAuthCLI(t, locale)
		if out := stdout(t, c.basicAuthStatus); !strings.Contains(out, "gate-keeper") || strings.Contains(out, "cli.") || strings.Contains(out, "argon2id") {
			t.Fatalf("%s, status on: %q", locale, out)
		}
		if out := stdout(t, func() { _ = c.panelURL() }); !strings.Contains(out, "gate-keeper") || !strings.Contains(out, "basic-auth off") {
			t.Fatalf("%s, panel-url: %q", locale, out)
		}
		var err error
		out := stdout(t, func() { err = c.basicAuthOff() })
		if err != nil || out == "" || strings.Contains(out, "cli.") {
			t.Fatalf("%s, off: %q %v", locale, out, err)
		}
		got, err := config.Load(cfgPath)
		if err != nil || got.Security.BasicAuthOn() || got.Security.Entry != "keep-this-entry" {
			t.Fatalf("%s, config after off: %+v %v", locale, got.Security, err)
		}
		var action, params, result, source string
		if err := c.db.QueryRow(`SELECT action, params, result, source FROM audit_log`).Scan(&action, &params, &result, &source); err != nil {
			t.Fatal(err)
		}
		if action != "settings.basic_auth" || params != `{"enabled":false}` || result != "ok" || source != "cli" {
			t.Fatalf("%s, audit: %s %s %s %s", locale, action, params, result, source)
		}
		if out := stdout(t, c.basicAuthStatus); strings.Contains(out, "gate-keeper") || out == "" || strings.Contains(out, "cli.") {
			t.Fatalf("%s, status off: %q", locale, out)
		}
		if out := stdout(t, func() { _ = c.panelURL() }); strings.Contains(out, "basic-auth") {
			t.Fatalf("%s, panel-url when off: %q", locale, out)
		}
	}
}

// Without the helper, nothing is recorded as done.
func TestBasicAuthOffNeedsTheHelper(t *testing.T) {
	c, _ := basicAuthCLI(t, "en")
	c.cfg.Paths.HelperSocket = filepath.Join(t.TempDir(), "no.sock")
	if err := c.basicAuthOff(); err == nil {
		t.Fatal("off without a helper")
	}
	var n int
	if err := c.db.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("audited: %d %v", n, err)
	}
}

// cairn guard takes an action (status by default) and, for unban, one
// address before or after the flags or --all; anything else is refused.
func TestGuardArgs(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		flags func(*guardCommand) // what newCLI's flag set would set
		extra []string            // what newCLI's flag set would leave
		want  guardCommand
		ok    bool
	}{
		{nil, nil, nil, guardCommand{action: "status"}, true},
		{[]string{"--lang", "en"}, nil, nil, guardCommand{action: "status"}, true},
		{[]string{"status"}, nil, nil, guardCommand{action: "status"}, true},
		{[]string{"status", "x"}, nil, []string{"x"}, guardCommand{action: "status"}, false},
		{[]string{"off"}, nil, nil, guardCommand{action: "off"}, true},
		{[]string{"off", "--lang", "zh-CN", "1.2.3.4"}, nil, []string{"1.2.3.4"}, guardCommand{action: "off"}, false},
		{[]string{"unban", "203.0.113.7"}, nil, nil, guardCommand{action: "unban", address: "203.0.113.7"}, true},
		{[]string{"unban", "203.0.113.7", "--lang", "en"}, nil, nil, guardCommand{action: "unban", address: "203.0.113.7"}, true},
		{[]string{"unban", "--lang", "en", "2001:db8::/64"}, nil, []string{"2001:db8::/64"}, guardCommand{action: "unban", address: "2001:db8::/64"}, true},
		{[]string{"unban", "--all"}, func(g *guardCommand) { g.all = true }, nil, guardCommand{action: "unban", all: true}, true},
		{[]string{"unban"}, nil, nil, guardCommand{action: "unban"}, false},
		{[]string{"unban", "203.0.113.7", "--all"}, func(g *guardCommand) { g.all = true }, nil, guardCommand{action: "unban", address: "203.0.113.7", all: true}, false},
		{[]string{"unban", "203.0.113.7", "--lang", "en", "198.51.100.1"}, nil, []string{"198.51.100.1"}, guardCommand{action: "unban", address: "203.0.113.7"}, false},
		{[]string{"unban", "--all", "203.0.113.7"}, func(g *guardCommand) { g.all = true }, []string{"203.0.113.7"}, guardCommand{action: "unban", address: "203.0.113.7", all: true}, false},
		{[]string{"ban", "203.0.113.7"}, nil, nil, guardCommand{action: "ban"}, false},
	} {
		var cmd guardCommand
		cmd.action, cmd.address, _ = splitGuardArgs(tc.args)
		if tc.flags != nil {
			tc.flags(&cmd)
		}
		got, ok := checkGuardCommand(cmd, tc.extra)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("%q: %+v %v, want %+v %v", tc.args, got, ok, tc.want, tc.ok)
		}
	}
	if _, _, rest := splitGuardArgs([]string{"unban", "203.0.113.7", "--lang", "en"}); len(rest) != 2 || rest[0] != "--lang" {
		t.Errorf("flags after the address: %q", rest)
	}
}

func testCatalog(t *testing.T) *i18n.Catalog {
	t.Helper()
	catalog, err := i18n.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

// guardStatusFixture is an intrusion prevention that is on, with bans.
func guardStatusFixture(now time.Time, bans ...guard.Ban) helperapi.GuardStatus {
	return helperapi.GuardStatus{
		GuardSettings: helperapi.GuardSettings{Enabled: true, SSH: guard.DefaultSource(), Panel: guard.DefaultSource()},
		Configured:    true, SSHPorts: []int{22, 2222}, PanelPorts: []int{8443}, Systemd: true, Active: true, Running: true,
		Daemon: &guard.Status{Enabled: true, Table: true, Bans: bans},
	}
}

// cairn guard status says whether intrusion prevention is on and lists the
// bans: where each blocks, what made it, when it ends (permanent when that
// is years ahead), which offence it is; in either language.
func TestGuardStatusRendering(t *testing.T) {
	catalog := testCatalog(t)
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	ssh := guard.Ban{Key: "203.0.113.7/32", Set: guard.SourceSSH, Source: guard.SourceSSH,
		Start: now.Add(-time.Minute).Unix(), End: now.Add(time.Hour).Unix(), Offence: 2}
	panel := guard.Ban{Key: "2001:db8:1:2::/64", Set: guard.SetAll, Source: guard.SourcePanel,
		Start: now.Add(-2 * time.Minute).Unix(), End: now.Add(30 * time.Minute).Unix(), Offence: 1}
	manual := guard.Ban{Key: "198.51.100.9/32", Set: guard.SetAll, Source: guard.SourceManual,
		Start: now.Add(-3 * time.Minute).Unix(), End: now.Add(-3 * time.Minute).Add(guard.Permanent).Unix(), Offence: 1}
	render := func(c *cli, st helperapi.GuardStatus) string {
		out := strings.Join(c.renderGuardStatus(st, now, loc), "\n") + "\n"
		if strings.Contains(out, "cli.") || strings.Contains(out, "<no value>") {
			t.Errorf("%s: untranslated: %q", c.locale, out)
		}
		return out
	}
	texts := map[string]map[string]string{}
	for _, locale := range []string{"en", "zh-CN"} {
		c := &cli{catalog: catalog, locale: locale}
		texts[locale] = map[string]string{}

		off := guardStatusFixture(now)
		off.Configured = false
		texts[locale]["never"] = render(c, off)
		off.Configured, off.Enabled = true, false
		texts[locale]["off"] = render(c, off)
		if texts[locale]["off"] != texts[locale]["never"] || !strings.Contains(texts[locale]["off"], c.t("cli.guard.off_status", nil)) {
			t.Errorf("%s, off: %q", locale, texts[locale]["off"])
		}

		down := guardStatusFixture(now)
		down.Running, down.Daemon = false, nil
		if out := render(c, down); !strings.Contains(out, "systemctl status cairn-guard") || !strings.Contains(out, "cairn guard off") {
			t.Errorf("%s, not running: %q", locale, out)
		}

		none := render(c, guardStatusFixture(now))
		if !strings.Contains(none, c.t("cli.guard.no_bans", nil)) || !strings.Contains(none, c.t("cli.guard.on", nil)) {
			t.Errorf("%s, no bans: %q", locale, none)
		}

		one := render(c, guardStatusFixture(now, ssh))
		if lines := strings.Split(strings.TrimSpace(one), "\n"); len(lines) != 4+guardSettingsLines ||
			!strings.Contains(lines[2], "203.0.113.7") || strings.Contains(lines[2], "/32") ||
			!strings.Contains(lines[2], "22, 2222") || !strings.Contains(lines[2], "2026-12-03 19:00") ||
			!strings.Contains(lines[2], "2") || !strings.Contains(lines[3], "cairn guard unban") {
			t.Errorf("%s, one ban: %q", locale, one)
		}

		several := render(c, guardStatusFixture(now, ssh, panel, manual))
		lines := strings.Split(strings.TrimSpace(several), "\n")
		if len(lines) != 6+guardSettingsLines || !strings.Contains(lines[1], "3") {
			t.Fatalf("%s, several bans: %q", locale, several)
		}
		// Oldest first: the manual ban, the IPv6 /64, the SSH one.
		if !strings.Contains(lines[2], "198.51.100.9") || !strings.Contains(lines[2], c.t("cli.guard.permanent", nil)) ||
			!strings.Contains(lines[2], c.t("cli.guard.set.all", nil)) || !strings.Contains(lines[2], c.t("cli.guard.source.manual", nil)) {
			t.Errorf("%s, permanent ban: %q", locale, lines[2])
		}
		if !strings.Contains(lines[3], "2001:db8:1:2::/64") || !strings.Contains(lines[3], "2026-12-03 18:30") ||
			!strings.Contains(lines[3], c.t("cli.guard.source.panel", nil)) {
			t.Errorf("%s, IPv6 ban: %q", locale, lines[3])
		}
		if !strings.Contains(lines[4], "203.0.113.7") || !strings.Contains(lines[4], c.t("cli.guard.source.ssh", nil)) {
			t.Errorf("%s, SSH ban: %q", locale, lines[4])
		}
	}
	if texts["en"]["off"] == texts["zh-CN"]["off"] {
		t.Error("both languages say the same")
	}
}

// guardSettingsLines is how many lines the settings take in the status.
const guardSettingsLines = 5

// The status ends with the settings: the three sources' rules and the
// tuning, the defaults those the guard had before they could be set.
func TestGuardStatusSettings(t *testing.T) {
	catalog := testCatalog(t)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	c := &cli{catalog: catalog, locale: "en"}
	st := guardStatusFixture(now)
	lines := c.renderGuardStatus(st, now, time.UTC)
	got := strings.Join(lines[len(lines)-guardSettingsLines:], "\n")
	for _, want := range []string{
		"Settings:",
		"failed SSH sign-ins: 5 in 10m, banned for 1h",
		"failed panel sign-ins: 5 in 10m, banned for 1h",
		"requests that did not come through the panel's entry address: 20 in 10m, banned for 1h",
		"double up to 7d", "new again 7d", "kept 30 days", "panel 30m after",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	probe := guard.Source{Enabled: false, MaxFailures: 20, WindowSeconds: 600, BanSeconds: 3600, Scope: guard.ScopePorts}
	tuning := guard.Tuning{MaxEscalatedSeconds: int(guard.Permanent / time.Second), ForgetSeconds: 90000, HistoryDays: 7, ExemptSeconds: 120}
	st.Probe, st.Tuning = &probe, &tuning
	st.SSH.Scope, st.SSH.BanSeconds = guard.ScopeAll, int(guard.Permanent/time.Second)
	lines = c.renderGuardStatus(st, now, time.UTC)
	got = strings.Join(lines[len(lines)-guardSettingsLines:], "\n")
	for _, want := range []string{"banned for permanent, on every port", "entry address: off", "double up to permanent", "new again 1d1h", "kept 7 days", "panel 2m after"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	zh := &cli{catalog: catalog, locale: "zh-CN"}
	if out := strings.Join(zh.renderGuardStatus(st, now, time.UTC), "\n"); strings.Contains(out, "cli.") || strings.Contains(out, "<no value>") {
		t.Errorf("zh-CN: %q", out)
	}
}

// Switching it off keeps the sources' settings for when it is switched on
// again in the panel.
func TestGuardOffRequest(t *testing.T) {
	st := guardStatusFixture(time.Now())
	st.SSH = guard.Source{Enabled: true, MaxFailures: 7, WindowSeconds: 600, BanSeconds: 3600, Scope: guard.ScopeAll}
	st.Panel = guard.Source{Enabled: false, MaxFailures: 3, WindowSeconds: 120, BanSeconds: 86400, Scope: guard.ScopePorts}
	probe := guard.Source{Enabled: false, MaxFailures: 40, WindowSeconds: 600, BanSeconds: 3600, Scope: guard.ScopeAll}
	tuning := guard.Tuning{MaxEscalatedSeconds: 3600, ForgetSeconds: 3600, HistoryDays: 3, ExemptSeconds: 600, AdminProbeDays: new(int)}
	st.Probe, st.Tuning = &probe, &tuning
	got := guardOffRequest(st)
	if got.Enabled || got.SSH != st.SSH || got.Panel != st.Panel || got.Probe == nil || *got.Probe != probe || got.Tuning == nil || !got.Tuning.Equal(tuning) {
		t.Fatalf("off request: %+v", got)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("off request refused: %v", err)
	}
	if !st.Enabled {
		t.Fatal("the status was changed")
	}
}

// guardCLI is the command line against a helper of its own that answers
// the guard's actions as the given handlers do, and a database of its own.
func guardCLI(t *testing.T, locale string, register func(*helper.Registry)) *cli {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Paths.HelperSocket = filepath.Join(dir, "helper.sock")
	l, err := helper.Listen(cfg.Paths.HelperSocket, -1)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := helper.NewRegistry()
	register(reg)
	srv := &helper.Server{Registry: reg, Allowed: func(uint32) bool { return true }, Log: log}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	db, err := store.Open(filepath.Join(dir, "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return &cli{cfg: cfg, catalog: testCatalog(t), locale: locale, db: db}
}

func auditRows(t *testing.T, c *cli) []string {
	t.Helper()
	rows, err := c.db.Query(`SELECT action, params, result, source FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var action, params, result, source string
		if err := rows.Scan(&action, &params, &result, &source); err != nil {
			t.Fatal(err)
		}
		out = append(out, action+" "+params+" "+result+" "+source)
	}
	return out
}

// cairn guard unban lifts the bans of an address, or every ban, through
// the helper as from the command line, audits it and lists what it
// lifted; a ban that is not there, an address that cannot be banned and a
// guard that is off or does not answer are errors in the console's
// language.
func TestGuardUnbanCommand(t *testing.T) {
	now := time.Now()
	lifted := []guard.Ban{
		{Key: "203.0.113.7/32", Set: guard.SourceSSH, Source: guard.SourceSSH, Start: now.Unix(), End: now.Add(time.Hour).Unix(), Offence: 1},
		{Key: "203.0.113.7/32", Set: guard.SetAll, Source: guard.SourceManual, Start: now.Unix(), End: now.Add(time.Hour).Unix(), Offence: 1},
		{Key: "2001:db8:1:2::/64", Set: guard.SourcePanel, Source: guard.SourcePanel, Start: now.Unix(), End: now.Add(time.Hour).Unix(), Offence: 3},
	}
	for _, locale := range []string{"en", "zh-CN"} {
		var got []helperapi.GuardUnbanRequest
		code := ""
		c := guardCLI(t, locale, func(r *helper.Registry) {
			helper.Register(r, helperapi.ActionGuardUnban, func(_ context.Context, caller helperapi.Caller, q helperapi.GuardUnbanRequest) (helperapi.GuardBans, error) {
				if caller.Source != "cli" {
					t.Errorf("caller %+v", caller)
				}
				got = append(got, q)
				if code != "" {
					return helperapi.GuardBans{}, &helperapi.Error{Code: code, Params: map[string]any{"detail": "nft: boom"}}
				}
				if q.All {
					return helperapi.GuardBans{Bans: lifted}, nil
				}
				return helperapi.GuardBans{Bans: lifted[:2]}, nil
			})
		})
		var err error
		out := stdout(t, func() { err = c.guard(guardCommand{action: "unban", address: "203.0.113.7"}) })
		if err != nil || !strings.Contains(out, "203.0.113.7") || strings.Contains(out, "/32") || !strings.Contains(out, "2") || strings.Contains(out, "cli.") {
			t.Fatalf("%s, unban one: %q %v", locale, out, err)
		}
		out = stdout(t, func() { err = c.guard(guardCommand{action: "unban", all: true}) })
		if err != nil || !strings.Contains(out, "203.0.113.7, 2001:db8:1:2::/64") || !strings.Contains(out, "3") {
			t.Fatalf("%s, unban all: %q %v", locale, out, err)
		}
		if len(got) != 2 || got[0] != (helperapi.GuardUnbanRequest{Address: "203.0.113.7"}) || got[1] != (helperapi.GuardUnbanRequest{All: true}) {
			t.Fatalf("%s, requests: %+v", locale, got)
		}
		want := []string{
			`guard.unban {"address":"203.0.113.7","all":false,"count":2} ok cli`,
			`guard.unban {"address":"","all":true,"count":3} ok cli`,
		}
		if rows := auditRows(t, c); strings.Join(rows, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s, audit: %q", locale, rows)
		}

		// Refused before the helper is asked.
		if err := c.guard(guardCommand{action: "unban", address: "127.0.0.1"}); err == nil || !strings.Contains(err.Error(), "127.0.0.1") || strings.HasPrefix(err.Error(), "cli.") {
			t.Fatalf("%s, loopback: %v", locale, err)
		}
		if len(got) != 2 {
			t.Fatalf("%s, loopback reached the helper", locale)
		}
		seen := map[string]bool{}
		for _, code = range []string{helperapi.CodeGuardNotBanned, helperapi.CodeGuardDisabled, helperapi.CodeGuardNotRunning, helperapi.CodeGuardAddress, helperapi.CodeGuardFailed} {
			err := c.guard(guardCommand{action: "unban", address: "198.51.100.1"})
			if err == nil {
				t.Fatalf("%s, %s: no error", locale, code)
			}
			msg := err.Error()
			if strings.Contains(msg, "cli.") || strings.Contains(msg, code) || strings.Contains(msg, "<no value>") || seen[msg] {
				t.Errorf("%s, %s: %q", locale, code, msg)
			}
			seen[msg] = true
			switch code {
			case helperapi.CodeGuardNotBanned, helperapi.CodeGuardAddress:
				if !strings.Contains(msg, "198.51.100.1") {
					t.Errorf("%s, %s without the address: %q", locale, code, msg)
				}
			case helperapi.CodeGuardFailed:
				if !strings.Contains(msg, "nft: boom") {
					t.Errorf("%s, failed without the detail: %q", locale, msg)
				}
			}
		}
		if len(auditRows(t, c)) != 2 {
			t.Fatalf("%s, failures audited", locale)
		}
	}
}

// Nothing banned: unban --all says so.
func TestGuardUnbanNothing(t *testing.T) {
	c := guardCLI(t, "en", func(r *helper.Registry) {
		helper.Register(r, helperapi.ActionGuardUnban, func(context.Context, helperapi.Caller, helperapi.GuardUnbanRequest) (helperapi.GuardBans, error) {
			return helperapi.GuardBans{Bans: []guard.Ban{}}, nil
		})
	})
	var err error
	if out := stdout(t, func() { err = c.guard(guardCommand{action: "unban", all: true}) }); err != nil || strings.TrimSpace(out) != c.t("cli.guard.unban_none", nil) {
		t.Fatalf("unban none: %q %v", out, err)
	}
}

// cairn guard off reads the settings and saves them with the switch off,
// the sources' settings kept, audits it and says how to switch it on
// again; when it is off already it changes nothing.
func TestGuardOffCommand(t *testing.T) {
	for _, locale := range []string{"en", "zh-CN"} {
		st := guardStatusFixture(time.Now())
		st.SSH.MaxFailures, st.Panel.Scope = 9, guard.ScopeAll
		var saved []helperapi.GuardSettings
		c := guardCLI(t, locale, func(r *helper.Registry) {
			helper.Register(r, helperapi.ActionGuardStatus, func(context.Context, helperapi.Caller, helperapi.GuardStatusRequest) (helperapi.GuardStatus, error) {
				return st, nil
			})
			helper.Register(r, helperapi.ActionGuardSettings, func(_ context.Context, caller helperapi.Caller, q helperapi.GuardSettings) (helperapi.Empty, error) {
				if caller.Source != "cli" {
					t.Errorf("caller %+v", caller)
				}
				saved = append(saved, q)
				st.GuardSettings = q
				return helperapi.Empty{}, nil
			})
		})
		var err error
		out := stdout(t, func() { err = c.guard(guardCommand{action: "off"}) })
		if err != nil || !strings.Contains(out, c.t("cli.guard.off", nil)) || strings.Contains(out, "cli.") {
			t.Fatalf("%s, off: %q %v", locale, out, err)
		}
		if len(saved) != 1 || saved[0].Enabled || saved[0].SSH.MaxFailures != 9 || saved[0].Panel.Scope != guard.ScopeAll {
			t.Fatalf("%s, saved: %+v", locale, saved)
		}
		if rows := auditRows(t, c); len(rows) != 1 || rows[0] != `guard.settings {"enabled":false} ok cli` {
			t.Fatalf("%s, audit: %q", locale, rows)
		}
		out = stdout(t, func() { err = c.guard(guardCommand{action: "off"}) })
		if err != nil || strings.TrimSpace(out) != c.t("cli.guard.already_off", nil) || len(saved) != 1 || len(auditRows(t, c)) != 1 {
			t.Fatalf("%s, off again: %q %v %d", locale, out, err, len(saved))
		}
		out = stdout(t, func() { err = c.guard(guardCommand{action: "status"}) })
		if err != nil || strings.TrimSpace(out) != c.t("cli.guard.off_status", nil) {
			t.Fatalf("%s, status after off: %q %v", locale, out, err)
		}
	}
}

// Without the helper, nothing is done or recorded.
func TestGuardNeedsTheHelper(t *testing.T) {
	c := guardCLI(t, "en", func(*helper.Registry) {})
	c.cfg.Paths.HelperSocket = filepath.Join(t.TempDir(), "no.sock")
	for _, cmd := range []guardCommand{{action: "status"}, {action: "off"}, {action: "unban", all: true}} {
		if err := c.guard(cmd); err == nil {
			t.Fatalf("%+v without a helper", cmd)
		}
	}
	if rows := auditRows(t, c); len(rows) != 0 {
		t.Fatalf("audited: %q", rows)
	}
}
