// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/platform"
)

// dnfReplacing is "dnf install --assumeno MariaDB-server" from MariaDB's
// 11.4 repository on AlmaLinux 9 with the system's mariadb client
// installed (dnf 4.14, 2026-12-02), shortened: the packages it would
// replace are listed under those that obsolete them.
const dnfReplacing = `Dependencies resolved.
================================================================================
 Package                  Arch      Version                  Repository    Size
================================================================================
Installing:
 MariaDB-client           x86_64    11.4.14-1.el9            mdb          9.1 M
     replacing  mariadb.x86_64 3:10.5.29-5.el9
 MariaDB-server           x86_64    11.4.14-1.el9            mdb           18 M
Installing dependencies:
 MariaDB-common           x86_64    11.4.14-1.el9            mdb           88 k
     replacing  mariadb-common.x86_64 3:10.5.29-5.el9
 MariaDB-shared           x86_64    11.4.14-1.el9            mdb          129 k
     replacing  mariadb-connector-c.x86_64 3.2.6-2.el9_8
     replacing  mariadb-connector-c-config.noarch 3.2.6-2.el9_8
 galera-4                 x86_64    26.4.29-1.el9            mdb          1.2 M

Transaction Summary
================================================================================
Install  25 Packages

Operation aborted.
Total download size: 32 M
`

// aptNoRemoveOutput is how apt 3.0 (Debian 13) stops an install that
// would remove chrony when --no-remove forbids it (2026-12-02).
const aptNoRemoveOutput = `Reading package lists...
Building dependency tree...
Reading state information...
The following additional packages will be installed:
  libapparmor1 libsystemd-shared systemd
The following packages will be REMOVED:
  chrony
The following NEW packages will be installed:
  libapparmor1 libsystemd-shared systemd systemd-timesyncd
0 upgraded, 4 newly installed, 1 to remove and 9 not upgraded.
E: Packages need to be removed but remove is disabled.
`

