// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
)

// TestNFTLive runs the real nft against the kernel: only where
// CAIRN_GUARD_NFT=1 says the test owns the network namespace (a container
// with CAP_NET_ADMIN).
func TestNFTLive(t *testing.T) {
	if os.Getenv("CAIRN_GUARD_NFT") != "1" {
		t.Skip("set CAIRN_GUARD_NFT=1 in a throwaway network namespace")
	}
	ctx := context.Background()
	fw := NFT{}
	list := func() string {
		t.Helper()
		res, err := execx.Run(ctx, execx.Cmd{Name: "nft", Args: []string{"list", "table", "inet", Table}})
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Stdout)
	}
	v4 := netip.MustParsePrefix("203.0.113.7/32")
	v6 := netip.MustParsePrefix("2001:db8:1:2::/64")

	if fw.Present(ctx) {
		t.Fatal("the table is there before the test")
	}
	if err := fw.Delete(ctx); err != nil {
		t.Fatalf("deleting a table that is not there: %v", err)
	}
	spec := TableSpec{
		SSHPorts: []int{22, 2222}, PanelPorts: []int{8443},
		Allow:   []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("2001:db8:9::1/128")},
		Proxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8:7::/48")},
		Elements: map[string][]Element{
			SourceSSH:    {{v4, time.Hour}, {v6, 30 * time.Minute}},
			setExempt:    {{netip.MustParsePrefix("198.51.100.1/32"), time.Minute}},
			setExemptSSH: {{netip.MustParsePrefix("198.51.100.2/32"), time.Minute}},
		},
	}
	// Twice: the second load replaces the first.
	for range 2 {
		if err := fw.Load(ctx, spec); err != nil {
			t.Fatalf("load: %v\n%s", err, Render(spec))
		}
	}
	if !fw.Present(ctx) {
		t.Fatal("the table is not there after a load")
	}
	out := list()
	for _, want := range []string{"203.0.113.7 timeout 1h", "2001:db8:1:2:: timeout 30m", "198.51.100.1 timeout 1m", "hook prerouting priority -350",
		// The exempt addresses pass for the panel's port only.
		"tcp dport 8443 ip saddr @exempt4 return", "tcp dport 8443 ip6 saddr & ffff:ffff:ffff:ffff:: == @exempt6 return",
		// The tunnels' clients pass for the SSH ports only.
		"198.51.100.2 timeout 1m", "tcp dport { 22, 2222 } ip saddr @exemptssh4 return",
		"tcp dport { 22, 2222 } ip6 saddr & ffff:ffff:ffff:ffff:: == @exemptssh6 return",
		// The trusted proxies pass for the panel's port only.
		"192.0.2.0/24", "2001:db8:7::/48", "tcp dport 8443 ip saddr @proxy4 return", "tcp dport 8443 ip6 saddr @proxy6 return"} {
		if !strings.Contains(out, want) {
			t.Errorf("the loaded table lacks %q:\n%s", want, out)
		}
	}

	// Put: a new element, then the same one with another time.
	other := netip.MustParsePrefix("203.0.113.8/32")
	if err := fw.Put(ctx, SetAll, other, time.Hour); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := fw.Put(ctx, SetAll, other, 2*time.Hour); err != nil {
		t.Fatalf("put again: %v", err)
	}
	if out := list(); !strings.Contains(out, "203.0.113.8 timeout 2h") {
		t.Errorf("the second put did not set the new time:\n%s", out)
	}
	if err := fw.Put(ctx, SourcePanel, v6, time.Hour); err != nil {
		t.Fatalf("put of a /64: %v", err)
	}

	// Remove: one that is there, one that is not.
	if err := fw.Remove(ctx, SetAll, other); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := fw.Remove(ctx, SetAll, other); err != nil {
		t.Fatalf("remove of an element that is not there: %v", err)
	}
	if out := list(); strings.Contains(out, "203.0.113.8") {
		t.Errorf("still there after a remove:\n%s", out)
	}

	if err := fw.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if fw.Present(ctx) {
		t.Fatal("the table is there after a delete")
	}
	if err := fw.Put(ctx, SetAll, other, time.Hour); err == nil {
		t.Error("put without the table did not fail")
	}
}
