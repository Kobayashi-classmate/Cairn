// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/platform"
)

var noble = platform.OSRelease{ID: "ubuntu", VersionID: "24.04", Codename: "noble"}

// A line's extras (Docker's plugins, containerd) are installed with it in
// the newest version its source has, whatever their numbering, exactly
// like its own packages; they play no part in whether the line is
// installed, and go with it.
func TestExtrasComeAndGoWithTheLine(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSystem{madison: strings.Join([]string{
		" docker.io | 29.1.3-0ubuntu3~24.04.2 | http://archive.ubuntu.com/ubuntu noble-updates/universe amd64 Packages",
		" docker.io | 24.0.7-0ubuntu4 | http://archive.ubuntu.com/ubuntu noble/universe amd64 Packages",
		" docker-compose-v2 | 2.40.3+ds1-0ubuntu1~24.04.1 | http://archive.ubuntu.com/ubuntu noble-updates/universe amd64 Packages",
		" docker-compose-v2 | 2.24.6+ds1-0ubuntu2 | http://archive.ubuntu.com/ubuntu noble/universe amd64 Packages",
		" docker-buildx | 0.30.1-0ubuntu1~24.04.1 | http://archive.ubuntu.com/ubuntu noble-updates/universe amd64 Packages",
	}, "\n")}
	f.use(t)
	s, o, r := softwareFor(t, cat, "ubuntu-24.04", noble, "apt")

	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "docker", Line: "29"})
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("install: %+v\n%s", op.Error, log)
	}
	if !f.ran("apt-get install -y --no-remove --no-install-recommends -o Dpkg::Options::=--force-confold " +
		"docker.io=29.1.3-0ubuntu3~24.04.2 docker-compose-v2=2.40.3+ds1-0ubuntu1~24.04.1 docker-buildx=0.30.1-0ubuntu1~24.04.1") {
		t.Fatalf("commands: %v", f.cmds)
	}
	var res helperapi.InstallResult
	_ = json.Unmarshal(op.Result, &res)
	if res.Origin != catalog.OriginSystem || len(res.Packages) != 3 || res.Packages[2].Name != "docker-buildx" {
		t.Fatalf("result: %+v", res)
	}

	// The line is installed by its own package, whatever became of the
	// extras.
	delete(f.installed, "docker-buildx")
	st, err := s.Status(context.Background())
	if err != nil || len(st.Installed["docker"]["29"]) != 1 {
		t.Fatalf("status: %+v %v", st.Installed, err)
	}
	op, _ = runSoftwareOp(t, o, r, helperapi.ActionPkgRemove, helperapi.SoftwareRequest{Software: "docker", Line: "29"})
	if op.State != helperapi.OpSucceeded || !f.ran("apt-get remove -y docker.io docker-compose-v2") {
		t.Fatalf("remove: %+v %v", op.Error, f.cmds)
	}

	// An extra the source does not have fails the install before anything
	// is installed.
	f.madison = " docker.io | 29.1.3-0ubuntu3~24.04.2 | http://archive.ubuntu.com/ubuntu noble-updates/universe amd64 Packages\n"
	op, _ = runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "docker", Line: "29"})
	if op.Error == nil || op.Error.Code != helperapi.CodePkgVersionUnknown || op.Error.Params["package"] != "docker-compose-v2" {
		t.Fatalf("missing extra: %+v", op.Error)
	}
}

