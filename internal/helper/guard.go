// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Guard is the helper's side of intrusion prevention (internal/guard). The
// daemon, cairn-guard.service, runs on its own with little more than the
// journal and its nftables table; the helper keeps what an administrator
// set (in its own state directory, never in the daemon's reach), writes
// the daemon's configuration from it, from the firewall's trusted
// addresses and from the SSH and panel ports, switches the unit on and
// off, and passes on the requests that act on bans.
//
// The ports and the trusted addresses change elsewhere (the firewall, SSH
// and panel port pages, SSH moved outside the panel): Sync, called from
// those places, brings the configuration after them.
type Guard struct {
	// StateDir is the helper's state directory; the settings are kept in
	// its guard/ subdirectory.
	StateDir string
	// Firewall gives the trusted addresses, the SSH ports and the panel's
	// ports (nil: none).
	Firewall *Firewall
	// Root prefixes the daemon's configuration file and control socket
	// (tests).
	Root string
	Log  *slog.Logger

	mu  sync.Mutex
	now func() time.Time
	// call asks the daemon (tests replace it; nil: guard.Call).
	call func(ctx context.Context, socket string, req guard.Request) (guard.Response, error)
}

const (
	guardUnit         = "cairn-guard.service"
	guardSettingsFile = "settings.json"
	// guardCallLimit bounds one request to the daemon; guardSyncLimit a
	// Sync made on the side of another change.
	guardCallLimit = 30 * time.Second
	guardSyncLimit = 2 * time.Minute
	// guardTableBackLimit bounds the request that has the daemon load its
	// table again after a firewall operation, which waits for it.
	guardTableBackLimit = 15 * time.Second
	// guardStatusHistory is how many ended bans a status holds when the
	// request does not say.
	guardStatusHistory = 200
)

// guardReloadTries and guardReloadPause bound the wait for a daemon just
// started before it answers.
var (
	guardReloadTries = 10
	guardReloadPause = 300 * time.Millisecond
)

// guardState is what the helper keeps: the settings as an administrator
// made them.
type guardState struct {
	Enabled bool                    `json:"enabled"`
	Sources map[string]guard.Source `json:"sources"`
	Allow   []helperapi.GuardAllow  `json:"allow"`
	// Tuning is nil until an administrator set it: the defaults.
	Tuning *guard.Tuning `json:"tuning,omitempty"`
	// EnabledSince is when the guard was last switched on: the daemon
	// drops the bans made before it (guard.Config.EnabledSince).
	EnabledSince int64 `json:"enabled_since,omitempty"`
}

// guardProxiesFile keeps the panel's trusted proxies (guard.proxies) apart
// from the settings: cairn-web sends them whether the guard was ever set
// up or not, which must not make it "configured".
const guardProxiesFile = "proxies.json"

// RegisterGuard adds the intrusion prevention actions. None of them is
// refused under root_access = "never": they give no root access (plan
// P2 3.8).
func RegisterGuard(r *Registry, g *Guard) {
	Register(r, helperapi.ActionGuardStatus, func(ctx context.Context, _ helperapi.Caller, q helperapi.GuardStatusRequest) (helperapi.GuardStatus, error) {
		return g.Status(ctx, q.History), nil
	})
	Register(r, helperapi.ActionGuardSettings, g.setSettings)
	Register(r, helperapi.ActionGuardAllowAdd, g.addAllow)
	Register(r, helperapi.ActionGuardAllowDelete, g.deleteAllow)
	Register(r, helperapi.ActionGuardUnban, g.unban)
	Register(r, helperapi.ActionGuardBan, g.ban)
	Register(r, helperapi.ActionGuardExempt, g.exempt)
	Register(r, helperapi.ActionGuardExemptTunnels, g.exemptTunnels)
	Register(r, helperapi.ActionGuardProxies, g.setProxies)
}

func guardErr(code string, params map[string]any) error {
	return &helperapi.Error{Code: code, Params: params}
}

func (g *Guard) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

func (g *Guard) dir(parts ...string) string {
	return filepath.Join(append([]string{g.StateDir, "guard"}, parts...)...)
}

