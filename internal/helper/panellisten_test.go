// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// newListenPanel is testPanel listening on a specific address, with the
// firewall following the scope as cmd/cairn-helper wires it.
func newListenPanel(t *testing.T) *testPanel {
	t.Helper()
	p := newTestPanel(t)
	p.f.PanelLocal = p.LocalOnly
	c := p.server(t)
	c.Listen = "203.0.113.5:28443"
	p.setServer(t, c)
	return p
}

func (p *testPanel) server(t *testing.T) config.Server {
	t.Helper()
	c, err := config.Load(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	return c.Server
}

func (p *testPanel) setServer(t *testing.T, s config.Server) {
	t.Helper()
	c, err := config.Load(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	c.Server = s
	if err := p.saveConfig(c); err != nil {
		t.Fatal(err)
	}
}

// panelLetIn reports whether the firewall's rules let the panel's port in.
func (p *testPanel) panelLetIn() bool {
	_, ok := panelRule(p.b.last().Rules)
	return ok
}

var (
	tunnelPeer  = helperapi.Caller{Source: "web", Remote: "127.0.0.1", Peer: "127.0.0.1"}
	outsidePeer = helperapi.Caller{Source: "web", Remote: "198.51.100.7", Peer: "198.51.100.7"}
)

// Switched to local, the panel listens as before and on loopback until the
// switch is confirmed, and the firewall keeps letting its port in; the
// confirmation counts only from this machine. Confirmed, the panel listens
// on loopback alone and the firewall lets nothing in for it, while the
// port guard and intrusion prevention keep the port. Switched back, the
// confirmation counts only from another host, and the listen address is
// the one from before, exactly.
func TestPanelListenSwitchAndConfirm(t *testing.T) {
	p := newListenPanel(t)
	ctx := context.Background()
	if !p.panelLetIn() {
		t.Fatal("the panel's port is not let in to begin with")
	}
	pending, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if left := pending.Expires - p.clock().Unix(); !helperapi.ValidPanelListenTxID(pending.ID) || pending.From != "all" || pending.To != "local" ||
		left < helperapi.PanelPortConfirmSeconds-1 || left > helperapi.PanelPortConfirmSeconds {
		t.Fatalf("pending %+v", pending)
	}
	if s := p.server(t); s.Listen != "203.0.113.5:28443" || s.Scope() != "all" || s.ListenPending != "local" || p.restarts != 1 {
		t.Fatalf("while waiting: %+v, %d restarts", s, p.restarts)
	}
	if p.LocalOnly() || !p.panelLetIn() || !slices.Equal(p.Ports(), []int{28443}) {
		t.Fatalf("while waiting: local %v, let in %v", p.LocalOnly(), p.panelLetIn())
	}
	st := p.ListenStatus(ctx)
	if st.Scope != "all" || st.Port != 28443 || st.Pending == nil || st.Pending.ID != pending.ID || !slices.Equal(st.SSHPorts, []int{22, 2222}) {
		t.Fatalf("status %+v", st)
	}
	confirm := helperapi.PanelListenConfirmRequest{ID: pending.ID}
	for _, c := range []helperapi.Caller{outsidePeer, {Source: "web"}, {Source: "web", Remote: "127.0.0.1", Peer: "203.0.113.9"}} {
		if _, err := p.confirmListen(ctx, c, confirm); !hasCode(err, helperapi.CodePanelListenNotTunnel) {
			t.Fatalf("confirmed from %+v: %v", c, err)
		}
	}
	if _, err := p.confirmListen(ctx, tunnelPeer, helperapi.PanelListenConfirmRequest{ID: "l000000000000000"}); !hasCode(err, helperapi.CodePanelListenNoPending) {
		t.Fatalf("another switch: %v", err)
	}
	// The restart is the last thing a confirmation does: cairn-web is told
	// to stop then, and waits only so long for the request that brought
	// the confirmation. The firewall has followed by that time.
	restart, followed := panelRestart, false
	panelRestart = func(ctx context.Context, w io.Writer) error {
		followed = !p.panelLetIn()
		return restart(ctx, w)
	}
	_, err = p.confirmListen(ctx, helperapi.Caller{Source: "web", Peer: "::1"}, confirm)
	panelRestart = restart
	if err != nil {
		t.Fatal(err)
	}
	if !followed {
		t.Fatal("cairn-web was restarted before the firewall followed the confirmed scope")
	}
	if s := p.server(t); s.Listen != "203.0.113.5:28443" || !s.LocalOnly() || p.restarts != 2 {
		t.Fatalf("confirmed: %+v, %d restarts", s, p.restarts)
	}
	if !p.LocalOnly() || p.panelLetIn() || !p.f.Status(ctx).PanelLocal || !slices.Equal(p.Ports(), []int{28443}) {
		t.Fatalf("confirmed: local %v, let in %v", p.LocalOnly(), p.panelLetIn())
	}
	// The timer that still fires finds nothing to undo.
	if err := p.Rollback(ctx, pending.ID); err != nil || !p.server(t).LocalOnly() || p.restarts != 2 {
		t.Fatalf("rollback after the confirmation: %v", err)
	}

	back, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if s := p.server(t); s.Scope() != "local" || s.ListenPending != "all" || p.LocalOnly() || !p.panelLetIn() {
		t.Fatalf("back, waiting: %+v, let in %v", s, p.panelLetIn())
	}
	for _, c := range []helperapi.Caller{tunnelPeer, {Source: "web", Peer: "::1"}, {Source: "web", Peer: "::ffff:127.0.0.1"}, {Source: "web"}} {
		if _, err := p.confirmListen(ctx, c, helperapi.PanelListenConfirmRequest{ID: back.ID}); !hasCode(err, helperapi.CodePanelListenNotOutside) {
			t.Fatalf("back confirmed from %+v: %v", c, err)
		}
	}
	if _, err := p.confirmListen(ctx, outsidePeer, helperapi.PanelListenConfirmRequest{ID: back.ID}); err != nil {
		t.Fatal(err)
	}
	if s := p.server(t); s.Listen != "203.0.113.5:28443" || s.Scope() != "all" || s.ListenPending != "" || !p.panelLetIn() {
		t.Fatalf("back: %+v, let in %v", s, p.panelLetIn())
	}
	data, err := os.ReadFile(p.ConfigPath)
	if err != nil || strings.Contains(string(data), "listen_scope") || strings.Contains(string(data), "listen_pending") {
		t.Fatalf("the file still names a scope: %v\n%s", err, data)
	}
}

// Not confirmed in time, the timer puts the scope back (the listen
// address never changed), restarts cairn-web and records it; the
// firewall follows.
func TestPanelListenRollback(t *testing.T) {
	p := newListenPanel(t)
	ctx := context.Background()
	pending, err := p.setListen(ctx, helperapi.Caller{Source: "web", Username: "admin"}, helperapi.PanelListenRequest{Scope: "local"})
	if err != nil {
		t.Fatal(err)
	}
	start := p.clock()
	if err := p.Rollback(ctx, pending.ID); err != nil {
		t.Fatal(err)
	}
	if waited := p.clock().Sub(start); waited < panelPortWait-time.Second {
		t.Fatalf("rolled back after %s", waited)
	}
	if s := p.server(t); s.Listen != "203.0.113.5:28443" || s.Scope() != "all" || s.ListenPending != "" || p.restarts != 2 || !p.panelLetIn() {
		t.Fatalf("rolled back: %+v, %d restarts", s, p.restarts)
	}
	st := p.ListenStatus(ctx)
	if st.Pending != nil || st.LastRollback == nil || st.LastRollback.ID != pending.ID || st.LastRollback.From != "all" ||
		st.LastRollback.To != "local" || st.LastRollback.User != "admin" {
		t.Fatalf("status %+v", st)
	}
	if _, err := p.confirmListen(ctx, tunnelPeer, helperapi.PanelListenConfirmRequest{ID: pending.ID}); !hasCode(err, helperapi.CodePanelListenNoPending) {
		t.Fatalf("confirmed after the rollback: %v", err)
	}

	// From local: back to local, and the firewall lets nothing in again.
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "local"}); err != nil {
		t.Fatal(err)
	}
	back, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.panelLetIn() {
		t.Fatal("the port is not let in while a switch to all waits")
	}
	p.restartErr = 1
	if err := p.Rollback(ctx, back.ID); err != nil {
		t.Fatal(err)
	}
	if s := p.server(t); !s.LocalOnly() || p.panelLetIn() || p.ListenStatus(ctx).Pending != nil {
		t.Fatalf("rolled back to local: %+v, let in %v", s, p.panelLetIn())
	}
}

