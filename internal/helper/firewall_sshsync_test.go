// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// rememberingBackend is a fake that tells whether the rules it applied
// last are r.
type rememberingBackend struct{ *fakeBackend }

func (b rememberingBackend) current(_ context.Context, r fwRender) bool {
	return len(b.applied) > 0 && reflect.DeepEqual(b.last(), r)
}

// sshMovedOutside makes the SSH ports the system tells ports, as after a
// port set on ssh.socket or a Port line edited by hand.
func sshMovedOutside(ports ...int) {
	sshDetect = func(context.Context, string) sshEndpoints { return sshEndpoints{Ports: ports, Installed: true} }
}

// renderedWith is what this version writes for cfg on f's system with the
// SSH ports ssh.
func renderedWith(f *Firewall, cfg fwConfig, ssh ...int) string {
	return renderNft(fwForwarding{f: f}.withForwarding(f.render(cfg, ssh)))
}

// nftInPlace is reapplyFirewall with its rules in place for SSH on 22.
func nftInPlace(t *testing.T) (*Firewall, fwConfig, *[]string, string) {
	t.Helper()
	f, cfg, calls, _ := reapplyFirewall(t)
	p := filepath.Join(f.Root, nftRulesFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(renderedWith(f, cfg, 22)), 0o600); err != nil {
		t.Fatal(err)
	}
	return f, cfg, calls, p
}

// SSH moved to another port outside the panel (here a port set on
// ssh.socket): the firewall page says the port is not let through yet,
// and SyncSSH lets it through, without a rollback window (the
// configuration is the one confirmed before). Then nothing is missing and
// nothing is written again.
func TestFirewallLetsThroughSSHPortsMovedOutsideThePanel(t *testing.T) {
	f, cfg, calls, p := nftInPlace(t)
	ctx := context.Background()
	if st := f.Status(ctx); st.SSHMissing != nil {
		t.Fatalf("missing before anything moved: %v", st.SSHMissing)
	}
	if opened, err := f.SyncSSH(ctx); err != nil || opened != nil || len(*calls) != 0 {
		t.Fatalf("nothing to let through: %v %v %q", opened, err, *calls)
	}

	sshMovedOutside(22, 2223)
	if st := f.Status(ctx); !slices.Equal(st.SSHMissing, []int{2223}) || !slices.Equal(st.SSHPorts, []int{22, 2223}) {
		t.Fatalf("status: missing %v, ports %v", st.SSHMissing, st.SSHPorts)
	}
	opened, err := f.SyncSSH(ctx)
	if err != nil || !slices.Equal(opened, []int{2223}) {
		t.Fatalf("sync: %v %v", opened, err)
	}
	if got := readTrim(t, p); got != strings.TrimSpace(renderedWith(f, cfg, 22, 2223)) {
		t.Fatalf("rules:\n%s", got)
	}
	if got := strings.Join(*calls, "\n"); got != nftBinary+" -c -f "+p+"\n"+nftBinary+" -f "+p {
		t.Fatalf("commands:\n%s", got)
	}
	if c := storedConfig(t, f); !slices.Equal(c.SSHSeen, []int{22, 2223}) || c.Pending != nil || len(f.timers) != 0 {
		t.Fatalf("stored: %+v, timers %v", c, f.timers)
	}

	*calls = nil
	if st := f.Status(ctx); st.SSHMissing != nil || !st.Enabled || !st.Loaded {
		t.Fatalf("status afterwards: %+v", st)
	}
	if opened, err := f.SyncSSH(ctx); err != nil || opened != nil || len(*calls) != 0 {
		t.Fatalf("second sync: %v %v %q", opened, err, *calls)
	}
}

