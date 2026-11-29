// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The unit name escaping of systemd-escape, as systemd 249 to 259 print it.
func TestUnitNameEscape(t *testing.T) {
	for in, want := range map[string]string{
		"php-test": `php\x2dtest`, "api": "api", "a/b": "a-b", ".x": `\x2ex`, "a.b": "a.b", "a b": `a\x20b`,
		`a\b`: `a\x5cb`, "x:y_z": "x:y_z", "-a": `\x2da`, "\u00fc": `\xc3\xbc`, "A9": "A9",
	} {
		if got := unitNameEscape(in); got != want {
			t.Errorf("unitNameEscape(%q) = %q, want %q", in, got, want)
		}
	}
	// A dash of the site code makes no level of its own: the app's slice is
	// in cairn-app.slice, which is in cairn.slice.
	if s := appSlice("php-test"); s != `cairn-app-php\x2dtest.slice` || strings.Count(s, "-") != 2 {
		t.Errorf("slice %q", s)
	}
	if g := appSliceGroup("php-test"); g != `cairn.slice/cairn-app.slice/cairn-app-php\x2dtest.slice` {
		t.Errorf("control group %q", g)
	}
	if c := appGuardChain("my-shop-2"); c != "app_my_shop_2" {
		t.Errorf("chain %q", c)
	}
	for group, in := range map[string]bool{
		"/cairn.slice/cairn-app.slice/cairn-app-php\\x2dtest.slice/cairn-app-php-test.service": true,
		"/system.slice/cairn-app-php-test.service":                                             false,
		// Another app whose code starts the same.
		"/cairn.slice/cairn-app.slice/cairn-app-php\\x2dtest2.slice/cairn-app-php-test2.service": false,
		"": false,
	} {
		if inAppSlice("php-test", group) != in {
			t.Errorf("inAppSlice(%q) = %v", group, !in)
		}
	}
}

const guardHead = `#!/usr/sbin/nft -f
# Managed by Cairn. Change the site in the panel instead of editing this file.
# A connection to the panel's port or an app site's is refused unless
# the panel or the app, in its own slice, would take it. Its first
# packet is checked, against the listening socket: "socket mark" is
# read from full sockets only, not from half-open connections or those
# in TIME_WAIT, which pass.
table inet cairn_appguard
delete table inet cairn_appguard
table inet cairn_appguard {
	chain input {
		type filter hook input priority filter - 20; policy accept;
`

// guardedTable is the table for app api on port 20001 (in the range the
// panel gives ports from) and app php-test on port 3000 (outside it), on a
// helper that does not know the panel's port.
const guardedTable = guardHead + `		tcp flags & (fin | syn | rst | ack) == syn tcp dport 20001 jump app_api
		tcp flags & (fin | syn | rst | ack) == syn tcp dport 3000 jump app_php_test
	}
	chain app_api {
		socket cgroupv2 level 3 "cairn.slice/cairn-app.slice/cairn-app-api.slice" return
		socket mark >= 0 reject with tcp reset
	}
	chain app_php_test {
		socket cgroupv2 level 3 "cairn.slice/cairn-app.slice/cairn-app-php\x2dtest.slice" return
		socket mark >= 0 reject with tcp reset
	}
}
`

// panelTable is the table for the panel's port 28443 and app api.
const panelTable = guardHead + `		tcp flags & (fin | syn | rst | ack) == syn tcp dport 28443 jump panel
		tcp flags & (fin | syn | rst | ack) == syn tcp dport 20001 jump app_api
	}
	chain panel {
		socket cgroupv2 level 2 "cairn.slice/cairn-panel.slice" return
		socket mark >= 0 reject with tcp reset
	}
	chain app_api {
		socket cgroupv2 level 3 "cairn.slice/cairn-app.slice/cairn-app-api.slice" return
		socket mark >= 0 reject with tcp reset
	}
}
`

// panelOnlyTable is the table for the panel's port 28443 alone.
const panelOnlyTable = guardHead + `		tcp flags & (fin | syn | rst | ack) == syn tcp dport 28443 jump panel
	}
	chain panel {
		socket cgroupv2 level 2 "cairn.slice/cairn-panel.slice" return
		socket mark >= 0 reject with tcp reset
	}
}
`