// A switch and a move of the port never wait at once, and a switch to the
// scope in force is refused; nothing changes then.
func TestPanelListenExclusive(t *testing.T) {
	p := newListenPanel(t)
	ctx := context.Background()
	if _, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "all"}); !hasCode(err, helperapi.CodePanelListenCurrent) {
		t.Fatalf("to the current scope: %v", err)
	}
	ch, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31500})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"}); !hasCode(err, helperapi.CodePanelPortPending) {
		t.Fatalf("while a move waits: %v", err)
	}
	if st := p.ListenStatus(ctx); !st.PortPending || st.Pending != nil {
		t.Fatalf("status %+v", st)
	}
	if _, err := p.confirm(ctx, helperapi.Caller{}, helperapi.PanelPortConfirmRequest{ID: ch.Pending.ID, Token: ch.Token}); err != nil {
		t.Fatal(err)
	}
	pending, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"})
	if err != nil {
		t.Fatal(err)
	}
	restarts := p.restarts
	if _, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31600}); !hasCode(err, helperapi.CodePanelListenPending) {
		t.Fatalf("move while a switch waits: %v", err)
	}
	if _, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"}); !hasCode(err, helperapi.CodePanelListenPending) {
		t.Fatalf("switch while a switch waits: %v", err)
	}
	if s := p.server(t); s.Listen != "203.0.113.5:31500" || s.ListenPending != "local" || p.restarts != restarts {
		t.Fatalf("changed: %+v", s)
	}
	if _, err := p.confirmListen(ctx, tunnelPeer, helperapi.PanelListenConfirmRequest{ID: pending.ID}); err != nil {
		t.Fatal(err)
	}
}

