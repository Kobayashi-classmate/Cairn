// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
)

// The table. It is no part of the firewall: the same with every backend
// (nftables, ufw, firewalld), and in force with the firewall switched off;
// a drop in any table is final.
//
// The chain hooks prerouting, ahead of connection tracking: an address
// banned on every port then reaches nothing, the ports containers publish
// included (their packets never pass input), and its open connections stop
// too. Rules, in order: loopback, IPv6 neighbour discovery (a ban of a
// /64 the host itself is in must not cut it off its router) and the
// addresses never banned pass on to the firewall; an address in the
// exempt set (an administrator at work in the panel), and one in the
// proxy set (a trusted proxy of the panel, through which everyone behind
// it comes), passes on to the firewall for the panel's ports only, whatever it is banned in, and
// stays banned everywhere else (a NAT address or a /64 it shares with
// others is no way past the SSH bans); an address in the exemptssh set
// passes on for the SSH ports only: while the panel listens on this
// machine only, its administrators reach it through SSH tunnels, so the
// lock-out protection sits on SSH, for the tunnels' clients alone (the
// cost: such an address is not blocked on SSH while it carries a tunnel,
// accepted in that mode only); then the bans. IPv6 is banned by
// /64: the rules mask the source and the sets hold network addresses,
// which keeps them plain hash sets whose elements can carry a timeout
// each.
const (
	Table = "cairn_guard"

	setExempt = "exempt"
	setAllow  = "allow"
	// setProxy holds the panel's trusted proxies: they reach the panel's
	// ports whatever they are banned in, and nothing else.
	setProxy = "proxy"
	// setExemptSSH holds the clients of SSH tunnels to a panel that
	// listens on this machine only (Engine.ExemptSSH): they reach the SSH
	// ports whatever they are banned in.
	setExemptSSH = "exemptssh"

	// setSize bounds each set; a full set refuses new elements.
	setSize = 65536
	// chainPriority is between defragmentation (-400) and raw (-300).
	chainPriority = -350

	mask64 = "ffff:ffff:ffff:ffff::"

	nftTimeout = 60 * time.Second
)

// timedSets are the sets whose elements expire.
var timedSets = []string{setExempt, setExemptSSH, SetAll, SourceSSH, SourcePanel}

// Element is an address in a timed set and how long it stays.
type Element struct {
	Key netip.Prefix
	TTL time.Duration
}

// TableSpec is everything the table is rendered from.
type TableSpec struct {
	SSHPorts, PanelPorts []int
	Allow                []netip.Prefix
	// Proxies reach the panel's ports whatever they are banned in.
	Proxies []netip.Prefix
	// Elements maps a timed set (exempt, all, ssh, panel) to its content.
	Elements map[string][]Element
}

// setName is the name of a set's half for key's address family.
func setName(set string, key netip.Prefix) string {
	if key.Addr().Is4() {
		return set + "4"
	}
	return set + "6"
}

// elemAddr is how a key stands in its set: the address, or the network
// address of the /64.
func elemAddr(key netip.Prefix) string { return key.Masked().Addr().String() }

func ttlSeconds(d time.Duration) string {
	return strconv.FormatInt(max(1, int64(d/time.Second)), 10) + "s"
}

func portSet(ports []int) string {
	ports = slices.Clone(ports)
	slices.Sort(ports)
	ports = slices.Compact(ports)
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = strconv.Itoa(p)
	}
	return "{ " + strings.Join(s, ", ") + " }"
}

