// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Where the panel listens -----------------------------------------------------
//
// The listen scope is in the configuration next to the listen address
// (config.Server: ListenScope, ListenPending), which cairn-web reads when
// it starts; the listen address itself is never rewritten by a switch, so
// that going back to all restores it exactly, a specific address included.
// A switch from the panel is the port move's flow (panelport.go), with
// its lock, state file, rollback timer, recovery and restart of
// cairn-web:
//
//  1. The switch is written down as pending and its rollback timer is
//     started, before anything changes.
//  2. The configuration gets the scope switched to as pending: cairn-web
//     then listens per both scopes (config.Server.ListenAddresses), where
//     it did and where it goes. The firewall keeps letting the panel's
//     port in while anything waits (a switch to all opens it).
//  3. cairn-web is restarted.
//
// A browser confirms it over the new way in (the web process checks the
// connection, the helper checks its peer again): the configuration then
// has the new scope alone, cairn-web is restarted on it, and the firewall
// follows (scope local: no rule lets the panel's port in). Not confirmed
// in time, the timer drops the pending scope and restarts cairn-web where
// it was. The console (ActionPanelListenApply, cairn panel-listen) switches
// at once, dropping a switch that waits: it is the way back.

// panelListenPending is a switch of the listen scope waiting for its
// confirmation.
type panelListenPending struct {
	helperapi.PanelListenPending
	// Applying is set until the switch is in place: one found so was cut
	// short, and is rolled back, never confirmed.
	Applying bool `json:"applying,omitempty"`
}

// RegisterPanelListen adds the actions that switch where the panel
// listens.
func RegisterPanelListen(r *Registry, p *PanelPort) {
	Register(r, helperapi.ActionPanelListenStatus, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.PanelListenStatus, error) {
		return p.ListenStatus(ctx), nil
	})
	Register(r, helperapi.ActionPanelListenSet, p.setListen)
	Register(r, helperapi.ActionPanelListenConfirm, p.confirmListen)
	Register(r, helperapi.ActionPanelListenApply, p.applyListen)
}

// LocalOnly reports whether the panel listens on this machine only, with
// no switch waiting: then nothing outside reaches its port, and the
// firewall lets nothing in for it. It reads the configuration every time
// (a switch is also rolled back by a process of its own).
func (p *PanelPort) LocalOnly() bool {
	cfg, err := config.Load(p.ConfigPath)
	return err == nil && cfg.Server.LocalOnly()
}

// configScope is the scope as the configuration writes it.
func configScope(scope string) string {
	if scope == helperapi.PanelListenLocal {
		return config.ListenScopeLocal
	}
	return ""
}

// ListenStatus tells where the panel listens, what is happening to it,
// and the SSH ports a tunnel goes through.
func (p *PanelPort) ListenStatus(ctx context.Context) helperapi.PanelListenStatus {
	out := helperapi.PanelListenStatus{Scope: helperapi.PanelListenAll, SSHPorts: []int{}}
	if cfg, _, port, err := p.configured(); err == nil {
		out.Scope, out.Port = cfg.Server.Scope(), port
	}
	st, err := p.load()
	if err != nil && p.Log != nil {
		p.Log.Warn("reading the state of where the panel listens failed", "err", err)
	}
	if st.Listen != nil {
		pending := st.Listen.PanelListenPending
		out.Pending = &pending
	}
	out.LastRollback = st.LastListenRollback
	out.PortPending = st.Pending != nil
	if ports := sshDetect(ctx, p.Root).Ports; len(ports) > 0 {
		out.SSHPorts = ports
	}
	out.RestartOwed = p.settleRestart()
	out.Tunnels = []string{}
	if clients, local := p.TunnelClients(); local {
		for _, c := range clients {
			out.Tunnels = append(out.Tunnels, c.String())
		}
	}
	out.NeverBlocked = []string{}
	if p.Firewall != nil {
		out.NeverBlocked = p.Firewall.Guard.tunnelAllowed()
	}
	return out
}

// panelListenRestart is a restart of cairn-web owed after a switch.
type panelListenRestart struct {
	// Scope is the scope cairn-web is to listen per.
	Scope string `json:"scope"`
	Since int64  `json:"since"`
}

