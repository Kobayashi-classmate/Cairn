// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// SSH access ----------------------------------------------------------------
//
// By default the firewall lets every host reach the SSH ports, whatever its
// other rules say: that is what keeps an administrator from locking
// themselves out. An administrator may limit SSH to some sources, or close
// it to other hosts altogether, and manage the server through the panel
// alone. The limit is a property of the protected SSH rule (see protected):
// it goes with the SSH ports wherever SSH moves, and while SSH is closed no
// rule for it is made at all, including by the minute's check that lets
// through SSH ports moved outside the panel (sshGap).
//
// What keeps the way back open is the panel: the change waits for its
// confirmation over a new connection to the panel, like every firewall
// change, so it stays only if the panel can still be reached, and SSH
// access is opened again there. For a panel that cannot be reached any
// more, root opens it from the server's console (OpenSSH, cairn-helper
// firewall ssh-open), and the install-time setup opens it too.

// setSSHAccess limits who may reach the SSH ports from other hosts, or
// lifts the limit. Only while the firewall is on: while it is off, a limit
// would lie in wait for whoever switches it on next. A limit is refused
// while rules the panel did not make let other hosts reach SSH anyway (an
// administrator's own "ufw allow OpenSSH"): it would not hold, and those
// rules are not the panel's to remove.
func (f *Firewall) setSSHAccess(ctx context.Context, c helperapi.Caller, q helperapi.FirewallSSHAccess) (helperapi.FirewallChange, error) {
	q.Sources = normalizeSources(q.Sources)
	return f.change(ctx, c, "ssh.access", func(cfg *fwConfig) error {
		if !cfg.Enabled {
			return fwErr(helperapi.CodeFirewallNotEnabled, nil)
		}
		if q.Mode != helperapi.SSHAccessOpen {
			if rules := f.sshOpeners(cfg.Backend, f.sshKept(ctx, *cfg).ports); len(rules) > 0 {
				return fwErr(helperapi.CodeFirewallSSHElsewhere, map[string]any{"rules": strings.Join(rules, "; ")})
			}
		}
		switch q.Mode {
		case helperapi.SSHAccessSources:
			cfg.SSHAccess, cfg.SSHSources = q.Mode, q.Sources
		case helperapi.SSHAccessClosed:
			cfg.SSHAccess, cfg.SSHSources = q.Mode, nil
		default:
			cfg.openSSH()
		}
		return nil
	})
}

// fwSSHOpeners is a backend that can list the rules it holds, besides
// Cairn's, that let other hosts reach the given ports (ufw: an
// administrator's own rules): the SSH ports, or the panel's. firewalld's
// zones need no such list: Cairn's policy drops those ports itself while
// access to them is limited.
type fwSSHOpeners interface {
	sshOpeners(ssh []int) []string
}

func (f *Firewall) sshOpeners(backend string, ssh []int) []string {
	b := f.backend(backend)
	if w, ok := b.(fwForwarding); ok {
		b = w.fwBackend
	}
	if o, ok := b.(fwSSHOpeners); ok {
		return o.sshOpeners(ssh)
	}
	return nil
}

// SSHAccess is who may reach the SSH ports from other hosts while the
// firewall is on.
func (f *Firewall) SSHAccess() helperapi.FirewallSSHAccess {
	f.mu.Lock()
	cfg, _ := f.load()
	f.mu.Unlock()
	return cfg.sshAccess()
}

// OpenSSH lets every host reach the SSH ports again, at once and without a
// confirmation: it only ever allows. It is the way back for an
// administrator who limited SSH access and cannot reach the panel any more
// (cairn-helper firewall ssh-open, from the server's console). A change
// waiting for confirmation is opened too, as is the configuration its
// rollback would bring back.
func (f *Firewall) OpenSSH(ctx context.Context, log io.Writer) error {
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
	limited := cfg.sshAccess().Mode != helperapi.SSHAccessOpen
	if cfg.Pending != nil && cfg.Pending.Previous.sshAccess().Mode != helperapi.SSHAccessOpen {
		cfg.Pending.Previous.openSSH()
		limited = true
	}
	if !limited {
		_, _ = fmt.Fprintln(log, "The firewall does not limit SSH access: nothing to do.")
		return nil
	}
	cfg.openSSH()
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
	if f.Log != nil {
		f.Log.Warn("SSH access was opened to every host from the command line", "ports", ssh.ports)
	}
	if !on {
		_, _ = fmt.Fprintln(log, "The firewall is off: every host may reach SSH, and will when it is switched on again.")
		return nil
	}
	_, _ = fmt.Fprintf(log, "Letting every host reach SSH (%s) through the firewall (%s).\n", strings.Join(portStrings(ssh.ports), ","), sys.backend)
	var out bytes.Buffer
	actx, cancel := detached(ctx, fwApplyLimit)
	defer cancel()
	if err := f.backend(sys.backend).apply(actx, &out, f.render(cfg, ssh.ports)); err != nil {
		return applyErr(err, out.String())
	}
	return nil
}

// portsClaimed reports which ports in lo-hi the port forwards take, and
// which the rules name (opening them, or closing them to some sources).
func (f *Firewall) portsClaimed(lo, hi int) (forwarded, ruled map[int]bool) {
	f.mu.Lock()
	cfg, _ := f.load()
	f.mu.Unlock()
	forwarded, ruled = map[int]bool{}, map[int]bool{}
	for _, fw := range cfg.Forwards {
		if fw.Port >= lo && fw.Port <= hi {
			forwarded[fw.Port] = true
		}
	}
	for _, r := range cfg.Rules {
		for _, spec := range r.Ports {
			if a, b, ok := helperapi.ParsePortRange(spec); ok {
				for p := max(a, lo); p <= min(b, hi); p++ {
					ruled[p] = true
				}
			}
		}
	}
	return forwarded, ruled
}
