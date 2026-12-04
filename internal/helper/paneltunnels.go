// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"net/netip"
	"slices"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// SSH tunnels to the panel ---------------------------------------------------
//
// While the panel listens on this machine only (or a switch to or from
// that waits), its administrators reach it through SSH tunnels: every
// request comes from 127.0.0.1, so the caller's address proves nothing
// about who would be cut off by a change of the firewall or a ban. The
// SSH connections that carry a forwarded connection to the panel's port
// do: their clients are the administrators' real addresses. The checks
// that keep an administrator from locking themselves out (the firewall's
// checkFor, a manual ban, the guard's never-block list and exemption) sit
// on SSH in this mode, for those addresses, because SSH is then the only
// way in.

// panelTunnelClients are the client addresses of the SSH connections that
// hold a connection to one of the panel's ports on a loopback address:
// sshd forwarding a tunnel to the panel. Loopback clients (a tunnel from
// the server itself) are left out; each address once, sorted.
func panelTunnelClients(scan sshScan, ports []int) []netip.Addr {
	var out []netip.Addr
	for _, c := range scan.conns {
		if !c.peer.IsValid() {
			continue
		}
		client := c.peer.Addr().Unmap()
		if client.IsLoopback() || slices.Contains(out, client) {
			continue
		}
		if slices.ContainsFunc(c.remotes, func(r netip.AddrPort) bool {
			return r.Addr().Unmap().IsLoopback() && slices.Contains(ports, int(r.Port()))
		}) {
			out = append(out, client)
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return out
}

// tunnelClientOf is the client address of the SSH connection whose
// forwarded connection to the panel is the one the panel sees from client
// (the address and port of the request's connection): the session a
// request came through. ok is false when no SSH connection holds it.
func tunnelClientOf(scan sshScan, client netip.AddrPort) (netip.Addr, bool) {
	client = netip.AddrPortFrom(client.Addr().Unmap(), client.Port())
	for _, c := range scan.conns {
		if c.peer.IsValid() && slices.Contains(c.locals, client) {
			return c.peer.Addr().Unmap(), true
		}
	}
	return netip.Addr{}, false
}

// tunnelScope reports whether the panel is reached through SSH tunnels:
// scope local, or a switch to it waiting.
func tunnelScope(s config.Server) bool {
	return s.Scope() == config.ListenScopeLocal || s.ListenPending == config.ListenScopeLocal
}

// TunnelClients are the client addresses of the SSH connections that
// carry a tunnel to the panel now, and whether the panel is reached that
// way (tunnelScope). Outside that scope the list is empty.
func (p *PanelPort) TunnelClients() ([]netip.Addr, bool) {
	cfg, err := config.Load(p.ConfigPath)
	if err != nil || !tunnelScope(cfg.Server) {
		return nil, false
	}
	return panelTunnelClients(scanSSH(p.Root), p.Ports()), true
}

// tunnelsKeepSSH refuses a firewall configuration that would keep one of
// the tunnels' clients from SSH: a blocked address, a deny rule on an SSH
// port, SSH access closed or limited to sources without it. A trusted
// address reaches every port. Without a tunnel found (it should be there:
// the request came through one) closing SSH access altogether is refused,
// since the panel could then not be reached at all.
func tunnelsKeepSSH(cfg fwConfig, clients []netip.Addr, ssh []int) error {
	access := cfg.sshAccess()
	if len(clients) == 0 {
		if access.Mode == helperapi.SSHAccessClosed {
			return fwErr(helperapi.CodeFirewallSSHLocalClosed, nil)
		}
		return nil
	}
	cut := func(a netip.Addr) error {
		return fwErr(helperapi.CodeFirewallSSHTunnel, map[string]any{"address": a.String()})
	}
	for _, a := range clients {
		trusted := false
		for _, e := range cfg.Addresses {
			p, ok := helperapi.ParseSource(e.Address)
			if !ok || !p.Contains(a) {
				continue
			}
			if e.Action == helperapi.FirewallDeny {
				return cut(a)
			}
			trusted = true
		}
		if trusted {
			continue
		}
		for _, r := range cfg.Rules {
			if r.Action == helperapi.FirewallDeny && sourcesContain(r, a) && coversAny(r, ssh) {
				return cut(a)
			}
		}
		switch access.Mode {
		case helperapi.SSHAccessClosed:
			return cut(a)
		case helperapi.SSHAccessSources:
			if !slices.ContainsFunc(access.Sources, func(s string) bool {
				p, ok := helperapi.ParseSource(s)
				return ok && p.Contains(a)
			}) {
				return cut(a)
			}
		}
	}
	return nil
}

// tunnels are the clients of the SSH tunnels to the panel while it is
// reached that way, as the firewall knows them (nil: none, or not in that
// scope).
func (g *Guard) tunnels() ([]netip.Addr, bool) {
	if g.Firewall == nil || g.Firewall.PanelTunnels == nil {
		return nil, false
	}
	return g.Firewall.PanelTunnels()
}

// checkTunnelBan refuses a manual ban of where an SSH tunnel to the panel
// comes from while the panel is reached that way: like banning one's own
// address, it would cut the panel off.
func (g *Guard) checkTunnelBan(a netip.Addr) error {
	clients, local := g.tunnels()
	if !local {
		return nil
	}
	for _, c := range clients {
		if guard.KeyOf(c) == guard.KeyOf(a) {
			return guardErr(helperapi.CodeGuardTunnelBan, map[string]any{"address": c.String()})
		}
	}
	return nil
}

// exemptTunnels keeps the clients of the SSH tunnels to the panel able to
// reach SSH (guard.Engine.ExemptSSH), only while the panel listens on this
// machine only: then the tunnel is the way to the panel, and the lock-out
// protection the panel exemption gives an administrator's address belongs
// on SSH. The addresses are the helper's own reading of the tunnels,
// never the caller's word. Nothing to do with the guard off.
func (g *Guard) exemptTunnels(ctx context.Context, _ helperapi.Caller, q helperapi.GuardExemptTunnelsRequest) (helperapi.GuardExemptTunnels, error) {
	out := helperapi.GuardExemptTunnels{Addresses: []string{}}
	if err := q.Validate(); err != nil {
		return out, err
	}
	if on, err := g.enabled(); err != nil || !on {
		return out, err
	}
	clients, local := g.tunnels()
	if !local {
		return out, nil
	}
	for _, c := range clients {
		if !guard.Bannable(c) {
			continue
		}
		if _, err := g.callDaemon(ctx, guard.Request{Op: guard.OpExemptSSH, Address: c.String(), Seconds: q.Seconds}); err != nil {
			return out, daemonErr(err)
		}
		out.Addresses = append(out.Addresses, c.String())
	}
	return out, nil
}

// tunnelAllowNote is the note of a never-block entry for a tunnel's
// client (GuardOriginTunnel).
const tunnelAllowNote = "SSH tunnel to the panel (this machine only)"

// keepTunnelClient puts a tunnel's client on the guard's never-block list
// with the origin GuardOriginTunnel, when the guard was ever configured
// and the address is not on the list already: done when a switch of the
// panel to this machine only is confirmed through that tunnel. Removing
// it later is the administrator's choice (or the switch back to all).
func (g *Guard) keepTunnelClient(ctx context.Context, a netip.Addr) (bool, error) {
	if !guard.Bannable(a) {
		return false, nil
	}
	if _, configured, err := g.load(); err != nil || !configured {
		return false, err
	}
	entry := helperapi.GuardAllow{Address: a.String(), Note: tunnelAllowNote, Origin: helperapi.GuardOriginTunnel, Added: g.clock().Unix()}
	err := g.change(ctx, func(st *guardState) error { return addGuardAllow(st, entry) })
	if he, ok := helperapi.AsError(err); ok && he.Code == helperapi.CodeGuardAllowExists {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	g.logInfo("the address of the SSH tunnel to the panel is never banned from now on", "address", entry.Address)
	return true, nil
}

// dropTunnelClients takes the entries of origin GuardOriginTunnel off the
// guard's list: the panel listens on all its addresses again.
func (g *Guard) dropTunnelClients(ctx context.Context) error {
	st, configured, err := g.load()
	if err != nil || !configured || !slices.ContainsFunc(st.Allow, func(a helperapi.GuardAllow) bool { return a.Origin == helperapi.GuardOriginTunnel }) {
		return err
	}
	return g.change(ctx, func(st *guardState) error {
		st.Allow = slices.DeleteFunc(st.Allow, func(a helperapi.GuardAllow) bool { return a.Origin == helperapi.GuardOriginTunnel })
		return nil
	})
}

// tunnelAllowed are the never-block entries of origin GuardOriginTunnel.
func (g *Guard) tunnelAllowed() []string {
	out := []string{}
	if g == nil {
		return out
	}
	st, _, err := g.load()
	if err != nil {
		return out
	}
	for _, a := range st.Allow {
		if a.Origin == helperapi.GuardOriginTunnel {
			out = append(out, a.Address)
		}
	}
	return out
}