// errPanelNoSystemd: without systemd the helper restarts nothing.
var errPanelNoSystemd = errors.New("systemd is not running: cairn-web was not restarted")

// restartFailed is the error of a restart of cairn-web that did not
// happen, for the page and the console.
func restartFailed(err error) error {
	return &helperapi.Error{Code: helperapi.CodePanelListenRestartFailed, Params: map[string]any{"detail": err.Error()}}
}

// listensPer reports whether something listens on port the way scope
// says, by the system's sockets: for local, on loopback addresses only;
// for all, on a non-loopback or wildcard address. The port guard keeps
// other programs off the panel's port, so what listens there is cairn-web.
func listensPer(root string, port int, scope string) bool {
	loopback, outside := false, false
	for _, s := range procSockets(root, false) {
		if s.state != tcpListen || int(s.local.Port()) != port {
			continue
		}
		if s.local.Addr().Unmap().IsLoopback() {
			loopback = true
		} else {
			outside = true
		}
	}
	if scope == helperapi.PanelListenLocal {
		return loopback && !outside
	}
	return outside
}

// owe records that cairn-web is to be restarted for scope (written with
// the state that goes with it by the caller).
func (p *PanelPort) owe(st *panelPortState, scope string) {
	st.ListenRestart = &panelListenRestart{Scope: scope, Since: p.clock().Unix()}
}

// settleRestart clears a restart owed once cairn-web is seen listening
// per its scope, and reports whether one is still owed.
func (p *PanelPort) settleRestart() bool {
	unlock, err := p.lock()
	if err != nil {
		return false
	}
	defer unlock()
	st, err := p.load()
	if err != nil || st.ListenRestart == nil {
		return false
	}
	_, _, port, err := p.configured()
	if err != nil || !listensPer(p.Root, port, st.ListenRestart.Scope) {
		return true
	}
	st.ListenRestart = nil
	if err := p.save(st); err != nil {
		return true
	}
	p.logf(p.logWriter(), "cairn-web listens per the new scope: no restart owed any more.")
	return false
}

// retryRestart tries an owed restart again (Recover: the helper started,
// or the system booted).
func (p *PanelPort) retryRestart(ctx context.Context) {
	if !p.settleRestart() {
		return
	}
	if err := panelRestart(ctx, p.logWriter()); err != nil && p.Log != nil {
		p.Log.Warn("cairn-web still does not listen as the configuration says and could not be restarted", "err", err)
	}
}

// listenConfirmPeer checks the connection a confirmation came over (its
// peer, never an address a proxy names): a switch to local counts only
// from this machine (the tunnel ends there), a switch to all only from
// another host.
func listenConfirmPeer(to, peer string) error {
	a, err := netip.ParseAddr(peer)
	if err != nil {
		a = netip.Addr{}
	}
	a = a.Unmap()
	switch {
	case to == helperapi.PanelListenLocal && !a.IsLoopback():
		return &helperapi.Error{Code: helperapi.CodePanelListenNotTunnel}
	case to == helperapi.PanelListenAll && (!a.IsValid() || a.IsLoopback()):
		return &helperapi.Error{Code: helperapi.CodePanelListenNotOutside}
	}
	return nil
}