// SSH moved off a port by hand: the new port is let through and the old
// one stays, so that nobody loses the connection they came in by. The
// next change of the firewall makes the rules for the ports SSH uses.
func TestFirewallSSHSyncOnlyAdds(t *testing.T) {
	f, cfg, _, p := nftInPlace(t)
	ctx := context.Background()
	sshMovedOutside(2223)
	if st := f.Status(ctx); !slices.Equal(st.SSHMissing, []int{2223}) {
		t.Fatalf("missing %v", st.SSHMissing)
	}
	if opened, err := f.SyncSSH(ctx); err != nil || !slices.Equal(opened, []int{2223}) {
		t.Fatalf("sync: %v %v", opened, err)
	}
	if got := readTrim(t, p); got != strings.TrimSpace(renderedWith(f, cfg, 22, 2223)) {
		t.Fatalf("rules:\n%s", got)
	}
	if st := f.Status(ctx); st.SSHMissing != nil {
		t.Fatalf("missing afterwards %v", st.SSHMissing)
	}
	if err := f.Refresh(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := readTrim(t, p); got != strings.TrimSpace(renderedWith(f, cfg, 2223)) {
		t.Fatalf("rules after the next change:\n%s", got)
	}
}

// Nothing is let through, or written, while the firewall is off, a change
// waits for confirmation, Cairn's table was removed outside the panel or
// the firewall's record is lost.
func TestFirewallSSHSyncLeavesTheFirewallAlone(t *testing.T) {
	ctx := context.Background()
	pending := func(cfg fwConfig) fwConfig {
		cfg.Pending = &fwPending{FirewallPending: helperapi.FirewallPending{ID: "x000000000000001", Kind: "rule.add",
			Expires: time.Now().Add(time.Minute).Unix()}, Previous: cfg.clone(), Backend: helperapi.FirewallNftables}
		return cfg
	}
	for name, prepare := range map[string]func(t *testing.T, f *Firewall, cfg fwConfig){
		"off": func(t *testing.T, f *Firewall, cfg fwConfig) {
			cfg.Enabled = false
			if err := f.save(cfg); err != nil {
				t.Fatal(err)
			}
		},
		"pending": func(t *testing.T, f *Firewall, cfg fwConfig) {
			if err := f.save(pending(cfg)); err != nil {
				t.Fatal(err)
			}
		},
		"table removed": func(*testing.T, *Firewall, fwConfig) {
			queryCommand = func(_ context.Context, name string, args ...string) (string, error) {
				if name == nftBinary {
					return "", os.ErrNotExist
				}
				return "", nil
			}
		},
		"lost": func(t *testing.T, f *Firewall, _ fwConfig) {
			if err := os.WriteFile(f.stateDir("state.json"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, cfg, calls, p := nftInPlace(t)
			prepare(t, f, cfg)
			sshMovedOutside(22, 2223)
			rules, state := readTrim(t, p), stateJSON(t, f)
			if st := f.Status(ctx); st.SSHMissing != nil {
				t.Fatalf("missing %v", st.SSHMissing)
			}
			if opened, err := f.SyncSSH(ctx); err != nil || opened != nil || len(*calls) != 0 {
				t.Fatalf("sync: %v %v %q", opened, err, *calls)
			}
			if readTrim(t, p) != rules || stateJSON(t, f) != state {
				t.Fatal("the firewall was changed")
			}
		})
	}
}

// The same on ufw and firewalld (and nftables seen through the backend),
// each on the platform it is the default of: the new port is let through
// while the backend runs as on record, and nothing is touched (above all,
// the backend is not switched on again) once it was switched off outside
// the panel. An apply cut short once is tried again; one that keeps
// failing is reported, with the record as it was.
func TestFirewallSSHSyncOnEveryBackend(t *testing.T) {
	ctx := context.Background()
	for _, backend := range []string{helperapi.FirewallUFW, helperapi.FirewallFirewalld, helperapi.FirewallNftables} {
		t.Run(backend, func(t *testing.T) {
			old, oldSystemd := sshDetect, systemdRunning
			t.Cleanup(func() { sshDetect, systemdRunning = old, oldSystemd })
			systemdRunning = func() bool { return false }
			sshMovedOutside(22)
			b := &fakeBackend{on: true}
			backends := map[string]fwBackend{helperapi.FirewallUFW: &fakeBackend{}, helperapi.FirewallFirewalld: &fakeBackend{},
				helperapi.FirewallNftables: &fakeBackend{}}
			backends[backend] = rememberingBackend{b}
			// The platform's own firewall: what would be switched on.
			platform := backend
			if backend == helperapi.FirewallNftables {
				platform = "none"
			}
			f := &Firewall{StateDir: t.TempDir(), Default: platform, PanelPort: 28443, backends: backends}
			fakeClock(t, f)
			if err := f.save(fwConfig{Enabled: true, Backend: backend,
				Rules: []helperapi.FirewallRule{{ID: "r00000000000001", Action: "allow", Protocol: "tcp", Ports: []string{"443"}}}}); err != nil {
				t.Fatal(err)
			}
			// The rules in place, for 22.
			if err := f.Reapply(ctx); err != nil || len(b.applied) != 1 {
				t.Fatalf("reapply: %v (%d applies)", err, len(b.applied))
			}

			sshMovedOutside(22, 2223)
			if st := f.Status(ctx); !slices.Equal(st.SSHMissing, []int{2223}) {
				t.Fatalf("missing %v", st.SSHMissing)
			}
			if opened, err := f.SyncSSH(ctx); err != nil || !slices.Equal(opened, []int{2223}) {
				t.Fatalf("sync: %v %v", opened, err)
			}
			r := b.last()
			if len(b.applied) != 2 || strings.Join(r.Rules[0].Ports, ",") != "22,2223" || len(r.Rules) != 3 || r.Rules[2].Ports[0] != "443" {
				t.Fatalf("applied %d, last %+v", len(b.applied), r.Rules)
			}

			// Switched off outside the panel.
			b.on = false
			sshMovedOutside(22, 2223, 2224)
			state := stateJSON(t, f)
			if st := f.Status(ctx); st.SSHMissing != nil {
				t.Fatalf("missing while off %v", st.SSHMissing)
			}
			if opened, err := f.SyncSSH(ctx); err != nil || opened != nil || len(b.applied) != 2 || stateJSON(t, f) != state {
				t.Fatalf("sync while off: %v %v (%d applies)", opened, err, len(b.applied))
			}

			// Running again: one failure is tried again.
			b.on, b.failNext = true, 1
			if opened, err := f.SyncSSH(ctx); err != nil || !slices.Equal(opened, []int{2224}) || len(b.applied) != 3 {
				t.Fatalf("sync after one failure: %v %v (%d applies)", opened, err, len(b.applied))
			}
			sshMovedOutside(22, 2223, 2224, 2225)
			b.failNext = 2
			state = stateJSON(t, f)
			if opened, err := f.SyncSSH(ctx); !hasCode(err, helperapi.CodeFirewallApplyFailed) || opened != nil || stateJSON(t, f) != state {
				t.Fatalf("sync failing: %v %v", opened, err)
			}
			if st := f.Status(ctx); !slices.Equal(st.SSHMissing, []int{2225}) {
				t.Fatalf("missing after the failure %v", st.SSHMissing)
			}
		})
	}
}