func (g *Guard) configPath() string { return filepath.Join(g.Root, guard.ConfigPath) }
func (g *Guard) socketPath() string { return filepath.Join(g.Root, guard.SocketPath) }

func (g *Guard) logWarn(msg string, args ...any) {
	if g.Log != nil {
		g.Log.Warn(msg, args...)
	}
}

func (g *Guard) logInfo(msg string, args ...any) {
	if g.Log != nil {
		g.Log.Info(msg, args...)
	}
}

// lock keeps changes apart, within the helper and across processes (the
// rollback timers of the firewall and the panel's port, and the
// installer, run in processes of their own and sync the guard too).
func (g *Guard) lock() (func(), error) {
	g.mu.Lock()
	if err := os.MkdirAll(g.dir(), 0o700); err != nil {
		g.mu.Unlock()
		return nil, err
	}
	fh, err := os.OpenFile(g.dir("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		g.mu.Unlock()
		return nil, err
	}
	if err := syscall.Flock(int(fh.Fd()), syscall.LOCK_EX); err != nil {
		_ = fh.Close()
		g.mu.Unlock()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(fh.Fd()), syscall.LOCK_UN)
		_ = fh.Close()
		g.mu.Unlock()
	}, nil
}

// load reads the settings; configured is false when they were never
// saved (an install upgraded from a version without the guard).
func (g *Guard) load() (st guardState, configured bool, err error) {
	data, err := os.ReadFile(g.dir(guardSettingsFile))
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(bytes.TrimSpace(data)) == 0 {
		return guardState{}, false, nil
	}
	if err != nil {
		return guardState{}, false, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return guardState{}, false, fmt.Errorf("guard settings %s: %w", g.dir(guardSettingsFile), err)
	}
	return st, true, nil
}

func (g *Guard) save(st guardState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileMode(g.dir(guardSettingsFile), data, 0o600)
}

// source is a source's settings, the defaults when none were saved (the
// probe source on settings saved before it existed among them).
func (st guardState) source(name string) guard.Source {
	if s, ok := st.Sources[name]; ok {
		return s
	}
	return guard.DefaultSourceOf(name)
}

// tuning is the tuning, every field set.
func (st guardState) tuning() guard.Tuning {
	if st.Tuning == nil {
		return guard.DefaultTuning()
	}
	return st.Tuning.Filled()
}

func (st guardState) settings() helperapi.GuardSettings {
	probe, tuning := st.source(guard.SourceProbe), st.tuning()
	return helperapi.GuardSettings{Enabled: st.Enabled, SSH: st.source(guard.SourceSSH), Panel: st.source(guard.SourcePanel),
		Probe: &probe, Tuning: &tuning}
}

