// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// testPanel is a panel on 28443 with the firewall on (ufw, confirmed), a
// listener on 31000, SSH on 22 and 2222, an app on 32000, a layer-4 proxy on
// 32001 and a port forward on 33000. Restarts of cairn-web are counted.
type testPanel struct {
	*PanelPort
	f        *Firewall
	b        *fakeBackend
	restarts int
	// restartErr fails that many restarts.
	restartErr int
}

func newTestPanel(t *testing.T) *testPanel {
	t.Helper()
	f, b := enabledTestFirewall(t)
	sshDetect = func(context.Context, string) sshEndpoints {
		return sshEndpoints{Ports: []int{22, 2222}, Installed: true}
	}
	root := t.TempDir()
	write := func(p, data string) {
		t.Helper()
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("/proc/net/tcp", "  sl  local_address rem_address   st\n   0: 00000000:7918 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1\n")
	write("/proc/net/udp", "  sl  local_address rem_address   st\n")
	spec, _ := json.Marshal(helperapi.SiteState{Spec: helperapi.SiteSpec{Code: "api", Type: helperapi.SiteApp, App: &helperapi.AppSpec{Port: 32000}}})
	write(filepath.Join(siteStateDir, "api.json"), string(spec))
	stream, _ := json.Marshal(helperapi.StreamSpec{Code: "game", Protocol: helperapi.StreamTCP, Port: 32001})
	write(filepath.Join(streamStateDir, "game.json"), string(stream))
	cfg, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Forwards = []helperapi.FirewallForward{{ID: "f000000000000001", Protocol: helperapi.ProtoTCP, Port: 33000, ToPort: 80}}
	if err := f.save(cfg); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "config.toml")
	c := config.Default()
	c.Server.Listen = "0.0.0.0:28443"
	if err := config.Save(path, c, 0o640, -1, -1); err != nil {
		t.Fatal(err)
	}
	p := &testPanel{f: f, b: b}
	p.PanelPort = &PanelPort{ConfigPath: path, StateDir: f.StateDir, Firewall: f, Sites: &Sites{Root: root}, Root: root, now: f.now}
	f.PanelPorts, p.Sites.PanelPorts = p.Ports, p.Ports
	old := panelRestart
	t.Cleanup(func() {
		panelRestart = old
		for _, timer := range p.timers {
			timer.Stop()
		}
	})
	panelRestart = func(context.Context, io.Writer) error {
		if p.restartErr > 0 {
			p.restartErr--
			return errors.New("systemctl failed")
		}
		p.restarts++
		return nil
	}
	return p
}

