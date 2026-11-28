// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/platform"
)

// anonServer answers the helper's statements about anonymous accounts as
// MariaDB and MySQL do: an anonymous account per host, and a client that
// stops at the first statement that fails.
type anonServer struct {
	t  *testing.T
	mu sync.Mutex
	// hosts of the anonymous accounts the server has.
	hosts []string
	// failDrop makes DROP USER of this host fail; lookupErr makes every
	// look at the accounts fail, readBackErr only the ones after a drop.
	failDrop               string
	lookupErr, readBackErr error
	scripts                []string
	dropped                bool
}

func (a *anonServer) use(t *testing.T) {
	t.Helper()
	a.t = t
	oldRun, oldWait := dbRun, dbRetryWait
	t.Cleanup(func() { dbRun, dbRetryWait = oldRun, oldWait })
	dbRetryWait = time.Millisecond
	dbRun = func(_ context.Context, c execx.Cmd) (execx.Result, error) {
		var data []byte
		if c.Stdin != nil {
			data, _ = io.ReadAll(c.Stdin)
		}
		script, ok := strings.CutPrefix(string(data), mysqlSession)
		if !ok {
			a.t.Errorf("script without the session line: %q", data)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.scripts = append(a.scripts, script)
		var out strings.Builder
		for n, stmt := range strings.Split(strings.TrimSpace(script), "\n") {
			switch {
			case stmt == "SELECT 'h', Host FROM mysql.user WHERE User = '';":
				if a.lookupErr != nil {
					return execx.Result{}, a.lookupErr
				}
				if a.dropped && a.readBackErr != nil {
					return execx.Result{}, a.readBackErr
				}
				for _, h := range a.hosts {
					fmt.Fprintf(&out, "h\t%s\n", h)
				}
			case strings.HasPrefix(stmt, "DROP USER ''@'") && strings.HasSuffix(stmt, "';"):
				a.dropped = true
				h := strings.TrimSuffix(strings.TrimPrefix(stmt, "DROP USER ''@'"), "';")
				if h == a.failDrop || !slices.Contains(a.hosts, h) {
					return execx.Result{Stdout: []byte(out.String())},
						exitErr(fmt.Sprintf("ERROR 1396 (HY000) at line %d: Operation DROP USER failed for ''@'%s'", n+2, h))
				}
				a.hosts = slices.DeleteFunc(a.hosts, func(x string) bool { return x == h })
			default:
				a.t.Errorf("unexpected statement %q", stmt)
				return execx.Result{}, exitErr("ERROR 1064 (42000): unexpected")
			}
		}
		return execx.Result{Stdout: []byte(out.String())}, nil
	}
}

func (a *anonServer) ran(part string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(a.scripts, func(s string) bool { return strings.Contains(s, part) })
}

func (a *anonServer) ranAny() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.scripts) > 0
}

// anonCase is a MariaDB or MySQL line from the system repositories, with
// what the package manager offers of it.
type anonCase struct {
	name, release, manager string
	osr                    platform.OSRelease
	software, line         string
	madison, repoquery     string
}

var anonCases = []anonCase{
	{name: "MariaDB on EL 9", release: "el-9", manager: "dnf", osr: platform.OSRelease{ID: "rocky", VersionID: "9.7"},
		software: "mariadb", line: "10.5", repoquery: "mariadb-server 3:10.5.29-5.el9\n"},
	{name: "MariaDB on Debian 13", release: "debian-13", manager: "apt", osr: trixie,
		software: "mariadb", line: "11.8", madison: trixieMadison},
	{name: "MySQL on Ubuntu 26.04", release: "ubuntu-26.04", manager: "apt", osr: platform.OSRelease{ID: "ubuntu", VersionID: "26.04", Codename: "resolute"},
		software: "mysql", line: "8.4", madison: " mysql-server | 8.4.7-0ubuntu1 | http://archive.ubuntu.com/ubuntu resolute/main amd64 Packages\n"},
}

