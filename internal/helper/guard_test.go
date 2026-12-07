// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// guardTest is a Guard on a temporary root, with the firewall it reads and
// the systemctl commands it ran.
type guardTest struct {
	*Guard
	fw *Firewall

	mu       sync.Mutex
	commands []string
	reloads  int
}

func (gt *guardTest) ran() []string {
	gt.mu.Lock()
	defer gt.mu.Unlock()
	return slices.Clone(gt.commands)
}

func (gt *guardTest) reloadCount() int {
	gt.mu.Lock()
	defer gt.mu.Unlock()
	return gt.reloads
}

func newTestGuard(t *testing.T) *guardTest {
	t.Helper()
	oldDetect, oldSystemd, oldRun, oldQuery := sshDetect, systemdRunning, runCommand, queryCommand
	oldTries, oldPause := guardReloadTries, guardReloadPause
	t.Cleanup(func() {
		sshDetect, systemdRunning, runCommand, queryCommand = oldDetect, oldSystemd, oldRun, oldQuery
		guardReloadTries, guardReloadPause = oldTries, oldPause
	})
	guardReloadTries, guardReloadPause = 3, time.Millisecond
	sshDetect = func(context.Context, string) sshEndpoints { return sshEndpoints{Ports: []int{22}, Installed: true} }
	systemdRunning = func() bool { return true }
	root := t.TempDir()
	state := filepath.Join(root, "var/lib/cairn-helper")
	gt := &guardTest{}
	runCommand = func(_ context.Context, _ io.Writer, name string, args ...string) error {
		gt.mu.Lock()
		defer gt.mu.Unlock()
		gt.commands = append(gt.commands, name+" "+strings.Join(args, " "))
		return nil
	}
	queryCommand = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "systemctl" && slices.Equal(args, []string{"is-active", guardUnit}) {
			return "inactive\n", errors.New("exit status 3")
		}
		return "", errors.New("not in a test")
	}
	gt.fw = &Firewall{StateDir: state, Root: root, Default: "ufw", PanelPort: 8443,
		backends: map[string]fwBackend{helperapi.FirewallUFW: &fakeBackend{}, helperapi.FirewallFirewalld: &fakeBackend{},
			helperapi.FirewallNftables: &fakeBackend{}}}
	gt.Guard = &Guard{StateDir: state, Firewall: gt.fw, Root: root,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: func() time.Time { return time.Unix(1_800_000_000, 0) }}
	gt.fw.Guard = gt.Guard
	// No daemon unless a test starts one: reloads are counted and find
	// nobody.
	gt.call = func(ctx context.Context, socket string, req guard.Request) (guard.Response, error) {
		if req.Op == guard.OpReload {
			gt.mu.Lock()
			gt.reloads++
			gt.mu.Unlock()
		}
		return guard.Call(ctx, socket, req)
	}
	return gt
}

