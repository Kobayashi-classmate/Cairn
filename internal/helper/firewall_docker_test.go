// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// dockerSystem stands in for nft, iptables and systemctl on a host with
// Docker, under root.
type dockerSystem struct {
	mu    sync.Mutex
	root  string
	calls []string
	// loaded: the guard's table is in the kernel.
	loaded bool
	// failCheck makes nft's check of a guard with this in it fail.
	failCheck string
	// dockerUser is what "iptables -S DOCKER-USER" prints; noChain: there
	// is no such chain.
	dockerUser string
	noChain    bool
	// dockerActive is what systemd says of docker.service.
	dockerActive string
}

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func fakeDockerSystem(t *testing.T, root string) *dockerSystem {
	t.Helper()
	oldRun, oldQuery, oldSystemd := runCommand, queryCommand, systemdRunning
	t.Cleanup(func() { runCommand, queryCommand, systemdRunning = oldRun, oldQuery, oldSystemd })
	systemdRunning = func() bool { return true }
	for _, p := range []string{nftBinary, iptablesBinary, "/usr/bin/dockerd"} {
		touch(t, filepath.Join(root, p))
	}
	s := &dockerSystem{root: root, dockerActive: "active", noChain: true}
	guard := filepath.Join(root, dockerGuardFile)
	queryCommand = func(_ context.Context, name string, args ...string) (string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		call := strings.TrimSpace(name + " " + strings.Join(args, " "))
		switch call {
		case nftBinary + " list tables":
			if s.loaded {
				return "table inet filter\ntable inet cairn_docker\n", nil
			}
			return "table inet filter\n", nil
		case iptablesBinary + " -w 10 -S DOCKER-USER":
			if s.noChain {
				return "iptables: No chain/target/match by that name.\n", errors.New("exit status 1")
			}
			return s.dockerUser, nil
		case "systemctl is-active docker.service":
			return s.dockerActive + "\n", nil
		}
		return "", nil
	}
	runCommand = func(_ context.Context, _ io.Writer, name string, args ...string) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		call := strings.TrimSpace(name + " " + strings.Join(args, " "))
		s.calls = append(s.calls, call)
		switch call {
		case nftBinary + " -c -f " + guard:
			if data, _ := os.ReadFile(guard); s.failCheck != "" && strings.Contains(string(data), s.failCheck) {
				return errors.New("Error: syntax error")
			}
		case nftBinary + " -f " + guard:
			s.loaded = true
		case nftBinary + " delete table inet " + dockerGuardTable:
			s.loaded = false
		case "systemctl enable " + dockerGuardUnit:
			touch(t, filepath.Join(root, dockerGuardWants))
		case "systemctl disable --now " + dockerGuardUnit:
			_ = os.Remove(filepath.Join(root, dockerGuardWants))
			s.loaded = false
		case "systemctl enable " + dockerForwardUnit:
			touch(t, filepath.Join(root, dockerForwardWants))
		case "systemctl disable " + dockerForwardUnit:
			_ = os.Remove(filepath.Join(root, dockerForwardWants))
		}
		return nil
	}
	return s
}

func (s *dockerSystem) took() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.calls
	s.calls = nil
	return out
}

func (s *dockerSystem) guard(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.root, dockerGuardFile))
	if err != nil {
		return ""
	}
	return string(data)
}