func TestParseRemovals(t *testing.T) {
	for _, tc := range []struct {
		name, manager, out string
		want               []string
	}{
		{"apt", "apt-get", "Remv chrony [4.6.1-3+deb13u2]\nInst libsystemd-shared (257.13-1~deb13u1 Debian:13.8/stable [amd64])\n" +
			"Inst systemd-timesyncd (257.13-1~deb13u1 Debian:13.8/stable [amd64])\nConf systemd-timesyncd (257.13-1~deb13u1 Debian:13.8/stable [amd64])\n",
			[]string{"chrony"}},
		{"apt, removals purged", "apt-get", "Purg chrony [4.6.1-3+deb13u2]\nPurg ntpsec [1.2.3]\nRemv chrony [4.6.1-3+deb13u2]\n", []string{"chrony", "ntpsec"}},
		{"apt, several", "apt-get", "Remv mysql-client [8.0.46-0ubuntu0.24.04.5]\nRemv mysql-client-8.0 [8.0.46-0ubuntu0.24.04.5]\n" +
			"Remv mysql-client-core-8.0 [8.0.46-0ubuntu0.24.04.5]\nInst mariadb-common (1:10.11.14-0ubuntu0.24.04.1 Ubuntu:24.04/noble-updates [all])\n",
			[]string{"mysql-client", "mysql-client-8.0", "mysql-client-core-8.0"}},
		{"apt, nothing removed", "apt-get", "Inst nginx (1.26.3-3+deb13u10 Debian:13.8/stable [amd64])\nConf nginx (1.26.3-3+deb13u10 Debian:13.8/stable [amd64])\n", nil},
		{"apt, failed", "apt-get", "E: Unable to locate package nope\n", nil},
		{"dnf 4", "dnf", dnfReplacing, []string{"mariadb", "mariadb-common", "mariadb-connector-c", "mariadb-connector-c-config"}},
		{"dnf 5", "dnf", "Installing:\n MariaDB-client  x86_64  11.4.14-1.el9  mdb  9.1 MiB\n   replacing mariadb  x86_64  3:10.5.29-5.el9  <unknown>  0.0 B\n", []string{"mariadb"}},
		// An upgrade removes the oldest kernel once installonly_limit are
		// installed: that is how kernels are kept, not a replacement.
		{"dnf, kernel kept to the limit", "dnf", "Installing:\n kernel-core  x86_64  5.14.0-611.el9  baseos  18 M\nUpgrading:\n openssl  x86_64  1:3.5.1-4.el9  baseos  1.5 M\n" +
			"Removing:\n kernel-core  x86_64  5.14.0-427.el9  @baseos  60 M\n\nTransaction Summary\nInstall  1 Package\nUpgrade  1 Package\nRemove   1 Package\n", nil},
		{"dnf, conflict refused by dnf itself", "dnf", "Error: \n Problem: problem with installed package foo-1-1.el9.x86_64\n  - package bar-1-1.el9.x86_64 conflicts with foo\n" +
			"(try to add '--allowerasing' to command line to replace conflicting packages or '--skip-broken' to skip uninstallable packages)\n", nil},
		{"apt output read as dnf", "dnf", "Remv chrony [4.6.1-3+deb13u2]\n", nil},
	} {
		if got := parseRemovals(tc.manager, tc.out); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAptRemoveStopped(t *testing.T) {
	if gone, ok := aptRemoveStopped(aptNoRemoveOutput); !ok || !slices.Equal(gone, []string{"chrony"}) {
		t.Errorf("apt 3.0: %v %v", gone, ok)
	}
	// Purged packages carry a star; a long list wraps.
	out := "The following packages will be REMOVED:\n  chrony* libfoo1*\n  ntpsec*\nThe following NEW packages will be installed:\n  systemd-timesyncd\n" + aptRemoveDisabled + "\n"
	if gone, ok := aptRemoveStopped(out); !ok || !slices.Equal(gone, []string{"chrony", "libfoo1", "ntpsec"}) {
		t.Errorf("purged: %v %v", gone, ok)
	}
	// With -qq apt prints the error only.
	if gone, ok := aptRemoveStopped(aptRemoveDisabled + "\n"); !ok || gone != nil {
		t.Errorf("quiet: %v %v", gone, ok)
	}
	if _, ok := aptRemoveStopped("E: Unable to locate package nope\n"); ok {
		t.Error("another failure taken for a removal")
	}
}

func TestWithPkgOptions(t *testing.T) {
	for _, tc := range []struct{ args, opts, want []string }{
		{[]string{"install", "nginx"}, []string{"-y", "--no-remove"}, []string{"install", "-y", "--no-remove", "nginx"}},
		{[]string{"-o", "Dir::Etc::SourceList=/x", "install", "--no-install-recommends", "a=1"}, []string{"-s"},
			[]string{"-o", "Dir::Etc::SourceList=/x", "install", "-s", "--no-install-recommends", "a=1"}},
		{[]string{"--setopt=reposdir=/x", "upgrade", "--exclude=cairn"}, []string{"--assumeno"},
			[]string{"--setopt=reposdir=/x", "upgrade", "--assumeno", "--exclude=cairn"}},
		{[]string{"-q"}, []string{"-y"}, []string{"-q", "-y"}},
	} {
		in := slices.Clone(tc.args)
		if got := withPkgOptions(tc.args, tc.opts...); !slices.Equal(got, tc.want) || !slices.Equal(tc.args, in) {
			t.Errorf("%q + %q: %q (args now %q)", in, tc.opts, got, tc.args)
		}
	}
}

// Any software's install is simulated first and refused when apt would
// remove installed packages, not only that of a time daemon; nothing is
// installed. Without removals it runs with --no-remove.
func TestEveryInstallIsSimulated(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{systemd: true,
		madison:    " unar | 1.10.7+ds1+really1.10.1-2+b1 | http://deb.debian.org/debian bookworm/main amd64 Packages",
		installed:  map[string]string{"something": "1"},
		installSim: "Remv something [1]\nInst unar (1.10.7+ds1+really1.10.1-2+b1 Debian:12.15/oldstable [amd64])\n"}
	f.use(t)
	_, o, r := softwareFor(t, cat, "debian-12", bookworm, "apt")
	req := helperapi.SoftwareRequest{Software: "unar", Line: "1.10"}
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, req)
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodePkgInstallRemoves ||
		op.Error.Params["software"] != "unar" || op.Error.Params["line"] != "1.10" || op.Error.Params["packages"] != "something" {
		t.Fatalf("unar: %+v\n%s", op.Error, log)
	}
	if f.ran("apt-get install") || f.installed["unar"] != "" || f.installed["something"] == "" ||
		!strings.Contains(log, "Installing The Unarchiver (unar) 1.10 would remove these installed packages: something. Nothing was installed") {
		t.Fatalf("installed despite the refusal: %v\n%s", f.cmds, log)
	}

	f.installSim = "Inst unar (1.10.7+ds1+really1.10.1-2+b1 Debian:12.15/oldstable [amd64])\n"
	if op, log = runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, req); op.State != helperapi.OpSucceeded ||
		!f.ran("apt-get install -y --no-remove --no-install-recommends -o Dpkg::Options::=--force-confold unar=1.10.7+ds1+really1.10.1-2+b1") {
		t.Fatalf("unar: %+v %v\n%s", op.Error, f.cmds, log)
	}
}