// listen is the listen address in the configuration.
func (p *testPanel) listen(t *testing.T) string {
	t.Helper()
	c, err := config.Load(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	return c.Server.Listen
}

// letIn are the ports the firewall lets in for the panel now.
func (p *testPanel) letIn() []string {
	r, _ := panelRule(p.b.last().Rules)
	return r.Ports
}

// Moved: the firewall lets both ports in, the configuration has the new one,
// cairn-web restarts, and both are the panel's; confirmed with the token,
// only the new one is.
func TestPanelPortMoveAndConfirm(t *testing.T) {
	p := newTestPanel(t)
	ctx := context.Background()
	ch, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31500})
	if err != nil {
		t.Fatal(err)
	}
	if left := ch.Pending.Expires - p.clock().Unix(); ch.Pending.OldPort != 28443 || ch.Pending.NewPort != 31500 || len(ch.Token) != 43 ||
		!helperapi.ValidPanelPortTxID(ch.Pending.ID) || left < helperapi.PanelPortConfirmSeconds-1 || left > helperapi.PanelPortConfirmSeconds {
		t.Fatalf("change %+v", ch)
	}
	if got := p.listen(t); got != "0.0.0.0:31500" || p.restarts != 1 {
		t.Fatalf("listen %q, %d restarts", got, p.restarts)
	}
	// Made while cairn-web still listened on the old port.
	if got := p.letIn(); !slices.Equal(got, []string{"28443", "31500"}) {
		t.Fatalf("firewall %v", got)
	}
	if !slices.Equal(p.Ports(), []int{31500, 28443}) {
		t.Fatalf("ports %v", p.Ports())
	}
	for _, port := range []int{28443, 31500} {
		app := helperapi.SiteSpec{Code: "other", Type: helperapi.SiteApp, App: &helperapi.AppSpec{Port: port}}
		if err := p.Sites.checkAppPort(app); !hasCode(err, helperapi.CodeAppPortTaken) {
			t.Fatalf("app on %d: %v", port, err)
		}
	}
	st := p.Status()
	if st.Port != 31500 || st.Pending == nil || st.Pending.ID != ch.Pending.ID || st.LastRollback != nil {
		t.Fatalf("status %+v", st)
	}
	if raw, _ := os.ReadFile(filepath.Join(p.StateDir, panelPortFile)); strings.Contains(string(raw), ch.Token) {
		t.Fatal("the token is kept in the state")
	}
	// A second move waits.
	if _, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31600}); !hasCode(err, helperapi.CodePanelPortPending) {
		t.Fatalf("second move: %v", err)
	}

	for _, q := range []helperapi.PanelPortConfirmRequest{
		{ID: ch.Pending.ID, Token: strings.Repeat("A", 43)},
		{ID: "p000000000000000", Token: ch.Token},
	} {
		if _, err := p.confirm(ctx, helperapi.Caller{}, q); !hasCode(err, helperapi.CodePanelPortNoPending) {
			t.Fatalf("%+v: %v", q, err)
		}
	}
	kept, err := p.confirm(ctx, helperapi.Caller{}, helperapi.PanelPortConfirmRequest{ID: ch.Pending.ID, Token: ch.Token})
	if err != nil || kept.OldPort != 28443 || kept.NewPort != 31500 {
		t.Fatalf("confirm %+v %v", kept, err)
	}
	if got := p.letIn(); !slices.Equal(got, []string{"31500"}) || !slices.Equal(p.Ports(), []int{31500}) {
		t.Fatalf("after the confirmation: firewall %v, ports %v", got, p.Ports())
	}
	if p.restarts != 1 || p.listen(t) != "0.0.0.0:31500" {
		t.Fatalf("restarts %d, listen %q", p.restarts, p.listen(t))
	}
	if _, err := p.confirm(ctx, helperapi.Caller{}, helperapi.PanelPortConfirmRequest{ID: ch.Pending.ID, Token: ch.Token}); !hasCode(err, helperapi.CodePanelPortNoPending) {
		t.Fatalf("confirm twice: %v", err)
	}
	// The timer, should it still fire, finds nothing to undo.
	if err := p.Rollback(ctx, ch.Pending.ID); err != nil || p.listen(t) != "0.0.0.0:31500" || p.restarts != 1 {
		t.Fatalf("late timer: %v %q %d", err, p.listen(t), p.restarts)
	}
	// The old port is free for others now.
	app := helperapi.SiteSpec{Code: "other", Type: helperapi.SiteApp, App: &helperapi.AppSpec{Port: 28443}}
	if err := p.Sites.checkAppPort(app); err != nil {
		t.Fatalf("app on the old port: %v", err)
	}
}

// Not confirmed: the timer, which fires before the move expires, waits for
// the rest, then puts the old port back everywhere and records it.
func TestPanelPortRollback(t *testing.T) {
	p := newTestPanel(t)
	ctx := context.Background()
	ch, err := p.set(ctx, helperapi.Caller{Source: "web", Remote: "203.0.113.5", Username: "admin"}, helperapi.PanelPortRequest{Port: 31500})
	if err != nil {
		t.Fatal(err)
	}
	start := p.clock()
	if err := p.Rollback(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if waited := p.clock().Sub(start); waited < panelPortWait-time.Second {
		t.Fatalf("rolled back after %s", waited)
	}
	if got := p.listen(t); got != "0.0.0.0:28443" || p.restarts != 2 {
		t.Fatalf("listen %q, %d restarts", got, p.restarts)
	}
	if got := p.letIn(); !slices.Equal(got, []string{"28443"}) || !slices.Equal(p.Ports(), []int{28443}) {
		t.Fatalf("firewall %v, ports %v", got, p.Ports())
	}
	st := p.Status()
	if st.Pending != nil || st.LastRollback == nil || st.LastRollback.ID != ch.Pending.ID || st.LastRollback.OldPort != 28443 ||
		st.LastRollback.NewPort != 31500 || st.LastRollback.User != "admin" {
		t.Fatalf("status %+v", st)
	}
	if _, err := p.confirm(ctx, helperapi.Caller{}, helperapi.PanelPortConfirmRequest{ID: ch.Pending.ID, Token: ch.Token}); !hasCode(err, helperapi.CodePanelPortNoPending) {
		t.Fatalf("confirm after the rollback: %v", err)
	}
	// A rollback whose restart of cairn-web fails stays pending and is
	// tried again.
	ch, err = p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31600})
	if err != nil {
		t.Fatal(err)
	}
	p.restartErr = 1
	if err := p.Rollback(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if st := p.Status(); st.Pending != nil || st.LastRollback.ID != ch.Pending.ID || p.listen(t) != "0.0.0.0:28443" || p.restarts != 4 {
		t.Fatalf("after a failed restart: %+v %q %d", st, p.listen(t), p.restarts)
	}
}