// setListen switches the panel to q.Scope; the switch waits for its
// confirmation.
func (p *PanelPort) setListen(ctx context.Context, c helperapi.Caller, q helperapi.PanelListenRequest) (helperapi.PanelListenPending, error) {
	ctx = context.WithoutCancel(ctx)
	unlock, err := p.lock()
	if err != nil {
		return helperapi.PanelListenPending{}, err
	}
	defer unlock()
	st, err := p.load()
	if err != nil {
		return helperapi.PanelListenPending{}, err
	}
	if st.Pending != nil {
		return helperapi.PanelListenPending{}, &helperapi.Error{Code: helperapi.CodePanelPortPending, Params: map[string]any{"id": st.Pending.ID}}
	}
	if st.Listen != nil {
		return helperapi.PanelListenPending{}, &helperapi.Error{Code: helperapi.CodePanelListenPending, Params: map[string]any{"id": st.Listen.ID}}
	}
	cfg, _, _, err := p.configured()
	if err != nil {
		return helperapi.PanelListenPending{}, err
	}
	from := cfg.Server.Scope()
	if q.Scope == from {
		return helperapi.PanelListenPending{}, &helperapi.Error{Code: helperapi.CodePanelListenCurrent, Params: map[string]any{"scope": from}}
	}
	pending := &panelListenPending{
		PanelListenPending: helperapi.PanelListenPending{ID: newHexID("l"), From: from, To: q.Scope,
			Expires: p.clock().Add(panelPortWait).Unix(), User: c.Username},
		Applying: true,
	}
	st.Listen = pending
	// Written down first: from here on the switch is rolled back unless
	// it is confirmed.
	if err := p.save(st); err != nil {
		return helperapi.PanelListenPending{}, err
	}
	if err := p.schedule(ctx, pending.ID, panelPortWait); err != nil {
		st.Listen = nil
		return helperapi.PanelListenPending{}, errors.Join(err, p.save(st))
	}
	log := p.logWriter()
	p.logf(log, "Switching where the panel listens from %s to %s; it listens per both until the switch is confirmed.", from, q.Scope)
	undo := func(cause error) error {
		cfg.Server.ListenPending = ""
		cerr := p.saveConfig(cfg)
		st.Listen = nil
		serr := p.save(st)
		p.unschedule(ctx, pending.ID)
		p.follow(ctx, log)
		return errors.Join(cause, cerr, serr)
	}
	cfg.Server.ListenPending = q.Scope
	p.logf(log, "Writing %s: listen_pending = %q", p.ConfigPath, q.Scope)
	if err := p.saveConfig(cfg); err != nil {
		return helperapi.PanelListenPending{}, undo(err)
	}
	// While the switch waits, the firewall lets the panel's port in (for a
	// switch to all, it opens it now) and the guards follow.
	if p.Firewall != nil {
		if err := p.Firewall.RefreshPanel(ctx, log); err != nil {
			return helperapi.PanelListenPending{}, undo(err)
		}
	}
	if p.Sites != nil {
		p.Sites.guardApps(ctx, log)
	}
	p.Firewall.syncGuard(ctx)
	if err := panelRestart(ctx, log); err != nil {
		// cairn-web was not restarted and listens as before.
		return helperapi.PanelListenPending{}, undo(restartFailed(err))
	}
	pending.Applying = false
	pending.Expires = p.clock().Add(panelPortWait).Unix()
	if err := p.save(st); err != nil {
		return helperapi.PanelListenPending{}, err
	}
	if p.Log != nil {
		p.Log.Warn("where the panel listens is switching; the switch is rolled back unless confirmed over the new way in", "from", from,
			"to", q.Scope, "user", c.Username, "seconds", helperapi.PanelPortConfirmSeconds)
	}
	return pending.PanelListenPending, nil
}