func TestRenderAppGuard(t *testing.T) {
	apps := []guardedPort{appGuardPort("api", 20001), appGuardPort("php-test", 3000)}
	if got := renderAppGuard(apps, false); got != guardedTable {
		t.Errorf("table:\n%s", got)
	}
	if got := renderAppGuard([]guardedPort{panelGuardPort(28443), apps[0]}, false); got != panelTable {
		t.Errorf("table with the panel:\n%s", got)
	}
	if got := renderAppGuard([]guardedPort{panelGuardPort(28443)}, false); got != panelOnlyTable {
		t.Errorf("table of the panel alone:\n%s", got)
	}
	// In a container the slice is looked for further down as well; every
	// return comes before the reject.
	got := renderAppGuard([]guardedPort{panelGuardPort(28443), apps[0]}, true)
	for _, want := range []string{"\tchain app_api {\n" +
		"\t\tsocket cgroupv2 level 3 \"cairn.slice/cairn-app.slice/cairn-app-api.slice\" return\n" +
		"\t\tsocket cgroupv2 level 4 \"cairn.slice/cairn-app.slice/cairn-app-api.slice\" return\n",
		"\t\tsocket cgroupv2 level 11 \"cairn.slice/cairn-app.slice/cairn-app-api.slice\" return\n" +
			"\t\tsocket mark >= 0 reject with tcp reset\n\t}\n",
		"\tchain panel {\n\t\tsocket cgroupv2 level 2 \"cairn.slice/cairn-panel.slice\" return\n",
		"\t\tsocket cgroupv2 level 10 \"cairn.slice/cairn-panel.slice\" return\n\t\tsocket mark >= 0 reject with tcp reset\n\t}\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("nested table lacks %q:\n%s", want, got)
		}
	}
}

func TestAppGuardLevels(t *testing.T) {
	if got := guardLevels(3, false); len(got) != 1 || got[0] != 3 {
		t.Errorf("an app's on a host: %v", got)
	}
	if got := guardLevels(2, true); len(got) != appGuardNesting+1 || got[0] != 2 || got[len(got)-1] != 2+appGuardNesting {
		t.Errorf("the panel's in a container: %v", got)
	}
	st := &Sites{Root: t.TempDir()}
	if st.nested() {
		t.Error("nested on a host")
	}
	// The root of a container's cgroup namespace is not the tree's root.
	writeSystemFile(t, st.Root, "/sys/fs/cgroup/cgroup.events", "populated 1\nfrozen 0\n")
	if !st.nested() {
		t.Error("not nested in a container")
	}
}

// The listings of the table's input chain by nft 1.0.2 to 1.1.6, plain and
// numeric.
func TestAppGuardJumps(t *testing.T) {
	listing := "table inet cairn_appguard {\n\tchain input {\n\t\ttype filter hook input priority -20; policy accept;\n" +
		"\t\ttcp flags syn / fin,syn,rst,ack tcp dport 20001 jump app_api\n" +
		"\t\ttcp flags 0x2 / 0x1,0x2,0x4,0x10 tcp dport 3000 jump app_php_test\n" +
		"\t\ttcp flags & (fin | syn | rst | ack) == syn tcp dport 20002 jump app_web\n" +
		"\t\ttcp flags & (0x1 | 0x2 | 0x4 | 0x10) == 0x2 tcp dport 20003 jump app_job\n" +
		"\t\ttcp dport 20004 accept\n\t\tjump app_none\n\t}\n}\n"
	got := appGuardJumps(listing)
	want := map[int]string{20001: "app_api", 3000: "app_php_test", 20002: "app_web", 20003: "app_job"}
	if len(got) != len(want) {
		t.Errorf("jumps %v", got)
	}
	for p, c := range want {
		if got[p] != c {
			t.Errorf("port %d: %q, want %q", p, got[p], c)
		}
	}
}

// guardEnv is a site engine whose fake systemd and nft keep the state the
// guard depends on: where cairn-web and each app run, the slices' control
// groups, the unit's enablement and the table in the kernel.
type guardEnv struct {
	*siteEnv
	mu sync.Mutex
	// placement: a unit's slice and its processes' control group, by unit;
	// a unit absent from it runs in its slice (placedIn).
	placement map[string][2]string
	// noGroup: slices whose control group "systemctl start" does not make.
	noGroup map[string]bool
	loaded  string // the table in the kernel (the file it was loaded from)
	bpf     bool
}

// placedIn is where a unit runs that its slice has: cairn-web in the
// panel's, an app in its own.
func placedIn(unit string) [2]string {
	if unit == panelUnit {
		return [2]string{panelSlice, "/" + panelSliceGroup + "/" + unit}
	}
	code := strings.TrimSuffix(strings.TrimPrefix(unit, "cairn-app-"), ".service")
	return [2]string{appSlice(code), "/" + appSliceGroup(code) + "/" + unit}
}

// place says where systemd has a unit: its loaded slice and its processes'
// control group ("" while it is stopped).
func (g *guardEnv) place(unit, slice, group string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.placement[unit] = [2]string{slice, group}
}

