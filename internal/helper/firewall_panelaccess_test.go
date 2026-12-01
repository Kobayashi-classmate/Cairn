// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// panelRule finds the protected panel rule among rules.
func panelRule(rules []helperapi.FirewallRule) (helperapi.FirewallRule, bool) {
	i := slices.IndexFunc(rules, func(r helperapi.FirewallRule) bool { return r.Owner == helperapi.OwnerPanel })
	if i < 0 {
		return helperapi.FirewallRule{}, false
	}
	return rules[i], true
}

// trust trusts an address, confirmed.
func trust(t *testing.T, f *Firewall, c helperapi.Caller, address string) string {
	t.Helper()
	ch, err := f.setAddress(context.Background(), c, helperapi.FirewallAddress{Address: address, Action: helperapi.FirewallAllow})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(context.Background(), ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	return ch.Address.ID
}

var (
	// fwLocal is a browser on the server itself (an SSH tunnel).
	fwLocal = helperapi.Caller{Source: "web", Remote: "127.0.0.1"}
	// fwOther is an administrator elsewhere.
	fwOther = helperapi.Caller{Source: "web", Remote: "198.51.100.7"}
)

// Only while the firewall is on, and checked before it reaches the
// firewall, like SSH access.
func TestFirewallPanelAccessNeedsTheFirewallOn(t *testing.T) {
	f, b := newTestFirewall(t)
	ctx := context.Background()
	if _, err := f.setPanelAccess(ctx, fwLocal, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed}); !hasCode(err, helperapi.CodeFirewallNotEnabled) {
		t.Fatalf("off: %v", err)
	}
	if got := f.PanelAccess(); got.Mode != helperapi.SSHAccessOpen || len(b.applied) != 0 {
		t.Fatalf("stored %+v, applied %d", got, len(b.applied))
	}
	for _, q := range []helperapi.FirewallPanelAccess{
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

// A setting that would keep out the browser making it is refused, unless
// the browser is this server itself or trusted; once trusted, the address
// cannot stop being trusted while the panel is closed to it.
func TestFirewallPanelAccessKeepsTheCallerIn(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	applied := len(b.applied)
	for _, q := range []helperapi.FirewallPanelAccess{
		{Mode: helperapi.SSHAccessClosed},
		{Mode: helperapi.SSHAccessSources, Sources: []string{"198.51.100.0/24"}},
	} {
		_, err := f.setPanelAccess(ctx, fwAdmin, q)
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != helperapi.CodeFirewallPanelSelf || he.Params["address"] != fwAdmin.Remote {
			t.Fatalf("%+v: %v", q, err)
		}
	}
	if len(b.applied) != applied || f.PanelAccess().Mode != helperapi.SSHAccessOpen {
		t.Fatalf("changed: %d applies, %+v", len(b.applied)-applied, f.PanelAccess())
	}

	// Among the sources: allowed.
	ch, err := f.setPanelAccess(ctx, fwAdmin, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources,
		Sources: []string{"203.0.113.0/24", "198.51.100.7/32"}})
	if err != nil || ch.Pending == nil || ch.Pending.Kind != "panel.access" {
		t.Fatalf("sources: %+v %v", ch, err)
	}
	if err := f.RollbackNow(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	// From this server itself (an SSH tunnel): closed is allowed.
	ch, err = f.setPanelAccess(ctx, fwLocal, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil {
		t.Fatalf("closed from this host: %v", err)
	}
	if err := f.RollbackNow(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	// Trusted: closed is allowed too, and the trust stays while it is.
	id := trust(t, f, fwAdmin, "203.0.113.5")
	ch, err = f.setPanelAccess(ctx, fwAdmin, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil {
		t.Fatalf("closed from a trusted address: %v", err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.deleteAddress(ctx, fwAdmin, helperapi.FirewallRef{ID: id}); !hasCode(err, helperapi.CodeFirewallPanelSelf) {
		t.Fatalf("untrusting itself: %v", err)
	}
	// Another administrator, through a tunnel, may.
	if _, err := f.deleteAddress(ctx, fwLocal, helperapi.FirewallRef{ID: id}); err != nil {
		t.Fatalf("untrusting from this host: %v", err)
	}
}

// Closing the panel takes its rule away (SSH's stays), limiting it puts the
// sources on it; a rollback brings back what was; and the rule covers both
// ports of a move of the panel, with the setting.
func TestFirewallPanelAccessRules(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	trust(t, f, fwAdmin, "203.0.113.5")

	ch, err := f.setPanelAccess(ctx, fwAdmin, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil {
		t.Fatal(err)
	}
	r := b.last()
	if _, ok := panelRule(r.Rules); ok || !slices.Equal(r.PanelLimited, []string{"28443"}) {
		t.Fatalf("closed: %+v %v", r.Rules, r.PanelLimited)
	}
	if _, ok := sshRule(r.Rules); !ok {
		t.Fatalf("SSH's rule went too: %+v", r.Rules)
	}
	st := f.Status(ctx)
	if _, ok := panelRule(st.Rules); ok || st.PanelAccess.Mode != helperapi.SSHAccessClosed || !slices.Equal(st.PanelPorts, []int{28443}) {
		t.Fatalf("status: %+v %+v", st.PanelAccess, st.Rules)
	}
	if err := f.RollbackNow(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if rule, ok := panelRule(b.last().Rules); !ok || len(rule.Sources) != 0 || b.last().PanelLimited != nil {
		t.Fatalf("after the rollback: %+v", b.last())
	}

	ch, err = f.setPanelAccess(ctx, fwAdmin, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources,
		Sources: []string{" 198.51.100.7/32", "2001:db8::/32", "198.51.100.7"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	want := []string{"198.51.100.7", "2001:db8::/32"}
	if rule, ok := panelRule(b.last().Rules); !ok || !slices.Equal(rule.Sources, want) || !slices.Equal(rule.Ports, []string{"28443"}) {
		t.Fatalf("sources: %+v", b.last().Rules)
	}
	if got := f.PanelAccess(); got.Mode != helperapi.SSHAccessSources || !slices.Equal(got.Sources, want) {
		t.Fatalf("stored: %+v", got)
	}

	// A move of the panel: both ports, for the same sources.
	f.PanelPorts = func() []int { return []int{31500, 28443} }
	if err := f.RefreshPanel(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	r = b.last()
	if rule, ok := panelRule(r.Rules); !ok || !slices.Equal(rule.Ports, []string{"31500", "28443"}) || !slices.Equal(rule.Sources, want) ||
		!slices.Equal(r.PanelLimited, []string{"31500", "28443"}) {
		t.Fatalf("moving: %+v %v", r.Rules, r.PanelLimited)
	}
	if st := f.Status(ctx); st.PanelPort != 31500 || !slices.Equal(st.PanelPorts, []int{31500, 28443}) {
		t.Fatalf("status while moving: %d %v", st.PanelPort, st.PanelPorts)
	}

	// Each backend: nftables lets the sources in on both ports only,
	// firewalld drops the ports for everyone else after them, ufw adds a
	// rule per source.
	nft := renderNft(r)
	for _, want := range []string{"ip saddr { 198.51.100.7 } tcp dport { 31500, 28443 } accept", "ip6 saddr { 2001:db8::/32 } tcp dport { 31500, 28443 } accept"} {
		if !strings.Contains(nft, want) {
			t.Errorf("nftables: no %q in\n%s", want, nft)
		}
	}
	if strings.Contains(nft, "\ttcp dport { 31500, 28443 } accept") {
		t.Errorf("nftables lets every host in:\n%s", nft)
	}
	xml, err := renderFirewalld(r)
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(xml)), "")
	for _, want := range []string{
		`<rule family="ipv4"><source address="198.51.100.7"></source><port port="31500" protocol="tcp"></port><accept></accept></rule>`,
		`<rule family="ipv6"><source address="2001:db8::/32"></source><port port="28443" protocol="tcp"></port><accept></accept></rule>`,
		`<rule priority="100"><port port="31500" protocol="tcp"></port><drop></drop></rule>`,
		`<rule priority="100"><port port="28443" protocol="tcp"></port><drop></drop></rule>`,
	} {
		if !strings.Contains(flat, strings.Join(strings.Fields(want), "")) {
			t.Errorf("firewalld: no %s in\n%s", want, xml)
		}
	}
	if strings.Contains(string(xml), "\n  <port port=\"28443\"") {
		t.Errorf("firewalld: 28443 is an open port of the policy:\n%s", xml)
	}
	var ufw []string
	for _, c := range ufwCommands(r) {
		ufw = append(ufw, strings.Join(c.args[:len(c.args)-2], " "))
	}
	for _, want := range []string{"allow proto tcp from 198.51.100.7 to any port 31500,28443", "allow proto tcp from 2001:db8::/32 to any port 31500,28443"} {
		if !slices.Contains(ufw, want) {
			t.Errorf("ufw: no %q in %q", want, ufw)
		}
	}
	if slices.Contains(ufw, "allow proto tcp from any to any port 31500,28443") {
		t.Errorf("ufw lets every host in: %q", ufw)
	}
}

// Rules ufw holds besides Cairn's that let other hosts reach the panel's
// port make a limit refused; opening is not.
func TestFirewallPanelAccessRefusedWhileOtherRulesOpenIt(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	f.backends[helperapi.FirewallUFW] = openersBackend{b, []string{"allow 28443 from any"}}
	_, err := f.setPanelAccess(ctx, fwLocal, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed})
	he, ok := helperapi.AsError(err)
	if !ok || he.Code != helperapi.CodeFirewallPanelElsewhere || he.Params["rules"] != "allow 28443 from any" {
		t.Fatalf("closed: %v", err)
	}
	if _, err := f.setPanelAccess(ctx, fwLocal, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessOpen}); err != nil {
		t.Fatalf("open: %v", err)
	}
}

// Switching the firewall on again keeps the panel limited, and says so; the
// install-time setup and the console open it, also in the configuration a
// pending change would roll back to.
func TestFirewallPanelAccessOnEnableSetupAndConsole(t *testing.T) {
	f, b := enabledTestFirewall(t)
	ctx := context.Background()
	ch, err := f.setPanelAccess(ctx, fwLocal, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed})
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
	p, err := f.Enable(ctx, fwLocal, true, &log)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := panelRule(b.last().Rules); ok || !strings.Contains(log.String(), "The panel (28443) stays closed to other hosts") {
		t.Fatalf("enable: %+v\n%s", b.last().Rules, log.String())
	}
	// The web process enabling it from elsewhere would be kept out.
	if err := f.RollbackNow(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Enable(ctx, fwAdmin, true, io.Discard); !hasCode(err, helperapi.CodeFirewallPanelSelf) {
		t.Fatalf("enable from elsewhere: %v", err)
	}

	log.Reset()
	if _, err := f.Setup(ctx, &log, FirewallSetup{}); err != nil {
		t.Fatal(err)
	}
	if rule, ok := panelRule(b.last().Rules); !ok || len(rule.Sources) != 0 || !strings.Contains(log.String(), "every host may reach the panel again") {
		t.Fatalf("setup: %+v\n%s", b.last().Rules, log.String())
	}

	// From the console, with a change pending that would close it again.
	ch, err = f.setPanelAccess(ctx, fwLocal, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"203.0.113.9"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	ch, err = f.setPanelAccess(ctx, fwLocal, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed})
	if err != nil {
		t.Fatal(err)
	}
	log.Reset()
	if err := f.OpenPanel(ctx, &log); err != nil {
		t.Fatal(err)
	}
	if rule, ok := panelRule(b.last().Rules); !ok || len(rule.Sources) != 0 || !strings.Contains(log.String(), "Letting every host reach the panel (28443)") {
		t.Fatalf("opened: %+v\n%s", b.last().Rules, log.String())
	}
	if err := f.RollbackNow(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if rule, ok := panelRule(b.last().Rules); !ok || len(rule.Sources) != 0 {
		t.Fatalf("the rollback limited the panel again: %+v", b.last().Rules)
	}
	log.Reset()
	applied := len(b.applied)
	if err := f.OpenPanel(ctx, &log); err != nil || len(b.applied) != applied || !strings.Contains(log.String(), "nothing to do") {
		t.Fatalf("again: %v, %d applies\n%s", err, len(b.applied)-applied, log.String())
	}
	if c := storedConfig(t, f); c.PanelAccess != "" || c.PanelSources != nil {
		t.Fatalf("stored: %+v", c)
	}
}