// extrasCatalog has an engine from a repository pinned to the line, with
// extras numbered on their own.
func extrasCatalog(t *testing.T, fpr string) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.LoadFS(fstest.MapFS{
		"repos/eng.toml": {Data: []byte(fmt.Sprintf(`id = "eng"
name = "Engine"
official = true
releases = ["debian-13", "el-9"]
pin_line = true
[apt]
uri = "https://repo.engine.example/{distro}"
suite = "{codename}"
components = ["stable"]
key = { url = "https://repo.engine.example/key.asc", fingerprints = ["%[1]s"] }
[dnf]
baseurl = "https://repo.engine.example/rhel/{major}/$basearch/stable"
key = { url = "https://repo.engine.example/key.asc", fingerprints = ["%[1]s"] }
`, fpr))},
		"software/eng.toml": {Data: []byte(`id = "eng"
name = "Engine"
category = "container"
provides = ["container-engine"]
single = true
lines = [{ version = "29" }]
[[sources]]
method = "vendor"
repo = "eng"
releases = ["debian-13", "el-9"]
lines = ["29"]
packages = ["eng-ce", "eng-cli"]
extras = ["runtime.io", "eng-plugin"]
services = ["eng"]
`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// A repository pinned to the line keeps the line's own packages on it; its
// extras stay free to move: apt pins only the line's packages, and dnf's
// filter of the repository lets every version of the extras through.
func TestExtrasOfAPinnedRepository(t *testing.T) {
	key, fpr := testKey(t, 1)
	cat := extrasCatalog(t, fpr)

	f := &fakeSystem{madison: strings.Join([]string{
		" eng-ce | 5:30.0.1-1~debian.13~trixie | https://repo.engine.example/debian trixie/stable amd64 Packages",
		" eng-ce | 5:29.10.1-1~debian.13~trixie | https://repo.engine.example/debian trixie/stable amd64 Packages",
		" eng-cli | 5:29.10.1-1~debian.13~trixie | https://repo.engine.example/debian trixie/stable amd64 Packages",
		" runtime.io | 2.4.2-4~debian.13~trixie | https://repo.engine.example/debian trixie/stable amd64 Packages",
		" eng-plugin | 5.8.1-1~debian.13~trixie | https://repo.engine.example/debian trixie/stable amd64 Packages",
	}, "\n")}
	f.use(t)
	s, o, r := softwareFor(t, cat, "debian-13", trixie, "apt")
	s.HTTP = &http.Client{Transport: keyServer{"https://repo.engine.example/key.asc": key}}
	op, log := runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "eng", Line: "29"})
	if op.State != helperapi.OpSucceeded || !f.ran("apt-get install -y --no-remove --no-install-recommends -o Dpkg::Options::=--force-confold "+
		"eng-ce=5:29.10.1-1~debian.13~trixie eng-cli=5:29.10.1-1~debian.13~trixie runtime.io=2.4.2-4~debian.13~trixie eng-plugin=5.8.1-1~debian.13~trixie") {
		t.Fatalf("install: %+v %v\n%s", op.Error, f.cmds, log)
	}
	prefs := readText(t, filepath.Join(s.Root, "etc/apt/preferences.d/cairn-eng-29"))
	if !strings.Contains(prefs, "Package: eng-ce eng-cli\nPin: version /^([0-9]+:)?29\\./\nPin-Priority: 600\n") || strings.Contains(prefs, "runtime.io") {
		t.Fatalf("preferences:\n%s", prefs)
	}

	rocky := platform.OSRelease{ID: "rocky", VersionID: "9.6"}
	f = &fakeSystem{repoquery: "eng-ce 3:29.10.0-1.el9\neng-ce 3:29.10.1-1.el9\neng-cli 1:29.10.1-1.el9\n" +
		"runtime.io 2.4.2-3.el9\nruntime.io 2.4.2-4.el9\neng-plugin 5.8.1-1.el9\n"}
	f.use(t)
	s, o, r = softwareFor(t, cat, "el-9", rocky, "dnf")
	s.HTTP = &http.Client{Transport: keyServer{"https://repo.engine.example/key.asc": key}}
	op, log = runSoftwareOp(t, o, r, helperapi.ActionPkgInstall, helperapi.SoftwareRequest{Software: "eng", Line: "29"})
	if op.State != helperapi.OpSucceeded ||
		!f.ran("dnf install -y eng-ce-3:29.10.1-1.el9 eng-cli-1:29.10.1-1.el9 runtime.io-2.4.2-4.el9 eng-plugin-5.8.1-1.el9") ||
		!f.ran("query dnf repoquery --qf %{name} %{evr}\n --repo cairn-eng-29 eng-ce eng-cli runtime.io eng-plugin") {
		t.Fatalf("install: %+v %v\n%s", op.Error, f.cmds, log)
	}
	repo := readText(t, filepath.Join(s.Root, "etc/yum.repos.d/cairn-eng-29.repo"))
	if !strings.Contains(repo, "includepkgs=eng-ce-29.* eng-cli-29.* runtime.io eng-plugin\n") {
		t.Fatalf("repository:\n%s", repo)
	}
}