func newGuardEnv(t *testing.T) *guardEnv {
	t.Helper()
	g := &guardEnv{siteEnv: newSiteEnv(t), placement: map[string][2]string{}, noGroup: map[string]bool{}}
	e := g.siteEnv
	e.f.systemd, e.f.isActive = true, "active"
	e.st.Software.Runtimes = &Runtimes{Dir: filepath.Join(e.st.Root, "opt/cairn/runtimes")}
	installRuntime(t, e.st.Software.Runtimes, "nodejs", "22", "22.21.1")
	writeSystemFile(t, e.st.Root, nftBinary, "#!binary")
	root := e.st.Root
	// Runs with the fake system's lock held.
	e.f.hook = func(cmd string, _ io.Writer) {
		if e.f.failPrefix != "" && strings.HasPrefix(cmd, e.f.failPrefix) {
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case strings.HasPrefix(cmd, "systemctl start "):
			for _, s := range strings.Fields(cmd)[2:] {
				group := filepath.Join(appSliceParent, s)
				if s == panelSlice {
					group = panelSliceGroup
				}
				if strings.HasSuffix(s, ".slice") && !g.noGroup[s] {
					if err := os.MkdirAll(filepath.Join(root, cgroupMount, group), 0o750); err != nil {
						t.Error(err)
					}
				}
			}
		case cmd == "systemctl enable "+appGuardUnit:
			link := filepath.Join(root, appGuardWants)
			if err := os.MkdirAll(filepath.Dir(link), 0o750); err != nil {
				t.Error(err)
			}
			if err := os.Symlink("/usr/lib/systemd/system/"+appGuardUnit, link); err != nil {
				t.Error(err)
			}
		case cmd == "systemctl disable --now "+appGuardUnit:
			_ = os.Remove(filepath.Join(root, appGuardWants))
			g.loaded = ""
		case cmd == "systemctl reload-or-restart "+appGuardUnit:
			data, err := os.ReadFile(filepath.Join(root, appGuardFile))
			if err != nil {
				t.Errorf("the unit loads a file that is not there: %v", err)
			}
			g.loaded = string(data)
		case cmd == nftBinary+" delete table inet "+appGuardTable:
			g.loaded = ""
		case strings.HasPrefix(cmd, "systemctl restart cairn-app-"):
			// Started again, an app runs in the slice its unit names.
			delete(g.placement, strings.Fields(cmd)[2])
		}
	}
	inner := queryCommand
	queryCommand = func(ctx context.Context, name string, args ...string) (string, error) {
		g.mu.Lock()
		cmd := strings.Join(append([]string{name}, args...), " ")
		switch {
		case name == "systemctl" && len(args) == 3 && args[0] == "show" && args[2] == "--property=Slice,ControlGroup":
			p, ok := g.placement[args[1]]
			if !ok {
				p = placedIn(args[1])
			}
			g.mu.Unlock()
			return "Slice=" + p[0] + "\nControlGroup=" + p[1] + "\n", nil
		case name == "systemctl" && len(args) == 1 && args[0] == "--version":
			defer g.mu.Unlock()
			if g.bpf {
				return "systemd 257 (257.13-1~deb13u1)\n+PAM +AUDIT +SECCOMP +BPF_FRAMEWORK +XZ\n", nil
			}
			return "systemd 252 (252.39-1~deb12u2)\n+PAM +AUDIT +SECCOMP -BPF_FRAMEWORK +XZ\n", nil
		case cmd == nftBinary+" list tables":
			defer g.mu.Unlock()
			if g.loaded != "" {
				return "table inet cairn\ntable inet " + appGuardTable + "\n", nil
			}
			return "table inet cairn\n", nil
		case cmd == nftBinary+" -n list chain inet "+appGuardTable+" input":
			defer g.mu.Unlock()
			if g.loaded == "" {
				return "", errors.New("Error: No such file or directory")
			}
			return g.loaded, nil
		}
		g.mu.Unlock()
		return inner(ctx, name, args...)
	}
	t.Cleanup(func() { queryCommand = inner })
	return g
}

func (g *guardEnv) apply(s helperapi.SiteSpec) string {
	g.t.Helper()
	op, log := g.run(helperapi.ActionSiteApply, s)
	if op.State != helperapi.OpSucceeded {
		g.t.Fatalf("apply %s: %+v\n%s", s.Code, op.Error, log)
	}
	return log
}

func (g *guardEnv) remove(code string) string {
	g.t.Helper()
	op, log := g.run(helperapi.ActionSiteRemove, helperapi.SiteRemoveRequest{Code: code})
	if op.State != helperapi.OpSucceeded {
		g.t.Fatalf("remove %s: %+v\n%s", code, op.Error, log)
	}
	return log
}

func (g *guardEnv) table() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.loaded
}

// status reads an app's status, with systemd reporting it running where
// the guard's fake systemd has it.
func (g *guardEnv) status(code string) helperapi.AppPortGuard {
	g.t.Helper()
	g.mu.Lock()
	p, ok := g.placement[appUnit(code)]
	g.mu.Unlock()
	if !ok {
		p = placedIn(appUnit(code))
	}
	g.f.mu.Lock()
	g.f.systemctlShow = "ActiveState=active\nSubState=running\nMainPID=42\nLoadState=loaded\nSlice=" + p[0] + "\nControlGroup=" + p[1] + "\n"
	g.f.mu.Unlock()
	s, err := g.st.AppStatus(g.t.Context(), code)
	if err != nil {
		g.t.Fatalf("status %s: %v", code, err)
	}
	return s.PortGuard
}

