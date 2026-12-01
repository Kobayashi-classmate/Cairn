// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"crypto/rand"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Random SSH ports ----------------------------------------------------------
//
// The SSH page offers a random port to move SSH to, drawn from 10000-19999:
//
//   - Ports below 1024 are where scanners knock first, and 1024-9999 hold
//     most of the registered and habitual ports of other software (3000,
//     5000, 8000, 8080, 8443, 9000 ...).
//   - 20000-29999 is the range the panel gives apps their ports from, and
//     the installer draws the panel's own port from 20000-60000.
//   - 30000-32767 is Kubernetes' range for node ports, and 32768-60999 the
//     kernel's default range for the local end of outgoing connections: a
//     port an outgoing connection holds cannot be bound by sshd when it
//     restarts.
//
// Within the range, a port is never drawn when:
//
//   - something listens on it (TCP or UDP), or it is the panel's port;
//   - an app has it (one given a port by hand may be outside the apps'
//     range), a layer-4 proxy listens on it or a port forward takes it;
//   - it is an SSH port now, or the new port of a move;
//   - SELinux gives it to another service (sshd could not bind it).
//
// It is drawn only when nothing else is left (which in practice never
// happens) when:
//
//   - common software listens on it by default (sshRandomAvoid), or the
//     system's /etc/services names it;
//   - a rule of the firewall names it (it was opened for something);
//   - the kernel's range for outgoing connections (ip_local_port_range)
//     was set to reach into the range.
//
// The draw only suggests: the port change checks the port again when it is
// made, and the administrator may type any other.
const (
	sshRandomMin = 10000
	sshRandomMax = 19999
)

// sshRandomAvoid are ports in that range that common software uses by
// default.
var sshRandomAvoid = []int{
	10000,        // Webmin
	10050, 10051, // Zabbix agent and server
	10250, 10255, 10256, 10257, 10259, // Kubernetes: kubelet, kube-proxy, controller manager, scheduler
	11211,        // memcached
	11434,        // Ollama
	15672, 15692, // RabbitMQ management and metrics
	16379, // Redis Cluster bus (6379 + 10000)
	16443, // MicroK8s API server
	18083, // EMQX dashboard
	19999, // Netdata
}

// randomPort draws a port to move SSH to (see above).
func (s *SSH) randomPort(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.SSHRandomPort, error) {
	taken, avoided := s.portsTaken(ctx), s.portsAvoided()
	var free, preferred []int
	for p := sshRandomMin; p <= sshRandomMax; p++ {
		if taken[p] {
			continue
		}
		free = append(free, p)
		if !avoided[p] {
			preferred = append(preferred, p)
		}
	}
	if len(preferred) == 0 {
		preferred = free
	}
	if len(preferred) == 0 {
		return helperapi.SSHRandomPort{}, sshErr(helperapi.CodeSSHNoFreePort, map[string]any{"min": sshRandomMin, "max": sshRandomMax})
	}
	i, err := rand.Int(rand.Reader, big.NewInt(int64(len(preferred))))
	if err != nil {
		return helperapi.SSHRandomPort{}, err
	}
	return helperapi.SSHRandomPort{Port: preferred[i.Int64()]}, nil
}

// portsTaken are the ports a random SSH port must never be.
func (s *SSH) portsTaken(ctx context.Context) map[int]bool {
	taken := procPorts(s.Root, false)
	for p := range procPorts(s.Root, true) {
		taken[p] = true
	}
	mark := func(ports ...int) {
		for _, p := range ports {
			taken[p] = true
		}
	}
	mark(sshDetect(ctx, s.Root).Ports...)
	mark(sshStatePorts(s.StateDir)...)
	if s.Firewall != nil {
		mark(s.Firewall.panelPorts()...)
		forwarded, _ := s.Firewall.portsClaimed(sshRandomMin, sshRandomMax)
		for p := range forwarded {
			taken[p] = true
		}
	}
	if s.Sites != nil {
		mark(s.Sites.panelPorts()...)
		mark(s.Sites.appAndStreamPorts()...)
	}
	for p := range selinuxTaken(ctx, s.Root, "ssh_port_t", sshRandomMin, sshRandomMax) {
		taken[p] = true
	}
	return taken
}

