// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helper"
)

// listenCLI is the command line against a helper of its own that switches
// where the panel listens in the configuration file at cfgPath (no
// systemd here: cairn-web is not restarted, which the helper says in its
// log only).
func listenCLI(t *testing.T, locale, listen string) (*cli, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	c := guardCLI(t, locale, func(reg *helper.Registry) {
		helper.RegisterPanelListen(reg, &helper.PanelPort{ConfigPath: cfgPath, StateDir: filepath.Join(dir, "state")})
	})
	c.cfg.Server.Listen = listen
	c.cfg.Security.Entry = "keep-this-entry"
	if err := config.Save(cfgPath, c.cfg, 0o640, -1, -1); err != nil {
		t.Fatal(err)
	}
	return c, cfgPath
}

// cairn panel-listen local switches at once, audits it as from the
// command line and prints the tunnel and the localhost address; without
// an argument it tells the scope; panel-url follows; cairn panel-listen
// all brings back the listen address exactly as it was. A switch to the
// scope in force changes nothing and is no error.
func TestPanelListenCommand(t *testing.T) {
	for _, locale := range []string{"en", "zh-CN"} {
		c, cfgPath := listenCLI(t, locale, "203.0.113.5:28443")
		var err error
		out := stdout(t, func() { err = c.panelListen("local") })
		if err != nil || strings.Contains(out, "cli.") || !strings.Contains(out, "ssh -N -L 28443:127.0.0.1:28443") ||
			!strings.Contains(out, "https://localhost:28443/keep-this-entry") || strings.Contains(out, "203.0.113.5:28443") {
			t.Fatalf("%s, local: %v\n%s", locale, err, out)
		}
		got, err := config.Load(cfgPath)
		if err != nil || !got.Server.LocalOnly() || got.Server.Listen != "203.0.113.5:28443" {
			t.Fatalf("%s, config: %+v %v", locale, got.Server, err)
		}
		if rows := auditRows(t, c); len(rows) != 1 || rows[0] != `settings.panel_listen {"from":"all","scope":"local"} ok cli` {
			t.Fatalf("%s, audit %q", locale, rows)
		}
		if out := stdout(t, func() { err = c.panelListen("") }); err != nil || !strings.Contains(out, "127.0.0.1") ||
			!strings.Contains(out, "https://localhost:28443/keep-this-entry") {
			t.Fatalf("%s, status: %v\n%s", locale, err, out)
		}
		if out := stdout(t, func() { err = c.panelURL() }); err != nil || !strings.Contains(out, "https://localhost:28443/keep-this-entry") ||
			!strings.Contains(out, "ssh -N -L") {
			t.Fatalf("%s, panel-url: %v\n%s", locale, err, out)
		}
		if out := stdout(t, func() { err = c.panelListen("local") }); err != nil || out == "" || strings.Contains(out, "cli.") || len(auditRows(t, c)) != 1 {
			t.Fatalf("%s, again: %v\n%s", locale, err, out)
		}
		out = stdout(t, func() { err = c.panelListen("all") })
		if err != nil || !strings.Contains(out, "https://203.0.113.5:28443/keep-this-entry") || strings.Contains(out, "localhost") {
			t.Fatalf("%s, all: %v\n%s", locale, err, out)
		}
		got, err = config.Load(cfgPath)
		if err != nil || got.Server.Scope() != "all" || got.Server.ListenPending != "" || got.Server.Listen != "203.0.113.5:28443" {
			t.Fatalf("%s, config back: %+v %v", locale, got.Server, err)
		}
	}
}

// Without the helper nothing changes and nothing is audited.
func TestPanelListenNeedsTheHelper(t *testing.T) {
	c, _ := listenCLI(t, "en", "0.0.0.0:28443")
	c.cfg.Paths.HelperSocket = filepath.Join(t.TempDir(), "no.sock")
	if err := c.panelListen("local"); err == nil {
		t.Fatal("switched without a helper")
	}
	if rows := auditRows(t, c); len(rows) != 0 {
		t.Fatalf("audited %q", rows)
	}
}

func TestTunnelCommand(t *testing.T) {
	for _, tc := range []struct {
		ports []int
		want  string
	}{
		{nil, "ssh -N -L 28443:127.0.0.1:28443 USER@SERVER"},
		{[]int{22, 2222}, "ssh -N -L 28443:127.0.0.1:28443 USER@SERVER"},
		{[]int{2222}, "ssh -N -L 28443:127.0.0.1:28443 -p 2222 USER@SERVER"},
	} {
		if got := tunnelCommand("28443", tc.ports); got != tc.want {
			t.Errorf("%v: %q", tc.ports, got)
		}
	}
}
