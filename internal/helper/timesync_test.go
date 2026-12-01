// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/platform"
)

var bookworm = platform.OSRelease{ID: "debian", VersionID: "12", Codename: "bookworm"}

// The host page offers systemd-timesyncd where Debian has no time
// synchronization service. It conflicts with every other time daemon, and
// apt would remove one installed outside the panel to make room (it does:
// "Remv chrony", checked in a Debian 12 container 2026-12-01): that install
// is refused, and nothing is installed.
func TestTimeSyncInstallRemovesNothing(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{systemd: true,
		madison:   " systemd-timesyncd | 252.39-1~deb12u2 | http://deb.debian.org/debian bookworm/main amd64 Packages",
		installed: map[string]string{"chrony": "4.3-2+deb12u3"},
		installSim: "Remv chrony [4.3-2+deb12u3]\n" +
			"Inst systemd (252.39-1~deb12u2 Debian:12.15/oldstable [amd64])\n" +
			"Inst systemd-timesyncd (252.39-1~deb12u2 Debian:12.15/oldstable [amd64])\n"}
	f.use(t)
	_, o, r := softwareFor(t, cat, "debian-12", bookworm, "apt")

	req := helperapi.SoftwareRequest{Software: "systemd-timesyncd", Line: "252"}
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, req)
	if op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodePkgInstallRemoves || op.Error.Params["packages"] != "chrony" ||
		op.Error.Params["software"] != "systemd-timesyncd" || op.Error.Params["line"] != "252" {
		t.Fatalf("refusal: %+v\n%s", op.Error, log)
	}
	if !f.ran("query apt-get install -s --no-install-recommends systemd-timesyncd=252.39-1~deb12u2") ||
		f.ran("apt-get install -y") || f.ran("systemctl") || f.installed["chrony"] == "" || f.installed["systemd-timesyncd"] != "" {
		t.Fatalf("installed despite the refusal: %v %v", f.cmds, f.installed)
	}
	if !strings.Contains(log, "Installing systemd-timesyncd 252 would remove chrony") {
		t.Fatalf("log: %s", log)
	}

	// Once nothing has to go, it is installed and started, and timedated
	// restarted so that timedatectl sees it at once.
	delete(f.installed, "chrony")
	f.installSim = "Inst systemd-timesyncd (252.39-1~deb12u2 Debian:12.15/oldstable [amd64])\n"
	op, log = runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, req)
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("install: %+v\n%s", op.Error, log)
	}
	var res helperapi.InstallResult
	_ = json.Unmarshal(op.Result, &res)
	if res.Software != "systemd-timesyncd" || res.Method != catalog.MethodSystem || len(res.Packages) != 1 || res.Packages[0].Version != "252.39-1~deb12u2" || !res.ServicesStarted {
		t.Fatalf("result: %+v", res)
	}
	if !f.ran("apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold systemd-timesyncd=252.39-1~deb12u2") ||
		!f.ran("systemctl enable --now systemd-timesyncd") || !f.ran("systemctl try-restart systemd-timedated.service") {
		t.Fatalf("commands: %v", f.cmds)
	}
}

// Only software that must not replace anything has its install simulated:
// other software installs as before, whatever apt would do.
func TestOnlyNoRemovalsSoftwareIsSimulated(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{systemd: true,
		madison:    " unar | 1.10.7+ds1+really1.10.1-2+b1 | http://deb.debian.org/debian bookworm/main amd64 Packages",
		installSim: "Remv something [1]\n"}
	f.use(t)
	_, o, r := softwareFor(t, cat, "debian-12", bookworm, "apt")
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "unar", Line: "1.10"})
	if op.State != helperapi.OpSucceeded || f.ran("query apt-get install -s") || f.ran("systemctl try-restart") {
		t.Fatalf("unar: %+v %v\n%s", op.Error, f.cmds, log)
	}
}

// On EL, chrony comes from the system's repositories with dnf, which
// removes nothing for an install by itself: no simulation. Without systemd
// (containers) nothing is started or restarted.
func TestChronyOnEL(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{repoquery: "chrony 4.8-1.el9\n"}
	f.use(t)
	_, o, r := softwareFor(t, cat, "el-9", platform.OSRelease{ID: "rocky", VersionID: "9.7"}, "dnf")
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "chrony", Line: "4"})
	if op.State != helperapi.OpSucceeded || f.installed["chrony"] != "4.8-1.el9" {
		t.Fatalf("chrony: %+v %v\n%s", op.Error, f.cmds, log)
	}
	if !f.ran("dnf install -y chrony-4.8-1.el9") || f.ran("query apt-get") || f.ran("systemctl") ||
		!strings.Contains(log, "systemd is not running; services not started: chronyd") {
		t.Fatalf("commands: %v\n%s", f.cmds, log)
	}
}