func (g *guardEnv) count(cmd string) int {
	g.f.mu.Lock()
	defer g.f.mu.Unlock()
	n := 0
	for _, c := range g.f.cmds {
		if c == cmd {
			n++
		}
	}
	return n
}

// The table, its unit and the drop-in follow the apps: an app's port is
// guarded from its first start on, to the slice its unit names; the last
// app takes them all away.
func TestAppGuardFollowsApps(t *testing.T) {
	g := newGuardEnv(t)
	e := g.siteEnv
	if g.status("api") != (helperapi.AppPortGuard{}) {
		t.Error("guarded before the app was applied")
	}
	g.apply(appSpec("api", 20001))
	g.apply(appSpec("php-test", 3000))
	if got := e.read(appGuardFile); got != guardedTable {
		t.Errorf("table file:\n%s", got)
	}
	if info, err := os.Stat(filepath.Join(e.st.Root, appGuardFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("table file mode: %v %v", info, err)
	}
	if g.table() != guardedTable {
		t.Errorf("the unit did not load the table:\n%s", g.table())
	}
	dropIn := e.read(appGuardDropIn)
	if !strings.Contains(dropIn, "[Unit]\nWants=cairn-app-api.slice cairn-app-php\\x2dtest.slice\nAfter=cairn-app-api.slice cairn-app-php\\x2dtest.slice\n") {
		t.Errorf("drop-in:\n%s", dropIn)
	}
	if unit := e.read(appUnitPath("php-test")); !strings.Contains(unit, "\nSlice=cairn-app-php\\x2dtest.slice\n") {
		t.Errorf("unit:\n%s", unit)
	}
	p := filepath.Join(e.st.Root, appGuardFile)
	for cmd, n := range map[string]int{
		"systemctl enable " + appGuardUnit:            1,
		"systemctl reload-or-restart " + appGuardUnit: 2,
		nftBinary + " -c -f " + p:                     2,
		// The slices are started before the table names them.
		"systemctl start cairn-app-api.slice":                              1,
		"systemctl start cairn-app-api.slice cairn-app-php\\x2dtest.slice": 1,
	} {
		if got := g.count(cmd); got != n {
			t.Errorf("%q ran %d times, want %d: %v", cmd, got, n, e.f.cmds)
		}
	}
	if pg := g.status("php-test"); !pg.Firewall || pg.SocketBind || pg.Reason != "" {
		t.Errorf("status: %+v", pg)
	}
	g.mu.Lock()
	g.bpf = true
	g.mu.Unlock()
	if pg := g.status("api"); !pg.Firewall || !pg.SocketBind {
		t.Errorf("status with systemd's BPF framework: %+v", pg)
	}

	// A static site's change leaves the guard alone.
	reloads := g.count("systemctl reload-or-restart " + appGuardUnit)
	g.apply(helperapi.SiteSpec{Code: "docs", Type: helperapi.SiteStatic, Domains: []string{"docs.example.com"}, Enabled: true})
	if g.count("systemctl reload-or-restart "+appGuardUnit) != reloads {
		t.Error("a static site reloaded the guard")
	}
	// A port changes with the app.
	moved := appSpec("api", 20009)
	g.apply(moved)
	if tab := g.table(); !strings.Contains(tab, "dport 20009 jump app_api\n") || strings.Contains(tab, "dport 20001 ") {
		t.Errorf("after the port changed:\n%s", tab)
	}
	// A table that still guards the app's former port does not count.
	g.mu.Lock()
	current := g.loaded
	g.loaded = strings.ReplaceAll(current, "dport 20009 ", "dport 20001 ")
	g.mu.Unlock()
	if pg := g.status("api"); pg.Firewall {
		t.Errorf("status with the former port in the table: %+v", pg)
	}
	g.mu.Lock()
	g.loaded = current
	g.mu.Unlock()
	// An app that becomes a static site leaves the table.
	moved.Type, moved.App, moved.Writable = helperapi.SiteStatic, nil, nil
	g.apply(moved)
	if tab := g.table(); strings.Contains(tab, "app_api") || !strings.Contains(tab, "dport 3000 jump app_php_test\n") {
		t.Errorf("after api became static:\n%s", tab)
	}
	if d := e.read(appGuardDropIn); strings.Contains(d, "cairn-app-api.slice") {
		t.Errorf("drop-in after api became static:\n%s", d)
	}
	// The last app goes: so do the table, its file and drop-in, and the unit.
	g.remove("php-test")
	if e.exists(appGuardFile) || e.exists(appGuardDropIn) || e.exists(appGuardWants) || g.table() != "" {
		t.Errorf("guard left behind: file %v, drop-in %v, enabled %v, table %q",
			e.exists(appGuardFile), e.exists(appGuardDropIn), e.exists(appGuardWants), g.table())
	}
	if g.count("systemctl disable --now "+appGuardUnit) != 1 {
		t.Errorf("the unit was not disabled: %v", e.f.cmds)
	}
	// Without apps nothing is started or loaded.
	n := len(e.f.cmds)
	e.st.Refresh(t.Context(), slog.New(slog.DiscardHandler))
	for _, c := range e.f.cmds[n:] {
		if strings.Contains(c, "appguard") || strings.Contains(c, ".slice") {
			t.Errorf("without apps: %q", c)
		}
	}
}

// An app that an earlier version started keeps running outside its slice
// after the upgrade's refresh: its port is left out of the table (which
// would refuse its own connections) until it restarts, and its status says
// so. A stopped app is guarded at once; one whose unit systemd has not
// loaded with its slice is not.
func TestAppGuardLeavesOutAppsOutsideTheirSlice(t *testing.T) {
	g := newGuardEnv(t)
	e := g.siteEnv
	for _, s := range []helperapi.SiteSpec{appSpec("api", 20001), appSpec("web", 20002), appSpec("job", 20003)} {
		g.apply(s)
	}
	g.place(appUnit("api"), appSlice("api"), "/system.slice/cairn-app-api.service")
	g.place(appUnit("web"), appSlice("web"), "")
	g.place(appUnit("job"), "system.slice", "")
	e.f.mu.Lock()
	e.f.cmds = nil
	e.f.mu.Unlock()
	var logs bytes.Buffer
	e.st.Refresh(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)))
	tab := g.table()
	if !strings.Contains(tab, "dport 20002 jump app_web\n") || strings.Contains(tab, "app_api") || strings.Contains(tab, "app_job") {
		t.Errorf("table after the refresh:\n%s", tab)
	}
	for _, want := range []string{"The port of app api (20001) is not guarded: it runs outside its slice until it restarts.",
		"The port of app job (20003) is not guarded: systemd has not loaded its unit with its slice."} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logs.String())
		}
	}
	if e.f.ran("systemctl restart") {
		t.Errorf("an app was restarted: %v", e.f.cmds)
	}
	if pg := g.status("api"); pg.Firewall || pg.Reason != helperapi.AppGuardRestart {
		t.Errorf("status of the app outside its slice: %+v", pg)
	}
	if pg := g.status("web"); !pg.Firewall || pg.Reason != "" {
		t.Errorf("status of the stopped app: %+v", pg)
	}
	// Restarted in the panel, the app runs in its slice and is guarded.
	if op, log := e.run(helperapi.ActionAppRestart, helperapi.AppRef{Code: "api"}); op.State != helperapi.OpSucceeded {
		t.Fatalf("restart: %+v\n%s", op.Error, log)
	}
	if tab := g.table(); !strings.Contains(tab, "dport 20001 jump app_api\n") {
		t.Errorf("table after the restart:\n%s", tab)
	}
	if pg := g.status("api"); !pg.Firewall || pg.Reason != "" {
		t.Errorf("status after the restart: %+v", pg)
	}
}