// Ports the panel cannot take, and a move the firewall would not let the
// caller in on, are refused before anything changes.
func TestPanelPortChecks(t *testing.T) {
	p := newTestPanel(t)
	ctx := context.Background()
	for port, want := range map[int]string{
		1000: helperapi.CodePanelPortInvalid, 28443: helperapi.CodePanelPortInvalid, 443: helperapi.CodePanelPortInvalid,
		31000: helperapi.CodePanelPortInUse, 2222: helperapi.CodePanelPortInUse, 32000: helperapi.CodePanelPortInUse,
		32001: helperapi.CodePanelPortInUse, 33000: helperapi.CodePanelPortInUse,
	} {
		if _, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: port}); !hasCode(err, want) {
			t.Errorf("%d: %v, want %s", port, err, want)
		}
	}
	if err := (helperapi.PanelPortRequest{Port: 80}).Validate(); !hasCode(err, helperapi.CodePanelPortInvalid) {
		t.Errorf("80: %v", err)
	}
	if err := (helperapi.PanelPortRequest{Port: 70000}).Validate(); !hasCode(err, "validation.invalid") {
		t.Errorf("70000: %v", err)
	}
	// A firewall change waits for its confirmation.
	ch, err := p.f.pingForTest(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31500}); !hasCode(err, helperapi.CodeFirewallPending) {
		t.Fatalf("while a firewall change waits: %v", err)
	}
	if err := p.f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	// The panel is limited to sources the caller is not among (another
	// administrator set it): the caller would not get in on the new port.
	ch, err = p.f.setPanelAccess(ctx, fwOther, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"198.51.100.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	applied := len(p.b.applied)
	if _, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31500}); !hasCode(err, helperapi.CodeFirewallPanelSelf) {
		t.Fatalf("caller kept out: %v", err)
	}
	// Nor while ufw has a rule of its own for the new port.
	p.f.backends[helperapi.FirewallUFW] = openersBackend{p.b, []string{"allow 31500 from any"}}
	if _, err := p.set(ctx, fwOther, helperapi.PanelPortRequest{Port: 31500}); !hasCode(err, helperapi.CodeFirewallPanelElsewhere) {
		t.Fatalf("ufw's own rule: %v", err)
	}
	if len(p.b.applied) != applied || p.listen(t) != "0.0.0.0:28443" || p.restarts != 0 || p.Status().Pending != nil {
		t.Fatalf("changed: %d applies, %q, %d restarts", len(p.b.applied)-applied, p.listen(t), p.restarts)
	}
	// Limited access goes with the panel to its new port.
	p.f.backends[helperapi.FirewallUFW] = p.b
	if _, err := p.set(ctx, fwOther, helperapi.PanelPortRequest{Port: 31500}); err != nil {
		t.Fatal(err)
	}
	if rule, _ := panelRule(p.b.last().Rules); !slices.Equal(rule.Ports, []string{"28443", "31500"}) || !slices.Equal(rule.Sources, []string{"198.51.100.0/24"}) {
		t.Fatalf("rule %+v", rule)
	}
}

// A move found pending when the helper starts or the system boots ends on
// one port: cut short while it was applied, or past its time, it is rolled
// back at once; with time left, it gets its timer again. Another process
// (the timer's, the boot's) sees both ports while it waits.
func TestPanelPortInterrupted(t *testing.T) {
	ctx := context.Background()
	pending := func(t *testing.T, p *testPanel, applying bool, expires time.Time) {
		t.Helper()
		c, err := config.Load(p.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		c.Server.Listen = "0.0.0.0:31500"
		if err := p.saveConfig(c); err != nil {
			t.Fatal(err)
		}
		_, hash, _ := newPanelToken()
		st := panelPortState{Pending: &panelPortPending{PanelPortPending: helperapi.PanelPortPending{ID: "p0123456789abcde", OldPort: 28443,
			NewPort: 31500, Expires: expires.Unix()}, OldListen: "0.0.0.0:28443", TokenHash: hash, Applying: applying}}
		if err := p.save(st); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		applying bool
		left     time.Duration
	}{
		{"cut short", true, time.Minute},
		{"past its time", false, -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestPanel(t)
			pending(t, p, tc.applying, p.clock().Add(tc.left))
			// The timer's process, or the next helper, reads the same files.
			other := &PanelPort{ConfigPath: p.ConfigPath, StateDir: p.StateDir}
			if !slices.Equal(other.Ports(), []int{31500, 28443}) {
				t.Fatalf("ports %v", other.Ports())
			}
			start := p.clock()
			if err := p.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if p.clock().Sub(start) > time.Second || p.listen(t) != "0.0.0.0:28443" || p.restarts != 1 {
				t.Fatalf("waited %s, listen %q, %d restarts", p.clock().Sub(start), p.listen(t), p.restarts)
			}
			if st := p.Status(); st.Pending != nil || st.LastRollback == nil || !slices.Equal(other.Ports(), []int{28443}) ||
				!slices.Equal(p.letIn(), []string{"28443"}) {
				t.Fatalf("status %+v, ports %v, firewall %v", st, other.Ports(), p.letIn())
			}
		})
	}
	t.Run("time left", func(t *testing.T) {
		p := newTestPanel(t)
		pending(t, p, false, p.clock().Add(time.Minute))
		if err := p.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := p.timers["p0123456789abcde"]; !ok || p.Status().Pending == nil || p.restarts != 0 || p.listen(t) != "0.0.0.0:31500" {
			t.Fatalf("timers %v, status %+v, %d restarts", p.timers, p.Status(), p.restarts)
		}
		// Taken over twice (the helper and the boot's unit): one timer.
		if err := p.Recover(ctx); err != nil || len(p.timers) != 1 {
			t.Fatalf("again: %v %v", err, p.timers)
		}
	})
	t.Run("nothing pending", func(t *testing.T) {
		p := newTestPanel(t)
		if err := p.Recover(ctx); err != nil || p.restarts != 0 || p.listen(t) != "0.0.0.0:28443" {
			t.Fatalf("%v %d %q", err, p.restarts, p.listen(t))
		}
	})
}

