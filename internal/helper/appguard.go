// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The port guard. nginx sends an app site's requests to 127.0.0.1 on
// the app's port, and while the app restarts, whatever listens there first
// gets them. systemd keeps the sites' code off the apps' ports (the app
// units' SocketBindAllow, siteBindDeny, fpmPortsConf), but only where it
// is built with its BPF framework, which Debian 12, Ubuntu 22.04 and 24.04
// and EL 9 lack. The guard holds everywhere: Cairn's nftables table
// cairn_appguard refuses a connection to an app's port when the socket
// that would take it is not in the app's control group.
//
// The rules name a slice of the app's own (cairn-app-<code>.slice in
// cairn.slice/cairn-app.slice), not its service: nft turns the path into
// the control group's number when it loads them, and systemd makes a
// service's group anew at every start, while a slice keeps its group as
// long as it is active. cairn-appguard.service, which loads the table at
// boot, wants the slices (a drop-in written here), so they are active from
// then on.
//
// Only a connection's first packet is checked, and only against a full
// socket, the listener that would take the connection: the last packet of
// the handshake meets the half-open connection's request socket, and a new
// connection from a port whose last one is in TIME_WAIT on the app's side
// meets that socket. Neither belongs to a control group, and refusing them
// would refuse the app's own connections. Where nothing listens, the
// kernel refuses the connection itself. A refused connection is reset, so
// that nginx answers 502 at once.
//
// The table is no part of the firewall: it is the same with every backend,
// and in force with the firewall switched off.
//
// The panel's own port is guarded the same way, to cairn-web's slice
// (cairn-panel.slice, named in its packaged unit and wanted by the guard's):
// while cairn-web restarts (an online update, a restart by hand), a site's
// code listening there could pose as the panel with a certificate of its
// own. The rule never keeps the panel itself out for longer than a start
// of cairn-web: it is there only while systemd runs cairn-web in that
// slice, or has it stopped with its unit loaded in it (it starts there
// again); and cairn-web, once started, has the helper bring the guard up to
// date (panel.guard), which drops the rule if cairn-web runs elsewhere and
// loads a slice made anew by its number. systemd's SocketBindDeny on the
// panel's port (fpmPortsConf, siteBindDeny) only helps: after a
// daemon-reload, systemd 257 no longer applies it to a running service
// until that restarts. While a move of the panel to another port waits for
// confirmation, both ports are the panel's and both are guarded.

const (
	appGuardFile   = "/etc/cairn-firewall/appguard.nft"
	appGuardTable  = "cairn_appguard"
	appGuardUnit   = "cairn-appguard.service"
	appGuardDropIn = "/etc/systemd/system/cairn-appguard.service.d/cairn-slices.conf"
	// appGuardWants is the link "systemctl enable" makes for the unit
	// (WantedBy=sysinit.target).
	appGuardWants = "/etc/systemd/system/sysinit.target.wants/cairn-appguard.service"
	// appSliceParent holds the apps' slices: cairn-app.slice in cairn.slice.
	appSliceParent = "cairn.slice/cairn-app.slice"
	// panelSlice is cairn-web's slice (its packaged unit's Slice=), in
	// cairn.slice; panelChain is the table's chain for the panel's port.
	panelSlice      = "cairn-panel.slice"
	panelSliceGroup = "cairn.slice/" + panelSlice
	panelChain      = "panel"
	cgroupMount     = "/sys/fs/cgroup"
	// appGuardNesting is how many levels of control groups above a
	// container's own the rules allow for (guardLevels).
	appGuardNesting = 8
	// The levels of the apps' slices and of the panel's in the control
	// group tree of a host.
	appSliceLevel   = 3
	panelSliceLevel = 2
)

// unitNameEscape escapes s for a part of a unit name as systemd-escape
// does: "/" becomes "-", and "-", "\", a leading "." and every byte outside
// [A-Za-z0-9:_.] become \xNN. In a slice's name a "-" makes a level of the
// hierarchy (a-b.slice is in a.slice), so a site code's dashes are escaped.
func unitNameEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '/':
			b.WriteByte('-')
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == ':', c == '_', c == '.' && i > 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	return b.String()
}

// appSlice is the slice an app's service runs in.
func appSlice(code string) string { return "cairn-app-" + unitNameEscape(code) + ".slice" }

