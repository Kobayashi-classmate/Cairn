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

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helper"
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