// A guard that cannot be loaded never fails the app's change: the app is
// started, the change succeeds and says why the port is not guarded, the
// helper's log too, and no table of before is left in force.
func TestAppGuardFailureLeavesAppsRunning(t *testing.T) {
	g := newGuardEnv(t)
	e := g.siteEnv
	var logs bytes.Buffer
	e.st.Log = slog.New(slog.NewTextHandler(&logs, nil))
	g.apply(appSpec("api", 20001))
	if g.table() == "" {
		t.Fatal("not loaded")
	}
	for name, fail := range map[string]func(){
		// A kernel or nft without socket cgroupv2.
		"nft refuses the table":  func() { e.f.failPrefix = nftBinary + " -c" },
		"systemd cannot load it": func() { e.f.failPrefix = "systemctl reload-or-restart " + appGuardUnit },
		"no nft": func() {
			if err := os.Remove(filepath.Join(e.st.Root, nftBinary)); err != nil {
				t.Fatal(err)
			}
		},
		// The slices' control groups are not where nft looks for them.
		"no control group": func() {
			g.mu.Lock()
			g.noGroup["cairn-app-web.slice"] = true
			g.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Guarded first, and a table of before without its unit enabled.
			g.apply(appSpec("api", 20001))
			if g.table() == "" {
				t.Fatal("not loaded")
			}
			if err := os.Remove(filepath.Join(e.st.Root, appGuardWants)); err != nil {
				t.Fatal(err)
			}
			logs.Reset()
			fail()
			_ = os.RemoveAll(filepath.Join(e.st.Root, cgroupMount, appSliceParent, "cairn-app-web.slice"))
			log := g.apply(appSpec("web", 20002))
			if !e.f.ran("systemctl restart cairn-app-web.service") {
				t.Error("the app was not started")
			}
			if name == "no control group" {
				// The other app keeps its guard.
				if tab := g.table(); !strings.Contains(tab, "app_api") || strings.Contains(tab, "app_web") ||
					!strings.Contains(log, "The port of app web (20002) is not guarded: its slice has no control group") {
					t.Errorf("table:\n%s\nlog:\n%s", tab, log)
				}
			} else {
				// Without nft no table can be taken out either; the unit
				// finds no file at the next boot.
				if e.exists(appGuardFile) || (name != "no nft" && g.table() != "") {
					t.Errorf("a guard left in force: file %v, table %q", e.exists(appGuardFile), g.table())
				}
				if !strings.Contains(log, "Warning: the port guard of the panel and the apps is not in force") ||
					!strings.Contains(logs.String(), "port guard not in force") {
					t.Errorf("not reported:\n%s\nhelper log:\n%s", log, logs.String())
				}
			}
			pg := g.status("web")
			if pg.Firewall || (name == "no nft") != (pg.Reason == helperapi.AppGuardNoNft) {
				t.Errorf("status: %+v", pg)
			}
			e.f.failPrefix = ""
			writeSystemFile(t, e.st.Root, nftBinary, "#!binary")
			g.mu.Lock()
			g.noGroup = map[string]bool{}
			g.mu.Unlock()
			g.apply(appSpec("web", 20002))
			if pg := g.status("web"); !pg.Firewall {
				t.Errorf("status once it loads again: %+v", pg)
			}
		})
	}
}