// dockerFirewall is a firewall (ufw, faked) on a host with Docker.
func dockerFirewall(t *testing.T) (*Firewall, *fakeBackend, *dockerSystem) {
	t.Helper()
	f, b := newTestFirewall(t)
	f.Root = t.TempDir()
	s := fakeDockerSystem(t, f.Root)
	// IPv4 forwarding is off: a forward to another host switches it on.
	proc := filepath.Join(f.Root, ipForwardProc)
	touch(t, proc)
	if err := os.WriteFile(proc, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f, b, s
}

func TestRenderDockerGuard(t *testing.T) {
	out := renderDockerGuard(sampleRender())
	for _, want := range []string{
		"table inet cairn_docker\ndelete table inet cairn_docker\ntable inet cairn_docker {",
		"set deny4 {\n\t\ttype ipv4_addr\n\t\tflags interval\n\t\tauto-merge\n\t\telements = { 198.51.100.0/24 }",
		"set allow6 {\n\t\ttype ipv6_addr\n\t\tflags interval\n\t\tauto-merge\n\t\telements = { 2001:db8:1::1 }",
		"type filter hook forward priority filter - 5; policy accept;",
		// From another host (not a Docker bridge), translated, to a bridge.
		`ct state new ct status dnat iifname != "docker0" iifname != "br-*" oifname "docker0" jump published`,
		`ct state new ct status dnat iifname != "docker0" iifname != "br-*" oifname "br-*" jump published`,
		"ct original ip daddr 127.0.0.0/8 drop",
		"ct original ip6 daddr ::1 drop",
		// The port a connection was sent to, not the container's.
		`meta l4proto 6 ct original proto-dst { 22 } accept comment "cairn:ssh"`,
		`meta l4proto 6 ct original proto-dst { 28443 } accept comment "cairn:panel"`,
		`meta l4proto 6 ct original proto-dst { 80, 443 } accept comment "cairn:r000000000000001"`,
		`ip saddr { 10.0.0.0/8 } meta l4proto { 6, 17 } ct original proto-dst { 8000-8100 } accept comment "cairn:r000000000000002"`,
		`ip6 saddr { 2001:db8::/32 } meta l4proto { 6, 17 } ct original proto-dst { 8000-8100 } accept comment "cairn:r000000000000002"`,
		`ip saddr { 192.0.2.1 } meta l4proto 6 ct original proto-dst { 25 } drop comment "cairn:r000000000000003"`,
		"\t\tdrop\n\t}\n}\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// The order of the input chain: blocked, trusted, deny rules, allow
	// rules, then the drop.
	order := []string{"ip saddr @deny4 drop", "ip6 saddr @allow6 accept", "ct original proto-dst { 25 } drop", "proto-dst { 22 } accept",
		"proto-dst { 8000-8100 } accept", "\t\tdrop\n"}
	at := -1
	for _, o := range order {
		i := strings.Index(out, o)
		if i < at {
			t.Fatalf("%q out of order in\n%s", o, out)
		}
		at = i
	}
	udp := renderDockerGuard(fwRender{Rules: []helperapi.FirewallRule{{ID: "r000000000000009", Action: "allow", Protocol: "udp", Ports: []string{"53"}}}})
	if !strings.Contains(udp, `meta l4proto 17 ct original proto-dst { 53 } accept`) || strings.Contains(udp, "elements") {
		t.Fatalf("udp:\n%s", udp)
	}
}

// The guard follows the firewall: it comes with the rules, follows every
// change and its rollback, and goes when the firewall is switched off.
func TestDockerGuardFollowsTheFirewall(t *testing.T) {
	f, _, s := dockerFirewall(t)
	ctx := context.Background()
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	g := s.guard(t)
	if !strings.Contains(g, "proto-dst { 22 } accept") || !strings.Contains(g, "proto-dst { 28443 } accept") {
		t.Fatalf("guard after enable:\n%s", g)
	}
	file := filepath.Join(f.Root, dockerGuardFile)
	calls := strings.Join(s.took(), "\n")
	for _, want := range []string{nftBinary + " -c -f " + file, nftBinary + " -f " + file, "systemctl enable " + dockerGuardUnit} {
		if !strings.Contains(calls, want) {
			t.Fatalf("missing %q in\n%s", want, calls)
		}
	}
	if st := f.Status(ctx); !st.DockerGuard.Docker || !st.DockerGuard.Active || st.DockerGuard.Stale || st.DockerGuard.Reason != "" {
		t.Fatalf("status %+v", st.DockerGuard)
	}

	// A change: in the guard at once; rolled back, gone again.
	ch, err := f.setRule(ctx, fwAdmin, helperapi.FirewallRule{Action: "allow", Protocol: "tcp", Ports: []string{"8080"}})
	if err != nil || ch.Pending == nil {
		t.Fatalf("%+v %v", ch, err)
	}
	if !strings.Contains(s.guard(t), "proto-dst { 8080 } accept") {
		t.Fatalf("guard after the change:\n%s", s.guard(t))
	}
	if err := f.Rollback(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.guard(t), "8080") {
		t.Fatalf("guard after the rollback:\n%s", s.guard(t))
	}
	// The rules in place are current; an older guard is not.
	cfg, _ := f.load()
	r := f.render(cfg, []int{22})
	w := f.backend(helperapi.FirewallUFW).(fwForwarding)
	if !w.current(ctx, r) {
		t.Fatal("not current")
	}
	r2 := r
	r2.Rules = append(slices.Clone(r.Rules), helperapi.FirewallRule{ID: "r00000000000000a", Action: "allow", Protocol: "tcp", Ports: []string{"9"}})
	if w.current(ctx, r2) {
		t.Fatal("current with another rule")
	}

	// Switched off: the guard goes (Docker's default holds).
	s.took()
	if err := f.Disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if fileExists(file) || s.loaded || !slices.Contains(s.took(), "systemctl disable --now "+dockerGuardUnit) {
		t.Fatal("guard left after the firewall went off")
	}
	if st := f.Status(ctx); st.DockerGuard.Active || st.DockerGuard.Stale {
		t.Fatalf("status when off %+v", st.DockerGuard)
	}
}

// Docker coming and going: the status says the guard is stale, and the
// sync brings it up to date.
func TestDockerGuardFollowsDocker(t *testing.T) {
	f, _, s := dockerFirewall(t)
	ctx := context.Background()
	dockerd := filepath.Join(f.Root, "/usr/bin/dockerd")
	_ = os.Remove(dockerd)
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	if s.guard(t) != "" || s.loaded {
		t.Fatal("a guard without Docker")
	}
	if g := f.Status(ctx).DockerGuard; g.Docker || g.Stale {
		t.Fatalf("no Docker: %+v", g)
	}
	touch(t, dockerd)
	if g := f.Status(ctx).DockerGuard; !g.Docker || !g.Stale || g.Active {
		t.Fatalf("Docker came: %+v", g)
	}
	if changed, err := f.SyncDockerGuard(ctx, io.Discard); err != nil || !changed || !s.loaded || s.guard(t) == "" {
		t.Fatalf("sync %v %v", changed, err)
	}
	if changed, err := f.SyncDockerGuard(ctx, io.Discard); err != nil || changed {
		t.Fatalf("second sync %v %v", changed, err)
	}
	// Its table taken out of the kernel (nft flush ruleset): loaded again.
	s.loaded = false
	if g := f.Status(ctx).DockerGuard; !g.Stale || g.Reason != helperapi.DockerGuardFailed {
		t.Fatalf("table gone: %+v", g)
	}
	if changed, err := f.SyncDockerGuard(ctx, io.Discard); err != nil || !changed || !s.loaded {
		t.Fatalf("sync after the flush %v %v", changed, err)
	}
	// Docker went.
	_ = os.Remove(dockerd)
	if g := f.Status(ctx).DockerGuard; !g.Stale {
		t.Fatalf("Docker went: %+v", g)
	}
	if changed, err := f.SyncDockerGuard(ctx, io.Discard); err != nil || !changed || s.loaded || s.guard(t) != "" {
		t.Fatalf("sync after Docker went %v %v", changed, err)
	}
	// A firewall that went off outside the panel takes the guard with it.
	touch(t, dockerd)
	if _, err := f.SyncDockerGuard(ctx, io.Discard); err != nil || !s.loaded {
		t.Fatal(err)
	}
	f.backends[helperapi.FirewallUFW].(*fakeBackend).on = false
	if g := f.Status(ctx).DockerGuard; !g.Stale {
		t.Fatalf("firewall off outside: %+v", g)
	}
	if _, err := f.SyncDockerGuard(ctx, io.Discard); err != nil || s.loaded || s.guard(t) != "" {
		t.Fatalf("sync with the firewall off: %v", err)
	}
}

// A guard nft refuses fails the change, which is undone, and leaves the
// file of before in place.
func TestDockerGuardCheckFailsTheChange(t *testing.T) {
	f, _, s := dockerFirewall(t)
	ctx := context.Background()
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	before := s.guard(t)
	s.failCheck = "8080"
	if _, err := f.setRule(ctx, fwAdmin, helperapi.FirewallRule{Action: "allow", Protocol: "tcp", Ports: []string{"8080"}}); !hasCode(err, helperapi.CodeFirewallApplyFailed) {
		t.Fatalf("change with a refused guard: %v", err)
	}
	if s.guard(t) != before {
		t.Fatalf("guard changed:\n%s", s.guard(t))
	}
	if cfg, _ := f.load(); cfg.Pending != nil || len(cfg.Rules) != 0 {
		t.Fatalf("state %+v", cfg)
	}
}

// Without nft the guard cannot be in force: the change goes through, and
// the status says so.
func TestDockerGuardWithoutNft(t *testing.T) {
	f, _, s := dockerFirewall(t)
	ctx := context.Background()
	_ = os.Remove(filepath.Join(f.Root, nftBinary))
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	if s.guard(t) != "" {
		t.Fatal("a guard without nft")
	}
	if g := f.Status(ctx).DockerGuard; g.Reason != helperapi.DockerGuardNoNft || g.Stale || g.Active {
		t.Fatalf("status %+v", g)
	}
	if changed, err := f.SyncDockerGuard(ctx, io.Discard); err != nil || changed {
		t.Fatalf("sync %v %v", changed, err)
	}
}

func TestDockerUserRules(t *testing.T) {
	rules := dockerUserRules(sampleForwards)
	if len(rules) != 2 {
		t.Fatalf("rules %+v", rules)
	}
	want := "-p udp -m conntrack --ctstate DNAT --ctorigdstport 5353 --ctreplsrc 10.0.0.5 --ctreplsrcport 53 -m comment --comment " + rules[1].tag + " -j ACCEPT"
	if got := strings.Join(rules[1].args, " "); got != want || !strings.HasPrefix(rules[1].tag, "cairn:f000000000000002:") || rules[0].tag == rules[1].tag {
		t.Fatalf("rule %q (%s)", got, rules[1].tag)
	}
	listing := "-N DOCKER-USER\n" +
		`-A DOCKER-USER -p tcp -m conntrack --ctstate DNAT --ctreplsrc 10.0.0.9/32 --ctorigdstport 8091 --ctreplsrcport 80 -m comment --comment "cairn:f000000000000003:0011aabb" -j ACCEPT` + "\n" +
		"-A DOCKER-USER -s 192.0.2.0/24 -j DROP\n-A DOCKER-USER -j RETURN\n"
	tags := dockerUserTags(listing)
	args, ok := tags["cairn:f000000000000003:0011aabb"]
	if len(tags) != 1 || !ok || strings.Join(args, " ") != "-p tcp -m conntrack --ctstate DNAT --ctreplsrc 10.0.0.9/32 --ctorigdstport 8091 --ctreplsrcport 80 -m comment --comment cairn:f000000000000003:0011aabb -j ACCEPT" {
		t.Fatalf("tags %q", tags)
	}
}

// The forwards to other hosts get accept rules in DOCKER-USER: added with
// the forward, taken away with it, the user's own left alone; without the
// chain nothing happens.
func TestDockerUserSync(t *testing.T) {
	f, _, s := dockerFirewall(t)
	ctx := context.Background()
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	s.took()
	// No chain (Docker not running, or its nftables backend): nothing to do
	// but have the unit put the rules in when Docker starts.
	remote := helperapi.FirewallForward{Protocol: "tcp", Port: 8091, ToAddress: "10.0.0.5", ToPort: 80}
	ch, err := f.setForward(ctx, fwAdmin, remote)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	calls := s.took()
	if !slices.Contains(calls, "systemctl enable "+dockerForwardUnit) || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, iptablesBinary) }) {
		t.Fatalf("without the chain: %q", calls)
	}
	// The chain is there (Docker started): the unit's run puts the rule in,
	// and drops an old one of Cairn's; the user's rules stay.
	s.noChain = false
	s.dockerUser = "-N DOCKER-USER\n" +
		`-A DOCKER-USER -p tcp -m conntrack --ctstate DNAT --ctreplsrc 10.0.0.9/32 --ctorigdstport 8095 --ctreplsrcport 80 -m comment --comment "cairn:f000000000000003:0011aabb" -j ACCEPT` + "\n" +
		"-A DOCKER-USER -s 192.0.2.0/24 -j DROP\n-A DOCKER-USER -j RETURN\n"
	if err := f.DockerForwards(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	cfg, _ := f.load()
	rule := dockerUserRules(cfg.Forwards)[0]
	calls = s.took()
	want := []string{
		iptablesBinary + " -w 10 -D DOCKER-USER -p tcp -m conntrack --ctstate DNAT --ctreplsrc 10.0.0.9/32 --ctorigdstport 8095 --ctreplsrcport 80 -m comment --comment cairn:f000000000000003:0011aabb -j ACCEPT",
		iptablesBinary + " -w 10 -I DOCKER-USER 1 " + strings.Join(rule.args, " "),
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
	// In place already: nothing to do.
	s.dockerUser = "-N DOCKER-USER\n-A DOCKER-USER " + strings.ReplaceAll(strings.Join(rule.args, " "), rule.tag, `"`+rule.tag+`"`) + "\n"
	if err := f.DockerForwards(ctx, io.Discard); err != nil || len(s.took()) != 0 {
		t.Fatalf("again: %v", err)
	}
	// The firewall off: the rule and the unit go.
	if err := f.Disable(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	calls = s.took()
	if !slices.Contains(calls, "systemctl disable "+dockerForwardUnit) || !slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, iptablesBinary+" -w 10 -D DOCKER-USER") && strings.Contains(c, rule.tag)
	}) {
		t.Fatalf("off: %q", calls)
	}
}

