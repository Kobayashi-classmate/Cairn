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

// The app port guard. nginx sends an app site's requests to 127.0.0.1 on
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
	cgroupMount    = "/sys/fs/cgroup"
	// appGuardNesting is how many levels of control groups above a
	// container's own the rules allow for (appGuardLevels).
	appGuardNesting = 8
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

// inAppSlice reports whether a control group, as systemd names it
// (ControlGroup), is in the app's slice.
func inAppSlice(code, group string) bool {
	return strings.HasPrefix(group, "/"+appSliceGroup(code)+"/")
}

// appGuardChain names an app's chain in the table. Site codes are made of
// lowercase letters, digits and dashes, never an underscore.
func appGuardChain(code string) string { return "app_" + strings.ReplaceAll(code, "-", "_") }

// appGuardLevels are the levels of the control group tree at which the
// rules look for an app's slice: 3 on a host (cairn.slice, cairn-app.slice,
// the app's). In a container whose cgroup namespace begins below the tree's
// root (its root has cgroup.events, which the real root lacks), the kernel
// counts the levels from the namespace's root or, depending on its
// version, from the real root the container does not see: the rules look
// further down as well. The group at a level is the slice itself or
// another (their numbers are unique), so no level lets in a process
// outside the slice.
func (st *Sites) appGuardLevels() []int {
	if _, err := os.Stat(st.path(cgroupMount + "/cgroup.events")); err != nil {
		return []int{3}
	}
	levels := make([]int, 0, appGuardNesting+1)
	for l := 3; l <= 3+appGuardNesting; l++ {
		levels = append(levels, l)
	}
	return levels
}

// guardedApp is an app whose port the table guards.
type guardedApp struct {
	code string
	port int
}