// confirmListen keeps a switch. The web process takes it only over the new
// way in (a connection from this machine without forwarding headers for
// local, from another host for all, by the connection's peer); the peer
// it passes as the caller's is checked here again.
func (p *PanelPort) confirmListen(ctx context.Context, c helperapi.Caller, q helperapi.PanelListenConfirmRequest) (helperapi.PanelListenPending, error) {
	ctx = context.WithoutCancel(ctx)
	unlock, err := p.lock()
	if err != nil {
		return helperapi.PanelListenPending{}, err
	}
	defer unlock()
	st, err := p.load()
	if err != nil {
		return helperapi.PanelListenPending{}, err
	}
	pending := st.Listen
	if pending == nil || pending.ID != q.ID || pending.Applying {
		return helperapi.PanelListenPending{}, &helperapi.Error{Code: helperapi.CodePanelListenNoPending, Params: map[string]any{"id": q.ID}}
	}
	if err := listenConfirmPeer(pending.To, c.Peer); err != nil {
		return helperapi.PanelListenPending{}, err
	}
	cfg, err := config.Load(p.ConfigPath)
	if err != nil {
		return helperapi.PanelListenPending{}, err
	}
	log := p.logWriter()
	// The SSH session the confirmation came through (before anything
	// changes: the tunnel is up now).
	var tunnelClient netip.Addr
	if pending.To == helperapi.PanelListenLocal && q.Client != "" {
		if ap, err := netip.ParseAddrPort(q.Client); err == nil {
			tunnelClient, _ = tunnelClientOf(scanSSH(p.Root), ap)
		}
	}
	cfg.Server.ListenScope, cfg.Server.ListenPending = configScope(pending.To), ""
	p.logf(log, "The switch of where the panel listens to %s was confirmed. Writing %s: listen_scope = %q", pending.To, p.ConfigPath,
		pending.To)
	// The configuration first: should the state not be written, the timer
	// still puts the old scope back, which worked.
	if err := p.saveConfig(cfg); err != nil {
		return helperapi.PanelListenPending{}, err
	}
	st.Listen = nil
	// The restart is owed from here on, written down before it is tried:
	// whatever cuts it short, the status says cairn-web may still listen
	// as before, and Recover tries again.
	p.owe(&st, pending.To)
	if err := p.save(st); err != nil {
		return helperapi.PanelListenPending{}, err
	}
	p.unschedule(ctx, pending.ID)
	p.followGuard(ctx, pending.To, tunnelClient)
	// The firewall and the port guard first, the restart last and right
	// before the answer: cairn-web is told to stop the moment the restart
	// is asked for, and waits only so long for the request that brought
	// this confirmation. What comes after the restart here keeps that
	// request waiting; bringing the firewall after took long enough on a
	// slow machine for cairn-web to give up and cut the confirmation off,
	// which the page then took for a failure. They follow the scope in
	// the configuration, written above, so their order does not matter
	// to them.
	p.follow(ctx, log)
	// cairn-web listens per the new scope alone from its restart on (it
	// still answers this request first).
	rerr := panelRestart(ctx, log)
	if rerr != nil {
		p.logf(log, "Warning: %s was not restarted: %v", panelUnit, rerr)
		if p.Log != nil {
			p.Log.Warn("cairn-web was not restarted after a switch of where it listens; it listens per both scopes until it is",
				"err", rerr)
		}
		return pending.PanelListenPending, restartFailed(rerr)
	}
	return pending.PanelListenPending, nil
}

// followGuard brings intrusion prevention after a switch made: to local,
// the client of the SSH session it was confirmed through goes on the
// never-block list (origin tunnel; nothing when not found or loopback);
// to all, the entries of origin tunnel go. A failure is logged: the
// switch is made.
func (p *PanelPort) followGuard(ctx context.Context, to string, client netip.Addr) {
	if p.Firewall == nil || p.Firewall.Guard == nil {
		return
	}
	g := p.Firewall.Guard
	var err error
	if to == helperapi.PanelListenLocal {
		if client.IsValid() {
			_, err = g.keepTunnelClient(ctx, client)
		}
	} else {
		err = g.dropTunnelClients(ctx)
	}
	if err != nil && p.Log != nil {
		p.Log.Warn("intrusion prevention's never-block list was not brought after the switch of where the panel listens", "err", err)
	}
}

// applyListen switches the panel to q.Scope at once, without waiting for a
// confirmation, dropping a switch that waits: what cairn panel-listen
// does on the console, the way back for whoever cannot open a tunnel (or
// the panel from outside). A move of the port that waits goes on.
func (p *PanelPort) applyListen(ctx context.Context, _ helperapi.Caller, q helperapi.PanelListenRequest) (helperapi.PanelListenChange, error) {
	ctx = context.WithoutCancel(ctx)
	unlock, err := p.lock()
	if err != nil {
		return helperapi.PanelListenChange{}, err
	}
	defer unlock()
	st, err := p.load()
	if err != nil {
		return helperapi.PanelListenChange{}, err
	}
	cfg, _, _, err := p.configured()
	if err != nil {
		return helperapi.PanelListenChange{}, err
	}
	out := helperapi.PanelListenChange{Scope: q.Scope, From: cfg.Server.Scope()}
	if st.Listen != nil {
		cancelled := st.Listen.PanelListenPending
		out.Cancelled = &cancelled
	}
	if out.From == q.Scope && cfg.Server.ListenPending == "" && out.Cancelled == nil {
		return out, &helperapi.Error{Code: helperapi.CodePanelListenCurrent, Params: map[string]any{"scope": q.Scope}}
	}
	log := p.logWriter()
	cfg.Server.ListenScope, cfg.Server.ListenPending = configScope(q.Scope), ""
	p.logf(log, "Switching where the panel listens to %s from the console. Writing %s: listen_scope = %q", q.Scope, p.ConfigPath, q.Scope)
	if err := p.saveConfig(cfg); err != nil {
		return out, err
	}
	st.Listen = nil
	p.owe(&st, q.Scope)
	if err := p.save(st); err != nil {
		return out, err
	}
	if out.Cancelled != nil {
		p.unschedule(ctx, out.Cancelled.ID)
	}
	p.followGuard(ctx, q.Scope, netip.Addr{})
	// The switch is made: should cairn-web not restart (or without
	// systemd), the console says so, the restart stays owed, and it
	// listens per the new scope from its next start.
	if err := panelRestart(ctx, log); err != nil {
		out.RestartFailed = err.Error()
		if p.Log != nil {
			p.Log.Warn("cairn-web was not restarted after a switch of where it listens", "err", err)
		}
	}
	p.follow(ctx, log)
	if p.Log != nil {
		p.Log.Warn("where the panel listens was switched from the console", "from", out.From, "to", q.Scope)
	}
	return out, nil
}

