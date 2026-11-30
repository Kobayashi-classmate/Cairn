// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// sshRule finds the protected SSH rule among rules.
func sshRule(rules []helperapi.FirewallRule) (helperapi.FirewallRule, bool) {
	i := slices.IndexFunc(rules, func(r helperapi.FirewallRule) bool { return r.Owner == helperapi.OwnerSSH })
	if i < 0 {
		return helperapi.FirewallRule{}, false
	}
	return rules[i], true
}

// enabledTestFirewall is newTestFirewall switched on and confirmed.
func enabledTestFirewall(t *testing.T) (*Firewall, *fakeBackend) {
	t.Helper()
	f, b := newTestFirewall(t)
	ctx := context.Background()
	p, err := f.Enable(ctx, fwAdmin, true, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	return f, b
}

// Closing SSH to other hosts takes the SSH rule away (the panel's stays),
// waits for confirmation like any change and is undone by a rollback;
// opening it again brings the rule back for every host.
func TestFirewallSSHAccessClosesAndOpens(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()

	ch, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil || ch.Pending == nil || ch.Pending.Kind != "ssh.access" {
		t.Fatalf("close: %+v %v", ch, err)
	}
	if _, ok := sshRule(b.last().Rules); ok {
		t.Fatalf("SSH still let through: %+v", b.last().Rules)
	}
	if b.last().Rules[0].Owner != helperapi.OwnerPanel {
		t.Fatalf("the panel's rule is gone: %+v", b.last().Rules)
	}
	st := f.Status(ctx)
	if st.SSHAccess.Mode != helperapi.SSHAccessClosed || !slices.Equal(st.SSHPorts, []int{22}) {
		t.Fatalf("status: %+v", st.SSHAccess)
	}
	if _, ok := sshRule(st.Rules); ok {
		t.Fatalf("status lists the SSH rule: %+v", st.Rules)
	}

	// Not confirmed: the rollback lets every host in again.
	if err := f.RollbackNow(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if r, ok := sshRule(b.last().Rules); !ok || len(r.Sources) != 0 {
		t.Fatalf("after the rollback: %+v", b.last().Rules)
	}
	if got := f.SSHAccess(); got.Mode != helperapi.SSHAccessOpen {
		t.Fatalf("stored after the rollback: %+v", got)
	}

	// Confirmed: it stays closed, through later changes too.
	ch, err = f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	ch, err = f.pingForTest(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.Refresh(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, ok := sshRule(b.last().Rules); ok || !b.last().BlockPing {
		t.Fatalf("after other changes: %+v", b.last())
	}

	ch, err = f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessOpen})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if r, ok := sshRule(b.last().Rules); !ok || len(r.Sources) != 0 || !slices.Equal(r.Ports, []string{"22"}) {
		t.Fatalf("opened: %+v", b.last().Rules)
	}
	if c := storedConfig(t, f); c.SSHAccess != "" || c.SSHSources != nil {
		t.Fatalf("stored: %+v", c)
	}
}

// Limited to some sources, the SSH rule lets only them in, written the way
// the firewall stores sources, and follows SSH to its new port.
func TestFirewallSSHAccessSources(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	ch, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessSources,
		Sources: []string{"203.0.113.9/32", "198.51.100.7/24", "203.0.113.9"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	want := []string{"203.0.113.9", "198.51.100.0/24"}
	if r, ok := sshRule(b.last().Rules); !ok || !slices.Equal(r.Sources, want) {
		t.Fatalf("rule: %+v", b.last().Rules)
	}
	if got := f.SSHAccess(); got.Mode != helperapi.SSHAccessSources || !slices.Equal(got.Sources, want) {
		t.Fatalf("access: %+v", got)
	}
	sshMovedOutside(2222)
	if err := f.Refresh(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if r, ok := sshRule(b.last().Rules); !ok || !slices.Equal(r.Ports, []string{"2222"}) || !slices.Equal(r.Sources, want) {
		t.Fatalf("after the move: %+v", b.last().Rules)
	}
}

// Only while the firewall is on: off, a limit would wait for whoever
// switches it on next. Requests are checked before they reach the
// firewall.
func TestFirewallSSHAccessNeedsTheFirewallOn(t *testing.T) {
	f, b := newTestFirewall(t)
	ctx := context.Background()
	if _, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed}); !hasCode(err, helperapi.CodeFirewallNotEnabled) {
		t.Fatalf("off: %v", err)
	}
	if got := f.SSHAccess(); got.Mode != helperapi.SSHAccessOpen || len(b.applied) != 0 {
		t.Fatalf("stored %+v, applied %d", got, len(b.applied))
	}
	for _, q := range []helperapi.FirewallSSHAccess{
		{Mode: "nobody"},
		{Mode: helperapi.SSHAccessSources},
		{Mode: helperapi.SSHAccessSources, Sources: []string{"example.com"}},
		{Mode: helperapi.SSHAccessClosed, Sources: []string{"203.0.113.9"}},
		{Mode: helperapi.SSHAccessSources, Sources: make([]string, helperapi.FirewallMaxSources+1)},
	} {
		if err := q.Validate(); !hasCode(err, "validation.invalid") {
			t.Errorf("%+v: %v", q, err)
		}
	}
}

// Switching the firewall on again keeps SSH closed, and says so; the
// install-time setup opens it (whoever installs works over SSH).
func TestFirewallSSHAccessOnEnableAndSetup(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	ch, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.Disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	p, err := f.Enable(ctx, fwAdmin, true, &log)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sshRule(b.last().Rules); ok || !strings.Contains(log.String(), "SSH (22) stays closed to other hosts") {
		t.Fatalf("enable: %+v\n%s", b.last().Rules, log.String())
	}
	if err := f.Confirm(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.Disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}

	plan, err := f.Plan(ctx, nil)
	if err != nil || !slices.Contains(plan.Ports, "22/tcp") {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	log.Reset()
	if _, err := f.Setup(ctx, &log, FirewallSetup{}); err != nil {
		t.Fatal(err)
	}
	if r, ok := sshRule(b.last().Rules); !ok || len(r.Sources) != 0 || !strings.Contains(log.String(), "every host may reach SSH again") {
		t.Fatalf("setup: %+v\n%s", b.last().Rules, log.String())
	}
	if got := f.SSHAccess(); got.Mode != helperapi.SSHAccessOpen {
		t.Fatalf("stored after setup: %+v", got)
	}
}

// From the console: SSH is opened at once, without a confirmation, also in
// the configuration a pending change would roll back to.
func TestFirewallOpenSSHFromTheConsole(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	ch, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"203.0.113.9"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	ch, err = f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if err := f.OpenSSH(ctx, &log); err != nil {
		t.Fatal(err)
	}
	if r, ok := sshRule(b.last().Rules); !ok || len(r.Sources) != 0 || !strings.Contains(log.String(), "Letting every host reach SSH (22)") {
		t.Fatalf("opened: %+v\n%s", b.last().Rules, log.String())
	}
	if err := f.RollbackNow(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if r, ok := sshRule(b.last().Rules); !ok || len(r.Sources) != 0 {
		t.Fatalf("the rollback limited SSH again: %+v", b.last().Rules)
	}
	log.Reset()
	applied := len(b.applied)
	if err := f.OpenSSH(ctx, &log); err != nil || len(b.applied) != applied || !strings.Contains(log.String(), "nothing to do") {
		t.Fatalf("again: %v, %d applies\n%s", err, len(b.applied)-applied, log.String())
	}
}

// The minute's check never lets SSH through while it is closed, wherever
// SSH moved and whatever the rules in force are; limited to sources, it
// lets the new port through to them only.
func TestFirewallSSHSyncKeepsClosedSSHClosed(t *testing.T) {
	ctx := context.Background()
	t.Run("closed", func(t *testing.T) {
		f, cfg, calls, p := nftInPlace(t)
		cfg.SSHAccess = helperapi.SSHAccessClosed
		if err := f.save(cfg); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(renderedWith(f, cfg, 22)), 0o600); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(readTrim(t, p), "dport { 22 } accept") {
			t.Fatal("the rules for closed SSH let it through")
		}
		for _, moved := range [][]int{{22}, {22, 2223}, {2223}} {
			sshMovedOutside(moved...)
			if st := f.Status(ctx); st.SSHMissing != nil || st.SSHAccess.Mode != helperapi.SSHAccessClosed {
				t.Fatalf("%v: status %+v %v", moved, st.SSHAccess, st.SSHMissing)
			}
			if opened, err := f.SyncSSH(ctx); err != nil || opened != nil || len(*calls) != 0 {
				t.Fatalf("%v: sync %v %v %q", moved, opened, err, *calls)
			}
		}
		// Rules written while SSH was open are not "missing" either: the
		// next change of the firewall makes them for closed SSH.
		if err := os.WriteFile(p, []byte(renderedWith(f, fwConfig{Enabled: true, Backend: cfg.Backend, Rules: cfg.Rules,
			Addresses: cfg.Addresses, Forwards: cfg.Forwards, BlockPing: cfg.BlockPing}, 22)), 0o600); err != nil {
			t.Fatal(err)
		}
		if opened, err := f.SyncSSH(ctx); err != nil || opened != nil || len(*calls) != 0 {
			t.Fatalf("sync over open rules: %v %v %q", opened, err, *calls)
		}
	})
	t.Run("sources", func(t *testing.T) {
		f, cfg, _, p := nftInPlace(t)
		cfg.SSHAccess, cfg.SSHSources = helperapi.SSHAccessSources, []string{"203.0.113.9"}
		if err := f.save(cfg); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(renderedWith(f, cfg, 22)), 0o600); err != nil {
			t.Fatal(err)
		}
		sshMovedOutside(22, 2223)
		if opened, err := f.SyncSSH(ctx); err != nil || !slices.Equal(opened, []int{2223}) {
			t.Fatalf("sync: %v %v", opened, err)
		}
		rules := readTrim(t, p)
		if !strings.Contains(rules, "ip saddr { 203.0.113.9 } tcp dport { 22, 2223 } accept") || strings.Contains(rules, "\ttcp dport { 22, 2223 } accept") {
			t.Fatalf("rules:\n%s", rules)
		}
	})
}

// openersBackend is a fake that holds rules besides Cairn's letting SSH in.
type openersBackend struct {
	*fakeBackend
	rules []string
}

func (b openersBackend) sshOpeners([]int) []string { return b.rules }

// While SSH is limited or closed, the render names the SSH ports to drop
// for everyone else, and firewalld's policy drops them after the sources
// it lets in: the zones behind it (whose default has the ssh service)
// never see them.
func TestFirewalldDropsLimitedSSH(t *testing.T) {
	f, _ := newTestFirewall(t)
	cfg := fwConfig{SSHAccess: helperapi.SSHAccessSources, SSHSources: []string{"203.0.113.9"}}
	r := f.render(cfg, []int{22, 2222})
	if !slices.Equal(r.SSHLimited, []string{"22", "2222"}) {
		t.Fatalf("limited: %v", r.SSHLimited)
	}
	out, err := renderFirewalld(r)
	if err != nil {
		t.Fatal(err)
	}
	xml := string(out)
	for _, want := range []string{
		`<rule family="ipv4"><source address="203.0.113.9"></source><port port="22" protocol="tcp"></port><accept></accept></rule>`,
		`<rule priority="100"><port port="22" protocol="tcp"></port><drop></drop></rule>`,
		`<rule priority="100"><port port="2222" protocol="tcp"></port><drop></drop></rule>`,
	} {
		if !strings.Contains(strings.Join(strings.Fields(xml), ""), strings.Join(strings.Fields(want), "")) {
			t.Errorf("missing %s in\n%s", want, xml)
		}
	}
	if strings.Contains(xml, "\n  <port port=\"22\"") {
		t.Errorf("22 is an open port of the policy:\n%s", xml)
	}

	cfg.SSHAccess, cfg.SSHSources = helperapi.SSHAccessClosed, nil
	if r := f.render(cfg, []int{22}); !slices.Equal(r.SSHLimited, []string{"22"}) {
		t.Fatalf("closed: %v", r.SSHLimited)
	}
	cfg.openSSH()
	r = f.render(cfg, []int{22})
	if r.SSHLimited != nil {
		t.Fatalf("open: %v", r.SSHLimited)
	}
	if out, _ := renderFirewalld(r); strings.Contains(string(out), "<drop>") {
		t.Fatalf("open SSH dropped:\n%s", out)
	}
}

// ufw: an administrator's own rules that let other hosts reach SSH (not
// Cairn's, not outgoing, not denying, not UDP) are found, by port, range,
// list or application.
func TestUFWSSHOpeners(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(root+"/etc/ufw", 0o750); err != nil {
		t.Fatal(err)
	}
	tag := "comment=" + hex.EncodeToString([]byte("cairn:ssh:0011aabb"))
	rules := strings.Join([]string{
		"### tuple ### allow tcp 22 0.0.0.0/0 any 0.0.0.0/0 in " + tag,
		"### tuple ### allow any 22 0.0.0.0/0 any 0.0.0.0/0 OpenSSH - in",
		"### tuple ### limit tcp 2000:3000 0.0.0.0/0 any 198.51.100.0/24 in",
		"### tuple ### allow tcp 22 0.0.0.0/0 any 0.0.0.0/0 out",
		"### tuple ### deny tcp 22 0.0.0.0/0 any 192.0.2.1 in",
		"### tuple ### allow udp 22 0.0.0.0/0 any 0.0.0.0/0 in",
		"### tuple ### allow tcp 80,443 0.0.0.0/0 any 0.0.0.0/0 in",
	}, "\n")
	if err := os.WriteFile(root+"/etc/ufw/user.rules", []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/etc/ufw/user6.rules", []byte("### tuple ### allow tcp any ::/0 any ::/0 in\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := &ufwBackend{root: root}
	want := []string{"allow 22 from any", "limit tcp 2000:3000 from 198.51.100.0/24", "allow tcp from any (v6)"}
	if got := u.sshOpeners([]int{22, 2222}); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := u.sshOpeners([]int{40000}); !slices.Equal(got, []string{"allow tcp from any (v6)"}) {
		t.Fatalf("40000: %q", got)
	}
}

// Such rules make a limit refused, with the rules named; opening SSH is
// not refused.
func TestFirewallSSHAccessRefusedWhileOtherRulesOpenSSH(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	f.backends[helperapi.FirewallUFW] = openersBackend{b, []string{"allow 22 from any", "allow tcp from any (v6)"}}
	applied := len(b.applied)
	_, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessClosed})
	he, ok := helperapi.AsError(err)
	if !ok || he.Code != helperapi.CodeFirewallSSHElsewhere || he.Params["rules"] != "allow 22 from any; allow tcp from any (v6)" {
		t.Fatalf("closed: %v", err)
	}
	if len(b.applied) != applied || f.SSHAccess().Mode != helperapi.SSHAccessOpen {
		t.Fatalf("changed: %d applies, %+v", len(b.applied)-applied, f.SSHAccess())
	}
	if _, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"203.0.113.9"}}); !hasCode(err, helperapi.CodeFirewallSSHElsewhere) {
		t.Fatalf("sources: %v", err)
	}
	if _, err := f.setSSHAccess(ctx, fwAdmin, helperapi.FirewallSSHAccess{Mode: helperapi.SSHAccessOpen}); err != nil {
		t.Fatalf("open: %v", err)
	}
}
