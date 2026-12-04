// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The SSH connections that carry a tunnel to the panel: alice's, from
// 203.0.113.5, forwards to 127.0.0.1:8888 (sshSessionsRoot); the panel
// sees that connection from 127.0.0.1:41000.
func TestPanelTunnelClients(t *testing.T) {
	scan := scanSSH(sshSessionsRoot(t))
	if got := panelTunnelClients(scan, []int{8888}); !slices.Equal(got, []netip.Addr{netip.MustParseAddr("203.0.113.5")}) {
		t.Fatalf("tunnels to 8888: %v", got)
	}
	if got := panelTunnelClients(scan, []int{28443}); len(got) != 0 {
		t.Fatalf("tunnels to 28443: %v", got)
	}
	if a, ok := tunnelClientOf(scan, netip.MustParseAddrPort("127.0.0.1:41000")); !ok || a.String() != "203.0.113.5" {
		t.Fatalf("the session of 127.0.0.1:41000: %v %v", a, ok)
	}
	if _, ok := tunnelClientOf(scan, netip.MustParseAddrPort("127.0.0.1:41001")); ok {
		t.Fatal("a session for a connection nobody holds")
	}
}

// tunnelRoot gives the test panel's /proc an SSH connection from client
// that forwards to the panel's port 28443 (seen there from 127.0.0.1:41000).
func tunnelRoot(t *testing.T, p *testPanel, client string) {
	t.Helper()
	writeProcNet(t, p.Root, "tcp",
		fakeSocket{local: "0.0.0.0:22", remote: "0.0.0.0:0", state: tcpListen, inode: 1},
		fakeSocket{local: "10.0.0.1:22", remote: client + ":50000", state: tcpEstablished, inode: 10},
		fakeSocket{local: "127.0.0.1:41000", remote: "127.0.0.1:28443", state: tcpEstablished, inode: 11})
	if _, err := os.Stat(filepath.Join(p.Root, "proc/4100")); err == nil {
		return // the processes are there from an earlier call
	}
	writeProcesses(t, p.Root,
		fakeProcess{pid: 4100, parent: 1, name: "sshd", sockets: []uint64{1}, title: "sshd: /usr/sbin/sshd -D [listener]"},
		fakeProcess{pid: 4200, parent: 4100, name: "sshd", sockets: []uint64{10}, title: "sshd: alice [priv]", start: 5000},
		fakeProcess{pid: 4201, parent: 4200, name: "sshd", sockets: []uint64{10, 11}, uid: 1000, title: "sshd: alice", start: 5010})
}

// While the panel listens on this machine only, a firewall change that
// would keep a tunnel's client from SSH is refused, naming the address,
// whoever the caller is (127.0.0.1 through the tunnel); one that keeps it
// in passes. Without a tunnel found, closing SSH access is refused. Scope
// all: as before.
func TestFirewallKeepsTheTunnel(t *testing.T) {
	p := newListenPanel(t)
	p.f.PanelTunnels = p.TunnelClients
	tunnelRoot(t, p, "198.51.100.20")
	ctx := context.Background()
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "local"}); err != nil {
		t.Fatal(err)
	}
	if clients, local := p.TunnelClients(); !local || !slices.Equal(clients, []netip.Addr{netip.MustParseAddr("198.51.100.20")}) {
		t.Fatalf("tunnels %v %v", clients, local)
	}
	cut := func(err error) {
		t.Helper()
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != helperapi.CodeFirewallSSHTunnel || he.Params["address"] != "198.51.100.20" {
			t.Fatalf("not refused for the tunnel: %v", err)
		}
	}
	_, err := p.f.setSSHAccess(ctx, tunnelPeer, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed})
	cut(err)
	_, err = p.f.setSSHAccess(ctx, tunnelPeer, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"203.0.113.0/24"}})
	cut(err)
	_, err = p.f.setAddress(ctx, tunnelPeer, helperapi.FirewallAddress{Address: "198.51.100.0/24", Action: helperapi.FirewallDeny})
	cut(err)
	_, err = p.f.setRule(ctx, tunnelPeer, helperapi.FirewallRule{Action: helperapi.FirewallDeny, Protocol: helperapi.ProtoTCP, Ports: []string{"22"},
		Sources: []string{"198.51.100.20"}})
	cut(err)
	// Limited to sources with the tunnel's client: kept.
	ch, err := p.f.setSSHAccess(ctx, tunnelPeer, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"198.51.100.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}

	// No tunnel found: closing SSH is refused, pointing to the console.
	tunnelRoot(t, p, "127.0.0.1")
	if _, err := p.f.setSSHAccess(ctx, tunnelPeer, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed}); !hasCode(err, helperapi.CodeFirewallSSHLocalClosed) {
		t.Fatalf("closed without a tunnel: %v", err)
	}

	// Scope all: the tunnels are no business of the firewall's.
	tunnelRoot(t, p, "198.51.100.20")
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	if _, local := p.TunnelClients(); local {
		t.Fatal("tunnels counted in scope all")
	}
	if _, err := p.f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"203.0.113.0/24"}}); err != nil {
		t.Fatalf("scope all: %v", err)
	}
}