// systemd takes up the drop-in with the slices whenever it changes, and
// only then.
func TestAppGuardDropInReload(t *testing.T) {
	g := newGuardEnv(t)
	e := g.siteEnv
	g.apply(appSpec("api", 20001))
	reloadsAfter := func(apply func()) int {
		e.f.mu.Lock()
		e.f.cmds = nil
		e.f.mu.Unlock()
		apply()
		return g.count("systemctl daemon-reload")
	}
	guard := func() {
		if err := e.st.applyAppGuard(t.Context(), io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if n := reloadsAfter(guard); n != 0 {
		t.Errorf("%d reloads for an unchanged drop-in", n)
	}
	if err := os.Remove(filepath.Join(e.st.Root, siteStateDir, "api.json")); err != nil {
		t.Fatal(err)
	}
	if n := reloadsAfter(guard); n != 1 || e.exists(appGuardDropIn) {
		t.Errorf("%d reloads for the drop-in gone (still there: %v)", n, e.exists(appGuardDropIn))
	}
	g.apply(appSpec("web", 20002))
	writeSystemFile(t, e.st.Root, appGuardDropIn, "[Unit]\nWants=cairn-app-old.slice\n")
	if n := reloadsAfter(guard); n != 1 || !strings.Contains(e.read(appGuardDropIn), "Wants=cairn-app-web.slice\n") {
		t.Errorf("%d reloads for the drop-in rewritten:\n%s", n, e.read(appGuardDropIn))
	}
}

// Two apps that claim one port (a state no change lets in) are neither
// guarded: the table would refuse one of them.
func TestAppGuardSharedPort(t *testing.T) {
	g := newGuardEnv(t)
	e := g.siteEnv
	g.apply(appSpec("api", 20001))
	other := appSpec("web", 20002)
	g.apply(other)
	other.App.Port = 20001
	data, err := json.Marshal(helperapi.SiteState{Spec: other})
	if err != nil {
		t.Fatal(err)
	}
	writeSystemFile(t, e.st.Root, siteStateDir+"/web.json", string(data))
	log := g.apply(appSpec("job", 20003))
	if tab := g.table(); strings.Contains(tab, "dport 20001") || !strings.Contains(tab, "dport 20003 jump app_job\n") {
		t.Errorf("table:\n%s", tab)
	}
	if !strings.Contains(log, "The port of app api (20001) is not guarded: another app or the panel has the same port.") {
		t.Errorf("log:\n%s", log)
	}
	// An app on the panel's port: neither is guarded.
	e.st.PanelPort = 20003
	_, log = g.run(helperapi.ActionPanelGuard, helperapi.Empty{})
	if tab := g.table(); tab != "" {
		t.Errorf("table with the panel's port taken by an app:\n%s", tab)
	}
	for _, want := range []string{"The panel's port (20003) is not guarded: an app has the same port.",
		"The port of app job (20003) is not guarded: another app or the panel has the same port."} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

// In a container whose cgroup namespace starts below the tree's root, the
// table looks for the slices at more levels.
func TestAppGuardInContainer(t *testing.T) {
	g := newGuardEnv(t)
	writeSystemFile(t, g.st.Root, cgroupMount+"/cgroup.events", "populated 1\nfrozen 0\n")
	g.apply(appSpec("api", 20001))
	tab := g.table()
	if !strings.Contains(tab, "level 3 \"cairn.slice/cairn-app.slice/cairn-app-api.slice\" return\n") ||
		!strings.Contains(tab, "level 11 \"cairn.slice/cairn-app.slice/cairn-app-api.slice\" return\n") {
		t.Errorf("table:\n%s", tab)
	}
}

// panelRule reports whether the table in the kernel guards the panel's port.
func (g *guardEnv) panelRule() bool {
	return strings.Contains(g.table(), " jump "+panelChain+"\n")
}

// keptOut reports whether the table would keep cairn-web out of its own
// port, as the fake systemd has it now: the rule is there while cairn-web
// runs outside its slice, or would start outside it.
func (g *guardEnv) keptOut() bool {
	g.mu.Lock()
	p, ok := g.placement[panelUnit]
	g.mu.Unlock()
	if !ok {
		p = placedIn(panelUnit)
	}
	return g.panelRule() && (p[0] != panelSlice || (p[1] != "" && !inSlice(panelSliceGroup, p[1])))
}

// guardPanel runs panel.guard, as cairn-web does once it has started.
func (g *guardEnv) guardPanel() helperapi.PanelGuardStatus {
	g.t.Helper()
	op, log := g.run(helperapi.ActionPanelGuard, helperapi.Empty{})
	if op.State != helperapi.OpSucceeded {
		g.t.Fatalf("panel.guard: %+v\n%s", op.Error, log)
	}
	var st helperapi.PanelGuardStatus
	if err := json.Unmarshal(op.Result, &st); err != nil {
		g.t.Fatalf("panel.guard result %s: %v", op.Result, err)
	}
	return st
}

// The panel's port is guarded to cairn-web's slice whether or not there are
// apps: the table outlives the last app, holding the panel's rule alone,
// and a helper without nginx (a new installation) guards it as well.
func TestPanelGuard(t *testing.T) {
	g := newGuardEnv(t)
	e := g.siteEnv
	e.st.PanelPort = 28443
	e.st.Refresh(t.Context(), slog.New(slog.DiscardHandler))
	if got := e.read(appGuardFile); got != panelOnlyTable {
		t.Errorf("table file:\n%s", got)
	}
	if g.table() != panelOnlyTable || e.exists(appGuardDropIn) || !e.f.ran("systemctl start "+panelSlice) {
		t.Errorf("loaded %q, drop-in %v, commands %v", g.table(), e.exists(appGuardDropIn), e.f.cmds)
	}
	if st := e.st.PanelGuardStatus(t.Context()); st != (helperapi.PanelGuardStatus{Port: 28443, Guarded: true}) {
		t.Errorf("status: %+v", st)
	}
	// The status follows systemd, not only the table: cairn-web's unit
	// loaded elsewhere since, or cairn-web run elsewhere, is not guarded.
	for _, p := range [][2]string{{"other.slice", ""}, {panelSlice, "/system.slice/cairn-web.service"}} {
		g.place(panelUnit, p[0], p[1])
		if st := e.st.PanelGuardStatus(t.Context()); st.Guarded {
			t.Errorf("status with cairn-web at %v: %+v", p, st)
		}
	}
	g.mu.Lock()
	delete(g.placement, panelUnit)
	g.mu.Unlock()
	g.apply(appSpec("api", 20001))
	if g.table() != panelTable {
		t.Errorf("with an app:\n%s", g.table())
	}
	g.remove("api")
	if g.table() != panelOnlyTable || !e.exists(appGuardWants) || e.exists(appGuardDropIn) || g.count("systemctl disable --now "+appGuardUnit) != 0 {
		t.Errorf("after the last app: loaded %q, enabled %v, drop-in %v, commands %v", g.table(), e.exists(appGuardWants), e.exists(appGuardDropIn), e.f.cmds)
	}
	// A new installation, before nginx is installed.
	if err := os.Remove(filepath.Join(e.st.Root, nginxBinary)); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.loaded = ""
	g.mu.Unlock()
	e.st.Refresh(t.Context(), slog.New(slog.DiscardHandler))
	if g.table() != panelOnlyTable {
		t.Errorf("without nginx:\n%s", g.table())
	}
	// Without the panel's port nothing is guarded, and nothing said to be.
	e.st.PanelPort = 0
	var logs bytes.Buffer
	e.st.Refresh(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)))
	if g.table() != "" || e.exists(appGuardFile) || !strings.Contains(logs.String(), "The panel's port is not guarded: the helper does not know it.") {
		t.Errorf("without the panel's port: loaded %q, file %v\n%s", g.table(), e.exists(appGuardFile), logs.String())
	}
	if st := e.st.PanelGuardStatus(t.Context()); st != (helperapi.PanelGuardStatus{}) {
		t.Errorf("status without the panel's port: %+v", st)
	}
}

// The panel's rule is in the table only while systemd runs cairn-web in its
// slice, or has it stopped with its unit loaded there (it starts there): it
// never keeps cairn-web out of its own port.
func TestPanelGuardNeverKeepsThePanelOut(t *testing.T) {
	for name, tc := range map[string]struct {
		slice, group string
		guarded      bool
		why, reason  string
	}{
		"in its slice":           {panelSlice, "/" + panelSliceGroup + "/" + panelUnit, true, "", ""},
		"stopped, in its slice":  {panelSlice, "", true, "", ""},
		"an earlier version's":   {panelSlice, "/system.slice/cairn-web.service", false, "it runs outside its slice until it restarts", helperapi.AppGuardRestart},
		"stopped, loaded before": {"system.slice", "", false, "systemd has not loaded its unit with its slice", ""},
		"put elsewhere":          {"other.slice", "/other.slice/cairn-web.service", false, "systemd has not loaded its unit with its slice", ""},
		"no control group":       {panelSlice, "", false, "its slice has no control group in /sys/fs/cgroup", ""},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGuardEnv(t)
			e := g.siteEnv
			e.st.PanelPort = 28443
			g.apply(appSpec("api", 20001))
			g.place(panelUnit, tc.slice, tc.group)
			if name == "no control group" {
				g.mu.Lock()
				g.noGroup[panelSlice] = true
				g.mu.Unlock()
				if err := os.RemoveAll(filepath.Join(e.st.Root, cgroupMount, panelSliceGroup)); err != nil {
					t.Fatal(err)
				}
			}
			var logs bytes.Buffer
			e.st.Refresh(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)))
			if g.panelRule() != tc.guarded || g.keptOut() || !strings.Contains(g.table(), "jump app_api\n") {
				t.Errorf("table:\n%s", g.table())
			}
			if tc.why != "" && !strings.Contains(logs.String(), "The panel's port (28443) is not guarded: "+tc.why+".") {
				t.Errorf("log lacks why:\n%s", logs.String())
			}
			st := e.st.PanelGuardStatus(t.Context())
			if st.Guarded != tc.guarded || st.Reason != tc.reason || st.Port != 28443 {
				t.Errorf("status: %+v", st)
			}
		})
	}
}