func (gt *guardTest) config(t *testing.T) guard.Config {
	t.Helper()
	data, err := os.ReadFile(gt.configPath())
	if err != nil {
		t.Fatal(err)
	}
	var cfg guard.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func (gt *guardTest) firewallAddresses(t *testing.T, addrs ...helperapi.FirewallAddress) {
	t.Helper()
	cfg, err := gt.fw.load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Addresses = addrs
	if err := gt.fw.save(cfg); err != nil {
		t.Fatal(err)
	}
}

var guardAdmin = helperapi.Caller{Source: "web", Username: "admin", Remote: "203.0.113.5"}

func guardOn() helperapi.GuardSettings {
	return helperapi.GuardSettings{Enabled: true, SSH: guard.DefaultSource(), Panel: guard.DefaultSource()}
}

func TestGuardComposesFromTheFirewall(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	// The firewall is off: its trusted addresses count all the same.
	gt.firewallAddresses(t,
		helperapi.FirewallAddress{ID: "a000000000000001", Address: "198.51.100.7", Action: helperapi.FirewallAllow, Note: "office"},
		helperapi.FirewallAddress{ID: "a000000000000002", Address: "2001:db8::/48", Action: helperapi.FirewallAllow},
		helperapi.FirewallAddress{ID: "a000000000000003", Address: "192.0.2.1", Action: helperapi.FirewallDeny})
	cfg, _ := gt.fw.load()
	cfg.SSHKeep = []int{2222}
	if err := gt.fw.save(cfg); err != nil {
		t.Fatal(err)
	}
	gt.fw.PanelPorts = func() []int { return []int{9443, 8443} }
	st := guardState{Enabled: true, Allow: []helperapi.GuardAllow{
		{Address: "203.0.113.0/24", Origin: helperapi.GuardOriginPanel},
		{Address: "198.51.100.7", Origin: helperapi.GuardOriginInstall},
	}}
	c, err := gt.compose(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"198.51.100.7/32", "2001:db8::/48", "203.0.113.0/24"}; !slices.Equal(c.cfg.Allow, want) {
		t.Errorf("allow %v, want %v", c.cfg.Allow, want)
	}
	if !slices.Equal(c.cfg.SSHPorts, []int{22, 2222}) || !slices.Equal(c.cfg.PanelPorts, []int{8443, 9443}) {
		t.Errorf("ports: ssh %v, panel %v", c.cfg.SSHPorts, c.cfg.PanelPorts)
	}
	var from []string
	for _, a := range c.allow {
		from = append(from, a.From+" "+a.Address)
	}
	want := []string{"guard 203.0.113.0/24", "guard 198.51.100.7", "firewall 198.51.100.7", "firewall 2001:db8::/48"}
	if !slices.Equal(from, want) {
		t.Errorf("allow with origins %v, want %v", from, want)
	}
	if s := c.cfg.Sources[guard.SourceSSH]; s != guard.DefaultSource() || len(c.cfg.Sources) != 3 || c.cfg.Sources[guard.SourceProbe] != guard.DefaultProbeSource() || !c.cfg.Tuning.Equal(guard.DefaultTuning()) {
		t.Errorf("sources %v", c.cfg.Sources)
	}
	if err := c.cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestGuardComposeNeedsTheFirewallState(t *testing.T) {
	gt := newTestGuard(t)
	if err := os.MkdirAll(gt.fw.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gt.fw.stateDir("state.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Without the trusted addresses it could ban them: nothing is written.
	if _, err := gt.setSettings(context.Background(), guardAdmin, guardOn()); err == nil {
		t.Fatal("settings applied without the firewall's trusted addresses")
	}
	if _, err := os.Stat(gt.configPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration written: %v", err)
	}
	if _, configured, _ := gt.load(); configured {
		t.Fatal("settings stored")
	}
}

func TestGuardSettingsSwitchTheUnit(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	on := guardOn()
	on.Panel.Scope = guard.ScopeAll
	if _, err := gt.setSettings(ctx, guardAdmin, on); err != nil {
		t.Fatal(err)
	}
	if got := gt.ran(); !slices.Equal(got, []string{"systemctl enable --now " + guardUnit}) {
		t.Fatalf("commands %v", got)
	}
	if gt.reloadCount() != guardReloadTries {
		t.Errorf("reload tried %d times, want %d (no daemon)", gt.reloadCount(), guardReloadTries)
	}
	cfg := gt.config(t)
	if !cfg.Enabled || cfg.Sources[guard.SourcePanel].Scope != guard.ScopeAll || !slices.Equal(cfg.SSHPorts, []int{22}) ||
		!slices.Equal(cfg.PanelPorts, []int{8443}) {
		t.Errorf("configuration %+v", cfg)
	}
	fi, err := os.Stat(gt.configPath())
	if err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(filepath.Dir(gt.configPath()))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 || di.Mode().Perm() != 0o755 {
		t.Errorf("modes: file %v, directory %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	si, err := os.Stat(gt.dir(guardSettingsFile))
	if err != nil || si.Mode().Perm() != 0o600 {
		t.Errorf("settings file: %v %v", si, err)
	}

	off := on
	off.Enabled = false
	if _, err := gt.setSettings(ctx, guardAdmin, off); err != nil {
		t.Fatal(err)
	}
	if got := gt.ran(); len(got) != 2 || got[1] != "systemctl disable --now "+guardUnit {
		t.Fatalf("commands %v", got)
	}
	if gt.config(t).Enabled {
		t.Error("configuration still on")
	}
	st := gt.Status(ctx, 0)
	if !st.Configured || st.Enabled || st.Panel.Scope != guard.ScopeAll || st.Running || st.Active || !st.Systemd {
		t.Errorf("status %+v", st)
	}

	// Switched on again: the configuration says since when, so that the
	// daemon, stopped meanwhile and never told of the switch, drops what
	// was banned before. Saving settings while on does not move the time.
	first := cfg.EnabledSince
	if first == 0 {
		t.Fatal("no time recorded when the guard was first switched on")
	}
	later := time.Unix(first, 0).Add(time.Hour)
	gt.now = func() time.Time { return later }
	if _, err := gt.setSettings(ctx, guardAdmin, on); err != nil {
		t.Fatal(err)
	}
	if got := gt.config(t).EnabledSince; got != later.Unix() {
		t.Errorf("enabled_since after switching on again = %d, want %d", got, later.Unix())
	}
	gt.now = func() time.Time { return later.Add(time.Hour) }
	on.SSH.MaxFailures = 7
	if _, err := gt.setSettings(ctx, guardAdmin, on); err != nil {
		t.Fatal(err)
	}
	if got := gt.config(t).EnabledSince; got != later.Unix() {
		t.Errorf("enabled_since moved by a change of settings: %d, want %d", got, later.Unix())
	}
}

func TestGuardSettingsValidated(t *testing.T) {
	gt := newTestGuard(t)
	for _, mutate := range []func(*helperapi.GuardSettings){
		func(s *helperapi.GuardSettings) { s.SSH.MaxFailures = guard.MinFailures - 1 },
		func(s *helperapi.GuardSettings) { s.Panel.MaxFailures = guard.MaxFailures + 1 },
		func(s *helperapi.GuardSettings) { s.SSH.WindowSeconds = 59 },
		func(s *helperapi.GuardSettings) { s.SSH.BanSeconds = int(guard.Permanent/time.Second) + 1 },
		func(s *helperapi.GuardSettings) { s.Panel.Scope = "everything" },
	} {
		s := guardOn()
		mutate(&s)
		_, err := gt.setSettings(context.Background(), guardAdmin, s)
		if he, ok := helperapi.AsError(err); !ok || he.Code != "validation.invalid" {
			t.Errorf("%+v: %v", s, err)
		}
	}
	if len(gt.ran()) != 0 {
		t.Errorf("commands run: %v", gt.ran())
	}
	s := guardOn()
	s.SSH.BanSeconds = int(guard.Permanent / time.Second)
	if err := s.Validate(); err != nil {
		t.Errorf("permanent refused: %v", err)
	}
}

func TestGuardSyncFollowsTheFirewall(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	// Off: the firewall's changes write nothing.
	gt.firewallAddresses(t, helperapi.FirewallAddress{ID: "a000000000000001", Address: "198.51.100.7", Action: helperapi.FirewallAllow})
	if _, err := os.Stat(gt.configPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration written while never set up: %v", err)
	}
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	reloads := gt.reloadCount()
	before, _ := os.ReadFile(gt.configPath())
	if err := gt.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if gt.reloadCount() != reloads {
		t.Error("reloaded although nothing changed")
	}
	if after, _ := os.ReadFile(gt.configPath()); string(after) != string(before) {
		t.Error("configuration rewritten although nothing changed")
	}

	// A trusted address added in the firewall (saved, firewall off).
	_, err := gt.fw.setAddress(ctx, guardAdmin, helperapi.FirewallAddress{Address: "192.0.2.0/24", Action: helperapi.FirewallAllow})
	if err != nil {
		t.Fatal(err)
	}
	if cfg := gt.config(t); !slices.Equal(cfg.Allow, []string{"192.0.2.0/24", "198.51.100.7/32"}) {
		t.Errorf("allow %v", cfg.Allow)
	}
	if gt.reloadCount() != reloads+1 {
		t.Errorf("reloads %d, want %d", gt.reloadCount(), reloads+1)
	}

	// SSH moved (outside the panel, or the first step of a port change)
	// and the panel moving: the next sync takes the ports.
	sshDetect = func(context.Context, string) sshEndpoints {
		return sshEndpoints{Ports: []int{22, 2200}, Installed: true}
	}
	gt.fw.PanelPorts = func() []int { return []int{8443, 9443} }
	gt.fw.syncGuard(ctx)
	if cfg := gt.config(t); !slices.Equal(cfg.SSHPorts, []int{22, 2200}) || !slices.Equal(cfg.PanelPorts, []int{8443, 9443}) {
		t.Errorf("ports: ssh %v, panel %v", cfg.SSHPorts, cfg.PanelPorts)
	}
	// The firewall's status (asked for every minute) syncs on the side.
	sshDetect = func(context.Context, string) sshEndpoints { return sshEndpoints{Ports: []int{2200}, Installed: true} }
	gt.fw.Status(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Equal(gt.config(t).SSHPorts, []int{2200}) {
		if time.Now().After(deadline) {
			t.Fatalf("status did not sync: %v", gt.config(t).SSHPorts)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Taking the lock waits for the sync the status started.
	unlock, err := gt.lock()
	if err != nil {
		t.Fatal(err)
	}
	unlock()

	// Switched off, nothing follows any more.
	off := guardOn()
	off.Enabled = false
	if _, err := gt.setSettings(ctx, guardAdmin, off); err != nil {
		t.Fatal(err)
	}
	before, _ = os.ReadFile(gt.configPath())
	sshDetect = func(context.Context, string) sshEndpoints { return sshEndpoints{Ports: []int{2201}, Installed: true} }
	if err := gt.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(gt.configPath()); string(after) != string(before) {
		t.Error("configuration rewritten while the guard is off")
	}
}

func TestGuardSyncFailureNeverFailsTheFirewall(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	// The configuration cannot be written: the firewall's change goes
	// through all the same.
	if err := os.Remove(gt.configPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(gt.configPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := gt.fw.setAddress(ctx, guardAdmin, helperapi.FirewallAddress{Address: "192.0.2.0/24", Action: helperapi.FirewallAllow}); err != nil {
		t.Fatalf("firewall change failed with the guard's: %v", err)
	}
	if cfg, _ := gt.fw.load(); len(cfg.Addresses) != 1 {
		t.Fatalf("addresses %v", cfg.Addresses)
	}
}

func TestGuardAllowList(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	e, err := gt.addAllow(ctx, guardAdmin, helperapi.GuardAllowRequest{Address: "198.51.100.7/32", Note: "office VPN"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Address != "198.51.100.7" || e.Origin != helperapi.GuardOriginPanel || e.Added != 1_800_000_000 {
		t.Errorf("entry %+v", e)
	}
	if !slices.Contains(gt.config(t).Allow, "198.51.100.7/32") {
		t.Errorf("not in the configuration: %v", gt.config(t).Allow)
	}
	_, err = gt.addAllow(ctx, guardAdmin, helperapi.GuardAllowRequest{Address: "198.51.100.7"})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardAllowExists {
		t.Errorf("duplicate: %v", err)
	}
	cli := helperapi.Caller{Source: "cli", PeerRoot: true}
	if e, err := gt.addAllow(ctx, cli, helperapi.GuardAllowRequest{Address: "2001:db8:1::/48"}); err != nil || e.Origin != helperapi.GuardOriginCLI {
		t.Errorf("from the command line: %+v %v", e, err)
	}
	for _, note := range []string{strings.Repeat("x", helperapi.GuardNoteMax+1), "a\nb", "tab\there", "quote\"", "bell\a"} {
		_, err := gt.addAllow(ctx, guardAdmin, helperapi.GuardAllowRequest{Address: "192.0.2.1", Note: note})
		if he, ok := helperapi.AsError(err); !ok || he.Code != "validation.invalid" {
			t.Errorf("note %q: %v", note, err)
		}
	}
	if _, err := gt.addAllow(ctx, guardAdmin, helperapi.GuardAllowRequest{Address: "192.0.2.1", Note: "\u529e\u516c\u5ba4 VPN"}); err != nil {
		t.Errorf("a note in Chinese: %v", err)
	}
	if _, err := gt.deleteAllow(ctx, guardAdmin, helperapi.GuardAllowDeleteRequest{Address: "198.51.100.7/32"}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(gt.config(t).Allow, "198.51.100.7/32") {
		t.Error("still in the configuration")
	}
	_, err = gt.deleteAllow(ctx, guardAdmin, helperapi.GuardAllowDeleteRequest{Address: "198.51.100.7"})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardAllowNotFound {
		t.Errorf("deleted twice: %v", err)
	}
	st, _, _ := gt.load()
	for i := len(st.Allow); i < helperapi.GuardMaxAllow; i++ {
		st.Allow = append(st.Allow, helperapi.GuardAllow{Address: netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}).String()})
	}
	if err := gt.save(st); err != nil {
		t.Fatal(err)
	}
	_, err = gt.addAllow(ctx, guardAdmin, helperapi.GuardAllowRequest{Address: "10.1.0.0/16"})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardAllowFull {
		t.Errorf("list full: %v", err)
	}
	// With the firewall's trusted addresses, more than the daemon takes.
	st.Allow = st.Allow[:10]
	if err := gt.save(st); err != nil {
		t.Fatal(err)
	}
	cfg, _ := gt.fw.load()
	for i := 0; i < 1020; i++ {
		cfg.Addresses = append(cfg.Addresses, helperapi.FirewallAddress{Address: netip.AddrFrom4([4]byte{172, 16, byte(i >> 8), byte(i)}).String(),
			Action: helperapi.FirewallAllow})
	}
	gt.fw.Guard = nil
	if err := gt.fw.save(cfg); err != nil {
		t.Fatal(err)
	}
	_, err = gt.addAllow(ctx, guardAdmin, helperapi.GuardAllowRequest{Address: "10.2.0.0/16"})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardAllowFull {
		t.Errorf("too many with the firewall's: %v", err)
	}
	if st, _, _ := gt.load(); len(st.Allow) != 10 {
		t.Errorf("stored although refused: %d entries", len(st.Allow))
	}
}

func TestGuardDaemonErrors(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "unix", Err: os.ErrNotExist}
	for err, code := range map[error]string{
		&guard.Error{Code: guard.CodeDisabled}:              helperapi.CodeGuardDisabled,
		&guard.Error{Code: guard.CodeAddress}:               helperapi.CodeGuardAddress,
		&guard.Error{Code: guard.CodeAllowed}:               helperapi.CodeGuardAllowed,
		&guard.Error{Code: guard.CodeDuration}:              helperapi.CodeGuardDuration,
		&guard.Error{Code: guard.CodeNotBanned}:             helperapi.CodeGuardNotBanned,
		&guard.Error{Code: guard.CodeInternal, Detail: "x"}: helperapi.CodeGuardFailed,
		&guard.Error{Code: guard.CodeBadRequest}:            helperapi.CodeGuardFailed,
		dial:                                                helperapi.CodeGuardNotRunning,
		errors.New("read: i/o timeout"):                     helperapi.CodeGuardFailed,
	} {
		he, ok := helperapi.AsError(daemonErr(err))
		if !ok || he.Code != code {
			t.Errorf("%v: %v, want %s", err, he, code)
		}
	}
	if daemonErr(nil) != nil {
		t.Error("nil is an error")
	}
}

func TestGuardWithoutDaemon(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	st := gt.Status(ctx, 0)
	if st.Configured || st.Enabled || st.Running || st.Daemon != nil || st.SSH != guard.DefaultSource() || st.Panel != guard.DefaultSource() {
		t.Errorf("status before any setting: %+v", st)
	}
	if !slices.Equal(st.SSHPorts, []int{22}) || !slices.Equal(st.PanelPorts, []int{8443}) || st.Own == nil || st.Allow == nil {
		t.Errorf("status %+v", st)
	}
	// Off: nothing to ban or lift; an exemption is nothing to do.
	_, err := gt.ban(ctx, guardAdmin, helperapi.GuardBanRequest{Address: "192.0.2.9", Seconds: 3600})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardDisabled {
		t.Errorf("ban while off: %v", err)
	}
	if _, err := gt.exempt(ctx, guardAdmin, helperapi.GuardExemptRequest{Address: "192.0.2.9", Seconds: 600}); err != nil {
		t.Errorf("exempt while off: %v", err)
	}
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	// On, but the daemon is not up.
	_, err = gt.unban(ctx, guardAdmin, helperapi.GuardUnbanRequest{All: true})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardNotRunning {
		t.Errorf("unban without the daemon: %v", err)
	}
	if st := gt.Status(ctx, 0); st.Running || !st.Enabled || !st.Configured {
		t.Errorf("status %+v", st)
	}
}

func TestGuardBanRefusesTheCaller(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	called := 0
	gt.call = func(context.Context, string, guard.Request) (guard.Response, error) {
		called++
		return guard.Response{}, nil
	}
	for _, c := range []struct{ remote, address string }{
		{"203.0.113.5", "203.0.113.5"},
		{"203.0.113.5", "::ffff:203.0.113.5"},
		{"2001:db8:1:2::10", "2001:db8:1:2::99"}, // the same /64
	} {
		_, err := gt.ban(ctx, helperapi.Caller{Source: "web", Remote: c.remote}, helperapi.GuardBanRequest{Address: c.address, Seconds: 3600})
		if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardSelfBan {
			t.Errorf("%s from %s: %v", c.address, c.remote, err)
		}
	}
	if called != 0 {
		t.Errorf("the daemon was asked %d times", called)
	}
	if _, err := gt.ban(ctx, helperapi.Caller{Source: "web", Remote: "2001:db8:1:3::10"}, helperapi.GuardBanRequest{Address: "2001:db8:1:2::99", Seconds: 3600}); err != nil {
		t.Errorf("another /64: %v", err)
	}
	if _, err := gt.ban(ctx, helperapi.Caller{Source: "cli", PeerRoot: true}, helperapi.GuardBanRequest{Address: "203.0.113.5", Seconds: 3600}); err != nil {
		t.Errorf("from the command line: %v", err)
	}
	if called != 2 {
		t.Errorf("the daemon was asked %d times, want 2", called)
	}
}

// guardFakeTable is the daemon's table, in memory.
type guardFakeTable struct {
	mu      sync.Mutex
	present bool
}

func (f *guardFakeTable) Load(context.Context, guard.TableSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.present = true
	return nil
}
func (f *guardFakeTable) Put(context.Context, string, netip.Prefix, time.Duration) error { return nil }
func (f *guardFakeTable) Remove(context.Context, string, netip.Prefix) error             { return nil }
func (f *guardFakeTable) Present(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.present
}
func (f *guardFakeTable) Delete(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.present = false
	return nil
}

// startGuardDaemon serves the daemon's control socket under the test's
// root, with an engine on a table in memory that reads the configuration
// the helper writes.
func startGuardDaemon(t *testing.T, gt *guardTest) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("the daemon answers root only")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := guard.NewEngine(&guardFakeTable{}, guard.Rules{SSHUIDs: []string{"0"}}, "", log)
	reload := func(ctx context.Context) error {
		cfg, err := guard.LoadConfig(gt.configPath())
		if err != nil {
			return err
		}
		return eng.SetConfig(ctx, cfg)
	}
	srv := &guard.Server{Engine: eng, Reload: reload, Log: log}
	if err := os.MkdirAll(filepath.Dir(gt.socketPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(gt.socketPath()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Serve(ctx)
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
	})
}

func TestGuardWithDaemon(t *testing.T) {
	gt := newTestGuard(t)
	// The daemon here keeps real time: the helper records since when the
	// guard is on by the same clock.
	gt.now = time.Now
	startGuardDaemon(t, gt)
	ctx := context.Background()
	gt.firewallAddresses(t, helperapi.FirewallAddress{ID: "a000000000000001", Address: "198.51.100.7", Action: helperapi.FirewallAllow})
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	// Running already, the daemon reads the new configuration at once.
	if gt.reloadCount() != 1 {
		t.Errorf("reloads %d, want 1", gt.reloadCount())
	}
	st := gt.Status(ctx, 0)
	if !st.Running || st.Daemon == nil || !st.Daemon.Enabled || !st.Daemon.Table || len(st.Daemon.Bans) != 0 {
		t.Fatalf("status %+v daemon %+v", st, st.Daemon)
	}

	res, err := gt.ban(ctx, guardAdmin, helperapi.GuardBanRequest{Address: "192.0.2.9", Seconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bans) != 1 || res.Bans[0].Key != "192.0.2.9/32" || res.Bans[0].Set != guard.SetAll || res.Bans[0].Source != guard.SourceManual {
		t.Errorf("ban %+v", res.Bans)
	}
	// A trusted address of the firewall is never banned.
	_, err = gt.ban(ctx, guardAdmin, helperapi.GuardBanRequest{Address: "198.51.100.7", Seconds: 3600})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardAllowed {
		t.Errorf("trusted address: %v", err)
	}
	if st := gt.Status(ctx, 0); st.Daemon == nil || len(st.Daemon.Bans) != 1 || st.Daemon.Seq != 1 {
		t.Errorf("status after the ban %+v", st.Daemon)
	}
	if _, err := gt.exempt(ctx, guardAdmin, helperapi.GuardExemptRequest{Address: "203.0.113.5", Seconds: 1800}); err != nil {
		t.Fatal(err)
	}
	if st := gt.Status(ctx, 0); st.Daemon == nil || !slices.Equal(st.Daemon.Exempt, []string{"203.0.113.5/32"}) {
		t.Errorf("exempt %+v", st.Daemon)
	}

	// Put on the guard's own list, the banned address is set free.
	if _, err := gt.addAllow(ctx, guardAdmin, helperapi.GuardAllowRequest{Address: "192.0.2.0/24"}); err != nil {
		t.Fatal(err)
	}
	st = gt.Status(ctx, 5)
	if st.Daemon == nil || len(st.Daemon.Bans) != 0 || len(st.Daemon.History) != 1 || st.Daemon.History[0].EndReason != guard.EndAllowed {
		t.Errorf("after allowing: %+v", st.Daemon)
	}
	if _, err := gt.deleteAllow(ctx, guardAdmin, helperapi.GuardAllowDeleteRequest{Address: "192.0.2.0/24"}); err != nil {
		t.Fatal(err)
	}

	if _, err := gt.ban(ctx, guardAdmin, helperapi.GuardBanRequest{Address: "2001:db8:5::1", Seconds: 600}); err != nil {
		t.Fatal(err)
	}
	res, err = gt.unban(ctx, guardAdmin, helperapi.GuardUnbanRequest{Address: "2001:db8:5::7"})
	if err != nil || len(res.Bans) != 1 || res.Bans[0].Key != "2001:db8:5::/64" {
		t.Fatalf("unban: %+v %v", res, err)
	}
	_, err = gt.unban(ctx, guardAdmin, helperapi.GuardUnbanRequest{Address: "2001:db8:5::/64"})
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardNotBanned {
		t.Errorf("unban twice: %v", err)
	}
	if _, err := gt.ban(ctx, guardAdmin, helperapi.GuardBanRequest{Address: "192.0.2.10", Seconds: 600}); err != nil {
		t.Fatal(err)
	}
	if res, err := gt.unban(ctx, guardAdmin, helperapi.GuardUnbanRequest{All: true}); err != nil || len(res.Bans) != 1 {
		t.Errorf("unban all: %+v %v", res, err)
	}

	// Switched off, the unit is stopped (here the daemon goes on
	// answering); without systemd, the daemon is told.
	off := guardOn()
	off.Enabled = false
	if _, err := gt.setSettings(ctx, guardAdmin, off); err != nil {
		t.Fatal(err)
	}
	if got := gt.ran(); got[len(got)-1] != "systemctl disable --now "+guardUnit {
		t.Errorf("commands %v", got)
	}
	if st := gt.Status(ctx, 0); st.Enabled || gt.config(t).Enabled {
		t.Errorf("status when off %+v", st)
	}
	systemdRunning = func() bool { return false }
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	if st := gt.Status(ctx, 0); !st.Enabled || st.Daemon == nil || !st.Daemon.Enabled || st.Active {
		t.Errorf("status without systemd %+v %+v", st, st.Daemon)
	}
	if _, err := gt.setSettings(ctx, guardAdmin, off); err != nil {
		t.Fatal(err)
	}
	if st := gt.Status(ctx, 0); st.Daemon == nil || st.Daemon.Enabled || st.Daemon.Table {
		t.Errorf("daemon still on without systemd %+v", st.Daemon)
	}
}

func TestGuardSetup(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	done, added, err := gt.Setup(ctx, "::ffff:198.51.100.20")
	if err != nil || !done || added != "198.51.100.20" {
		t.Fatalf("setup: %v %q %v", done, added, err)
	}
	if got := gt.ran(); !slices.Equal(got, []string{"systemctl enable --now " + guardUnit}) {
		t.Errorf("commands %v", got)
	}
	st := gt.Status(ctx, 0)
	if !st.Configured || !st.Enabled || st.SSH != guard.DefaultSource() || st.Panel != guard.DefaultSource() {
		t.Errorf("status %+v", st)
	}
	if len(st.Own) != 1 || st.Own[0].Address != "198.51.100.20" || st.Own[0].Origin != helperapi.GuardOriginInstall {
		t.Errorf("own list %+v", st.Own)
	}
	if cfg := gt.config(t); !cfg.Enabled || !slices.Equal(cfg.Allow, []string{"198.51.100.20/32"}) {
		t.Errorf("configuration %+v", cfg)
	}
	// Run again (or over settings an administrator made): nothing changes.
	off := guardOn()
	off.Enabled = false
	if _, err := gt.setSettings(ctx, guardAdmin, off); err != nil {
		t.Fatal(err)
	}
	n := len(gt.ran())
	if done, added, err := gt.Setup(ctx, "198.51.100.21"); err != nil || done || added != "" {
		t.Errorf("setup again: %v %q %v", done, added, err)
	}
	if st := gt.Status(ctx, 0); st.Enabled || len(st.Own) != 1 || len(gt.ran()) != n {
		t.Errorf("setup again changed something: %+v %v", st, gt.ran())
	}

	// From this host itself, or an address that is none: no entry.
	for _, addr := range []string{"127.0.0.1", "::1", "not-an-address", "fe80::1%eth0"} {
		gt := newTestGuard(t)
		if done, added, err := gt.Setup(ctx, addr); err != nil || !done || added != "" {
			t.Fatalf("%s: %v %q %v", addr, done, added, err)
		}
		if st := gt.Status(ctx, 0); len(st.Own) != 0 || !st.Enabled {
			t.Errorf("%s: %+v", addr, st)
		}
	}
}

func TestGuardFollowsSSHAndPanelChanges(t *testing.T) {
	gt := newTestGuard(t)
	ctx := context.Background()
	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	// Each step of an SSH port change ends with its state saved, with the
	// firewall off as here or on.
	s := &SSH{StateDir: gt.StateDir, Firewall: gt.fw}
	sshDetect = func(context.Context, string) sshEndpoints {
		return sshEndpoints{Ports: []int{22, 2200}, Installed: true}
	}
	if err := s.save(sshState{Ports: []int{22, 2200}, Pending: &helperapi.SSHPortPending{OldPorts: []int{22}, NewPort: 2200}}); err != nil {
		t.Fatal(err)
	}
	if cfg := gt.config(t); !slices.Equal(cfg.SSHPorts, []int{22, 2200}) {
		t.Errorf("after the first step: %v", cfg.SSHPorts)
	}
	sshDetect = func(context.Context, string) sshEndpoints { return sshEndpoints{Ports: []int{2200}, Installed: true} }
	if err := s.save(sshState{Ports: []int{2200}}); err != nil {
		t.Fatal(err)
	}
	if cfg := gt.config(t); !slices.Equal(cfg.SSHPorts, []int{2200}) {
		t.Errorf("after the second step: %v", cfg.SSHPorts)
	}
	// A move of the panel's port and its rollback.
	ports := []int{8443, 9443}
	gt.fw.PanelPorts = func() []int { return ports }
	p := &PanelPort{StateDir: gt.StateDir, Firewall: gt.fw}
	p.follow(ctx, io.Discard)
	if cfg := gt.config(t); !slices.Equal(cfg.PanelPorts, []int{8443, 9443}) {
		t.Errorf("during the move: %v", cfg.PanelPorts)
	}
	ports = []int{8443}
	p.follow(ctx, io.Discard)
	if cfg := gt.config(t); !slices.Equal(cfg.PanelPorts, []int{8443}) {
		t.Errorf("after the rollback: %v", cfg.PanelPorts)
	}
	// SSH moved by hand: the guard's own status takes it up too.
	sshDetect = func(context.Context, string) sshEndpoints { return sshEndpoints{Ports: []int{2300}, Installed: true} }
	if st := gt.Status(ctx, 0); !slices.Equal(st.SSHPorts, []int{2300}) || !slices.Equal(gt.config(t).SSHPorts, []int{2300}) {
		t.Errorf("status %v, configuration %v", st.SSHPorts, gt.config(t).SSHPorts)
	}
}

// Every time the firewall's rules are applied or removed, a guard that is
// on is asked to load its table again at once: what the backend started
// may have flushed the whole ruleset (firewalld stops nftables.service).
// Not while the guard is off, and its failure never fails the firewall.
func TestGuardTableBackAfterFirewallOperations(t *testing.T) {
	gt := newTestGuard(t)
	// Without systemd: the firewall's rollback runs in the helper, not
	// from a transient timer.
	systemdRunning = func() bool { return false }
	fakeClock(t, gt.fw)
	ctx := context.Background()
	ufw := gt.fw.backend(helperapi.FirewallUFW)
	render := gt.fw.render(fwConfig{}, []int{22})

	// Never set up: nobody is asked.
	if err := ufw.apply(ctx, io.Discard, render); err != nil {
		t.Fatal(err)
	}
	if err := ufw.disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if n := gt.reloadCount(); n != 0 {
		t.Fatalf("%d reloads while the guard was never set up", n)
	}

	if _, err := gt.setSettings(ctx, guardAdmin, guardOn()); err != nil {
		t.Fatal(err)
	}
	config, _ := os.ReadFile(gt.configPath())
	count := gt.reloadCount()
	want := func(what string, n int) {
		t.Helper()
		count += n
		if got := gt.reloadCount(); got != count {
			t.Fatalf("%s: %d reloads, want %d", what, got, count)
		}
	}
	if err := ufw.apply(ctx, io.Discard, render); err != nil {
		t.Fatal(err)
	}
	want("apply", 1)
	if err := ufw.disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	want("disable", 1)
	// A failed apply may have flushed as much as one that worked.
	fake := gt.fw.backends[helperapi.FirewallUFW].(*fakeBackend)
	fake.fail = true
	if err := ufw.apply(ctx, io.Discard, render); !hasCode(err, helperapi.CodeFirewallApplyFailed) {
		t.Fatalf("the backend's error did not come through: %v", err)
	}
	fake.fail = false
	want("failed apply", 1)

	// Through the firewall's own operations: switched on (a change waiting
	// for confirmation), rolled back on request (switched off again), on
	// once more as the installer does (no wait) and off. None of them changes the guard's configuration, so the
	// reloads are these alone.
	p, err := gt.fw.Enable(ctx, guardAdmin, true, io.Discard)
	if err != nil || p == nil {
		t.Fatalf("enable: %v %v", p, err)
	}
	want("enable", 1)
	if err := gt.fw.RollbackNow(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	want("rollback", 1)
	if _, err := gt.fw.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	want("enable at install time", 1)
	if err := gt.fw.Disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	want("disable", 1)
	if after, _ := os.ReadFile(gt.configPath()); string(after) != string(config) {
		t.Fatal("the guard's configuration changed: the counts above are not the table's alone")
	}

	// The daemon refusing is logged, never the firewall's failure.
	call := gt.call
	gt.call = func(context.Context, string, guard.Request) (guard.Response, error) {
		gt.mu.Lock()
		gt.reloads++
		gt.mu.Unlock()
		return guard.Response{}, &guard.Error{Code: "failed", Detail: "nft: no such file"}
	}
	if err := ufw.apply(ctx, io.Discard, render); err != nil {
		t.Fatalf("the guard's failure failed the firewall: %v", err)
	}
	want("apply with a failing daemon", 1)
	gt.call = call

	// Switched off: nobody is asked any more.
	off := guardOn()
	off.Enabled = false
	if _, err := gt.setSettings(ctx, guardAdmin, off); err != nil {
		t.Fatal(err)
	}
	count = gt.reloadCount()
	if err := ufw.apply(ctx, io.Discard, render); err != nil {
		t.Fatal(err)
	}
	if err := ufw.disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	want("guard off", 0)
}