// portsAvoided are the ports a random SSH port should not be.
func (s *SSH) portsAvoided() map[int]bool {
	avoided := servicePorts(s.Root)
	for _, p := range sshRandomAvoid {
		avoided[p] = true
	}
	if s.Firewall != nil {
		_, ruled := s.Firewall.portsClaimed(sshRandomMin, sshRandomMax)
		for p := range ruled {
			avoided[p] = true
		}
	}
	if lo, hi, ok := localPortRange(s.Root); ok {
		for p := max(lo, sshRandomMin); p <= min(hi, sshRandomMax); p++ {
			avoided[p] = true
		}
	}
	return avoided
}

// appAndStreamPorts are the ports of the apps and of the layer-4 proxies,
// as last applied.
func (st *Sites) appAndStreamPorts() []int {
	var out []int
	if states, err := st.states(); err == nil {
		for _, s := range states {
			if s.Spec.Type == helperapi.SiteApp && s.Spec.App != nil {
				out = append(out, s.Spec.App.Port)
			}
		}
	}
	if streams, err := st.streamStates(); err == nil {
		for _, s := range streams {
			out = append(out, s.Port)
		}
	}
	return out
}

// servicePorts are the TCP ports the system's /etc/services names.
func servicePorts(root string) map[int]bool {
	out := map[int]bool{}
	data, err := os.ReadFile(filepath.Join(root, "/etc/services")) //nolint:gosec // G304: a fixed system file.
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if port, proto, ok := strings.Cut(f[1], "/"); ok && proto == "tcp" {
			if n, err := strconv.Atoi(port); err == nil {
				out[n] = true
			}
		}
	}
	return out
}

// localPortRange reads the kernel's range for the local ports of outgoing
// connections.
func localPortRange(root string) (lo, hi int, ok bool) {
	data, err := os.ReadFile(filepath.Join(root, "/proc/sys/net/ipv4/ip_local_port_range")) //nolint:gosec // G304: a fixed /proc file.
	if err != nil {
		return 0, 0, false
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return 0, 0, false
	}
	lo, err1 := strconv.Atoi(f[0])
	hi, err2 := strconv.Atoi(f[1])
	return lo, hi, err1 == nil && err2 == nil && lo <= hi
}

// selinuxTaken are the ports in lo-hi that SELinux gives a service of its
// own, other than the one of the port type own (with "ssh_port_t", the
// ports sshd could not bind: a move there is refused, see labelPort).
// Without SELinux, or without semanage to ask, it is empty; an SSH move
// then checks the port once semanage is installed.
func selinuxTaken(ctx context.Context, root, own string, lo, hi int) map[int]bool {
	mode, err := queryCommand(ctx, "getenforce")
	if err != nil || strings.TrimSpace(mode) == "Disabled" || !fileExists(filepath.Join(root, "/usr/sbin/semanage")) {
		return nil
	}
	list, err := queryCommand(ctx, "/usr/sbin/semanage", "port", "-l", "-n")
	if err != nil {
		return nil
	}
	return selinuxOtherPorts(list, own, lo, hi)
}

// selinuxOtherPorts reads "semanage port -l" as selinuxPortType does: the
// TCP ports in lo-hi with a type of their own other than own (a port that
// also has own is its service's; own "" counts every type).
func selinuxOtherPorts(list, own string, lo, hi int) map[int]bool {
	other, ssh := map[int]bool{}, map[int]bool{}
	for _, line := range strings.Split(list, "\n") {
		f := strings.Fields(strings.ReplaceAll(line, ",", " "))
		if len(f) < 3 || f[1] != "tcp" || slices.Contains(genericPortTypes, f[0]) {
			continue
		}
		for _, spec := range f[2:] {
			a, b, ok := helperapi.ParsePortRange(spec)
			if !ok {
				continue
			}
			for p := max(a, lo); p <= min(b, hi); p++ {
				if own != "" && f[0] == own {
					ssh[p] = true
				} else {
					other[p] = true
				}
			}
		}
	}
	for p := range ssh {
		delete(other, p)
	}
	return other
}
