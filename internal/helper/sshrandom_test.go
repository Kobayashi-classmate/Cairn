// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// randomSSH is a system where every port of the random range is listened on
// except free; the firewall is on, with a forward on 13000 and a rule for
// 15000, an app has 11000 (outside the apps' range, set by hand) and a
// layer-4 proxy 12000. Commands answer as run says (nil: as on a system
// without SELinux).
func randomSSH(t *testing.T, free []int, run func(name string, args ...string) (string, error)) *SSH {
	t.Helper()
	oldQuery, oldSSH := queryCommand, sshDetect
	t.Cleanup(func() { queryCommand, sshDetect = oldQuery, oldSSH })
	if run == nil {
		run = func(string, ...string) (string, error) { return "", os.ErrNotExist }
	}
	queryCommand = func(_ context.Context, name string, args ...string) (string, error) { return run(name, args...) }
	root := t.TempDir()
	write := func(p, data string) {
		t.Helper()
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var tcp strings.Builder
	tcp.WriteString("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n")
	for p := sshRandomMin; p <= sshRandomMax; p++ {
		if !slices.Contains(free, p) {
			fmt.Fprintf(&tcp, "   0: 00000000:%04X 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1\n", p)
		}
	}
	write("/proc/net/tcp", tcp.String())
	write("/proc/net/udp", "  sl  local_address rem_address   st\n")
	spec, _ := json.Marshal(helperapi.SiteState{Spec: helperapi.SiteSpec{Code: "api", Type: helperapi.SiteApp, App: &helperapi.AppSpec{Port: 11000}}})
	write(filepath.Join(siteStateDir, "api.json"), string(spec))
	stream, _ := json.Marshal(helperapi.StreamSpec{Code: "game", Protocol: helperapi.StreamTCP, Port: 12000})
	write(filepath.Join(streamStateDir, "game.json"), string(stream))

	f, _ := enabledTestFirewall(t)
	cfg, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Forwards = []helperapi.FirewallForward{{ID: "f000000000000001", Protocol: helperapi.ProtoTCP, Port: 13000, ToPort: 80}}
	cfg.Rules = []helperapi.FirewallRule{{ID: "r000000000000001", Action: helperapi.FirewallAllow, Protocol: helperapi.ProtoTCP,
		Ports: []string{"14990-15000"}}}
	if err := f.save(cfg); err != nil {
		t.Fatal(err)
	}
	sshDetect = func(context.Context, string) sshEndpoints {
		return sshEndpoints{Ports: []int{22, 14000}, Installed: true}
	}
	return &SSH{StateDir: t.TempDir(), Root: root, Firewall: f, Sites: &Sites{Root: root, PanelPort: 16000}}
}

func drawPorts(t *testing.T, s *SSH, times int) []int {
	t.Helper()
	var out []int
	for range times {
		got, err := s.randomPort(context.Background(), helperapi.Caller{}, helperapi.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(out, got.Port) {
			out = append(out, got.Port)
		}
	}
	slices.Sort(out)
	return out
}

// The ports of apps, proxies, forwards, SSH and the panel are never drawn,
// nor ports SELinux gives another service.
func TestSSHRandomPortLeavesTakenPortsOut(t *testing.T) {
	semanage := func(name string, _ ...string) (string, error) {
		switch name {
		case "getenforce":
			return "Enforcing\n", nil
		case "/usr/sbin/semanage":
			return "ssh_port_t   tcp   22, 17500\nzabbix_port_t   tcp   10051, 17000-17999\nunreserved_port_t   tcp   1024-32767\n", nil
		}
		return "", os.ErrNotExist
	}
	s := randomSSH(t, []int{11000, 12000, 13000, 14000, 16000, 17200, 17500, 18000}, semanage)
	if err := os.MkdirAll(filepath.Join(s.Root, "/usr/sbin"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "/usr/sbin/semanage"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := drawPorts(t, s, 40); !slices.Equal(got, []int{17500, 18000}) {
		t.Fatalf("drawn %v", got)
	}
}

// Ports common software uses, the system names, a rule opens or the kernel
// uses for outgoing connections are left out while others are free, and
// drawn when nothing else is.
func TestSSHRandomPortPrefersQuietPorts(t *testing.T) {
	s := randomSSH(t, []int{10050, 14995, 15500, 16379, 17777, 19000}, nil)
	if err := os.MkdirAll(filepath.Join(s.Root, "/etc"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "/etc/services"), []byte("# names\nfoo\t\t17777/tcp\t# a service\nbar 19000/udp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.Root, "/proc/sys/net/ipv4"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "/proc/sys/net/ipv4/ip_local_port_range"), []byte("15000\t15999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := drawPorts(t, s, 20); !slices.Equal(got, []int{19000}) {
		t.Fatalf("drawn %v", got)
	}

	s = randomSSH(t, []int{10050, 14995, 16379}, nil)
	if got := drawPorts(t, s, 40); !slices.Equal(got, []int{10050, 14995, 16379}) {
		t.Fatalf("drawn without a quiet port %v", got)
	}
}

func TestSSHRandomPortNoneFree(t *testing.T) {
	s := randomSSH(t, []int{11000, 12000, 13000, 14000, 16000}, nil)
	if _, err := s.randomPort(context.Background(), helperapi.Caller{}, helperapi.Empty{}); !hasCode(err, helperapi.CodeSSHNoFreePort) {
		t.Fatalf("got %v", err)
	}
}

func TestSelinuxOtherPorts(t *testing.T) {
	list := "http_port_t tcp 80, 10080-10082\nssh_port_t tcp 10081\nfoo_port_t udp 10090\nunreserved_port_t tcp 1024-32767\nbar_port_t tcp 9999-10000\n"
	got := selinuxOtherPorts(list, "ssh_port_t", 10000, 10100)
	var ports []int
	for p := range got {
		ports = append(ports, p)
	}
	slices.Sort(ports)
	if !slices.Equal(ports, []int{10000, 10080, 10082}) {
		t.Fatalf("got %v", ports)
	}
}