// loadProxies reads the panel's trusted proxies (none when never sent).
func (g *Guard) loadProxies() ([]string, error) {
	data, err := os.ReadFile(g.dir(guardProxiesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("guard proxies %s: %w", g.dir(guardProxiesFile), err)
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// composed is the daemon's configuration and where its allowed addresses
// come from.
type composed struct {
	cfg   guard.Config
	allow []helperapi.GuardAllowed
}

// compose works out the daemon's configuration: the settings, the
// addresses never banned (the guard's own list and the firewall's trusted
// addresses, whether the firewall is on or not), and the ports a ban
// closes. The SSH ports are the ones the firewall keeps for SSH, worked
// out the same way with the firewall on or off: what sshd's configuration,
// its socket units and the SSH servers running say now, with the ports
// kept for an administrator and, while sshd's configuration cannot be
// read, the ones known before. The panel's are where cairn-web listens,
// and during a move of its port the other port too.
func (g *Guard) compose(ctx context.Context, st guardState) (composed, error) {
	proxies, err := g.loadProxies()
	if err != nil {
		// Without the proxies the guard could ban them, and with them
		// everyone behind them.
		return composed{}, err
	}
	return g.composeWith(ctx, st, proxies)
}

// composeWith is compose with the panel's trusted proxies given, which
// are never banned either.
func (g *Guard) composeWith(ctx context.Context, st guardState, proxies []string) (composed, error) {
	var c composed
	c.cfg = guard.Config{Enabled: st.Enabled, Sources: map[string]guard.Source{}, Tuning: st.tuning(), EnabledSince: st.EnabledSince}
	for _, name := range guard.Sources {
		c.cfg.Sources[name] = st.source(name)
	}
	seen := map[netip.Prefix]bool{}
	add := func(address, from, note string) {
		p, err := guard.ParseAllow(address)
		if err != nil {
			g.logWarn("an address never to be banned is not valid; it is left out", "address", address, "from", from)
			return
		}
		c.allow = append(c.allow, helperapi.GuardAllowed{Address: helperapi.CanonicalSource(p), From: from, Note: note})
		if !seen[p] {
			seen[p] = true
			c.cfg.Allow = append(c.cfg.Allow, p.String())
		}
	}
	for _, a := range st.Allow {
		add(a.Address, helperapi.GuardFromGuard, a.Note)
	}
	// The trusted proxies are never blocked from the panel's ports, and
	// only from them: on SSH they are banned as anyone (guard.Config.Proxies).
	for _, p := range proxies {
		pp, err := guard.ParseAllow(p)
		if err != nil {
			g.logWarn("a trusted proxy is not valid; it is left out", "address", p)
			continue
		}
		c.allow = append(c.allow, helperapi.GuardAllowed{Address: helperapi.CanonicalSource(pp), From: helperapi.GuardFromProxy})
		if !slices.Contains(c.cfg.Proxies, pp.String()) {
			c.cfg.Proxies = append(c.cfg.Proxies, pp.String())
		}
	}
	if g.Firewall != nil {
		fw, err := g.Firewall.load()
		if err != nil {
			// Without the trusted addresses the guard could ban them.
			return composed{}, fmt.Errorf("guard: reading the firewall's state: %w", err)
		}
		for _, a := range fw.Addresses {
			if a.Action == helperapi.FirewallAllow {
				add(a.Address, helperapi.GuardFromFirewall, a.Note)
			}
		}
		c.cfg.SSHPorts = slices.Clone(g.Firewall.sshKept(ctx, fw).ports)
		c.cfg.PanelPorts = slices.Sorted(slices.Values(g.Firewall.panelPorts()))
	}
	slices.Sort(c.cfg.Allow)
	slices.Sort(c.cfg.Proxies)
	if c.cfg.Allow == nil {
		c.cfg.Allow = []string{}
	}
	if c.cfg.SSHPorts == nil {
		c.cfg.SSHPorts = []int{}
	}
	if c.cfg.PanelPorts == nil {
		c.cfg.PanelPorts = []int{}
	}
	if c.allow == nil {
		c.allow = []helperapi.GuardAllowed{}
	}
	return c, nil
}

// check refuses a configuration the daemon would refuse.
func checkGuardConfig(cfg guard.Config) error {
	if err := cfg.Validate(); err != nil {
		if errors.Is(err, guard.ErrAllowFull) {
			return guardErr(helperapi.CodeGuardAllowFull, map[string]any{"max": len(cfg.Allow)})
		}
		return guardErr(helperapi.CodeGuardFailed, map[string]any{"detail": err.Error()})
	}
	return nil
}

func renderGuardConfig(cfg guard.Config) ([]byte, error) {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// writeConfig writes the daemon's configuration when it differs from the
// file, and reports whether it did. The file holds no secret: root's, in a
// directory everyone may read, like the rest of /etc.
func (g *Guard) writeConfig(data []byte) (bool, error) {
	p := g.configPath()
	if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, data) { //nolint:gosec // G304: a fixed path under the test root.
		return false, nil
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: a configuration directory under /etc.
		return false, err
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // G302: as above.
		return false, err
	}
	if err := writeFileMode(p, data, 0o644); err != nil { //nolint:gosec // G306: no secret in it.
		return false, err
	}
	return true, nil
}

// callDaemon asks the daemon.
func (g *Guard) callDaemon(ctx context.Context, req guard.Request) (guard.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, guardCallLimit)
	defer cancel()
	call := g.call
	if call == nil {
		call = guard.Call
	}
	return call(ctx, g.socketPath(), req)
}

// notReached reports whether err says the daemon was not there to ask.
func notReached(err error) bool {
	var ge *guard.Error
	if errors.As(err, &ge) {
		return false
	}
	var oe *net.OpError
	return errors.As(err, &oe) && oe.Op == "dial" || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// daemonErr turns the daemon's refusal, or its absence, into the helper's
// error.
func daemonErr(err error) error {
	if err == nil {
		return nil
	}
	var ge *guard.Error
	if errors.As(err, &ge) {
		switch ge.Code {
		case guard.CodeDisabled:
			return guardErr(helperapi.CodeGuardDisabled, nil)
		case guard.CodeAddress:
			return guardErr(helperapi.CodeGuardAddress, nil)
		case guard.CodeAllowed:
			return guardErr(helperapi.CodeGuardAllowed, nil)
		case guard.CodeDuration:
			return guardErr(helperapi.CodeGuardDuration, nil)
		case guard.CodeNotBanned:
			return guardErr(helperapi.CodeGuardNotBanned, nil)
		}
		return guardErr(helperapi.CodeGuardFailed, map[string]any{"detail": tailString(ge.Detail, 600)})
	}
	if notReached(err) {
		return guardErr(helperapi.CodeGuardNotRunning, nil)
	}
	return guardErr(helperapi.CodeGuardFailed, map[string]any{"detail": tailString(err.Error(), 600)})
}

// reload has the daemon read its configuration again, waiting up to
// tries times for one that was just started. A daemon that is not there
// is no error: it reads the file when it starts.
func (g *Guard) reload(ctx context.Context, tries int) error {
	for i := 0; ; i++ {
		_, err := g.callDaemon(ctx, guard.Request{Op: guard.OpReload})
		if err == nil || !notReached(err) {
			return daemonErr(err)
		}
		if i+1 >= tries {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(guardReloadPause):
		}
	}
}

// apply writes the configuration and makes the unit follow it: enabled
// and running, and told to read it again, while the guard is on; stopped
// and disabled (which removes its table) while it is off.
func (g *Guard) apply(ctx context.Context, c composed) error {
	data, err := renderGuardConfig(c.cfg)
	if err != nil {
		return err
	}
	if _, err := g.writeConfig(data); err != nil {
		return err
	}
	if !systemdRunning() {
		// No unit to switch (a container): a daemon started by hand
		// follows the file.
		return g.reload(ctx, 1)
	}
	var out bytes.Buffer
	if c.cfg.Enabled {
		if err := runCommand(ctx, &out, "systemctl", "enable", "--now", guardUnit); err != nil {
			return guardErr(helperapi.CodeGuardFailed, map[string]any{"detail": tailString(strings.TrimSpace(out.String()+"\n"+err.Error()), 600)})
		}
		// Started just now it read the file already; running before, it
		// reads it now.
		return g.reload(ctx, guardReloadTries)
	}
	if err := runCommand(ctx, &out, "systemctl", "disable", "--now", guardUnit); err != nil {
		return guardErr(helperapi.CodeGuardFailed, map[string]any{"detail": tailString(strings.TrimSpace(out.String()+"\n"+err.Error()), 600)})
	}
	return nil
}

// change makes a change of the settings: the configuration it makes must
// be one the daemon takes, or nothing is stored.
func (g *Guard) change(ctx context.Context, mutate func(*guardState) error) error {
	ctx = context.WithoutCancel(ctx)
	unlock, err := g.lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, _, err := g.load()
	if err != nil {
		return err
	}
	if err := mutate(&st); err != nil {
		return err
	}
	c, err := g.compose(ctx, st)
	if err != nil {
		return err
	}
	if err := checkGuardConfig(c.cfg); err != nil {
		return err
	}
	if err := g.save(st); err != nil {
		return err
	}
	return g.apply(ctx, c)
}

// Sync brings the daemon's configuration after the firewall's trusted
// addresses, the SSH ports and the panel's ports. It writes and reloads
// only while the guard is on and when the configuration differs from the
// file. Callers log a failure: it never fails the change that called it.
func (g *Guard) Sync(ctx context.Context) error {
	unlock, err := g.lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, configured, err := g.load()
	if err != nil || !configured || !st.Enabled {
		return err
	}
	c, err := g.compose(ctx, st)
	if err != nil {
		return err
	}
	if err := checkGuardConfig(c.cfg); err != nil {
		return err
	}
	data, err := renderGuardConfig(c.cfg)
	if err != nil {
		return err
	}
	changed, err := g.writeConfig(data)
	if err != nil || !changed {
		return err
	}
	g.logInfo("intrusion prevention follows a change of the trusted addresses or the SSH or panel ports",
		"ssh_ports", c.cfg.SSHPorts, "panel_ports", c.cfg.PanelPorts, "allow", len(c.cfg.Allow))
	// One try: a daemon that is not running reads the file when it starts.
	return g.reload(ctx, 1)
}

// syncGuard is Sync on the side of a change of the firewall, SSH or the
// panel's port, which it never fails: a failure is logged. It outlives
// ctx's cancellation (the change it follows is made by then).
func (f *Firewall) syncGuard(ctx context.Context) {
	if f == nil || f.Guard == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), guardSyncLimit)
	defer cancel()
	if err := f.Guard.Sync(ctx); err != nil {
		f.Guard.logWarn("intrusion prevention was not brought up to date with the firewall, SSH or the panel's port", "err", err)
	}
}

// guardTableBack asks a running guard daemon to load its table again at
// once, after the firewall's rules were applied or removed. Cairn's own
// backends leave other tables alone, but what they start may not:
// starting firewalld stops nftables.service (the units conflict), whose
// stop flushes the whole ruleset, and a distribution's firewall may do
// the same in ways Cairn does not see. The daemon puts a missing table
// back by itself, but only at its next check; until then nothing is
// banned. Unlike Sync this does not wait for a change of the
// configuration: the daemon loads the table anew (the bans with the time
// they have left) whether it was gone or not. Skipped while the guard is
// off; a failure is logged and never fails the firewall's operation.
func (f *Firewall) guardTableBack(ctx context.Context) {
	if f == nil || f.Guard == nil {
		return
	}
	g := f.Guard
	on, err := g.enabled()
	if err != nil {
		g.logWarn("reading the intrusion prevention settings failed", "err", err)
		return
	}
	if !on {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), guardTableBackLimit)
	defer cancel()
	// A daemon that is not running loads its table when it starts.
	if _, err := g.callDaemon(ctx, guard.Request{Op: guard.OpReload}); err != nil && !notReached(err) {
		g.logWarn("intrusion prevention did not load its table again after a change of the firewall", "err", err)
	}
}