// A move whose firewall cannot be brought up to date changes nothing: the
// configuration keeps the old port, nothing waits, cairn-web stays.
func TestPanelPortApplyFails(t *testing.T) {
	p := newTestPanel(t)
	p.b.failNext = 1
	if _, err := p.set(context.Background(), fwAdmin, helperapi.PanelPortRequest{Port: 31500}); !hasCode(err, helperapi.CodeFirewallApplyFailed) {
		t.Fatalf("set: %v", err)
	}
	if p.listen(t) != "0.0.0.0:28443" || p.restarts != 0 || p.Status().Pending != nil || len(p.timers) != 0 || !slices.Equal(p.letIn(), []string{"28443"}) {
		t.Fatalf("listen %q, %d restarts, %+v, timers %v, firewall %v", p.listen(t), p.restarts, p.Status(), p.timers, p.letIn())
	}
	// cairn-web could not be restarted: it still listens on the old port,
	// which goes back into the configuration at once.
	p.restartErr = 1
	if _, err := p.set(context.Background(), fwAdmin, helperapi.PanelPortRequest{Port: 31500}); err == nil || !strings.Contains(err.Error(), "systemctl failed") {
		t.Fatalf("set without a restart: %v", err)
	}
	if p.listen(t) != "0.0.0.0:28443" || p.Status().Pending != nil || len(p.timers) != 0 || !slices.Equal(p.letIn(), []string{"28443"}) {
		t.Fatalf("listen %q, %+v, timers %v, firewall %v", p.listen(t), p.Status(), p.timers, p.letIn())
	}
}

// A random port is in the range and free of everything the panel's port
// must not share; none left is said so.
func TestPanelPortRandom(t *testing.T) {
	p := newTestPanel(t)
	ctx := context.Background()
	free := []int{30001, 30002, 30003, 30004, 30005}
	var tcp strings.Builder
	tcp.WriteString("  sl  local_address rem_address   st\n")
	for port := panelRandomMin; port <= panelRandomMax; port++ {
		if !slices.Contains(free, port) {
			fmt.Fprintf(&tcp, "   0: 00000000:%04X 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1\n", port)
		}
	}
	if err := os.WriteFile(filepath.Join(p.Root, "/proc/net/tcp"), []byte(tcp.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(helperapi.SiteState{Spec: helperapi.SiteSpec{Code: "api", Type: helperapi.SiteApp, App: &helperapi.AppSpec{Port: 30001}}})
	if err := os.WriteFile(filepath.Join(p.Root, siteStateDir, "api.json"), spec, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := p.f.load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Forwards = append(cfg.Forwards, helperapi.FirewallForward{ID: "f000000000000002", Protocol: helperapi.ProtoTCP, Port: 30002, ToPort: 80})
	cfg.Rules = append(cfg.Rules, helperapi.FirewallRule{ID: "r000000000000009", Action: helperapi.FirewallAllow, Protocol: helperapi.ProtoTCP,
		Ports: []string{"30003"}})
	if err := p.f.save(cfg); err != nil {
		t.Fatal(err)
	}
	c, _ := config.Load(p.ConfigPath)
	c.Server.Listen = "0.0.0.0:30004"
	if err := p.saveConfig(c); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		got, err := p.random(ctx, helperapi.Caller{}, helperapi.Empty{})
		if err != nil || got.Port != 30005 {
			t.Fatalf("drew %d %v", got.Port, err)
		}
	}
	if err := os.WriteFile(filepath.Join(p.Root, "/proc/net/tcp"), []byte(tcp.String()+
		"   0: 00000000:7535 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.random(ctx, helperapi.Caller{}, helperapi.Empty{}); !hasCode(err, helperapi.CodePanelPortNoFree) {
		t.Fatalf("none left: %v", err)
	}
}
