// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

var (
	// fwSameHost came through a reverse proxy on this server: the client
	// is 203.0.113.5, the connection to the panel's port the loopback.
	fwSameHost = helperapi.Caller{Source: "web", Remote: "203.0.113.5", Peer: "127.0.0.1"}
	// fwProxied came through a proxy on another host, 198.51.100.7.
	fwProxied = helperapi.Caller{Source: "web", Remote: "203.0.113.5", Peer: "198.51.100.7"}
)

// Behind a trusted proxy the caller has two addresses, and each is kept
// reachable where it connects: neither may be a blocked address; the
// panel's port (deny rules there, its access limit) is the proxy's
// connection, never the client's; SSH, reached directly, is the client's.
func TestFirewallChecksBothAddresses(t *testing.T) {
	f, _ := enabledTestFirewall(t)
	ctx := context.Background()
	// A change that passes is rolled back, so that the next starts clean.
	passes := func(name string, ch helperapi.FirewallChange, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		if ch.Pending != nil {
			if err := f.RollbackNow(ctx, ch.Pending.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	refused := func(name string, err error, code, address string) {
		t.Helper()
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != code || he.Params["address"] != address {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The administrator's real address, behind nginx on this server: the
	// loopback would never have been refused.
	_, err := f.setAddress(ctx, fwSameHost, helperapi.FirewallAddress{Address: "203.0.113.0/24", Action: "deny"})
	refused("block the client behind a local proxy", err, helperapi.CodeFirewallSelfBlock, "203.0.113.5")
	_, err = f.setAddress(ctx, fwProxied, helperapi.FirewallAddress{Address: "198.51.100.0/24", Action: "deny"})
	refused("block the proxy", err, helperapi.CodeFirewallSelfBlock, "198.51.100.7")
	_, err = f.setRule(ctx, fwSameHost, helperapi.FirewallRule{Action: "deny", Protocol: "tcp", Ports: []string{"22"}, Sources: []string{"203.0.113.5"}})
	refused("deny SSH to the client", err, helperapi.CodeFirewallSelfBlock, "203.0.113.5")
	_, err = f.setRule(ctx, fwProxied, helperapi.FirewallRule{Action: "deny", Protocol: "tcp", Ports: []string{"28443"}, Sources: []string{"198.51.100.7"}})
	refused("deny the panel's port to the proxy", err, helperapi.CodeFirewallSelfBlock, "198.51.100.7")
	ch, err := f.setRule(ctx, fwProxied, helperapi.FirewallRule{Action: "deny", Protocol: "tcp", Ports: []string{"28443"}, Sources: []string{"203.0.113.5"}})
	passes("deny the panel's port to the client, who comes through the proxy", ch, err)

	// The panel's port for the proxy only: what the panel recommends.
	ch, err = f.setPanelAccess(ctx, fwProxied, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"198.51.100.7"}})
	passes("the panel's port for the proxy only", ch, err)
	_, err = f.setPanelAccess(ctx, fwProxied, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources, Sources: []string{"203.0.113.5"}})
	refused("the panel's port for the client only", err, helperapi.CodeFirewallPanelSelf, "198.51.100.7")
	// A proxy on this server reaches the panel through the loopback.
	ch, err = f.setPanelAccess(ctx, fwSameHost, helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessClosed})
	passes("the panel's port closed to other hosts behind a local proxy", ch, err)
}

// The guard does not ban the caller's client address, nor the proxy it
// came through.
func TestGuardBanRefusesBothAddresses(t *testing.T) {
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
	for _, own := range []string{"203.0.113.5", "198.51.100.7"} {
		_, err := gt.ban(ctx, fwProxied, helperapi.GuardBanRequest{Address: own, Seconds: 3600})
		if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeGuardSelfBan || he.Params["address"] != own {
			t.Errorf("%s: %v", own, err)
		}
	}
	if called != 0 {
		t.Errorf("the daemon was asked %d times", called)
	}
}