// Status describes intrusion prevention. A daemon that does not answer is
// no error: the status says so.
func (g *Guard) Status(ctx context.Context, history int) helperapi.GuardStatus {
	// Asked for regularly (by the panel's guard module, as the firewall's
	// status is by its module): SSH moved outside the panel is taken up
	// here too, the firewall's module switched off or not.
	if err := g.Sync(ctx); err != nil {
		g.logWarn("intrusion prevention was not brought up to date with the firewall, SSH or the panel's port", "err", err)
	}
	st, configured, err := g.load()
	if err != nil {
		g.logWarn("reading the intrusion prevention settings failed", "err", err)
	}
	out := helperapi.GuardStatus{GuardSettings: st.settings(), Configured: configured, Own: slices.Clone(st.Allow),
		Allow: []helperapi.GuardAllowed{}, SSHPorts: []int{}, PanelPorts: []int{}, Systemd: systemdRunning()}
	if out.Own == nil {
		out.Own = []helperapi.GuardAllow{}
	}
	// Left nil when unreadable: the panel then sends them again.
	if proxies, err := g.loadProxies(); err != nil {
		g.logWarn("reading the panel's trusted proxies failed", "err", err)
	} else {
		out.Proxies = proxies
	}
	if c, err := g.compose(ctx, st); err != nil {
		g.logWarn("working out the intrusion prevention configuration failed", "err", err)
	} else {
		out.Allow, out.SSHPorts, out.PanelPorts = c.allow, c.cfg.SSHPorts, c.cfg.PanelPorts
	}
	if out.Systemd {
		res, _ := queryCommand(ctx, "systemctl", "is-active", guardUnit)
		out.Active = strings.TrimSpace(res) == "active"
	}
	if history <= 0 {
		history = guardStatusHistory
	}
	if resp, err := g.callDaemon(ctx, guard.Request{Op: guard.OpStatus, History: history}); err == nil && resp.Status != nil {
		out.Running, out.Daemon = true, resp.Status
	}
	return out
}