// apt's --no-remove stops an install the simulation did not show to remove
// anything (it failed, or the system changed in between): that is the
// same refusal, with the packages apt listed.
func TestNoRemoveStopsWhatTheSimulationMissed(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{systemd: true,
		madison:     " systemd-timesyncd | 257.13-1~deb13u1 | http://deb.debian.org/debian trixie/main amd64 Packages",
		installed:   map[string]string{"chrony": "4.6.1-3+deb13u2"},
		failInstall: "systemd-timesyncd=",
		hook: func(cmd string, log io.Writer) {
			if strings.HasPrefix(cmd, "apt-get install -y --no-remove ") {
				_, _ = io.WriteString(log, aptNoRemoveOutput)
			}
		}}
	f.use(t)
	_, o, r := softwareFor(t, cat, "debian-13", trixie, "apt")
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "systemd-timesyncd", Line: "257"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodePkgInstallRemoves ||
		op.Error.Params["packages"] != "chrony" || op.Error.Params["software"] != "systemd-timesyncd" || f.installed["chrony"] == "" {
		t.Fatalf("refusal: %+v\n%s", op.Error, log)
	}
	if !strings.Contains(log, "Installing systemd-timesyncd 257 would remove these installed packages: chrony.") {
		t.Fatalf("log: %s", log)
	}
}

// dnf removes nothing else for an install without --allowerasing (which
// the panel never passes), but replaces what a package it installs
// obsoletes: that install is refused the same way.
func TestDNFInstallReplacingPackagesIsRefused(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{repoquery: "chrony 4.8-1.el9\n", installed: map[string]string{"ntpsec": "1.2.3-1.el9"},
		simulate: func(string, []string) string {
			return "Installing:\n chrony  x86_64  4.8-1.el9  baseos  300 k\n     replacing  ntpsec.x86_64 1.2.3-1.el9\n"
		}}
	f.use(t)
	_, o, r := softwareFor(t, cat, "el-9", platform.OSRelease{ID: "rocky", VersionID: "9.7"}, "dnf")
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "chrony", Line: "4"})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodePkgInstallRemoves ||
		op.Error.Params["packages"] != "ntpsec" || op.Error.Params["software"] != "chrony" || op.Error.Params["line"] != "4" {
		t.Fatalf("refusal: %+v\n%s", op.Error, log)
	}
	if !f.ran("query dnf install --assumeno chrony-4.8-1.el9") || f.ran("dnf install") || f.installed["chrony"] != "" {
		t.Fatalf("commands: %v", f.cmds)
	}
}

// In a transaction of several lines, the one that would remove packages
// is refused on its own and the others are installed.
func TestInstallSetRefusesOnlyTheLineThatRemoves(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{systemd: true, madison: trixieMadison, installed: map[string]string{"mysql-client-core": "8.4.7-1"},
		simulate: func(_ string, args []string) string {
			if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "mariadb-server=") }) {
				return "Remv mysql-client-core [8.4.7-1]\nInst mariadb-server (1:11.8.3-0+deb13u1 Debian:13.8/stable [amd64])\n"
			}
			return "Inst nginx (1.26.3-3+deb13u10 Debian:13.8/stable [amd64])\n"
		}}
	f.use(t)
	_, o, r := softwareFor(t, cat, "debian-13", trixie, "apt")
	op, res, log := runSetOp(t, o, r,
		helperapi.SoftwareRequest{Software: "nginx", Line: "1.26"},
		helperapi.SoftwareRequest{Software: "mariadb", Line: "11.8"},
	)
	if op.State != helperapi.OpSucceeded || res.Items[0].Result == nil || res.Items[0].Error != nil || res.Items[1].Result != nil {
		t.Fatalf("op %s %+v %+v\n%s", op.State, op.Error, res.Items, log)
	}
	if e := res.Items[1].Error; e == nil || e.Code != helperapi.CodePkgInstallRemoves || e.Params["software"] != "mariadb" ||
		e.Params["line"] != "11.8" || e.Params["packages"] != "mysql-client-core" {
		t.Fatalf("mariadb: %+v", e)
	}
	// Only nginx's own transaction ran; the combined one and MariaDB's
	// were refused before they started.
	if f.count("apt-get install") != 1 || !f.ran("apt-get install -y --no-remove --no-install-recommends -o Dpkg::Options::=--force-confold nginx=") ||
		f.installed["mariadb-server"] != "" || f.installed["mysql-client-core"] == "" || !strings.Contains(log, "Not installed: MariaDB 11.8.") {
		t.Fatalf("commands %v\n%s", f.cmds, log)
	}
}