// guardDaemon records the daemon requests of a test guard and answers
// them.
type guardDaemon struct {
	mu   sync.Mutex
	reqs []guard.Request
}

func (d *guardDaemon) call(_ context.Context, _ string, req guard.Request) (guard.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reqs = append(d.reqs, req)
	return guard.Response{}, nil
}

func (d *guardDaemon) ops(op string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, r := range d.reqs {
		if r.Op == op {
			out = append(out, r.Address)
		}
	}
	return out
}

// Intrusion prevention in local scope: the tunnel's client cannot be
// banned by hand, is exempted from the SSH bans on request (the helper
// finds it; loopback never), goes on the never-block list (origin tunnel)
// when the switch is confirmed through its tunnel, and comes off it when
// the panel listens on all addresses again.
func TestGuardFollowsTheTunnel(t *testing.T) {
	p := newListenPanel(t)
	p.f.PanelTunnels = p.TunnelClients
	tunnelRoot(t, p, "198.51.100.20")
	d := &guardDaemon{}
	g := &Guard{StateDir: p.StateDir, Firewall: p.f, Root: p.Root, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), call: d.call}
	p.f.Guard = g
	ctx := context.Background()
	if err := g.save(guardState{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Scope all: nothing of this.
	if out, err := g.exemptTunnels(ctx, helperapi.Caller{}, helperapi.GuardExemptTunnelsRequest{Seconds: 1800}); err != nil || len(out.Addresses) != 0 {
		t.Fatalf("exempt in scope all: %v %v", out, err)
	}
	if _, err := g.ban(ctx, tunnelPeer, helperapi.GuardBanRequest{Address: "198.51.100.20", Seconds: 3600}); err != nil {
		t.Fatalf("ban in scope all: %v", err)
	}

	pending, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.ban(ctx, tunnelPeer, helperapi.GuardBanRequest{Address: "198.51.100.20", Seconds: 3600}); !hasCode(err, helperapi.CodeGuardTunnelBan) {
		t.Fatalf("ban of the tunnel's client: %v", err)
	}
	out, err := g.exemptTunnels(ctx, helperapi.Caller{}, helperapi.GuardExemptTunnelsRequest{Seconds: 1800})
	if err != nil || !slices.Equal(out.Addresses, []string{"198.51.100.20"}) || !slices.Equal(d.ops(guard.OpExemptSSH), []string{"198.51.100.20"}) {
		t.Fatalf("exempt: %v %v %v", out, err, d.ops(guard.OpExemptSSH))
	}
	if _, err := p.confirmListen(ctx, tunnelPeer, helperapi.PanelListenConfirmRequest{ID: pending.ID, Client: "127.0.0.1:41000"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ := g.load()
	if len(st.Allow) != 1 || st.Allow[0].Address != "198.51.100.20" || st.Allow[0].Origin != helperapi.GuardOriginTunnel || st.Allow[0].Note == "" {
		t.Fatalf("never-block list %+v", st.Allow)
	}
	if ls := p.ListenStatus(ctx); !slices.Equal(ls.NeverBlocked, []string{"198.51.100.20"}) || !slices.Equal(ls.Tunnels, []string{"198.51.100.20"}) {
		t.Fatalf("status %+v", ls)
	}
	// An entry of the administrator's own stays when the panel listens on
	// all addresses again; the tunnel's goes.
	if err := g.change(ctx, func(st *guardState) error {
		return addGuardAllow(st, helperapi.GuardAllow{Address: "192.0.2.1", Origin: helperapi.GuardOriginPanel})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ = g.load()
	if len(st.Allow) != 1 || st.Allow[0].Address != "192.0.2.1" {
		t.Fatalf("after the switch back %+v", st.Allow)
	}
}

// A confirmation whose restart of cairn-web fails (or happens without
// systemd) keeps the switch, says so (panel.listen_restart_failed), and
// leaves the restart owed: the status reports it until cairn-web is seen
// listening per the new scope; Recover tries it again.
func TestPanelListenRestartOwed(t *testing.T) {
	for _, restartErr := range []error{nil, errPanelNoSystemd} {
		p := newListenPanel(t)
		ctx := context.Background()
		pending, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"})
		if err != nil {
			t.Fatal(err)
		}
		saved := panelRestart
		failing := func(context.Context, io.Writer) error {
			if restartErr != nil {
				return restartErr
			}
			return io.ErrUnexpectedEOF
		}
		panelRestart = failing
		_, err = p.confirmListen(ctx, tunnelPeer, helperapi.PanelListenConfirmRequest{ID: pending.ID})
		panelRestart = saved
		if !hasCode(err, helperapi.CodePanelListenRestartFailed) {
			t.Fatalf("%v: confirm: %v", restartErr, err)
		}
		if !p.server(t).LocalOnly() {
			t.Fatalf("%v: the switch was not kept", restartErr)
		}
		// cairn-web still listens on the outside address (the fixture's
		// /proc: nothing on 28443 at all, so not per local either).
		writeProcNet(t, p.Root, "tcp", fakeSocket{local: "203.0.113.5:28443", remote: "0.0.0.0:0", state: tcpListen, inode: 1})
		if st := p.ListenStatus(ctx); !st.RestartOwed {
			t.Fatalf("%v: no restart owed", restartErr)
		}
		restarts := p.restarts
		if err := p.Recover(ctx); err != nil || p.restarts != restarts+1 {
			t.Fatalf("%v: Recover did not try again: %v, %d restarts", restartErr, err, p.restarts-restarts)
		}
		// Back, listening on loopback only: settled.
		writeProcNet(t, p.Root, "tcp",
			fakeSocket{local: "127.0.0.1:28443", remote: "0.0.0.0:0", state: tcpListen, inode: 1},
			fakeSocket{local: "[::1]:28443", remote: "[::]:0", state: tcpListen, inode: 2})
		if st := p.ListenStatus(ctx); st.RestartOwed {
			t.Fatalf("%v: still owed", restartErr)
		}
		if err := p.Recover(ctx); err != nil || p.restarts != restarts+1 {
			t.Fatalf("%v: Recover restarted again: %v", restartErr, err)
		}
	}
}

// Without systemd a switch from the panel is refused, never taken for
// done; the console's switch is made and says it did not restart.
func TestPanelListenWithoutSystemd(t *testing.T) {
	p := newListenPanel(t)
	ctx := context.Background()
	saved := panelRestart
	t.Cleanup(func() { panelRestart = saved })
	panelRestart = func(context.Context, io.Writer) error { return errPanelNoSystemd }
	if _, err := p.setListen(ctx, fwAdmin, helperapi.PanelListenRequest{Scope: "local"}); !hasCode(err, helperapi.CodePanelListenRestartFailed) {
		t.Fatalf("switch: %v", err)
	}
	if s := p.server(t); s.ListenPending != "" || p.ListenStatus(ctx).Pending != nil {
		t.Fatalf("left pending: %+v", s)
	}
	ch, err := p.applyListen(ctx, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: "local"})
	if err != nil || ch.RestartFailed == "" || !p.server(t).LocalOnly() || !p.ListenStatus(ctx).RestartOwed {
		t.Fatalf("console: %+v %v", ch, err)
	}
}