// renderAppGuard renders the table for apps, in order. nft replaces the
// table whole, in one transaction, when it loads the file.
func renderAppGuard(apps []guardedApp, levels []int) string {
	var b strings.Builder
	b.WriteString("#!/usr/sbin/nft -f\n# " + siteManaged + "\n" +
		"# A connection to an app site's port is refused unless the app, in its\n" +
		"# own slice, would take it. Its first packet is checked, against the\n" +
		"# listening socket: \"socket mark\" is read from full sockets only, not\n" +
		"# from half-open connections or those in TIME_WAIT, which pass.\n")
	b.WriteString("table inet " + appGuardTable + "\ndelete table inet " + appGuardTable + "\n")
	b.WriteString("table inet " + appGuardTable + " {\n\tchain input {\n\t\ttype filter hook input priority filter - 20; policy accept;\n")
	for _, a := range apps {
		b.WriteString("\t\ttcp flags & (fin | syn | rst | ack) == syn tcp dport " + strconv.Itoa(a.port) + " jump " + appGuardChain(a.code) + "\n")
	}
	b.WriteString("\t}\n")
	for _, a := range apps {
		b.WriteString("\tchain " + appGuardChain(a.code) + " {\n")
		for _, l := range levels {
			b.WriteString("\t\tsocket cgroupv2 level " + strconv.Itoa(l) + " \"" + appSliceGroup(a.code) + "\" return\n")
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

// guardApps brings the port guard to the apps after one changed. A guard
// that cannot be put in force does not fail the change: the app's status
// says that its port is not guarded, and the logs say why.
func (st *Sites) guardApps(ctx context.Context, log io.Writer) {
	err := st.applyAppGuard(ctx, log)
	if err == nil {
		return
	}
	_, _ = fmt.Fprintf(log, "Warning: the apps' port guard is not in force: %v\n", err)
	if st.Log != nil {
		st.Log.Warn("app port guard not in force", "err", err)
	}
}

// applyAppGuard brings the port guard to the app sites applied now: the
// drop-in with their slices, and the table with every app that runs in its
// slice or is stopped. When the table cannot be loaded, none is left in
// force: the rules of before could refuse the connections of an app that
// has taken another one's port since.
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
	if len(codes) == 0 {
		return st.dropAppGuard(ctx, log)
	}
	apps, err := st.appsToGuard(ctx, log, states, codes)
	switch {
	case err == nil && len(apps) == 0:
		return st.dropAppGuard(ctx, log)
	case err == nil:
		err = st.loadAppGuard(ctx, log, apps)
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

// appsToGuard starts the apps' slices (a reload of the guard's unit does
// not start what it wants) and returns the apps whose ports the table can
// guard. An app that still runs where an earlier version started it is
// left out until it restarts: the table would refuse its own connections.
func (st *Sites) appsToGuard(ctx context.Context, log io.Writer, states map[string]helperapi.SiteState, codes []string) ([]guardedApp, error) {
	args := []string{"start"}
	owners := map[int]int{}
	for _, c := range codes {
		args = append(args, appSlice(c))
		owners[states[c].Spec.App.Port]++
	}
	if err := runCommand(ctx, log, "systemctl", args...); err != nil {
		return nil, err
	}
	var apps []guardedApp
	for _, code := range codes {
		port := states[code].Spec.App.Port
		why := "another app has the same port"
		if owners[port] == 1 {
			why = st.appUnguarded(ctx, code)
		}
		if why != "" {
			_, _ = fmt.Fprintf(log, "The port of app %s (%d) is not guarded: %s.\n", code, port, why)
			continue
		}
		apps = append(apps, guardedApp{code: code, port: port})
	}
	return apps, nil
}

// appUnguarded says why the table cannot guard an app's port now, or "".
func (st *Sites) appUnguarded(ctx context.Context, code string) string {
	slice, group, err := appPlacement(ctx, code)
	switch {
	case err != nil:
		return "systemd does not say where it runs (" + err.Error() + ")"
	case slice != appSlice(code):
		// It would start outside its slice and be refused.
		return "systemd has not loaded its unit with its slice"
	case group != "" && !inAppSlice(code, group):
		return "it runs outside its slice until it restarts"
	}
	if info, err := os.Stat(st.path(cgroupMount + "/" + appSliceGroup(code))); err != nil || !info.IsDir() {
		return "its slice has no control group in " + cgroupMount
	}
	return ""
}

// appPlacement reads the slice systemd has an app's unit in and the
// control group its processes run in (empty while it is stopped).
func appPlacement(ctx context.Context, code string) (slice, group string, err error) {
	out, err := queryCommand(ctx, "systemctl", "show", appUnit(code), "--property=Slice,ControlGroup")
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

// loadAppGuard writes the table for apps, checks it and has the guard's
// unit load it (and at every boot).
func (st *Sites) loadAppGuard(ctx context.Context, log io.Writer, apps []guardedApp) error {
	if !fileExists(st.path(nftBinary)) {
		return errors.New("nft is not installed")
	}
	p := st.path(appGuardFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	want := []byte(renderAppGuard(apps, st.appGuardLevels()))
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
		g.Reason = helperapi.AppGuardRestart
		return g
	case slice != appSlice(code):
		return g
	}
	data, err := os.ReadFile(st.path(path.Join(siteStateDir, code+".json"))) //nolint:gosec // G304: a validated site code.
	var s helperapi.SiteState
	if err != nil || json.Unmarshal(data, &s) != nil || s.Spec.App == nil {
		return g
	}
	g.Firewall = st.appGuardInForce(ctx, code, s.Spec.App.Port)
	return g
}

// socketBindWorks reports whether systemd puts SocketBindAllow= and
// SocketBindDeny= in force: built without its BPF framework, it ignores
// them.
func socketBindWorks(ctx context.Context) bool {
	out, err := queryCommand(ctx, "systemctl", "--version")
	return err == nil && strings.Contains(out, "+BPF_FRAMEWORK")
}

// appGuardInForce reports whether the table in the kernel sends the
// connections to port to the app's chain.
func (st *Sites) appGuardInForce(ctx context.Context, code string, port int) bool {
	out, err := queryCommand(ctx, nftBinary, "-n", "list", "chain", "inet", appGuardTable, "input")
	return err == nil && appGuardJumps(out)[port] == appGuardChain(code)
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