func (g *Guard) setSettings(ctx context.Context, c helperapi.Caller, q helperapi.GuardSettings) (helperapi.Empty, error) {
	if err := q.Validate(); err != nil {
		return helperapi.Empty{}, err
	}
	err := g.change(ctx, func(st *guardState) error {
		if q.Enabled && !st.Enabled {
			// Switched on: whatever was banned before it was switched
			// off is not to come back with it.
			st.EnabledSince = g.clock().Unix()
		}
		st.Enabled = q.Enabled
		// What the request leaves out (a client from before the probe
		// source and the tuning) stays as it was.
		probe := st.source(guard.SourceProbe)
		if q.Probe != nil {
			probe = *q.Probe
		}
		st.Sources = map[string]guard.Source{guard.SourceSSH: q.SSH, guard.SourcePanel: q.Panel, guard.SourceProbe: probe}
		if q.Tuning != nil {
			t := *q.Tuning
			st.Tuning = &t
		}
		return nil
	})
	if err == nil {
		g.logInfo("intrusion prevention settings changed", "enabled", q.Enabled, "user", c.Username, "source", c.Source)
	}
	return helperapi.Empty{}, err
}

// setProxies keeps the panel's trusted proxies, which the guard never
// bans, and brings the daemon's configuration after them while the guard
// is on. A list that would leave the daemon more addresses never banned
// than it takes is refused and nothing changes.
func (g *Guard) setProxies(ctx context.Context, _ helperapi.Caller, q helperapi.GuardProxiesRequest) (helperapi.Empty, error) {
	if err := q.Validate(); err != nil {
		return helperapi.Empty{}, err
	}
	proxies := q.Canonical()
	changed, err := func() (bool, error) {
		unlock, err := g.lock()
		if err != nil {
			return false, err
		}
		defer unlock()
		old, err := g.loadProxies()
		if err == nil && slices.Equal(old, proxies) {
			return false, nil
		}
		st, _, err := g.load()
		if err != nil {
			return false, err
		}
		c, err := g.composeWith(ctx, st, proxies)
		if err != nil {
			return false, err
		}
		if err := checkGuardConfig(c.cfg); err != nil {
			return false, err
		}
		data, err := json.Marshal(proxies)
		if err != nil {
			return false, err
		}
		return true, writeFileMode(g.dir(guardProxiesFile), data, 0o600)
	}()
	if err != nil || !changed {
		return helperapi.Empty{}, err
	}
	g.logInfo("the panel's trusted proxies, never banned, changed", "count", len(proxies))
	return helperapi.Empty{}, g.Sync(ctx)
}

