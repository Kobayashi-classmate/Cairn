// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Panel access --------------------------------------------------------------
//
// Like SSH access (firewall_sshaccess.go), for the panel's own port: by
// default the firewall lets every host reach it, and an administrator may
// limit it to some sources, or close it to other hosts altogether and reach
// the panel from the server itself through an SSH tunnel. The limit is a
// property of the protected panel rule (see protected): it goes with the
// panel to a new port, and while it is closed no rule for the panel is made
// at all. This host (loopback, and its own addresses, which reach it over
// loopback too) and trusted addresses always pass, and connections already
// made stay up.
//
// The change waits for its confirmation over a new connection to the panel
// like every firewall change, so it stays only if the browser that made it
// can still reach the panel; a setting under which the caller's own address
// could not is refused before anything changes (panelReaches). For a panel
// nobody can reach any more, root opens it from the server's console
// (cairn-helper firewall panel-open), and the install-time setup opens it
// too.

// setPanelAccess limits who may reach the panel's port from other hosts, or
// lifts the limit. Only while the firewall is on, and not while rules the
// panel did not make let other hosts reach the panel's port anyway (ufw: an
// administrator's own "ufw allow <port>"): the limit would not hold.
func (f *Firewall) setPanelAccess(ctx context.Context, c helperapi.Caller, q helperapi.FirewallPanelAccess) (helperapi.FirewallChange, error) {
	q.Sources = normalizeSources(q.Sources)
	return f.change(ctx, c, "panel.access", func(cfg *fwConfig) error {
		if !cfg.Enabled {
			return fwErr(helperapi.CodeFirewallNotEnabled, nil)
		}
		if q.Mode != helperapi.SSHAccessOpen {
			if rules := f.sshOpeners(cfg.Backend, f.panelPorts()); len(rules) > 0 {
				return fwErr(helperapi.CodeFirewallPanelElsewhere, map[string]any{"rules": strings.Join(rules, "; ")})
			}
		}
		switch q.Mode {
		case helperapi.SSHAccessSources:
			cfg.PanelAccess, cfg.PanelSources = q.Mode, q.Sources
		case helperapi.SSHAccessClosed:
			cfg.PanelAccess, cfg.PanelSources = q.Mode, nil
		default:
			cfg.openPanel()
		}
		return nil
	})
}

// panelReaches refuses a configuration under which the caller (ip, which
// arrived as remote) could no longer reach the panel's port because of
// panel access: the caller is not among the sources it is limited to, or
// it is closed, and the caller is neither this host itself nor a trusted
// address. Blocked addresses and deny rules are checked by check.
func panelReaches(cfg fwConfig, ip netip.Addr, remote string) error {
	access := cfg.panelAccess()
	if access.Mode == helperapi.SSHAccessOpen || ip.IsLoopback() || slices.Contains(localAddrs(), ip) {
		return nil
	}
	for _, a := range cfg.Addresses {
		if p, ok := helperapi.ParseSource(a.Address); ok && a.Action == helperapi.FirewallAllow && p.Contains(ip) {
			return nil
		}
	}
	for _, s := range access.Sources {
		if p, ok := helperapi.ParseSource(s); ok && p.Contains(ip) {
			return nil
		}
	}
	return fwErr(helperapi.CodeFirewallPanelSelf, map[string]any{"address": remote})
}

// PanelAccess is who may reach the panel's port from other hosts while the
// firewall is on.
func (f *Firewall) PanelAccess() helperapi.FirewallPanelAccess {
	f.mu.Lock()
	cfg, _ := f.load()
	f.mu.Unlock()
	return cfg.panelAccess()
}

// OpenPanel lets every host reach the panel's port again, at once and
// without a confirmation: it only ever allows. It is the way back for an
// administrator who limited access to the panel and cannot reach it any
// more (cairn-helper firewall panel-open, from the server's console). A
// change waiting for confirmation is opened too, as is the configuration
// its rollback would bring back.
func (f *Firewall) OpenPanel(ctx context.Context, log io.Writer) error {
	ctx = context.WithoutCancel(ctx)
	unlock, err := f.lock()
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := f.load()
	if err != nil {
		return err
	}
	limited := cfg.panelAccess().Mode != helperapi.SSHAccessOpen
	if cfg.Pending != nil && cfg.Pending.Previous.panelAccess().Mode != helperapi.SSHAccessOpen {
		cfg.Pending.Previous.openPanel()
		limited = true
	}
	if !limited {
		_, _ = fmt.Fprintln(log, "The firewall does not limit access to the panel: nothing to do.")
		return nil
	}
	cfg.openPanel()
	sys := f.detect(ctx, cfg)
	// As SetManaged: without rules in force, only stored (applying them
	// would switch on rules that deny by default).
	on := sys.conflict == "" && f.active(ctx, &cfg, sys) && f.inForce(ctx, sys)
	var ssh fwSSH
	if on {
		ssh = f.sshRemember(ctx, &cfg)
	}
	if err := f.save(cfg); err != nil {
		return err
	}
	ports := strings.Join(portStrings(f.panelPorts()), ",")
	if f.Log != nil {
		f.Log.Warn("access to the panel was opened to every host from the command line", "ports", ports)
	}
	if !on {
		_, _ = fmt.Fprintln(log, "The firewall is off: every host may reach the panel, and will when it is switched on again.")
		return nil
	}
	_, _ = fmt.Fprintf(log, "Letting every host reach the panel (%s) through the firewall (%s).\n", ports, sys.backend)
	var out bytes.Buffer
	actx, cancel := detached(ctx, fwApplyLimit)
	defer cancel()
	if err := f.backend(sys.backend).apply(actx, &out, f.render(cfg, ssh.ports)); err != nil {
		return applyErr(err, out.String())
	}
	return nil
}

// checkPanelMove checks, before the panel moves to port, that the firewall
// will let the caller (remote) in there: no firewall change waits for its
// confirmation (the move would be made under rules that may go), the
// caller is not blocked from the new port, and while panel access is
// limited no rule of the backend's own lets other hosts reach the new port
// (the limit would not hold there). Nothing is checked while the firewall
// is off.
func (f *Firewall) checkPanelMove(ctx context.Context, remote string, port int) error {
	f.mu.Lock()
	cfg, err := f.load()
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if cfg.Pending != nil {
		return fwErr(helperapi.CodeFirewallPending, map[string]any{"id": cfg.Pending.ID})
	}
	sys := f.detect(ctx, cfg)
	if sys.conflict != "" {
		return fwErr(helperapi.CodeFirewallConflict, map[string]any{"conflict": sys.conflict})
	}
	if !f.active(ctx, &cfg, sys) {
		return nil
	}
	if cfg.panelAccess().Mode != helperapi.SSHAccessOpen {
		if rules := f.sshOpeners(cfg.Backend, []int{port}); len(rules) > 0 {
			return fwErr(helperapi.CodeFirewallPanelElsewhere, map[string]any{"rules": strings.Join(rules, "; ")})
		}
	}
	return f.checkFor(cfg, remote, f.sshKept(ctx, cfg).ports, addPorts(slices.Clone(f.panelPorts()), port))
}