// appSliceGroup is that slice's control group, below the cgroup mount.
func appSliceGroup(code string) string { return appSliceParent + "/" + appSlice(code) }

// inSlice reports whether a control group, as systemd names it
// (ControlGroup), is in the slice whose group is slice.
func inSlice(slice, group string) bool {
	return strings.HasPrefix(group, "/"+slice+"/")
}

// inAppSlice reports whether a control group is in the app's slice.
func inAppSlice(code, group string) bool { return inSlice(appSliceGroup(code), group) }

// appGuardChain names an app's chain in the table. Site codes are made of
// lowercase letters, digits and dashes, never an underscore.
func appGuardChain(code string) string { return "app_" + strings.ReplaceAll(code, "-", "_") }

// nested reports whether the cgroup mount's root is not the tree's: the
// root of a container's cgroup namespace has cgroup.events, which the real
// root lacks.
func (st *Sites) nested() bool {
	_, err := os.Stat(st.path(cgroupMount + "/cgroup.events"))
	return err == nil
}

// guardLevels are the levels of the control group tree at which the rules
// look for a slice that is at level base on a host (3 for an app's:
// cairn.slice, cairn-app.slice, the app's; 2 for the panel's). In a
// container whose cgroup namespace begins below the tree's root, the kernel
// counts the levels from the namespace's root or, depending on its version,
// from the real root the container does not see: the rules look further
// down as well. The group at a level is the slice itself or another (their
// numbers are unique), so no level lets in a process outside the slice.
func guardLevels(base int, nested bool) []int {
	if !nested {
		return []int{base}
	}
	levels := make([]int, 0, appGuardNesting+1)
	for l := base; l <= base+appGuardNesting; l++ {
		levels = append(levels, l)
	}
	return levels
}

// guardedPort is a port the table guards: a connection to it reaches only
// a listener in the slice whose control group is group, at level on a host.
type guardedPort struct {
	port  int
	chain string
	group string
	level int
}

// appGuardPort is an app's guardedPort.
func appGuardPort(code string, port int) guardedPort {
	return guardedPort{port: port, chain: appGuardChain(code), group: appSliceGroup(code), level: appSliceLevel}
}

// panelGuardPort is the panel's guardedPort.
func panelGuardPort(port int) guardedPort {
	return guardedPort{port: port, chain: panelChain, group: panelSliceGroup, level: panelSliceLevel}
}

