// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The firewall and Docker (P2 plan 1.5).
//
// Docker publishes a container's port by translating the destination of
// the connections to it (DNAT, in its own NAT rules) to the container's
// address. The connections then go through the host's forward hook, not
// its input hook: ufw's chains, firewalld's zones and Cairn's own input
// chain never see them, and a published port is open to every host. While
// the firewall is on and Docker is on the host, the table inet cairn_docker
// closes that gap the same way for every backend: a new connection that
// came in from another host, was translated, and goes out to one of
// Docker's bridges is let through only when the firewall's rules let in
// the port it was sent to (the original destination port, before Docker
// translated it), from its source; blocked addresses are dropped and
// trusted addresses let through, as on every other port. Anything else
// passes untouched: replies, connections between containers (they come in
// from a bridge), connections of the containers going out, and those of
// this host to its containers (they leave from the output hook and never
// reach the forward hook).
//
// A drop in any table is final, an accept is not: what this table lets
// through still meets Docker's own rules (its FORWARD chain with
// iptables, its docker-bridges tables with its nftables backend), and
// firewalld's. Docker names its bridges docker0 and br-<network ID>; a
// network given a bridge name of its own (com.docker.network.bridge.name)
// is not guarded.
//
// The table is rendered from the same state as the backend's rules, by
// every apply and disable (fwForwarding), so it follows changes, their
// rollback and the firewall being switched on and off; it is loaded at
// boot by cairn-dockerguard.service before Docker starts its containers.
// When Docker comes or goes, ActionFirewallDockerSync (asked by the
// firewall module every minute while the status says the guard is stale)
// brings it up to date.
//
// Port forwards to other hosts: Docker, when it switched IPv4 forwarding
// on itself, sets the policy of iptables' FORWARD chain to DROP, which
// drops the forwarded connections whatever Cairn's tables accept. Cairn
// puts an accept rule for each such forward into Docker's chain for this,
// DOCKER-USER (dockerUserSync): with every apply, and each time Docker
// starts (cairn-docker-forward.service, wanted by docker.service), since
// Docker creates its chains anew at boot. Docker keeps the chain's rules
// when it restarts and when firewalld reloads.

const (
	dockerGuardFile  = "/etc/cairn-firewall/docker.nft"
	dockerGuardTable = "cairn_docker"
	dockerGuardUnit  = "cairn-dockerguard.service"
	// dockerGuardWants is the link "systemctl enable" makes for the unit
	// (WantedBy=sysinit.target).
	dockerGuardWants = "/etc/systemd/system/sysinit.target.wants/" + dockerGuardUnit
	// dockerForwardUnit puts the forwards' rules into DOCKER-USER each time
	// Docker starts; dockerForwardWants is its link (WantedBy=docker.service).
	dockerForwardUnit  = "cairn-docker-forward.service"
	dockerForwardWants = "/etc/systemd/system/docker.service.wants/" + dockerForwardUnit
	iptablesBinary     = "/usr/sbin/iptables"
	dockerUserChain    = "DOCKER-USER"
)

// dockerBridges match the bridges of Docker's networks: docker0, and
// br-<network ID> of the networks made with "docker network create" and by
// Compose.
var dockerBridges = []string{"docker0", "br-*"}

// dockerMarks are what tells that Docker is on the host: its daemon, or
// its default bridge (Docker installed some other way, a snap).
var dockerMarks = []string{"/usr/bin/dockerd", "/usr/sbin/dockerd", "/sys/class/net/docker0"}

// dockerPresent reports whether Docker is on the host (root: a prefix).
func dockerPresent(root string) bool {
	return slices.ContainsFunc(dockerMarks, func(p string) bool { return fileExists(filepath.Join(root, p)) })
}

// errDockerGuardNoNft: nft is not installed, so the guard cannot be put in
// force. Not an error of the change: the firewall's status says so.
var errDockerGuardNoNft = errors.New("nft is not installed: the published ports of containers are not guarded")

// dockerGuardMatch renders the match of a rule's ports and protocol
// against the port a connection was sent to before Docker translated it.
func dockerGuardMatch(r helperapi.FirewallRule) string {
	proto := "meta l4proto 6"
	switch r.Protocol {
	case helperapi.ProtoUDP:
		proto = "meta l4proto 17"
	case helperapi.ProtoBoth:
		// Numbers, as in nftRuleLines (6 = tcp, 17 = udp).
		proto = "meta l4proto { 6, 17 }"
	}
	return proto + " ct original proto-dst " + nftPorts(r.Ports)
}