func guardOrigin(c helperapi.Caller) string {
	if c.Source == "cli" {
		return helperapi.GuardOriginCLI
	}
	return helperapi.GuardOriginPanel
}

func (g *Guard) addAllow(ctx context.Context, c helperapi.Caller, q helperapi.GuardAllowRequest) (helperapi.GuardAllow, error) {
	if err := q.Validate(); err != nil {
		return helperapi.GuardAllow{}, err
	}
	p, _ := guard.ParseAllow(q.Address)
	entry := helperapi.GuardAllow{Address: helperapi.CanonicalSource(p), Note: q.Note, Origin: guardOrigin(c), Added: g.clock().Unix()}
	err := g.change(ctx, func(st *guardState) error { return addGuardAllow(st, entry) })
	if err != nil {
		return helperapi.GuardAllow{}, err
	}
	g.logInfo("address added to those intrusion prevention never bans", "address", entry.Address, "user", c.Username, "source", c.Source)
	return entry, nil
}

// addGuardAllow adds an entry to the guard's own list.
func addGuardAllow(st *guardState, entry helperapi.GuardAllow) error {
	p, err := guard.ParseAllow(entry.Address)
	if err != nil {
		return guardErr("validation.invalid", map[string]any{"field": "address", "rule": "cidr"})
	}
	for _, a := range st.Allow {
		if q, err := guard.ParseAllow(a.Address); err == nil && q == p {
			return guardErr(helperapi.CodeGuardAllowExists, map[string]any{"address": entry.Address})
		}
	}
	if len(st.Allow) >= helperapi.GuardMaxAllow {
		return guardErr(helperapi.CodeGuardAllowFull, map[string]any{"max": helperapi.GuardMaxAllow})
	}
	st.Allow = append(st.Allow, entry)
	return nil
}