// Render is the nft script that replaces the table with spec's.
func Render(spec TableSpec) string {
	var b strings.Builder
	// "table" makes sure there is one to delete: the three lines replace
	// the table in one transaction, or make it.
	b.WriteString("table inet " + Table + "\ndelete table inet " + Table + "\ntable inet " + Table + " {\n")

	split := func(nets []netip.Prefix) (v4, v6 []string) {
		for _, p := range nets {
			if p.Addr().Is4() {
				v4 = append(v4, p.String())
			} else {
				v6 = append(v6, p.String())
			}
		}
		return v4, v6
	}
	allow4, allow6 := split(spec.Allow)
	proxy4, proxy6 := split(spec.Proxies)
	for _, half := range []struct {
		name, typ string
		elems     []string
	}{{setAllow + "4", "ipv4_addr", allow4}, {setAllow + "6", "ipv6_addr", allow6},
		{setProxy + "4", "ipv4_addr", proxy4}, {setProxy + "6", "ipv6_addr", proxy6}} {
		b.WriteString("\tset " + half.name + " {\n\t\ttype " + half.typ + "\n\t\tflags interval\n\t\tauto-merge\n")
		if len(half.elems) > 0 {
			slices.Sort(half.elems)
			b.WriteString("\t\telements = { " + strings.Join(half.elems, ", ") + " }\n")
		}
		b.WriteString("\t}\n")
	}
	for _, set := range timedSets {
		var v4, v6 []string
		for _, e := range spec.Elements[set] {
			s := elemAddr(e.Key) + " timeout " + ttlSeconds(e.TTL)
			if e.Key.Addr().Is4() {
				v4 = append(v4, s)
			} else {
				v6 = append(v6, s)
			}
		}
		for _, half := range []struct {
			name, typ string
			elems     []string
		}{{set + "4", "ipv4_addr", v4}, {set + "6", "ipv6_addr", v6}} {
			b.WriteString("\tset " + half.name + " {\n\t\ttype " + half.typ + "\n\t\tflags timeout\n\t\tsize " + strconv.Itoa(setSize) + "\n")
			if len(half.elems) > 0 {
				slices.Sort(half.elems)
				b.WriteString("\t\telements = { " + strings.Join(half.elems, ", ") + " }\n")
			}
			b.WriteString("\t}\n")
		}
	}

	fmt.Fprintf(&b, "\tchain prerouting {\n\t\ttype filter hook prerouting priority %d; policy accept;\n", chainPriority)
	b.WriteString("\t\tiifname \"lo\" return\n")
	b.WriteString("\t\ticmpv6 type { nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } return\n")
	b.WriteString("\t\tip saddr @" + setAllow + "4 return\n\t\tip6 saddr @" + setAllow + "6 return\n")
	// The exempt addresses and the trusted proxies reach the panel; without
	// its ports known there is nothing they are let through to. The
	// proxies are whole networks (an interval set, not masked to /64).
	if len(spec.PanelPorts) > 0 {
		ports := portSet(spec.PanelPorts)
		b.WriteString("\t\ttcp dport " + ports + " ip saddr @" + setProxy + "4 return\n")
		b.WriteString("\t\ttcp dport " + ports + " ip6 saddr @" + setProxy + "6 return\n")
		b.WriteString("\t\ttcp dport " + ports + " ip saddr @" + setExempt + "4 return\n")
		b.WriteString("\t\ttcp dport " + ports + " ip6 saddr & " + mask64 + " @" + setExempt + "6 return\n")
	}
	// The clients of SSH tunnels to a panel that listens on this machine
	// only reach SSH, the only way to the panel then.
	if len(spec.SSHPorts) > 0 {
		ports := portSet(spec.SSHPorts)
		b.WriteString("\t\ttcp dport " + ports + " ip saddr @" + setExemptSSH + "4 return\n")
		b.WriteString("\t\ttcp dport " + ports + " ip6 saddr & " + mask64 + " @" + setExemptSSH + "6 return\n")
	}
	b.WriteString("\t\tip saddr @" + SetAll + "4 counter drop\n\t\tip6 saddr & " + mask64 + " @" + SetAll + "6 counter drop\n")
	for _, svc := range []struct {
		set   string
		ports []int
	}{{SourceSSH, spec.SSHPorts}, {SourcePanel, spec.PanelPorts}} {
		if len(svc.ports) == 0 {
			continue
		}
		ports := portSet(svc.ports)
		b.WriteString("\t\ttcp dport " + ports + " ip saddr @" + svc.set + "4 counter drop\n")
		b.WriteString("\t\ttcp dport " + ports + " ip6 saddr & " + mask64 + " @" + svc.set + "6 counter drop\n")
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

// putScript sets key in set for ttl whether it is there or not. Adding an
// element that exists keeps its old timeout, and deleting one that does
// not fails the transaction, hence: make sure it is there, delete, add.
func putScript(set string, key netip.Prefix, ttl time.Duration) string {
	target := "inet " + Table + " " + setName(set, key)
	elem := elemAddr(key)
	timed := "{ " + elem + " timeout " + ttlSeconds(ttl) + " }"
	return "add element " + target + " " + timed + "\ndelete element " + target + " { " + elem + " }\nadd element " + target + " " + timed + "\n"
}

// removeScript takes key out of set whether it is there or not.
func removeScript(set string, key netip.Prefix) string {
	target := "inet " + Table + " " + setName(set, key)
	elem := elemAddr(key)
	return "add element " + target + " { " + elem + " timeout 1s }\ndelete element " + target + " { " + elem + " }\n"
}

// Firewall is the table as the engine uses it.
type Firewall interface {
	// Load replaces the table.
	Load(ctx context.Context, spec TableSpec) error
	// Put sets key in a timed set for ttl; Remove takes it out.
	Put(ctx context.Context, set string, key netip.Prefix, ttl time.Duration) error
	Remove(ctx context.Context, set string, key netip.Prefix) error
	// Present reports whether the table is loaded.
	Present(ctx context.Context) bool
	// Delete removes the table, and every ban with it.
	Delete(ctx context.Context) error
}

// NFT is the Firewall that runs nft.
type NFT struct{}

func (NFT) run(ctx context.Context, script string) error {
	_, err := execx.Run(ctx, execx.Cmd{Name: "nft", Args: []string{"-f", "-"}, Stdin: strings.NewReader(script), Timeout: nftTimeout})
	return err
}

func (n NFT) Load(ctx context.Context, spec TableSpec) error { return n.run(ctx, Render(spec)) }

func (n NFT) Put(ctx context.Context, set string, key netip.Prefix, ttl time.Duration) error {
	return n.run(ctx, putScript(set, key, ttl))
}

func (n NFT) Remove(ctx context.Context, set string, key netip.Prefix) error {
	return n.run(ctx, removeScript(set, key))
}

func (NFT) Present(ctx context.Context) bool {
	// Terse: without the sets' elements.
	_, err := execx.Run(ctx, execx.Cmd{Name: "nft", Args: []string{"-t", "list", "table", "inet", Table}, Timeout: nftTimeout})
	return err == nil
}

func (n NFT) Delete(ctx context.Context) error {
	return n.run(ctx, "table inet "+Table+"\ndelete table inet "+Table+"\n")
}