// install installs the case's line with the anonymous accounts dropped as
// the helper wires it, and returns the result and the log.
func (c anonCase) install(t *testing.T, a *anonServer, prepare func(s *Software)) (helperapi.Op, helperapi.InstallResult, string) {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{systemd: true, madison: c.madison, repoquery: c.repoquery}
	f.use(t)
	s, o, r := softwareFor(t, cat, c.release, c.osr, c.manager)
	d := &DBs{Software: s, Root: s.Root}
	s.MySQLInstalled = d.DropAnonymous
	a.use(t)
	if prepare != nil {
		prepare(s)
	}
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: c.software, Line: c.line})
	var res helperapi.InstallResult
	_ = json.Unmarshal(op.Result, &res)
	return op, res, log
}

// The anonymous accounts a fresh MariaDB or MySQL server has right after
// the panel installed it are dropped, and said so, before anyone uses
// them: the one at localhost would refuse the users the panel makes for
// any host when they connect from this machine.
func TestInstallDropsTheAnonymousAccounts(t *testing.T) {
	for _, c := range anonCases {
		t.Run(c.name, func(t *testing.T) {
			a := &anonServer{hosts: []string{"localhost", "srv1.example.com"}}
			op, res, log := c.install(t, a, nil)
			if op.State != helperapi.OpSucceeded || !res.ServicesStarted {
				t.Fatalf("install: %+v %+v\n%s", op.Error, res, log)
			}
			want := []string{"''@'localhost'", "''@'srv1.example.com'"}
			if res.Anonymous == nil || !slices.Equal(res.Anonymous.Found, want) || !slices.Equal(res.Anonymous.Dropped, want) ||
				len(res.Anonymous.Left) != 0 || res.Anonymous.Error != nil {
				t.Fatalf("anonymous: %+v\n%s", res.Anonymous, log)
			}
			if !a.ran("DROP USER ''@'localhost';\nDROP USER ''@'srv1.example.com';\n") || len(a.hosts) != 0 {
				t.Fatalf("scripts %q, left %v", a.scripts, a.hosts)
			}
			for _, line := range []string{
				"Looking for the anonymous accounts of ",
				"The server has anonymous accounts, which would take the connections from this machine of every user whose account is for any host: ''@'localhost', ''@'srv1.example.com'.",
				"Dropped the anonymous accounts ''@'localhost', ''@'srv1.example.com'.",
			} {
				if !strings.Contains(log, line) {
					t.Errorf("log lacks %q:\n%s", line, log)
				}
			}
			// They go only once the service runs.
			if i, j := strings.Index(log, "systemctl enable --now"), strings.Index(log, "DROP USER"); i < 0 || j < i {
				t.Errorf("dropped before the service started:\n%s", log)
			}
		})
	}
}

// A server without anonymous accounts (Debian's packages, MySQL) is left
// as it is.
func TestInstallWithoutAnonymousAccounts(t *testing.T) {
	for _, c := range anonCases {
		t.Run(c.name, func(t *testing.T) {
			a := &anonServer{}
			op, res, log := c.install(t, a, nil)
			if op.State != helperapi.OpSucceeded || res.Anonymous == nil || len(res.Anonymous.Found) != 0 ||
				len(res.Anonymous.Dropped) != 0 || res.Anonymous.Error != nil {
				t.Fatalf("install: %+v %+v\n%s", op.Error, res.Anonymous, log)
			}
			if a.ran("DROP USER") || !strings.Contains(log, "The server has no anonymous accounts.") {
				t.Fatalf("scripts %q\n%s", a.scripts, log)
			}
		})
	}
}