// sitesAt writes an app site and a stream proxy under root.
func sitesAt(t *testing.T, root string) *Sites {
	t.Helper()
	write := func(p string, v any) {
		data, _ := json.Marshal(v)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, siteStateDir, "shop.json"), helperapi.SiteState{Spec: helperapi.SiteSpec{Code: "shop", Type: helperapi.SiteApp,
		App: &helperapi.AppSpec{Port: 31000}}})
	write(filepath.Join(root, streamStateDir, "dns.json"), helperapi.StreamSpec{Code: "dns", Protocol: "udp", Port: 5300, Upstreams: []string{"10.0.0.5:53"}})
	return &Sites{Root: root}
}

// procListener makes a process (pid, name) listen on a TCP port under root.
func procListener(t *testing.T, root, pid, name string, port int, inode string) {
	t.Helper()
	tcp := filepath.Join(root, "/proc/net/tcp")
	data, _ := os.ReadFile(tcp)
	if len(data) == 0 {
		data = []byte("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n")
	}
	line := "   0: 00000000:" + hexPort(port) + " 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 " + inode + " 1 0000000000000000 100 0 0 10 0\n"
	touch(t, tcp)
	if err := os.WriteFile(tcp, append(data, line...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "/proc", pid, "fd"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:["+inode+"]", filepath.Join(root, "/proc", pid, "fd", "3")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "/proc", pid, "stat"), []byte(pid+" ("+name+") S 1 1 1"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hexPort(p int) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[p>>12&15], digits[p>>8&15], digits[p>>4&15], digits[p&15]})
}

func TestCheckPublish(t *testing.T) {
	f, _ := newTestFirewall(t)
	ctx := context.Background()
	root := t.TempDir()
	// A forward on 8090 (stored while the firewall is off).
	if _, err := f.setForward(ctx, fwAdmin, helperapi.FirewallForward{Protocol: "tcp", Port: 8090, ToPort: 80}); err != nil {
		t.Fatal(err)
	}
	procListener(t, root, "100", "nginx", 8081, "111")
	procListener(t, root, "200", "docker-proxy", 8082, "222")
	df := &DockerFirewall{Firewall: f, Sites: sitesAt(t, root), Root: root}
	pub := func(ip string, port int, proto string) []helperapi.DockerPublish {
		return []helperapi.DockerPublish{{HostIP: ip, HostPort: port, ContainerPort: 80, Protocol: proto}}
	}
	for _, c := range []struct {
		ip    string
		port  int
		proto string
		code  string
		param string
	}{
		{"", 28443, "tcp", helperapi.CodeDockerPortPanel, ""},
		{"127.0.0.1", 28443, "tcp", helperapi.CodeDockerPortPanel, ""},
		{"", 22, "tcp", helperapi.CodeDockerPortSSH, ""},
		{"", 20000, "tcp", helperapi.CodeDockerPortAppRange, ""},
		{"::", 29999, "tcp", helperapi.CodeDockerPortAppRange, ""},
		{"", 31000, "tcp", helperapi.CodeDockerPortApp, "shop"},
		{"", 5300, "udp", helperapi.CodeDockerPortStream, "dns"},
		{"", 8090, "tcp", helperapi.CodeDockerPortForward, ""},
		{"", 8081, "tcp", helperapi.CodeDockerPortInUse, "nginx"},
		{"127.0.0.1", 8081, "tcp", helperapi.CodeDockerPortInUse, "nginx"},
		// Allowed: UDP in the apps' range, SSH's port over UDP, the stream's
		// port over TCP, a port Docker holds itself, a free one.
		{"", 20000, "udp", "", ""},
		{"", 22, "udp", "", ""},
		{"", 5300, "tcp", "", ""},
		{"", 8082, "tcp", "", ""},
		{"", 8083, "tcp", "", ""},
		{"0.0.0.0", 8090, "udp", "", ""},
	} {
		err := df.CheckPublish(ctx, pub(c.ip, c.port, c.proto))
		if c.code == "" {
			if err != nil {
				t.Errorf("%s:%d/%s refused: %v", c.ip, c.port, c.proto, err)
			}
			continue
		}
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != c.code || he.Params["port"] != c.port || he.Params["protocol"] != c.proto {
			t.Errorf("%s:%d/%s: %v, want %s", c.ip, c.port, c.proto, err, c.code)
			continue
		}
		if c.param != "" && he.Params["site"] != c.param && he.Params["stream"] != c.param && he.Params["process"] != c.param {
			t.Errorf("%d: params %v, want %s", c.port, he.Params, c.param)
		}
	}
	// A listener on another address of the host is no conflict.
	procListener(t, root, "300", "app", 8084, "333")
	data, _ := os.ReadFile(filepath.Join(root, "/proc/net/tcp"))
	data = []byte(strings.Replace(string(data), "00000000:"+hexPort(8084), "0100007F:"+hexPort(8084), 1))
	_ = os.WriteFile(filepath.Join(root, "/proc/net/tcp"), data, 0o600)
	if err := df.CheckPublish(ctx, pub("10.0.0.7", 8084, "tcp")); err != nil {
		t.Errorf("another address: %v", err)
	}
	if err := df.CheckPublish(ctx, pub("", 8084, "tcp")); !hasCode(err, helperapi.CodeDockerPortInUse) {
		t.Errorf("all addresses: %v", err)
	}
	// Through the hook of the Docker engine.
	d := &Docker{Ports: df}
	if err := d.CheckPublish(ctx, pub("", 22, "tcp")); !hasCode(err, helperapi.CodeDockerPortSSH) {
		t.Errorf("hook: %v", err)
	}
}

func TestPortSpecs(t *testing.T) {
	if got := portSpecs([]int{8082, 80, 8080, 8081, 443, 80}); !slices.Equal(got, []string{"80", "443", "8080-8082"}) {
		t.Fatalf("%q", got)
	}
	if got := specPorts([]string{"80", "8080-8082"}); !slices.Equal(got, []int{80, 8080, 8081, 8082}) {
		t.Fatalf("%v", got)
	}
}

// The ports a container or project publishes for other hosts are opened by
// managed rules of its own, which keep the sources an administrator set,
// follow the ports and go with the owner.
func TestPublishedRules(t *testing.T) {
	f, b := newTestFirewall(t)
	ctx := context.Background()
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	df := &DockerFirewall{Firewall: f}
	d := &Docker{Ports: df}
	ports := []helperapi.DockerPublish{
		{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"},
		{HostIP: "::", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: 8081, ContainerPort: 81, Protocol: "tcp"},
		{HostPort: 5353, ContainerPort: 53, Protocol: "udp"},
		// This host only: no rule.
		{HostIP: "127.0.0.1", HostPort: 9000, ContainerPort: 9000, Protocol: "tcp"},
	}
	if err := d.OpenPublished(ctx, "docker:container:web", ports); err != nil {
		t.Fatal(err)
	}
	owned := func() []helperapi.FirewallRule {
		var out []helperapi.FirewallRule
		for _, r := range b.last().Rules {
			if r.Owner == "docker:container:web" {
				out = append(out, r)
			}
		}
		return out
	}
	got := owned()
	if len(got) != 2 || got[0].Protocol != "tcp" || !slices.Equal(got[0].Ports, []string{"8080-8081"}) || got[1].Protocol != "udp" ||
		!slices.Equal(got[1].Ports, []string{"5353"}) {
		t.Fatalf("rules %+v", got)
	}
	if cfg, _ := f.load(); cfg.Pending != nil {
		t.Fatal("waits for confirmation")
	}
	// An administrator limits the TCP rule to a network: the sources stay
	// when the ports change, and so does the rule.
	ch, err := f.setRule(ctx, fwAdmin, helperapi.FirewallRule{ID: got[0].ID, Action: "allow", Protocol: "tcp", Ports: got[0].Ports,
		Sources: []string{"10.0.0.0/8"}, Owner: "docker:container:web"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.OpenPublished(ctx, "docker:container:web", ports[:2]); err != nil {
		t.Fatal(err)
	}
	if after := owned(); len(after) != 1 || after[0].ID != got[0].ID || !slices.Equal(after[0].Sources, []string{"10.0.0.0/8"}) ||
		!slices.Equal(after[0].Ports, []string{"8080"}) {
		t.Fatalf("after %+v", after)
	}
	// More than a rule holds: split.
	var many []helperapi.DockerPublish
	for p := 40000; p < 40040; p += 2 {
		many = append(many, helperapi.DockerPublish{HostPort: p, ContainerPort: p, Protocol: "tcp"})
	}
	if err := d.OpenPublished(ctx, "docker:compose:shop", many); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range b.last().Rules {
		if r.Owner == "docker:compose:shop" {
			n++
			if len(r.Ports) > helperapi.FirewallMaxPorts || r.Validate() != nil {
				t.Fatalf("rule %+v", r)
			}
		}
	}
	if n != 2 {
		t.Fatalf("%d rules for 20 ports", n)
	}
	// The owner goes: its rules go.
	if err := d.ClosePublished(ctx, "docker:container:web"); err != nil || len(owned()) != 0 {
		t.Fatalf("closed: %v %+v", err, owned())
	}
	// The user's rules and other owners stay; bad owners are refused.
	if err := df.OpenPublished(ctx, "stream:x", ports); err == nil {
		t.Fatal("another feature's owner")
	}
	for _, bad := range []string{"docker:", "docker:web", "docker:container:", "docker:compose:Shop"} {
		if err := df.ClosePublished(ctx, bad); err == nil {
			t.Fatalf("owner %q taken", bad)
		}
	}
	// Managed rules cannot be deleted from the rules list.
	for _, r := range b.last().Rules {
		if r.Owner == "docker:compose:shop" {
			if _, err := f.deleteRule(ctx, fwAdmin, helperapi.FirewallRef{ID: r.ID}); !hasCode(err, helperapi.CodeFirewallManaged) {
				t.Fatalf("delete: %v", err)
			}
			break
		}
	}
}

func TestDockerExposure(t *testing.T) {
	rules := []helperapi.FirewallRule{
		{ID: "r1", Action: "allow", Protocol: "tcp", Ports: []string{"8080"}, Owner: "docker:container:web"},
		{ID: "r2", Action: "allow", Protocol: "both", Ports: []string{"9000-9100"}, Sources: []string{"10.0.0.0/8"}},
		{ID: "r3", Action: "allow", Protocol: "udp", Ports: []string{"9050"}},
		{ID: "r4", Action: "deny", Protocol: "tcp", Ports: []string{"8081"}, Sources: []string{"192.0.2.1"}},
	}
	for _, c := range []struct {
		ip, proto   string
		port        int
		on, guarded bool
		exposure    string
		rule        string
		managed     bool
	}{
		{"0.0.0.0", "tcp", 8080, true, true, helperapi.DockerExposureOpen, "r1", true},
		{"::", "tcp", 8080, true, true, helperapi.DockerExposureOpen, "r1", true},
		{"127.0.0.1", "tcp", 8080, true, true, helperapi.DockerExposureLocal, "", true},
		{"0.0.0.0", "udp", 8080, true, true, helperapi.DockerExposureClosed, "", false},
		{"0.0.0.0", "tcp", 9050, true, true, helperapi.DockerExposureLimited, "r2", false},
		{"0.0.0.0", "udp", 9050, true, true, helperapi.DockerExposureOpen, "r3", false},
		{"0.0.0.0", "tcp", 8081, true, true, helperapi.DockerExposureClosed, "", false},
		{"0.0.0.0", "tcp", 8081, false, false, helperapi.DockerExposureOff, "", false},
		{"0.0.0.0", "tcp", 8081, true, false, helperapi.DockerExposureUnguarded, "", false},
		{"::1", "tcp", 8081, false, false, helperapi.DockerExposureLocal, "", false},
	} {
		p := helperapi.FirewallDockerPort{HostIP: c.ip, HostPort: c.port, Protocol: c.proto, Owner: "docker:container:web"}
		e, r, m := dockerExposure(p, c.on, c.guarded, rules)
		if e != c.exposure || r != c.rule || m != c.managed {
			t.Errorf("%s %d/%s on=%v guarded=%v: %s %s %v, want %s %s %v", c.ip, c.port, c.proto, c.on, c.guarded, e, r, m, c.exposure, c.rule, c.managed)
		}
	}
}

// fakeEngine answers the container calls the firewall makes.
type fakeEngine struct {
	mu         sync.Mutex
	containers []map[string]any
	inspect    map[string]map[string]any
}

func (e *fakeEngine) serve(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if r.URL.Path == "/containers/json" {
			_ = json.NewEncoder(w).Encode(e.containers)
			return
		}
		name, ok := strings.CutPrefix(r.URL.Path, "/containers/")
		if name, ok2 := strings.CutSuffix(name, "/json"); ok && ok2 {
			if c, ok := e.inspect[name]; ok {
				_ = json.NewEncoder(w).Encode(c)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such container"}`)
			return
		}
		http.NotFound(w, r)
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

func dockerEngineFirewall(t *testing.T) (*Firewall, *DockerFirewall, *fakeEngine, *dockerSystem) {
	t.Helper()
	f, _, s := dockerFirewall(t)
	e := &fakeEngine{
		containers: []map[string]any{
			{"Names": []string{"/web"}, "State": "running", "Labels": map[string]string{},
				"Ports": []map[string]any{{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8095, "Type": "tcp"},
					{"IP": "::", "PrivatePort": 80, "PublicPort": 8095, "Type": "tcp"},
					{"IP": "127.0.0.1", "PrivatePort": 81, "PublicPort": 8097, "Type": "tcp"},
					{"PrivatePort": 9999, "Type": "tcp"}}},
			{"Names": []string{"/shop-db-1"}, "State": "running", "Labels": map[string]string{composeProjectLabel: "shop"},
				"Ports": []map[string]any{{"IP": "0.0.0.0", "PrivatePort": 53, "PublicPort": 5354, "Type": "udp"}}},
		},
		inspect: map[string]map[string]any{
			"web": {"Name": "/web", "Config": map[string]any{"Labels": map[string]string{}},
				"HostConfig": map[string]any{"PortBindings": map[string]any{"80/tcp": []map[string]string{{"HostIp": "", "HostPort": "8095"}},
					"81/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": "8097"}}}},
				"NetworkSettings": map[string]any{"Ports": map[string]any{}}},
			"shop-db-1": {"Name": "/shop-db-1", "Config": map[string]any{"Labels": map[string]string{composeProjectLabel: "shop"}},
				"HostConfig":      map[string]any{"PortBindings": map[string]any{}},
				"NetworkSettings": map[string]any{"Ports": map[string]any{"53/udp": []map[string]string{{"HostIp": "0.0.0.0", "HostPort": "5354"}}}}},
		},
	}
	df := &DockerFirewall{Firewall: f, Docker: &Docker{Socket: e.serve(t), Log: slog.New(slog.DiscardHandler)}, Root: f.Root}
	return f, df, e, s
}

// The firewall page lists the published ports with what the firewall does
// with each, and opens and closes them as changes to confirm.
func TestDockerPortsOpenAndClose(t *testing.T) {
	f, df, _, _ := dockerEngineFirewall(t)
	ctx := context.Background()
	// Off: Docker's default.
	out := df.Ports(ctx)
	if out.Firewall || out.Engine != helperapi.DockerEngineRunning || len(out.Ports) != 4 {
		t.Fatalf("off %+v", out)
	}
	for _, p := range out.Ports {
		want := helperapi.DockerExposureOff
		if p.HostIP == "127.0.0.1" {
			want = helperapi.DockerExposureLocal
		}
		if p.Exposure != want {
			t.Fatalf("off: %+v", p)
		}
	}
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	out = df.Ports(ctx)
	if !out.Firewall || !out.Guard.Active || out.Ports[0].HostPort != 5354 || out.Ports[0].Owner != "docker:compose:shop" || out.Ports[0].Project != "shop" ||
		out.Ports[0].Container != "shop-db-1" || out.Ports[0].Exposure != helperapi.DockerExposureClosed {
		t.Fatalf("on %+v", out)
	}
	// Open web's 8095: a change to confirm, with a rule of web's.
	q := helperapi.FirewallDockerPortRequest{Container: "web", Port: 8095, Protocol: "tcp"}
	ch, err := df.change(ctx, fwAdmin, q, true)
	if err != nil || ch.Pending == nil || ch.Pending.Kind != "docker.open" {
		t.Fatalf("open %+v %v", ch, err)
	}
	if err := f.Confirm(ctx, ch.Pending.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range df.Ports(ctx).Ports {
		if p.HostPort == 8095 && (p.Exposure != helperapi.DockerExposureOpen || !p.Managed || p.Owner != "docker:container:web") {
			t.Fatalf("opened %+v", p)
		}
	}
	// Opened already: nothing to confirm.
	if ch, err := df.change(ctx, fwAdmin, q, true); err != nil || ch.Pending != nil {
		t.Fatalf("again %+v %v", ch, err)
	}
	// A project's container: the project's rule.
	ch, err = df.change(ctx, fwAdmin, helperapi.FirewallDockerPortRequest{Container: "shop-db-1", Port: 5354, Protocol: "udp"}, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Confirm(ctx, ch.Pending.ID)
	cfg, _ := f.load()
	if p := ownedPorts(cfg, "docker:compose:shop"); !slices.Equal(p["udp"], []int{5354}) {
		t.Fatalf("project %+v", p)
	}
	// Not published for other hosts, or not at all, or not there: refused.
	for _, bad := range []helperapi.FirewallDockerPortRequest{{Container: "web", Port: 8097, Protocol: "tcp"},
		{Container: "web", Port: 8095, Protocol: "udp"}, {Container: "gone", Port: 8095, Protocol: "tcp"}} {
		if _, err := df.change(ctx, fwAdmin, bad, true); !hasCode(err, helperapi.CodeFirewallDockerNotPublished) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	// Close: the rule goes, once confirmed.
	ch, err = df.change(ctx, fwAdmin, q, false)
	if err != nil || ch.Pending == nil || ch.Pending.Kind != "docker.close" {
		t.Fatalf("close %+v %v", ch, err)
	}
	_ = f.Confirm(ctx, ch.Pending.ID)
	cfg, _ = f.load()
	if p := ownedPorts(cfg, "docker:container:web"); len(p) != 0 {
		t.Fatalf("closed %+v", p)
	}
	if _, err := df.change(ctx, fwAdmin, q, false); !hasCode(err, helperapi.CodeFirewallNotFound) {
		t.Fatalf("close twice: %v", err)
	}
}

func TestDockerPortsEngineStopped(t *testing.T) {
	_, df, _, s := dockerEngineFirewall(t)
	s.dockerActive = "inactive"
	ctx := context.Background()
	if out := df.Ports(ctx); out.Engine != helperapi.DockerEngineStopped || len(out.Ports) != 0 {
		t.Fatalf("stopped %+v", out)
	}
	if _, err := df.change(ctx, fwAdmin, helperapi.FirewallDockerPortRequest{Container: "web", Port: 8095, Protocol: "tcp"}, true); !hasCode(err, helperapi.CodeDockerUnreachable) {
		t.Fatalf("open while stopped: %v", err)
	}
	if res, err := df.Sync(ctx, io.Discard); err != nil || len(res.Removed) != 0 {
		t.Fatalf("sync while stopped %+v %v", res, err)
	}
}

// The rules of containers and projects that are gone are removed; those
// of containers that exist, stopped or not, of projects with containers
// or a directory of the panel's, stay.
func TestDockerSyncRemovesGoneOwners(t *testing.T) {
	f, df, e, _ := dockerEngineFirewall(t)
	ctx := context.Background()
	if _, err := f.Enable(ctx, fwSetup, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	e.containers = append(e.containers, map[string]any{"Names": []string{"/stopped"}, "State": "exited"})
	if err := os.MkdirAll(filepath.Join(df.Root, DockerProjectsDir, "blog"), 0o750); err != nil {
		t.Fatal(err)
	}
	pub := []helperapi.DockerPublish{{HostPort: 8100, ContainerPort: 80, Protocol: "tcp"}}
	// A container's owner and a project's are told apart: no container is
	// named shop, no project web.
	for _, owner := range []string{"docker:container:web", "docker:container:stopped", "docker:compose:shop", "docker:compose:blog",
		"docker:container:gone", "docker:compose:old-project", "docker:container:shop", "docker:compose:web"} {
		if err := df.OpenPublished(ctx, owner, pub); err != nil {
			t.Fatal(err)
		}
	}
	if g := f.Status(ctx).DockerGuard; g.Owned != 8 {
		t.Fatalf("owned %d", g.Owned)
	}
	res, err := df.Sync(ctx, io.Discard)
	gone := []string{"docker:container:gone", "docker:compose:old-project", "docker:container:shop", "docker:compose:web"}
	if err != nil || !slices.Equal(res.Removed, gone) || res.Guard {
		t.Fatalf("sync %+v %v", res, err)
	}
	cfg, _ := f.load()
	for _, r := range cfg.Rules {
		if slices.Contains(gone, r.Owner) {
			t.Fatalf("left %+v", r)
		}
	}
	if g := f.Status(ctx).DockerGuard; g.Owned != 4 {
		t.Fatalf("owned after %d", g.Owned)
	}
	if res, err := df.Sync(ctx, io.Discard); err != nil || len(res.Removed) != 0 {
		t.Fatalf("again %+v %v", res, err)
	}
}

func TestValidDockerOwner(t *testing.T) {
	for _, ok := range []string{"docker:container:web", "docker:compose:shop_1", "docker:container:My.app-2", "docker:compose:web"} {
		if !helperapi.ValidDockerOwner(ok) || (helperapi.FirewallRule{Action: "allow", Protocol: "tcp", Ports: []string{"80"}, Owner: ok}).Validate() != nil {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"docker:", "docker:web", "docker:container:", "docker:container:/x", "docker:compose:My.app", "docker:compose:-x",
		"dock:container:web", "docker:volume:x"} {
		if helperapi.ValidDockerOwner(bad) {
			t.Errorf("%q taken", bad)
		}
	}
	if helperapi.DockerOwner("web", "") != "docker:container:web" || helperapi.DockerOwner("shop-db-1", "shop") != "docker:compose:shop" {
		t.Fatal("owner")
	}
	if name, project, ok := helperapi.ParseDockerOwner("docker:compose:shop"); !ok || !project || name != "shop" {
		t.Fatal("parse")
	}
}

// Where Docker is and nft is not (ufw systems), switching the firewall on
// and installing Docker through the panel install nftables for the guard.
func TestDockerGuardInstallsNft(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	fs := &fakeSystem{}
	fs.use(t)
	s, _, _ := softwareFor(t, cat, "ubuntu-24.04", noble, "apt")
	f := &Firewall{StateDir: t.TempDir(), Root: t.TempDir(), Software: s}
	var log strings.Builder
	if err := f.dockerNft(context.Background(), &log); err != nil || len(fs.cmds) != 0 {
		t.Fatalf("without Docker: %v %q", err, fs.cmds)
	}
	touch(t, filepath.Join(f.Root, "/usr/bin/dockerd"))
	if err := f.dockerNft(context.Background(), &log); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(fs.cmds, func(c string) bool { return strings.HasPrefix(c, "apt-get install") && strings.Contains(c, "nftables") }) {
		t.Fatalf("nftables not installed: %q\n%s", fs.cmds, log.String())
	}
	fs.cmds = nil
	touch(t, filepath.Join(f.Root, nftBinary))
	if err := f.dockerNft(context.Background(), &log); err != nil || len(fs.cmds) != 0 {
		t.Fatalf("with nft: %v %q", err, fs.cmds)
	}
}