// dockerGuardLines renders one rule for the published ports: a line per
// address family when it has sources.
func dockerGuardLines(r helperapi.FirewallRule) []string {
	verdict := "accept"
	if r.Action == helperapi.FirewallDeny {
		verdict = "drop"
	}
	tail := dockerGuardMatch(r) + " " + verdict + ` comment "cairn:` + r.ID + `"`
	if len(r.Sources) == 0 {
		return []string{tail}
	}
	v4, v6 := splitSources(r.Sources)
	var lines []string
	if len(v4) > 0 {
		lines = append(lines, "ip saddr { "+strings.Join(v4, ", ")+" } "+tail)
	}
	if len(v6) > 0 {
		lines = append(lines, "ip6 saddr { "+strings.Join(v6, ", ")+" } "+tail)
	}
	return lines
}

// renderDockerGuard renders the table for r: the rules in the order of
// the input chain of renderNft (blocked addresses, trusted ones, deny
// rules, allow rules), then a drop. A port published on a loopback
// address is never let through from another host.
func renderDockerGuard(r fwRender) string {
	allow4, allow6, deny4, deny6 := addressSets(r.Addresses)
	var b strings.Builder
	b.WriteString("#!/usr/sbin/nft -f\n# Managed by Cairn. Change the firewall in the panel instead of editing this file.\n" +
		"# A new connection from another host that Docker translated to a\n" +
		"# container passes only when the firewall lets in the port it was sent to.\n")
	b.WriteString("table inet " + dockerGuardTable + "\ndelete table inet " + dockerGuardTable + "\ntable inet " + dockerGuardTable + " {\n")
	b.WriteString(nftSet("allow4", "ipv4_addr", allow4))
	b.WriteString(nftSet("allow6", "ipv6_addr", allow6))
	b.WriteString(nftSet("deny4", "ipv4_addr", deny4))
	b.WriteString(nftSet("deny6", "ipv6_addr", deny6))
	b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority filter - 5; policy accept;\n")
	from := ""
	for _, br := range dockerBridges {
		from += `iifname != "` + br + `" `
	}
	for _, br := range dockerBridges {
		b.WriteString("\t\tct state new ct status dnat " + from + `oifname "` + br + `" jump published` + "\n")
	}
	b.WriteString("\t}\n\tchain published {\n")
	lines := []string{
		"ct original ip daddr 127.0.0.0/8 drop",
		"ct original ip6 daddr ::1 drop",
		"ip saddr @deny4 drop",
		"ip6 saddr @deny6 drop",
		"ip saddr @allow4 accept",
		"ip6 saddr @allow6 accept",
	}
	for _, action := range []string{helperapi.FirewallDeny, helperapi.FirewallAllow} {
		for _, rule := range r.Rules {
			if rule.Action == action {
				lines = append(lines, dockerGuardLines(rule)...)
			}
		}
	}
	lines = append(lines, "drop")
	for _, l := range lines {
		b.WriteString("\t\t" + l + "\n")
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

// setDockerGuard loads the guard for r (and keeps it loaded at boot), or
// takes it away (r nil). A table that does not pass nft's check leaves the
// one before in place.
func setDockerGuard(ctx context.Context, log io.Writer, root string, r *fwRender) error {
	p := filepath.Join(root, dockerGuardFile)
	nft := filepath.Join(root, nftBinary)
	if r == nil {
		if fileExists(p) {
			_, _ = fmt.Fprintf(log, "Removing %s\n", dockerGuardFile)
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if _, err := os.Lstat(filepath.Join(root, dockerGuardWants)); err == nil && systemdRunning() {
			// Its ExecStop deletes the table.
			if err := runCommand(ctx, log, "systemctl", "disable", "--now", dockerGuardUnit); err != nil {
				return err
			}
		}
		if !fileExists(nft) || !dockerGuardLoaded(ctx) {
			return nil
		}
		return runCommand(ctx, log, nftBinary, "delete", "table", "inet", dockerGuardTable)
	}
	if !fileExists(nft) {
		return errDockerGuardNoNft
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	want := []byte(renderDockerGuard(*r))
	old, oldErr := os.ReadFile(p) //nolint:gosec // G304: a fixed path.
	if oldErr != nil || !bytes.Equal(old, want) {
		_, _ = fmt.Fprintf(log, "Writing %s (published ports of containers)\n", dockerGuardFile)
		if err := writeFileMode(p, want, 0o600); err != nil {
			return err
		}
	}
	put := func() {
		if oldErr == nil {
			_ = writeFileMode(p, old, 0o600)
		} else {
			_ = os.Remove(p)
		}
	}
	if err := runCommand(ctx, log, nftBinary, "-c", "-f", p); err != nil {
		put()
		return err
	}
	if err := runCommand(ctx, log, nftBinary, "-f", p); err != nil {
		put()
		return err
	}
	if _, err := os.Lstat(filepath.Join(root, dockerGuardWants)); err != nil && systemdRunning() {
		return runCommand(ctx, log, "systemctl", "enable", dockerGuardUnit)
	}
	return nil
}

// dockerGuardLoaded reports whether the guard's table is in the kernel.
func dockerGuardLoaded(ctx context.Context) bool {
	out, err := queryCommand(ctx, nftBinary, "list", "tables")
	return err == nil && hasLine(out, "table inet "+dockerGuardTable)
}

// dockerGuardCurrent reports whether the guard on disk is what r renders
// to (r nil: there is none). Without nft there is nothing to bring up to
// date.
func dockerGuardCurrent(root string, r *fwRender) bool {
	data, err := os.ReadFile(filepath.Join(root, dockerGuardFile)) //nolint:gosec // G304: a fixed path.
	if r == nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	if !fileExists(filepath.Join(root, nftBinary)) {
		return true
	}
	return err == nil && string(data) == renderDockerGuard(*r)
}

// dockerGuardFor is the guard r calls for: r while Docker is on the host,
// none otherwise (or without r: the firewall is off).
func (f *Firewall) dockerGuardFor(r *fwRender) *fwRender {
	if r == nil || !dockerPresent(f.Root) {
		return nil
	}
	return r
}

// dockerRules brings what Cairn puts in place for Docker to r, the rules
// the backend has just been given (nil: it was switched off): the guard of
// the published ports, and the port forwards' rules in DOCKER-USER. A
// guard that cannot be put in force for want of nft does not fail the
// change (the status says the ports are not guarded), nor does Docker's
// chain, which is Docker's.
func (f *Firewall) dockerRules(ctx context.Context, log io.Writer, r *fwRender) error {
	err := setDockerGuard(ctx, log, f.Root, f.dockerGuardFor(r))
	if errors.Is(err, errDockerGuardNoNft) {
		_, _ = fmt.Fprintf(log, "Warning: %v.\n", err)
		if f.Log != nil {
			f.Log.Warn("the guard of the containers' published ports is not in force", "err", err)
		}
		err = nil
	}
	var forwards []helperapi.FirewallForward
	if r != nil {
		forwards = r.Forwards
	}
	if uerr := f.dockerUserSync(ctx, log, forwards); uerr != nil {
		_, _ = fmt.Fprintf(log, "Warning: the port forwards' rules in Docker's %s chain could not be updated: %v\n", dockerUserChain, uerr)
		if f.Log != nil {
			f.Log.Warn("updating the port forwards' rules in DOCKER-USER failed", "err", uerr)
		}
	}
	return err
}

// Docker's FORWARD policy ------------------------------------------------------

// dockerUserRule is an accept rule in DOCKER-USER for one protocol of a
// port forward to another host: the connections translated for it, both
// ways (conntrack's tuples, not the packet's addresses). tag is its
// comment, "cairn:<forward id>:<hash of the rule>".
type dockerUserRule struct {
	tag  string
	args []string
}

// dockerUserRules are the rules the forwards to other hosts need.
func dockerUserRules(forwards []helperapi.FirewallForward) []dockerUserRule {
	var out []dockerUserRule
	for _, fw := range forwards {
		if !fw.Remote() {
			continue
		}
		for _, proto := range protocols(fw.Protocol) {
			match := []string{"-p", proto, "-m", "conntrack", "--ctstate", "DNAT", "--ctorigdstport", strconv.Itoa(fw.Port),
				"--ctreplsrc", fw.ToAddress, "--ctreplsrcport", strconv.Itoa(fw.ToPort)}
			sum := sha256.Sum256([]byte(strings.Join(match, " ")))
			tag := ufwTagHead + fw.ID + ":" + hex.EncodeToString(sum[:4])
			out = append(out, dockerUserRule{tag: tag, args: append(match, "-m", "comment", "--comment", tag, "-j", "ACCEPT")})
		}
	}
	return out
}

// dockerUserTags reads the comments of Cairn's rules in DOCKER-USER from
// "iptables -S" ("-A DOCKER-USER ... --comment cairn:f...:1a2b3c4d ..."),
// with the rule's arguments after the chain.
func dockerUserTags(listing string) map[string][]string {
	out := map[string][]string{}
	for _, line := range strings.Split(listing, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "-A" || f[1] != dockerUserChain {
			continue
		}
		for i := 2; i+1 < len(f); i++ {
			if f[i] == "--comment" {
				if tag := strings.Trim(f[i+1], `"`); strings.HasPrefix(tag, ufwTagHead) {
					// iptables quotes the comment (it has colons); the
					// arguments go to it again without a shell.
					args := make([]string, 0, len(f)-2)
					for _, a := range f[2:] {
						args = append(args, strings.Trim(a, `"`))
					}
					out[tag] = args
				}
			}
		}
	}
	return out
}

// dockerUserSync puts the rules of the forwards to other hosts into
// DOCKER-USER and takes Cairn's other rules out of it, and keeps
// cairn-docker-forward.service enabled while there are some. Without
// iptables or the chain (Docker not running with its iptables rules) there
// is nothing to do: Docker creates the chain when it starts, and the unit
// fills it then.
func (f *Firewall) dockerUserSync(ctx context.Context, log io.Writer, forwards []helperapi.FirewallForward) error {
	want := dockerUserRules(forwards)
	if err := f.dockerForwardUnit(ctx, log, len(want) > 0 && dockerPresent(f.Root)); err != nil {
		return err
	}
	if !fileExists(filepath.Join(f.Root, iptablesBinary)) {
		return nil
	}
	listing, err := queryCommand(ctx, iptablesBinary, "-w", "10", "-S", dockerUserChain)
	if err != nil {
		return nil //nolint:nilerr // no DOCKER-USER chain: Docker does not run with iptables
	}
	have := dockerUserTags(listing)
	wanted := map[string]bool{}
	for _, r := range want {
		wanted[r.tag] = true
	}
	for tag, args := range have {
		if wanted[tag] {
			continue
		}
		if err := runCommand(ctx, log, iptablesBinary, append([]string{"-w", "10", "-D", dockerUserChain}, args...)...); err != nil {
			return err
		}
	}
	for _, r := range want {
		if _, ok := have[r.tag]; ok {
			continue
		}
		if err := runCommand(ctx, log, iptablesBinary, append([]string{"-w", "10", "-I", dockerUserChain, "1"}, r.args...)...); err != nil {
			return err
		}
	}
	return nil
}

// dockerForwardUnit enables cairn-docker-forward.service (on) or disables it.
func (f *Firewall) dockerForwardUnit(ctx context.Context, log io.Writer, on bool) error {
	if !systemdRunning() {
		return nil
	}
	_, err := os.Lstat(filepath.Join(f.Root, dockerForwardWants))
	switch {
	case on && err != nil:
		return runCommand(ctx, log, "systemctl", "enable", dockerForwardUnit)
	case !on && err == nil:
		return runCommand(ctx, log, "systemctl", "disable", dockerForwardUnit)
	}
	return nil
}

// DockerForwards puts the rules of the forwards to other hosts into
// DOCKER-USER as the firewall in force has them (none while it is off):
// what cairn-docker-forward.service runs once Docker has started and made
// its chains.
func (f *Firewall) DockerForwards(ctx context.Context, log io.Writer) error {
	unlock, err := f.lock()
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := f.load()
	if err != nil {
		return err
	}
	sys := f.detect(ctx, cfg)
	var forwards []helperapi.FirewallForward
	if sys.conflict == "" && f.active(ctx, &cfg, sys) && f.inForce(ctx, sys) {
		forwards = cfg.Forwards
	}
	return f.dockerUserSync(ctx, log, forwards)
}

// The guard's state -------------------------------------------------------------

// dockerGuardWanted is the guard the firewall in force calls for now (nil:
// none), with whether the state allows telling at all: not while a change
// waits for confirmation, the record is lost or two firewalls run. ssh are
// the SSH ports kept open (sshKept).
func (f *Firewall) dockerGuardWanted(ctx context.Context, cfg fwConfig, sys fwSystem, ssh []int) (*fwRender, bool) {
	if cfg.Pending != nil || cfg.Lost || sys.conflict != "" {
		return nil, false
	}
	if !f.active(ctx, &cfg, sys) || !f.inForce(ctx, sys) {
		return nil, true
	}
	r := f.render(cfg, ssh)
	return f.dockerGuardFor(&r), true
}

// dockerGuardStatus reports the guard for the firewall's status; ssh are
// the SSH ports kept open (sshKept).
func (f *Firewall) dockerGuardStatus(ctx context.Context, cfg fwConfig, sys fwSystem, ssh []int) helperapi.FirewallDockerGuard {
	g := helperapi.FirewallDockerGuard{Docker: dockerPresent(f.Root)}
	for _, r := range cfg.Rules {
		if strings.HasPrefix(r.Owner, helperapi.OwnerDockerPrefix) {
			g.Owned++
		}
	}
	nft := fileExists(filepath.Join(f.Root, nftBinary))
	g.Active = nft && dockerGuardLoaded(ctx)
	want, known := f.dockerGuardWanted(ctx, cfg, sys, ssh)
	if !known {
		return g
	}
	onDisk := fileExists(filepath.Join(f.Root, dockerGuardFile))
	switch {
	case want != nil && !nft:
		g.Reason = helperapi.DockerGuardNoNft
	case want != nil && !onDisk:
		// Docker came, or the guard is new in this version.
		g.Stale = true
	case want != nil && !g.Active:
		// Written but not loaded: the load failed, or the table was taken
		// out of the kernel (nft flush ruleset).
		g.Reason, g.Stale = helperapi.DockerGuardFailed, true
	case want == nil:
		g.Stale = onDisk || g.Active
	}
	return g
}

// dockerNft installs nftables when the guard needs nft and it is missing
// (ufw systems may lack it), while the caller holds the package lock: when
// the firewall is switched on, and when the panel has installed Docker.
func (f *Firewall) dockerNft(ctx context.Context, log io.Writer) error {
	if !dockerPresent(f.Root) || fileExists(filepath.Join(f.Root, nftBinary)) || f.Software == nil || f.Software.Manager == "" {
		return nil
	}
	_, _ = fmt.Fprintln(log, "Installing nftables from the system repositories: the guard of the containers' published ports needs nft.")
	return f.Software.ensureLibraries(ctx, log, []string{"nftables"})
}

// DockerInstalled is the software's hook for a container engine the panel
// has just installed (with the package lock held): nft where the guard
// needs it, and the guard of the published ports at once.
func (f *Firewall) DockerInstalled(ctx context.Context, log io.Writer) {
	if f.ActiveBackend(ctx) != "" {
		if err := f.dockerNft(ctx, log); err != nil {
			_, _ = fmt.Fprintf(log, "Warning: nftables could not be installed: %v\n", err)
		}
	}
	if _, err := f.SyncDockerGuard(ctx, log); err != nil {
		_, _ = fmt.Fprintf(log, "Warning: the firewall's guard of the published ports is not in force: %v\n", err)
	}
}

// SyncDockerGuard brings the guard to what the firewall in force calls for
// when it is not (Docker came or went, the firewall went off outside the
// panel, the table was taken out of the kernel); it reports whether it
// changed anything.
func (f *Firewall) SyncDockerGuard(ctx context.Context, log io.Writer) (bool, error) {
	ctx = context.WithoutCancel(ctx)
	unlock, err := f.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	cfg, err := f.load()
	if err != nil {
		return false, err
	}
	sys := f.detect(ctx, cfg)
	ssh := f.sshKept(ctx, cfg).ports
	if g := f.dockerGuardStatus(ctx, cfg, sys, ssh); !g.Stale {
		return false, nil
	}
	want, _ := f.dockerGuardWanted(ctx, cfg, sys, ssh)
	actx, cancel := detached(ctx, fwApplyLimit)
	defer cancel()
	var out bytes.Buffer
	if err := f.dockerRules(actx, io.MultiWriter(log, &out), want); err != nil {
		return false, applyErr(err, out.String())
	}
	if f.Log != nil {
		f.Log.Info("the guard of the containers' published ports was brought up to date", "in_force", want != nil)
	}
	return true, nil
}