// A drop that fails does not fail the install: the log and the result say
// what is gone and what is still there.
func TestInstallSucceedsWhenTheAnonymousAccountsStay(t *testing.T) {
	for _, c := range anonCases {
		t.Run(c.name, func(t *testing.T) {
			// The second statement fails; the first one is done.
			a := &anonServer{hosts: []string{"localhost", "srv1"}, failDrop: "srv1"}
			op, res, log := c.install(t, a, nil)
			if op.State != helperapi.OpSucceeded {
				t.Fatalf("install failed: %+v\n%s", op.Error, log)
			}
			an := res.Anonymous
			if an == nil || an.Error == nil || an.Error.Code != helperapi.CodeDBQuery ||
				!slices.Equal(an.Dropped, []string{"''@'localhost'"}) || !slices.Equal(an.Left, []string{"''@'srv1'"}) {
				t.Fatalf("anonymous: %+v\n%s", an, log)
			}
			for _, line := range []string{
				"Dropped the anonymous accounts ''@'localhost'.",
				"Dropping the anonymous accounts failed: ",
				"ERROR 1396 (HY000) at line 3: Operation DROP USER failed for ''@'srv1'",
				"Still there: ''@'srv1'. Users whose account is for any host cannot sign in from this machine until they are dropped",
			} {
				if !strings.Contains(log, line) {
					t.Errorf("log lacks %q:\n%s", line, log)
				}
			}

			// The server cannot be asked at all.
			a = &anonServer{hosts: []string{"localhost"}, lookupErr: exitErr("ERROR 1698 (28000): Access denied for user 'root'@'localhost'")}
			op, res, log = c.install(t, a, nil)
			if op.State != helperapi.OpSucceeded || res.Anonymous == nil || res.Anonymous.Error == nil ||
				res.Anonymous.Error.Code != helperapi.CodeDBAccessDenied || len(res.Anonymous.Found) != 0 || a.ran("DROP USER") {
				t.Fatalf("denied: %+v %+v\n%s", op.Error, res.Anonymous, log)
			}
			if !strings.Contains(log, "Looking for anonymous accounts failed: ") {
				t.Errorf("log:\n%s", log)
			}

			// The drop fails and what is left cannot be read back: none is
			// counted as gone.
			a = &anonServer{hosts: []string{"localhost"}, failDrop: "localhost", readBackErr: exitErr("ERROR 2013 (HY000): Lost connection to server during query")}
			op, res, log = c.install(t, a, nil)
			if op.State != helperapi.OpSucceeded || res.Anonymous == nil || res.Anonymous.Error == nil ||
				len(res.Anonymous.Dropped) != 0 || !slices.Equal(res.Anonymous.Left, []string{"''@'localhost'"}) {
				t.Fatalf("unknown: %+v %+v\n%s", op.Error, res.Anonymous, log)
			}
			if !strings.Contains(log, "Which of them are gone could not be read back (") {
				t.Errorf("log:\n%s", log)
			}
		})
	}
}

// Accounts on a data directory a server used before the install are
// someone's: the panel leaves them alone, as on any server it did not
// install, and so it does without systemd, where the server does not run.
func TestInstallLeavesOtherAnonymousAccountsAlone(t *testing.T) {
	for _, c := range anonCases {
		t.Run(c.name, func(t *testing.T) {
			markers := []string{"mysql/global_priv.MAD", "mysql/user.frm"}
			if c.software == "mysql" {
				markers = []string{"mysql.ibd", "mysql/general_log.CSM"}
			}
			for _, marker := range markers {
				a := &anonServer{hosts: []string{"localhost"}}
				op, res, log := c.install(t, a, func(s *Software) {
					writeSystemFile(t, s.Root, "/var/lib/mysql/"+marker, "x")
				})
				if op.State != helperapi.OpSucceeded || res.Anonymous != nil || a.ranAny() {
					t.Fatalf("%s: %+v %+v %q\n%s", marker, op.Error, res.Anonymous, a.scripts, log)
				}
				if !strings.Contains(log, "The data directory /var/lib/mysql held accounts before this install: the panel leaves them as they are.") {
					t.Errorf("%s: log:\n%s", marker, log)
				}
			}

			a := &anonServer{hosts: []string{"localhost"}}
			op, res, log := c.install(t, a, func(*Software) { systemdRunning = func() bool { return false } })
			if op.State != helperapi.OpSucceeded || res.Anonymous != nil || a.ranAny() || !strings.Contains(log, "is not running, so its anonymous accounts were not looked for") {
				t.Fatalf("without systemd: %+v %+v\n%s", op.Error, res.Anonymous, log)
			}
		})
	}
}

// Other software never gets near the accounts.
func TestInstallOtherSoftwareLeavesTheAccounts(t *testing.T) {
	c := anonCases[1]
	a := &anonServer{hosts: []string{"localhost"}}
	c.software, c.line = "php", "8.4"
	op, res, log := c.install(t, a, nil)
	if op.State != helperapi.OpSucceeded || res.Anonymous != nil || a.ranAny() {
		t.Fatalf("php: %+v %+v\n%s", op.Error, res.Anonymous, log)
	}
}