// The console switches at once, without a confirmation, whatever waits:
// a switch is dropped (its timer with it), a move of the port goes on.
func TestPanelListenApply(t *testing.T) {
	p := newListenPanel(t)
	ctx := context.Background()
	pending, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "local"})
	if err != nil || ch.From != "all" || ch.Scope != "local" || ch.Cancelled == nil || ch.Cancelled.ID != pending.ID {
		t.Fatalf("%+v %v", ch, err)
	}
	if _, ok := p.timers[pending.ID]; ok || !p.server(t).LocalOnly() || p.panelLetIn() || p.ListenStatus(ctx).Pending != nil {
		t.Fatalf("after: timers %v, %+v", p.timers, p.server(t))
	}
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "local"}); !hasCode(err, helperapi.CodePanelListenCurrent) {
		t.Fatalf("again: %v", err)
	}
	// Back to all while a move of the port waits: the listen address
	// with the new port, the move still waiting.
	move, err := p.set(ctx, fwAdmin, helperapi.PanelPortRequest{Port: 31500})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	if s := p.server(t); s.Listen != "203.0.113.5:31500" || s.Scope() != "all" || p.Status().Pending == nil || !p.panelLetIn() {
		t.Fatalf("back while moving: %+v", s)
	}
	if err := p.Rollback(ctx, move.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if s := p.server(t); s.Listen != "203.0.113.5:28443" || s.Scope() != "all" {
		t.Fatalf("after the move's rollback: %+v", s)
	}
}