// Upgrades and restarts of cairn-web, step by step: at no step does the
// table keep cairn-web out of its port, and once cairn-web has run in its
// slice the port stays guarded, while an online update has it stopped too.
func TestPanelGuardAcrossUpgrades(t *testing.T) {
	g := newGuardEnv(t)
	e := g.siteEnv
	e.st.PanelPort = 28443
	step := func(name string, guarded bool) {
		t.Helper()
		if g.panelRule() != guarded || g.keptOut() {
			t.Errorf("%s: rule %v (want %v), keeps cairn-web out %v", name, g.panelRule(), guarded, g.keptOut())
		}
	}
	refresh := func() { e.st.Refresh(t.Context(), slog.New(slog.DiscardHandler)) }

	// The package's postinst restarts the helper and cairn-web: the new
	// helper may refresh while the earlier cairn-web still runs in
	// system.slice, with the new unit already loaded.
	g.place(panelUnit, panelSlice, "/system.slice/cairn-web.service")
	refresh()
	step("refresh beside the earlier cairn-web", false)
	// Between its stop and its start.
	g.place(panelUnit, panelSlice, "")
	refresh()
	step("refresh while cairn-web restarts", true)
	// Started in its slice, cairn-web asks for the guard.
	g.place(panelUnit, panelSlice, "/"+panelSliceGroup+"/"+panelUnit)
	if st := g.guardPanel(); !st.Guarded {
		t.Errorf("panel.guard: %+v", st)
	}
	step("cairn-web started in its slice", true)

	// An online update: run-update stops cairn-web, the package's postinst
	// restarts the helper, whose refresh keeps the rule while nothing listens.
	g.place(panelUnit, panelSlice, "")
	refresh()
	step("the update's refresh, cairn-web stopped", true)
	// run-update starts cairn-web again.
	g.place(panelUnit, panelSlice, "/"+panelSliceGroup+"/"+panelUnit)
	reloads := g.count("systemctl reload-or-restart " + appGuardUnit)
	g.guardPanel()
	step("cairn-web started after the update", true)
	// Loaded again: a slice made anew (stopped by hand) has another number.
	if g.count("systemctl reload-or-restart "+appGuardUnit) != reloads+1 {
		t.Error("cairn-web's start did not load the table again")
	}

	// An administrator moves cairn-web to another slice and restarts it: the
	// guard it asks for once started takes the rule away.
	g.place(panelUnit, "other.slice", "/other.slice/cairn-web.service")
	if st := g.guardPanel(); st.Guarded || st.Reason != "" {
		t.Errorf("panel.guard elsewhere: %+v", st)
	}
	step("cairn-web put elsewhere", false)
}