func (g *Guard) deleteAllow(ctx context.Context, c helperapi.Caller, q helperapi.GuardAllowDeleteRequest) (helperapi.Empty, error) {
	if err := q.Validate(); err != nil {
		return helperapi.Empty{}, err
	}
	p, _ := guard.ParseAllow(q.Address)
	err := g.change(ctx, func(st *guardState) error {
		n := len(st.Allow)
		st.Allow = slices.DeleteFunc(st.Allow, func(a helperapi.GuardAllow) bool {
			ap, err := guard.ParseAllow(a.Address)
			return err == nil && ap == p
		})
		if len(st.Allow) == n {
			return guardErr(helperapi.CodeGuardAllowNotFound, map[string]any{"address": q.Address})
		}
		return nil
	})
	if err == nil {
		g.logInfo("address removed from those intrusion prevention never bans", "address", q.Address, "user", c.Username, "source", c.Source)
	}
	return helperapi.Empty{}, err
}

// enabled reports whether the guard is switched on.
func (g *Guard) enabled() (bool, error) {
	st, configured, err := g.load()
	return configured && st.Enabled, err
}

func (g *Guard) unban(ctx context.Context, c helperapi.Caller, q helperapi.GuardUnbanRequest) (helperapi.GuardBans, error) {
	if err := q.Validate(); err != nil {
		return helperapi.GuardBans{}, err
	}
	if on, err := g.enabled(); err != nil {
		return helperapi.GuardBans{}, err
	} else if !on {
		return helperapi.GuardBans{}, guardErr(helperapi.CodeGuardDisabled, nil)
	}
	req := guard.Request{Op: guard.OpUnban, Set: q.Set}
	if !q.All {
		key, _ := helperapi.GuardBanKey(q.Address)
		req.Address = key.String()
	}
	resp, err := g.callDaemon(ctx, req)
	if err != nil {
		return helperapi.GuardBans{}, daemonErr(err)
	}
	g.logInfo("bans lifted", "address", req.Address, "set", q.Set, "all", q.All, "count", len(resp.Bans), "user", c.Username, "source", c.Source)
	return helperapi.GuardBans{Bans: orEmpty(resp.Bans)}, nil
}

func orEmpty(b []guard.Ban) []guard.Ban {
	if b == nil {
		return []guard.Ban{}
	}
	return b
}

// sameHost reports whether address is (in) the caller's own address, the
// way the guard bans it: an IPv4 address, an IPv6 /64.
func sameHost(remote string, address netip.Addr) bool {
	if remote == "" {
		return false
	}
	r, err := netip.ParseAddr(remote)
	if err != nil {
		return false
	}
	return guard.KeyOf(r) == guard.KeyOf(address)
}