// An install set (the first-login wizard) drops them as well, and says so
// in the item of the line.
func TestInstallSetDropsTheAnonymousAccounts(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{systemd: true, madison: trixieMadison}
	f.use(t)
	s, o, r := softwareFor(t, cat, "debian-13", trixie, "apt")
	d := &DBs{Software: s, Root: s.Root}
	s.MySQLInstalled = d.DropAnonymous
	a := &anonServer{hosts: []string{"localhost"}}
	a.use(t)
	op, res, log := runSetOp(t, o, r, helperapi.SoftwareRequest{Software: "nginx", Line: "1.26"}, helperapi.SoftwareRequest{Software: "mariadb", Line: "11.8"})
	if op.State != helperapi.OpSucceeded || len(res.Items) != 2 || res.Items[0].Result == nil || res.Items[1].Result == nil {
		t.Fatalf("set: %+v %+v\n%s", op.Error, res, log)
	}
	if res.Items[0].Result.Anonymous != nil {
		t.Errorf("nginx: %+v", res.Items[0].Result.Anonymous)
	}
	if an := res.Items[1].Result.Anonymous; an == nil || !slices.Equal(an.Dropped, []string{"''@'localhost'"}) || an.Error != nil {
		t.Fatalf("mariadb: %+v\n%s", an, log)
	}
	if len(a.hosts) != 0 || !strings.Contains(log, "Dropped the anonymous accounts ''@'localhost'.") {
		t.Fatalf("left %v\n%s", a.hosts, log)
	}
}

// The status reports the anonymous accounts of a server the panel did not
// install, and drops nothing.
func TestMySQLStatusReportsAnonymousAccounts(t *testing.T) {
	e := newDBEnv(t, map[string]string{"mariadb-server": mariadbInstalled})
	rows := []string{
		"v\t11.8.3-MariaDB-0+deb13u1", "bind_address\t127.0.0.1", "port\t3306", "skip_networking\tOFF",
		"d\tshop\t4096",
		// As the client prints them: the empty name is an empty column.
		"u\t\tlocalhost", "u\t\tsrv1.example.com", "u\tPUBLIC\t", "u\troot\tlocalhost", "u\tshop\t%",
	}
	e.reply = func(dbCall) (string, error) { return strings.Join(rows, "\n"), nil }
	m := e.status().Engines[0]
	if !slices.Equal(m.AnonymousAccounts, []string{"''@'localhost'", "''@'srv1.example.com'"}) {
		t.Fatalf("anonymous accounts %v", m.AnonymousAccounts)
	}
	// They are no users of the panel's list.
	for _, u := range m.Users {
		if u.Name == "" {
			t.Fatalf("users %+v", m.Users)
		}
	}
	if strings.Contains(e.script(), "DROP") {
		t.Fatalf("the status changed the server:\n%s", e.script())
	}

	rows = rows[:len(rows)-5]
	rows = append(rows, "u\troot\tlocalhost", "u\tshop\t%")
	if m := e.status().Engines[0]; m.AnonymousAccounts != nil {
		t.Fatalf("none: %v", m.AnonymousAccounts)
	}
}

// What the data directory says about accounts made before an install.
func TestDataHasAccounts(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "mysql-data")
	if dataHasAccounts(dir) {
		t.Fatal("no directory")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if dataHasAccounts(dir) {
		t.Fatal("empty directory")
	}
	writeSystemFile(t, dir, "/ib_logfile0", "x")
	if dataHasAccounts(dir) {
		t.Fatal("no system database")
	}
	writeSystemFile(t, dir, "/mysql/db.opt", "x")
	if !dataHasAccounts(dir) {
		t.Fatal("MariaDB's mysql/")
	}
	if err := os.RemoveAll(filepath.Join(dir, "mysql")); err != nil {
		t.Fatal(err)
	}
	writeSystemFile(t, dir, "/mysql.ibd", "x")
	if !dataHasAccounts(dir) {
		t.Fatal("MySQL's mysql.ibd")
	}
	// Whatever has the name counts, a link too; so does what cannot be read
	// as a directory.
	if err := os.Remove(filepath.Join(dir, "mysql.ibd")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent", filepath.Join(dir, "mysql")); err != nil {
		t.Fatal(err)
	}
	if !dataHasAccounts(dir) {
		t.Fatal("a link named mysql")
	}
	file := filepath.Join(root, "file")
	writeSystemFile(t, root, "/file", "x")
	if !dataHasAccounts(file) {
		t.Fatal("a file instead of the directory")
	}
}