// Installing a PHP extension is refused the same way; the error names the
// packages only.
func TestExtensionInstallRemovesNothing(t *testing.T) {
	f := &fakeSystem{systemd: true, isActive: "active",
		installed:  map[string]string{"php8.4-fpm": "8.4.27-1~deb13u1", "php8.4-cli": "8.4.27-1~deb13u1", "libicu-old": "1"},
		phpModules: "[PHP Modules]\nCore\n",
		installSim: "Remv libicu-old [1]\nInst php8.4-intl (8.4.27-1~deb13u1 Debian:13.8/stable [amd64])\n"}
	_, o, r := lineSoftware(t, f)
	op, log := runLineOp(t, o, r, helperapi.ActionPkgExtApply, helperapi.ExtApplyRequest{Software: "php", Line: "8.4", Install: []string{"intl"}})
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodePkgInstallRemoves || op.Error.Params["packages"] != "libicu-old" ||
		op.Error.Params["software"] != nil {
		t.Fatalf("refusal: %+v\n%s", op.Error, log)
	}
	if f.ran("apt-get install") || f.ran("systemctl reload") || f.installed["libicu-old"] == "" ||
		!strings.Contains(log, "Installing php8.4-intl for PHP 8.4 would remove these installed packages: libicu-old.") {
		t.Fatalf("commands %v\n%s", f.cmds, log)
	}
}

// The system's updates are refused as a whole on apt when installing them
// would remove packages (apt's resolver may remove one to upgrade
// another). On dnf they go on when new packages obsolete installed ones,
// the distribution's way of renaming or splitting packages, and the log
// names the replaced packages. dnf removing the oldest kernel is not a
// replacement.
func TestSystemUpdateRemovesNothing(t *testing.T) {
	stubPackageManager(t)
	oldRun, oldQuery := runCommand, queryCommand
	t.Cleanup(func() { runCommand, queryCommand = oldRun, oldQuery })
	var ran []string
	runCommand = func(_ context.Context, _ io.Writer, name string, args ...string) error {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return nil
	}
	sim := ""
	queryCommand = func(_ context.Context, name string, args ...string) (string, error) {
		switch {
		case name == "apt-get" && slices.Equal(args, []string{"-s", "--with-new-pkgs", "upgrade"}):
			return "Inst libfoo2 [2.0-1] (2.0-2 Debian-Security:13/stable-security [amd64])\n", nil
		case name == "apt-get" && len(args) > 1 && args[0] == "install" && args[1] == "-s":
			return sim, nil
		case name == "dnf" && len(args) > 1 && args[0] == "upgrade" && args[1] == "--assumeno":
			return sim, &execx.ExitError{Name: name, ExitCode: 1}
		}
		return "", nil
	}
	for _, tc := range []struct {
		manager, sim, gone, want, logged string
	}{
		{"apt", "Remv libfoo1 [1.0-1]\nInst libfoo2 [2.0-1] (2.0-2 Debian-Security:13/stable-security [amd64])\n", "libfoo1", "", ""},
		{"apt", "Inst libfoo2 [2.0-1] (2.0-2 Debian-Security:13/stable-security [amd64])\n", "",
			"apt-get install -y --no-remove --only-upgrade -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold libfoo2", ""},
		{"dnf", "Installing:\n iwlwifi-dvm-firmware  noarch  20250812-151.el9  baseos  1 M\n     replacing  iwl100-firmware.noarch 39.31.5.1-146.el9\n", "",
			"dnf upgrade -y --exclude=cairn", "The updates replace these installed packages, which new packages obsolete: iwl100-firmware.\n"},
		{"dnf", "Installing:\n kernel-core  x86_64  5.14.0-611.el9  baseos  18 M\nRemoving:\n kernel-core  x86_64  5.14.0-427.el9  @baseos  60 M\n", "",
			"dnf upgrade -y --exclude=cairn", ""},
	} {
		ran, sim = nil, tc.sim
		h := &Host{StateDir: t.TempDir(), Root: t.TempDir(), Software: &Software{Manager: tc.manager, Log: slog.New(slog.DiscardHandler)}}
		var log strings.Builder
		_, err := h.installUpdates(t.Context(), helperapi.Caller{}, helperapi.UpdatesInstallRequest{}, &log)
		if tc.gone != "" {
			var he *helperapi.Error
			if !errors.As(err, &he) || he.Code != helperapi.CodePkgInstallRemoves || he.Params["packages"] != tc.gone || he.Params["software"] != nil ||
				len(ran) != 0 || !strings.Contains(log.String(), "Installing the updates would remove these installed packages: "+tc.gone+".") {
				t.Errorf("%s: %v %v\n%s", tc.manager, err, ran, log.String())
			}
			continue
		}
		if err != nil || !slices.Equal(ran, []string{tc.want}) {
			t.Errorf("%s: %v %v", tc.manager, err, ran)
		}
		if tc.logged != "" && !strings.Contains(log.String(), tc.logged) {
			t.Errorf("%s: log\n%s", tc.manager, log.String())
		}
	}
}