func (g *Guard) ban(ctx context.Context, c helperapi.Caller, q helperapi.GuardBanRequest) (helperapi.GuardBans, error) {
	if err := q.Validate(); err != nil {
		return helperapi.GuardBans{}, err
	}
	a, err := netip.ParseAddr(q.Address)
	if err != nil {
		return helperapi.GuardBans{}, guardErr("validation.invalid", map[string]any{"field": "address", "rule": "ip"})
	}
	a = a.Unmap()
	// Neither the client nor the proxy it came through (helperapi.Caller).
	for _, own := range []string{c.Remote, c.Peer} {
		if sameHost(own, a) {
			return helperapi.GuardBans{}, guardErr(helperapi.CodeGuardSelfBan, map[string]any{"address": own})
		}
	}
	// Nor, while the panel is reached through SSH tunnels, where they come
	// from (the caller is 127.0.0.1 then).
	if err := g.checkTunnelBan(a); err != nil {
		return helperapi.GuardBans{}, err
	}
	if on, err := g.enabled(); err != nil {
		return helperapi.GuardBans{}, err
	} else if !on {
		return helperapi.GuardBans{}, guardErr(helperapi.CodeGuardDisabled, nil)
	}
	resp, err := g.callDaemon(ctx, guard.Request{Op: guard.OpBan, Address: a.String(), Seconds: q.Seconds})
	if err != nil {
		return helperapi.GuardBans{}, daemonErr(err)
	}
	g.logInfo("address banned by hand", "address", a.String(), "seconds", q.Seconds, "user", c.Username, "source", c.Source)
	return helperapi.GuardBans{Bans: orEmpty(resp.Bans)}, nil
}

// exempt keeps an address able to reach the panel for a while (the
// daemon lets it through to the panel's ports only, and does not count
// its failed panel sign-ins). With the guard off there is nothing to keep
// it out of.
func (g *Guard) exempt(ctx context.Context, _ helperapi.Caller, q helperapi.GuardExemptRequest) (helperapi.Empty, error) {
	if err := q.Validate(); err != nil {
		return helperapi.Empty{}, err
	}
	if on, err := g.enabled(); err != nil || !on {
		return helperapi.Empty{}, err
	}
	_, err := g.callDaemon(ctx, guard.Request{Op: guard.OpExempt, Address: q.Address, Seconds: q.Seconds})
	return helperapi.Empty{}, daemonErr(err)
}

// Setup switches the guard on with its defaults (guard.Default) on a new
// install: "cairn-helper guard setup" from install.sh. allow is the
// address of the SSH client the installer runs from ("" when it is not
// known), which goes on the guard's own list unless it is this host's
// loopback or no address; added says what went on it. Settings saved
// before are left as they are: done is false then and nothing changes.
func (g *Guard) Setup(ctx context.Context, allow string) (done bool, added string, err error) {
	ctx = context.WithoutCancel(ctx)
	unlock, err := g.lock()
	if err != nil {
		return false, "", err
	}
	defer unlock()
	if _, configured, err := g.load(); err != nil || configured {
		return false, "", err
	}
	def := guard.Default()
	st := guardState{Enabled: def.Enabled, Sources: def.Sources, EnabledSince: g.clock().Unix()}
	if allow != "" {
		if a, err := netip.ParseAddr(allow); err == nil && a.Zone() == "" && !a.Unmap().IsLoopback() && !a.Unmap().IsUnspecified() {
			a = a.Unmap()
			if err := addGuardAllow(&st, helperapi.GuardAllow{Address: a.String(), Origin: helperapi.GuardOriginInstall, Added: g.clock().Unix()}); err != nil {
				return false, "", err
			}
			added = a.String()
		} else {
			g.logWarn("the installer's SSH client address is not one to keep from bans; it is left out", "address", allow)
		}
	}
	c, err := g.compose(ctx, st)
	if err != nil {
		return false, "", err
	}
	if err := checkGuardConfig(c.cfg); err != nil {
		return false, "", err
	}
	if err := g.save(st); err != nil {
		return false, "", err
	}
	return true, added, g.apply(ctx, c)
}
