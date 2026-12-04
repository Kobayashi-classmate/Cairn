// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
	"github.com/Kobayashi-classmate/Cairn/internal/store"
)

func TestSecurityArgs(t *testing.T) {
	for _, tc := range []struct {
		args        []string
		action      string
		names, rest []string
	}{
		{nil, "list", nil, nil},
		{[]string{"--lang", "en"}, "list", nil, []string{"--lang", "en"}},
		{[]string{"list"}, "list", nil, nil},
		{[]string{"defaults"}, "defaults", nil, nil},
		{[]string{"defaults", "session_idle", "security.step_up_window", "--lang", "en"}, "defaults",
			[]string{"session_idle", "security.step_up_window"}, []string{"--lang", "en"}},
		{[]string{"defaults", "--lang", "en", "session_idle"}, "defaults", nil, []string{"--lang", "en", "session_idle"}},
	} {
		action, names, rest := splitSecurityArgs(tc.args)
		if action != tc.action || !slices.Equal(names, tc.names) || !slices.Equal(rest, tc.rest) {
			t.Errorf("%q: %q %q %q", tc.args, action, names, rest)
		}
	}
}

func TestFormatSeconds(t *testing.T) {
	for n, want := range map[int64]string{0: "0s", 59: "59s", 60: "1m", 300: "5m", 5400: "1h30m", 7200: "2h", 86400: "1d", 604800: "7d", 90061: "1d1h1m1s"} {
		if got := formatSeconds(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}

// securityCLI is the command line with a database of its own.
func securityCLI(t *testing.T, locale string) *cli {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return &cli{cfg: config.Default(), catalog: testCatalog(t), locale: locale, db: db}
}

// cairn security lists the settings with their values, defaults and
// ranges; cairn security defaults puts the named ones (by name or key) or
// all back to their defaults in the database, says what changed and that
// the panel takes it within its reload, and audits it as from the command
// line; names it does not know, and a partial reset the other settings do
// not allow, are errors in the console's language that change nothing.
func TestSecurityCommands(t *testing.T) {
	c := securityCLI(t, "en")
	if _, err := c.db.Exec(`INSERT INTO kv(key, value) VALUES('security.session_idle', '1800'), ('security.session_absolute', '3600'),
		('security.step_up_window', '120'), ('security.step_up', 'off')`); err != nil {
		t.Fatal(err)
	}
	var err error
	out := stdout(t, func() { err = c.securityList() })
	if err != nil {
		t.Fatal(err)
	}
	// Every setting has its line; one of them shows how a value, its
	// default and its range read.
	for _, d := range secset.PanelDefs() {
		if !strings.Contains(out, "\n  "+secset.Name(d.Key)+": ") {
			t.Errorf("list lacks %s:\n%s", d.Key, out)
		}
	}
	for _, want := range []string{"  session_idle: 30m (default 2h; from 5m to 1d), set in the panel\n", "sudo cairn security defaults",
		"  trusted_proxies: none (default none; at most 64 entries)\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}

	// Unknown names, and a reset the other settings do not allow.
	var all []string
	for _, d := range secset.PanelDefs() {
		all = append(all, secset.Name(d.Key))
	}
	for _, names := range [][]string{{"session_idle", "nope"}, {"security.nope"}, {"stepup"}} {
		if err := c.securityDefaults(names); err == nil || !strings.Contains(err.Error(), "is not a security setting") ||
			!strings.Contains(err.Error(), strings.Join(all, ", ")) {
			t.Errorf("%q: %v", names, err)
		}
	}
	err = c.securityDefaults([]string{"session_idle"})
	if err == nil || !strings.Contains(err.Error(), "sudo cairn security defaults session_idle session_absolute") {
		t.Fatalf("a reset the absolute timeout does not allow: %v", err)
	}
	if rows := auditRows(t, c); len(rows) != 0 {
		t.Fatalf("refused resets audited: %q", rows)
	}

	// By name and by key.
	out = stdout(t, func() { err = c.securityDefaults([]string{"session_idle", "security.session_absolute"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Put 2 settings back to the default:\n", "  session_idle: 30m -> 2h\n", "  session_absolute: 1h -> 12h\n",
		"within 30 seconds"} {
		if !strings.Contains(out, want) {
			t.Errorf("defaults lacks %q:\n%s", want, out)
		}
	}
	// All of them: what is left.
	out = stdout(t, func() { err = c.securityDefaults(nil) })
	if err != nil || !strings.Contains(out, "Put 2 settings back to the default:\n  step_up: off -> on\n  step_up_window: 2m -> 10m\n") {
		t.Fatalf("defaults: %v\n%s", err, out)
	}
	out = stdout(t, func() { err = c.securityDefaults(nil) })
	if err != nil || !strings.Contains(out, "Nothing to do") {
		t.Fatalf("again: %v\n%s", err, out)
	}
	var left []string
	rows, _ := c.db.Query(`SELECT key FROM kv WHERE key LIKE 'security.%'`)
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		left = append(left, k)
	}
	_ = rows.Close()
	// The step-up switch is one of the registry's settings (S4).
	if len(left) != 0 {
		t.Fatalf("rows left: %q", left)
	}
	want := []string{
		`settings.security {"changes":[{"key":"security.session_absolute","kind":"duration","new":43200,"old":3600,"reset":true},` +
			`{"key":"security.session_idle","kind":"duration","new":7200,"old":1800,"reset":true}]} ok cli`,
		`settings.security {"changes":[{"key":"security.step_up","kind":"bool","new":true,"old":false,"reset":true},` +
			`{"key":"security.step_up_window","kind":"duration","new":600,"old":120,"reset":true}]} ok cli`,
	}
	if got := auditRows(t, c); !slices.Equal(got, want) {
		t.Fatalf("audit:\n%q\nwant\n%q", got, want)
	}

	// In the console's language, never a raw message key.
	zh := securityCLI(t, "zh-CN")
	out = stdout(t, func() { err = zh.securityList() })
	if err != nil || strings.Contains(out, "cli.") || !strings.Contains(out, "session_idle") {
		t.Fatalf("zh-CN list: %v\n%s", err, out)
	}
	if err := zh.securityDefaults([]string{"nope"}); err == nil || strings.HasPrefix(err.Error(), "cli.") {
		t.Fatalf("zh-CN unknown: %v", err)
	}
	out = stdout(t, func() { err = zh.securityDefaults(nil) })
	if err != nil || strings.Contains(out, "cli.") {
		t.Fatalf("zh-CN defaults: %v\n%s", err, out)
	}
}

// A stored value that does not fit is listed as ignored, and a reset
// takes it away.
func TestSecurityIgnoredValues(t *testing.T) {
	c := securityCLI(t, "en")
	if _, err := c.db.Exec(`INSERT INTO kv(key, value) VALUES('security.session_idle', '10')`); err != nil {
		t.Fatal(err)
	}
	var err error
	out := stdout(t, func() { err = c.securityList() })
	if err != nil || !strings.Contains(out, "  session_idle: 2h (default 2h; from 5m to 1d)\n") || !strings.Contains(out, "the defaults apply: session_idle\n") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	// The ignored row goes; the value was the default all along.
	out = stdout(t, func() { err = c.securityDefaults([]string{"session_idle"}) })
	if err != nil || !strings.Contains(out, "Nothing to do") {
		t.Fatalf("defaults: %v\n%s", err, out)
	}
	var n int
	_ = c.db.QueryRow(`SELECT count(*) FROM kv WHERE key = 'security.session_idle'`).Scan(&n)
	if n != 0 {
		t.Fatal("the ignored row stayed")
	}
}

// A list reads as its entries separated by commas, or "none".
func TestSecurityListValue(t *testing.T) {
	c := securityCLI(t, "en")
	d, _ := secset.Panel().Def(secset.TrustedProxies)
	if got := c.securityValue(d, "127.0.0.1\n10.0.0.0/8"); got != "127.0.0.1, 10.0.0.0/8" {
		t.Errorf("%q", got)
	}
	if got := c.securityValue(d, ""); got != "none" {
		t.Errorf("%q", got)
	}
}