// rollbackListen puts the scope back when the switch tx was not confirmed
// in time (Rollback; the lock is held). Like a port move, it waits for the
// rest of the time once, and stays pending until cairn-web was restarted.
func (p *PanelPort) rollbackListen(ctx context.Context, st panelPortState, tx string, mayWait bool) (time.Duration, error) {
	pending := st.Listen
	if pending == nil || pending.ID != tx {
		return 0, nil // confirmed meanwhile
	}
	delete(p.timers, tx)
	if left := time.Unix(pending.Expires, 0).Sub(p.clock()); mayWait && !pending.Applying && left > 0 {
		return min(left, panelPortWait), nil
	}
	log := p.logWriter()
	p.logf(log, "The switch of where the panel listens to %s was not confirmed in time: back to %s.", pending.To, pending.From)
	cfg, err := config.Load(p.ConfigPath)
	if err != nil {
		return 0, err
	}
	if cfg.Server.Scope() != pending.From || cfg.Server.ListenPending != "" {
		cfg.Server.ListenScope, cfg.Server.ListenPending = configScope(pending.From), ""
		p.logf(log, "Writing %s: listen_scope = %q, no switch pending", p.ConfigPath, pending.From)
		if err := p.saveConfig(cfg); err != nil {
			return 0, err
		}
	}
	// Without systemd nothing restarts cairn-web: the rollback is made
	// all the same, with the restart owed (it listens per both scopes,
	// which includes the old one, until then).
	if err := panelRestart(ctx, log); errors.Is(err, errPanelNoSystemd) {
		p.owe(&st, pending.From)
	} else if err != nil {
		return 0, err
	}
	st.Listen = nil
	st.LastListenRollback = &helperapi.PanelListenRollback{ID: tx, At: p.clock().Unix(), From: pending.From, To: pending.To, User: pending.User}
	if err := p.save(st); err != nil {
		return 0, err
	}
	if p.Log != nil {
		p.Log.Warn("a switch of where the panel listens was rolled back: it was not confirmed in time", "tx", tx, "scope", pending.From,
			"unconfirmed", pending.To, "interrupted", pending.Applying)
	}
	p.follow(ctx, log)
	return 0, nil
}

// dropStaleListen takes a pending scope out of the configuration that no
// switch on record waits for (the state was lost, or the file edited):
// cairn-web would otherwise listen per both scopes for good. The lock is
// held.
func (p *PanelPort) dropStaleListen(ctx context.Context, log io.Writer) error {
	cfg, err := config.Load(p.ConfigPath)
	if err != nil || cfg.Server.ListenPending == "" {
		return nil
	}
	p.logf(log, "No switch of where the panel listens waits: dropping listen_pending = %q from %s.", cfg.Server.ListenPending, p.ConfigPath)
	cfg.Server.ListenPending = ""
	if err := p.saveConfig(cfg); err != nil {
		return err
	}
	if err := panelRestart(ctx, log); err != nil && !errors.Is(err, errPanelNoSystemd) {
		return err
	}
	p.follow(ctx, log)
	return nil
}