// The panel's own update does not remove packages either: should a
// dependency the new version added conflict with an installed package
// (apt) or obsolete one (dnf), it is not completed, and the update rolls
// back as after any failed installation.
func TestSelfUpdateRemovesNothing(t *testing.T) {
	old := updateCommand
	t.Cleanup(func() { updateCommand = old })
	for _, tc := range []struct {
		file, sim, gone string
		want            []string
	}{
		{"/u/cairn_0.2.0_amd64.deb", "Remv chrony [4.3-2+deb12u3]\nInst nftables (1.0.6-2+deb12u2 Debian:12.15/oldstable [amd64])\n", "chrony",
			[]string{"dpkg -i /u/cairn_0.2.0_amd64.deb", "apt-get update -qq", "apt-get install -s --no-install-recommends /u/cairn_0.2.0_amd64.deb"}},
		{"/u/cairn_0.2.0_amd64.deb", "Inst nftables (1.0.6-2+deb12u2 Debian:12.15/oldstable [amd64])\n", "",
			[]string{"dpkg -i /u/cairn_0.2.0_amd64.deb", "apt-get update -qq", "apt-get install -s --no-install-recommends /u/cairn_0.2.0_amd64.deb",
				"apt-get install -y --no-remove --no-install-recommends /u/cairn_0.2.0_amd64.deb"}},
		{"/u/cairn-0.2.0-1.x86_64.rpm", "Installing:\n nftables  x86_64  1:1.0.9-3.el9  baseos  400 k\n     replacing  iptables-nft.x86_64 1.8.10-4.el9\n", "iptables-nft",
			[]string{"rpm -U /u/cairn-0.2.0-1.x86_64.rpm", "dnf install --assumeno /u/cairn-0.2.0-1.x86_64.rpm"}},
	} {
		var ran []string
		updateCommand = func(limit time.Duration, name string, args ...string) (string, error) {
			cmd := name + " " + strings.Join(args, " ")
			ran = append(ran, cmd)
			switch {
			case strings.HasPrefix(cmd, "dpkg -i "), strings.HasPrefix(cmd, "rpm -U "):
				return "dependency problems\n", &execx.ExitError{Name: name, ExitCode: 1}
			case strings.Contains(cmd, " -s "), strings.Contains(cmd, " --assumeno "):
				if limit != simulateTimeout {
					t.Errorf("%s: limit %v", cmd, limit)
				}
				return tc.sim, nil
			}
			return "", nil
		}
		var out strings.Builder
		err := install(tc.file, false, &out)
		if (err != nil) != (tc.gone != "") || !slices.Equal(ran, tc.want) {
			t.Errorf("%s: %v %q\n%s", tc.file, err, ran, out.String())
		}
		if tc.gone != "" && !strings.Contains(out.String(), "would remove these installed packages: "+tc.gone+", so it was not completed") {
			t.Errorf("%s: log %s", tc.file, out.String())
		}
	}
}

// Every package manager transaction that installs or upgrades packages
// goes through runInstall, which refuses one that would remove installed
// packages: none calls runPackageManager with its command written out.
func TestEveryInstallGoesThroughRunInstall(t *testing.T) {
	commands := map[string]bool{`"install"`: true, `"upgrade"`: true, `"reinstall"`: true, `"downgrade"`: true,
		`"distro-sync"`: true, `"dist-upgrade"`: true, `"full-upgrade"`: true, `"--only-upgrade"`: true}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	calls := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn, ok := call.Fun.(*ast.Ident)
			if !ok || fn.Name != "runPackageManager" && fn.Name != "runInstall" {
				return true
			}
			calls++
			if fn.Name != "runPackageManager" {
				return true
			}
			for _, a := range call.Args {
				ast.Inspect(a, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && commands[lit.Value] {
						t.Errorf("%s: runPackageManager runs %s without the removal check (use runInstall)", fset.Position(call.Pos()), lit.Value)
					}
					return true
				})
			}
			return true
		})
	}
	if calls == 0 {
		t.Fatal("found no package manager call at all")
	}
}