// A switch found pending when the helper starts or the system boots: cut
// short or past its time, rolled back at once; with time left, its timer
// again. A pending scope in the configuration that no switch waits for is
// dropped.
func TestPanelListenRecover(t *testing.T) {
	ctx := context.Background()
	pending := func(t *testing.T, p *testPanel, applying bool, expires time.Time) {
		t.Helper()
		s := p.server(t)
		s.ListenPending = "local"
		p.setServer(t, s)
		st := panelPortState{Listen: &panelListenPending{PanelListenPending: helperapi.PanelListenPending{ID: "l0123456789abcde",
			From: "all", To: "local", Expires: expires.Unix()}, Applying: applying}}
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
			p := newListenPanel(t)
			pending(t, p, tc.applying, p.clock().Add(tc.left))
			// Another process (the timer's, the boot's) sees the switch.
			other := &PanelPort{ConfigPath: p.ConfigPath, StateDir: p.StateDir}
			if other.LocalOnly() {
				t.Fatal("local only while the switch waits")
			}
			start := p.clock()
			if err := p.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if p.clock().Sub(start) > time.Second || p.restarts != 1 {
				t.Fatalf("waited %s, %d restarts", p.clock().Sub(start), p.restarts)
			}
			if s := p.server(t); s.Scope() != "all" || s.ListenPending != "" || s.Listen != "203.0.113.5:28443" {
				t.Fatalf("%+v", s)
			}
			if st := p.ListenStatus(ctx); st.Pending != nil || st.LastRollback == nil {
				t.Fatalf("status %+v", st)
			}
		})
	}
	t.Run("time left", func(t *testing.T) {
		p := newListenPanel(t)
		pending(t, p, false, p.clock().Add(time.Minute))
		if err := p.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := p.timers["l0123456789abcde"]; !ok || p.restarts != 0 || p.server(t).ListenPending != "local" {
			t.Fatalf("timers %v, %d restarts", p.timers, p.restarts)
		}
		if err := p.Recover(ctx); err != nil || len(p.timers) != 1 {
			t.Fatalf("again: %v %v", err, p.timers)
		}
	})
	t.Run("stale", func(t *testing.T) {
		p := newListenPanel(t)
		s := p.server(t)
		s.ListenScope, s.ListenPending = "local", "all"
		p.setServer(t, s)
		if err := p.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if s := p.server(t); !s.LocalOnly() || p.restarts != 1 {
			t.Fatalf("%+v, %d restarts", s, p.restarts)
		}
	})
}

// A switch whose restart of cairn-web fails changes nothing: the
// configuration has no pending scope, nothing waits.
func TestPanelListenRestartFails(t *testing.T) {
	p := newListenPanel(t)
	p.restartErr = 1
	if _, err := p.setListen(context.Background(), fwAdmin, helperapi.PanelListenRequest{Scope: "local"}); err == nil {
		t.Fatal("no error")
	}
	if s := p.server(t); s.ListenPending != "" || s.Scope() != "all" || p.ListenStatus(context.Background()).Pending != nil || len(p.timers) != 0 {
		t.Fatalf("%+v, timers %v", s, p.timers)
	}
}

// Panel access set while the panel listens locally is kept as it is, and
// applies again once it listens outside.
func TestPanelListenKeepsPanelAccess(t *testing.T) {
	p := newListenPanel(t)
	ctx := context.Background()
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "local"}); err != nil {
		t.Fatal(err)
	}
	ch, err := p.f.setPanelAccess(ctx, fwOther, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"198.51.100.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if st := p.f.Status(ctx); !st.PanelLocal || st.PanelAccess.Mode != helperapi.SSHAccessSources || p.panelLetIn() {
		t.Fatalf("local: %+v", st.PanelAccess)
	}
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	rule, ok := panelRule(p.b.last().Rules)
	if !ok || !slices.Equal(rule.Sources, []string{"198.51.100.0/24"}) {
		t.Fatalf("all again: %+v %v", rule, ok)
	}
}

func TestListenConfirmPeer(t *testing.T) {
	for _, tc := range []struct{ to, peer, code string }{
		{"local", "127.0.0.1", ""},
		{"local", "127.0.0.53", ""},
		{"local", "::1", ""},
		{"local", "::ffff:127.0.0.1", ""},
		{"local", "203.0.113.5", helperapi.CodePanelListenNotTunnel},
		{"local", "", helperapi.CodePanelListenNotTunnel},
		{"local", "not an address", helperapi.CodePanelListenNotTunnel},
		{"all", "203.0.113.5", ""},
		{"all", "2001:db8::1", ""},
		{"all", "127.0.0.1", helperapi.CodePanelListenNotOutside},
		{"all", "::1", helperapi.CodePanelListenNotOutside},
		{"all", "", helperapi.CodePanelListenNotOutside},
	} {
		err := listenConfirmPeer(tc.to, tc.peer)
		if tc.code == "" && err != nil || tc.code != "" && !hasCode(err, tc.code) {
			t.Errorf("%s from %q: %v", tc.to, tc.peer, err)
		}
	}
}