// renderAppGuard renders the table for ports, in order. nft replaces the
// table whole, in one transaction, when it loads the file.
func renderAppGuard(ports []guardedPort, nested bool) string {
	var b strings.Builder
	b.WriteString("#!/usr/sbin/nft -f\n# " + siteManaged + "\n" +
		"# A connection to the panel's port or an app site's is refused unless\n" +
		"# the panel or the app, in its own slice, would take it. Its first\n" +
		"# packet is checked, against the listening socket: \"socket mark\" is\n" +
		"# read from full sockets only, not from half-open connections or those\n" +
		"# in TIME_WAIT, which pass.\n")
	b.WriteString("table inet " + appGuardTable + "\ndelete table inet " + appGuardTable + "\n")
	b.WriteString("table inet " + appGuardTable + " {\n\tchain input {\n\t\ttype filter hook input priority filter - 20; policy accept;\n")
	for _, p := range ports {
		b.WriteString("\t\ttcp flags & (fin | syn | rst | ack) == syn tcp dport " + strconv.Itoa(p.port) + " jump " + p.chain + "\n")
	}
	b.WriteString("\t}\n")
	written := map[string]bool{}
	for _, p := range ports {
		// The panel's two ports while it moves share its chain.
		if written[p.chain] {
			continue
		}
		written[p.chain] = true
		b.WriteString("\tchain " + p.chain + " {\n")
		for _, l := range guardLevels(p.level, nested) {
			b.WriteString("\t\tsocket cgroupv2 level " + strconv.Itoa(l) + " \"" + p.group + "\" return\n")
		}
		b.WriteString("\t\tsocket mark >= 0 reject with tcp reset\n\t}\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// renderAppGuardDropIn renders the drop-in of the guard's unit that wants
// the apps' slices.
func renderAppGuardDropIn(codes []string) string {
	slices := make([]string, len(codes))
	for i, c := range codes {
		slices[i] = appSlice(c)
	}
	s := strings.Join(slices, " ")
	return "# " + siteManaged + "\n" +
		"# The apps' slices, whose control groups the port guard's rules name:\n" +
		"# active from boot on, they keep the groups the rules were loaded with.\n" +
		"[Unit]\nWants=" + s + "\nAfter=" + s + "\n"
}

// guardApps brings the port guard to the apps after one changed (and to
// cairn-web after it started). A guard that cannot be put in force does not
// fail the change: the app's status says that its port is not guarded, the
// overview that the panel's is not, and the logs say why.
func (st *Sites) guardApps(ctx context.Context, log io.Writer) {
	err := st.applyAppGuard(ctx, log)
	if err == nil {
		return
	}
	_, _ = fmt.Fprintf(log, "Warning: the port guard of the panel and the apps is not in force: %v\n", err)
	if st.Log != nil {
		st.Log.Warn("port guard not in force", "err", err)
	}
}

// guardPanel implements panel.guard: cairn-web has started, maybe in a
// slice made anew or in another place than before.
func (st *Sites) guardPanel(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty, log io.Writer) (any, error) {
	st.guardApps(ctx, log)
	return st.PanelGuardStatus(ctx), nil
}

// applyAppGuard brings the port guard to the panel's port and the app sites
// applied now: the drop-in with the apps' slices, and the table with the
// panel and every app that runs in its slice or is stopped there. When the
// table cannot be loaded, none is left in force: the rules of before could
// refuse the connections of an app that has taken another one's port since.
func (st *Sites) applyAppGuard(ctx context.Context, log io.Writer) error {
	if !systemdRunning() {
		return nil
	}
	states, err := st.states()
	if err != nil {
		return err
	}
	var codes []string
	for code, s := range states {
		if s.Spec.Type == helperapi.SiteApp && s.Spec.App != nil {
			codes = append(codes, code)
		}
	}
	sort.Strings(codes)
	changed, err := st.writeAppGuardDropIn(log, codes)
	if err != nil {
		return err
	}
	if changed {
		if err := runCommand(ctx, log, "systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	ports, err := st.portsToGuard(ctx, log, states, codes)
	switch {
	case err == nil && len(ports) == 0:
		return st.dropAppGuard(ctx, log)
	case err == nil:
		err = st.loadAppGuard(ctx, log, ports)
	}
	if err != nil {
		if derr := st.dropAppGuard(ctx, log); derr != nil {
			_, _ = fmt.Fprintf(log, "Warning: the earlier port guard could not be taken away: %v\n", derr)
		}
		return err
	}
	return nil
}

// writeAppGuardDropIn writes the drop-in for the apps (none: no drop-in);
// it reports whether it changed.
func (st *Sites) writeAppGuardDropIn(log io.Writer, codes []string) (bool, error) {
	p := st.path(appGuardDropIn)
	have, err := os.ReadFile(p) //nolint:gosec // G304: a fixed path.
	if len(codes) == 0 {
		if err != nil {
			return false, nil
		}
		_, _ = fmt.Fprintf(log, "Removing %s\n", appGuardDropIn)
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		return true, nil
	}
	want := []byte(renderAppGuardDropIn(codes))
	if err == nil && bytes.Equal(have, want) {
		return false, nil
	}
	_, _ = fmt.Fprintf(log, "Writing %s\n", appGuardDropIn)
	return true, writeFile(p, want)
}

// validPort reports whether p is a TCP port.
func validPort(p int) bool { return p >= 1 && p <= 65535 }

// portsToGuard starts the slices (a reload of the guard's unit does not
// start what it wants) and returns the ports the table can guard: the
// panel's first, then the apps'. A service that still runs where an earlier
// version started it is left out until it restarts, and so is one whose
// unit systemd has not loaded with its slice: the table would refuse its
// own connections. The panel's port is left out while it is not known.
func (st *Sites) portsToGuard(ctx context.Context, log io.Writer, states map[string]helperapi.SiteState, codes []string) ([]guardedPort, error) {
	panel := st.panelPorts()
	if len(panel) == 0 {
		_, _ = fmt.Fprintf(log, "The panel's port is not guarded: the helper does not know it.\n")
	}
	if len(panel) == 0 && len(codes) == 0 {
		return nil, nil
	}
	args := []string{"start"}
	owners := map[int]int{}
	if len(panel) > 0 {
		args = append(args, panelSlice)
		for _, p := range panel {
			owners[p]++
		}
	}
	for _, c := range codes {
		args = append(args, appSlice(c))
		owners[states[c].Spec.App.Port]++
	}
	if err := runCommand(ctx, log, "systemctl", args...); err != nil {
		return nil, err
	}
	var ports []guardedPort
	if len(panel) > 0 {
		placed, asked := "", false
		for _, port := range panel {
			why := "an app has the same port"
			if owners[port] == 1 {
				if !asked {
					placed, asked = st.unguarded(ctx, panelUnit, panelSlice, panelSliceGroup), true
				}
				why = placed
			}
			if why == "" {
				ports = append(ports, panelGuardPort(port))
			} else {
				_, _ = fmt.Fprintf(log, "The panel's port (%d) is not guarded: %s.\n", port, why)
			}
		}
	}
	for _, code := range codes {
		port := states[code].Spec.App.Port
		why := "another app or the panel has the same port"
		if owners[port] == 1 {
			why = st.unguarded(ctx, appUnit(code), appSlice(code), appSliceGroup(code))
		}
		if why != "" {
			_, _ = fmt.Fprintf(log, "The port of app %s (%d) is not guarded: %s.\n", code, port, why)
			continue
		}
		ports = append(ports, appGuardPort(code, port))
	}
	return ports, nil
}

// unguarded says why the table cannot guard the port of the service unit,
// whose slice is slice with the control group group, now; or "".
func (st *Sites) unguarded(ctx context.Context, unit, slice, group string) string {
	loaded, running, err := unitPlacement(ctx, unit)
	switch {
	case err != nil:
		return "systemd does not say where it runs (" + err.Error() + ")"
	case loaded != slice:
		// It would start outside its slice and be refused.
		return "systemd has not loaded its unit with its slice"
	case running != "" && !inSlice(group, running):
		return "it runs outside its slice until it restarts"
	}
	if info, err := os.Stat(st.path(cgroupMount + "/" + group)); err != nil || !info.IsDir() {
		return "its slice has no control group in " + cgroupMount
	}
	return ""
}

// unitPlacement reads the slice systemd has a unit in and the control
// group its processes run in (empty while it is stopped).
func unitPlacement(ctx context.Context, unit string) (slice, group string, err error) {
	out, err := queryCommand(ctx, "systemctl", "show", unit, "--property=Slice,ControlGroup")
	if err != nil {
		return "", "", err
	}
	for _, l := range strings.Split(out, "\n") {
		switch k, v, _ := strings.Cut(strings.TrimSpace(l), "="); k {
		case "Slice":
			slice = v
		case "ControlGroup":
			group = v
		}
	}
	return slice, group, nil
}

// loadAppGuard writes the table for ports, checks it and has the guard's
// unit load it (and at every boot).
func (st *Sites) loadAppGuard(ctx context.Context, log io.Writer, ports []guardedPort) error {
	if !fileExists(st.path(nftBinary)) {
		return errors.New("nft is not installed")
	}
	p := st.path(appGuardFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	want := []byte(renderAppGuard(ports, st.nested()))
	if have, err := os.ReadFile(p); err != nil || !bytes.Equal(have, want) { //nolint:gosec // G304: a fixed path.
		_, _ = fmt.Fprintf(log, "Writing %s\n", appGuardFile)
		if err := writeFileMode(p, want, 0o600); err != nil {
			return err
		}
	}
	// A kernel or an nft too old for the matches (socket cgroupv2 came
	// with Linux 5.13) fails the check, which loads nothing.
	if err := runCommand(ctx, log, nftBinary, "-c", "-f", p); err != nil {
		return err
	}
	if _, err := os.Lstat(st.path(appGuardWants)); err != nil {
		if err := runCommand(ctx, log, "systemctl", "enable", appGuardUnit); err != nil {
			return err
		}
	}
	// Loaded again even when the file is unchanged: a slice started anew
	// has another control group.
	return runCommand(ctx, log, "systemctl", "reload-or-restart", appGuardUnit)
}

// dropAppGuard takes the guard away: no file to load at boot, the unit
// disabled and stopped, and the table out of the kernel.
func (st *Sites) dropAppGuard(ctx context.Context, log io.Writer) error {
	p := st.path(appGuardFile)
	if _, err := os.Stat(p); err == nil {
		_, _ = fmt.Fprintf(log, "Removing %s\n", appGuardFile)
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if _, err := os.Lstat(st.path(appGuardWants)); err == nil {
		// Its ExecStop deletes the table.
		if err := runCommand(ctx, log, "systemctl", "disable", "--now", appGuardUnit); err != nil {
			return err
		}
	}
	if !fileExists(st.path(nftBinary)) {
		return nil
	}
	out, err := queryCommand(ctx, nftBinary, "list", "tables")
	if err != nil || !hasLine(out, "table inet "+appGuardTable) {
		return nil
	}
	return runCommand(ctx, log, nftBinary, "delete", "table", "inet", appGuardTable)
}

// hasLine reports whether text has line, ignoring surrounding spaces.
func hasLine(text, line string) bool {
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

// portGuard reports what keeps other sites' code off an app's port, given
// where systemd has the app: its unit's slice and its processes' control
// group.
func (st *Sites) portGuard(ctx context.Context, code, slice, group string) helperapi.AppPortGuard {
	g := helperapi.AppPortGuard{SocketBind: socketBindWorks(ctx)}
	switch {
	case !fileExists(st.path(nftBinary)):
		g.Reason = helperapi.AppGuardNoNft
		return g
	case group != "" && !inAppSlice(code, group):
		// A restart moves it in only when systemd has loaded its unit
		// with its slice.
		if slice == appSlice(code) {
			g.Reason = helperapi.AppGuardRestart
		}
		return g
	case slice != appSlice(code):
		return g
	}
	data, err := os.ReadFile(st.path(path.Join(siteStateDir, code+".json"))) //nolint:gosec // G304: a validated site code.
	var s helperapi.SiteState
	if err != nil || json.Unmarshal(data, &s) != nil || s.Spec.App == nil {
		return g
	}
	g.Firewall = guardJumps(ctx)[s.Spec.App.Port] == appGuardChain(code)
	return g
}

// PanelGuardStatus reports whether the table guards the panel's port, given
// where systemd has cairn-web.
func (st *Sites) PanelGuardStatus(ctx context.Context) helperapi.PanelGuardStatus {
	s := helperapi.PanelGuardStatus{}
	if st.panelPort() == 0 || !systemdRunning() {
		return s
	}
	s.Port = st.panelPort()
	if !fileExists(st.path(nftBinary)) {
		s.Reason = helperapi.AppGuardNoNft
		return s
	}
	slice, group, err := unitPlacement(ctx, panelUnit)
	switch {
	case err != nil:
		return s
	case group != "" && !inSlice(panelSliceGroup, group):
		if slice == panelSlice {
			s.Reason = helperapi.AppGuardRestart
		}
		return s
	case slice != panelSlice:
		return s
	}
	s.Guarded = guardJumps(ctx)[s.Port] == panelChain
	return s
}

// socketBindWorks reports whether systemd puts SocketBindAllow= and
// SocketBindDeny= in force: built without its BPF framework, it ignores
// them.
func socketBindWorks(ctx context.Context) bool {
	out, err := queryCommand(ctx, "systemctl", "--version")
	return err == nil && strings.Contains(out, "+BPF_FRAMEWORK")
}

// guardJumps reads, from the table in the kernel, the chain each port's
// connections go to; nothing without the table.
func guardJumps(ctx context.Context) map[int]string {
	out, err := queryCommand(ctx, nftBinary, "-n", "list", "chain", "inet", appGuardTable, "input")
	if err != nil {
		return nil
	}
	return appGuardJumps(out)
}

// appGuardJumps reads, from a listing of the table's input chain, the
// chain each port's connections go to.
func appGuardJumps(listing string) map[int]string {
	jumps := map[int]string{}
	for _, l := range strings.Split(listing, "\n") {
		f := strings.Fields(l)
		port, chain := 0, ""
		for i := 0; i+1 < len(f); i++ {
			switch f[i] {
			case "dport":
				port, _ = strconv.Atoi(f[i+1])
			case "jump":
				chain = f[i+1]
			}
		}
		if port > 0 && chain != "" {
			jumps[port] = chain
		}
	}
	return jumps
}
