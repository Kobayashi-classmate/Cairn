// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

func (e *siteEnv) mkdir(p string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Join(e.st.Root, p), 0o750); err != nil {
		e.t.Fatal(err)
	}
}

func (e *siteEnv) mode(p string) os.FileMode {
	e.t.Helper()
	info, err := os.Lstat(filepath.Join(e.st.Root, p))
	if err != nil {
		e.t.Fatalf("%s: %v", p, err)
	}
	return info.Mode() & (os.ModeType | os.ModePerm | os.ModeSetgid)
}

// A new site gets its web root, made for the owner like app/, with the
// placeholder page in it; an existing site's missing web root is left to
// the panel's check and never made by a later apply.
func TestSiteNewWebRoot(t *testing.T) {
	e := newSiteEnv(t)
	spec := helperapi.SiteSpec{Code: "shop", Type: helperapi.SiteStatic, Domains: []string{"shop.example.com"}, Root: "web/public", Enabled: true}
	op, log := e.run(helperapi.ActionSiteApply, spec)
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("apply: %+v\n%s", op.Error, log)
	}
	for _, p := range []string{"/srv/www/shop/app/web", "/srv/www/shop/app/web/public"} {
		if m := e.mode(p); m != os.ModeDir|0o750|os.ModeSetgid {
			t.Errorf("%s: %v", p, m)
		}
	}
	page := e.read("/srv/www/shop/app/web/public/index.html")
	for _, want := range []string{"shop.example.com is ready", "Put the site's files in /srv/www/shop/app.", "web root, /srv/www/shop/app/web/public."} {
		if !strings.Contains(page, want) {
			t.Errorf("placeholder lacks %q: %s", want, page)
		}
	}
	if e.exists("/srv/www/shop/app/index.html") {
		t.Error("placeholder written to app/ as well")
	}
	if !strings.Contains(log, "Created the web root /srv/www/shop/app/web/public") {
		t.Errorf("log: %s", log)
	}
	if conf := e.read(siteConfPath("shop")); !strings.Contains(conf, "root /srv/www/shop/app/web/public;") {
		t.Errorf("conf:\n%s", conf)
	}

	// Saved again with another web root: an existing site's folders are
	// not made (the panel refused the change already), nor is a page put
	// anywhere.
	spec.Root = "dist"
	if op, log := e.run(helperapi.ActionSiteApply, spec); op.State != helperapi.OpSucceeded {
		t.Fatalf("change: %+v\n%s", op.Error, log)
	}
	if e.exists("/srv/www/shop/app/dist") {
		t.Error("an existing site's web root was made")
	}

	// A site created again on the files a deleted one left: the missing
	// web root is made with the page; an existing one is left alone.
	if op, _ := e.run(helperapi.ActionSiteRemove, helperapi.SiteRemoveRequest{Code: "shop"}); op.State != helperapi.OpSucceeded {
		t.Fatalf("remove: %+v", op.Error)
	}
	spec.Root = "dist"
	if op, log := e.run(helperapi.ActionSiteApply, spec); op.State != helperapi.OpSucceeded {
		t.Fatalf("again: %+v\n%s", op.Error, log)
	}
	if !strings.Contains(e.read("/srv/www/shop/app/dist/index.html"), "shop.example.com is ready") {
		t.Error("no placeholder in the new web root")
	}
	if op, _ := e.run(helperapi.ActionSiteRemove, helperapi.SiteRemoveRequest{Code: "shop"}); op.State != helperapi.OpSucceeded {
		t.Fatalf("remove: %+v", op.Error)
	}
	spec.Root = "web"
	if op, log := e.run(helperapi.ActionSiteApply, spec); op.State != helperapi.OpSucceeded {
		t.Fatalf("on existing files: %+v\n%s", op.Error, log)
	}
	if e.exists("/srv/www/shop/app/web/index.html") {
		t.Error("a placeholder was put into an existing folder")
	}

	// A link where the web root would be is the owner's: left as it is,
	// and nothing is made through it.
	outside := filepath.Join(e.st.Root, "etc", "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if op, _ := e.run(helperapi.ActionSiteRemove, helperapi.SiteRemoveRequest{Code: "shop"}); op.State != helperapi.OpSucceeded {
		t.Fatalf("remove: %+v", op.Error)
	}
	if err := os.Symlink(outside, filepath.Join(e.st.Root, "srv/www/shop/app/linked")); err != nil {
		t.Fatal(err)
	}
	spec.Root = "linked/public"
	if op, log := e.run(helperapi.ActionSiteApply, spec); op.State != helperapi.OpSucceeded {
		t.Fatalf("linked web root: %+v\n%s", op.Error, log)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 || e.mode("/srv/www/shop/app/linked")&os.ModeSymlink == 0 {
		t.Fatalf("made through a link: %v", entries)
	}
}

// An app's working directory is made with the site; its placeholder stays
// in app/, as an app has no web root.
func TestAppSiteWorkDirMade(t *testing.T) {
	e := newSiteEnv(t)
	e.f.systemd = true
	spec := helperapi.SiteSpec{Code: "api", Type: helperapi.SiteApp, Domains: []string{"api.example.com"}, Enabled: true,
		App: &helperapi.AppSpec{Command: "./server", WorkDir: "current", Port: 20005}}
	op, log := e.run(helperapi.ActionSiteApply, spec)
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("apply: %+v\n%s", op.Error, log)
	}
	if m := e.mode("/srv/www/api/app/current"); m != os.ModeDir|0o750|os.ModeSetgid {
		t.Errorf("working directory: %v", m)
	}
	if !e.exists("/srv/www/api/app/index.html") || e.exists("/srv/www/api/app/current/index.html") {
		t.Error("placeholder")
	}
	if unit := e.read(appUnitPath("api")); !strings.Contains(unit, "WorkingDirectory=/srv/www/api/app/current\n") {
		t.Errorf("unit:\n%s", unit)
	}
}

func TestSiteDirsListing(t *testing.T) {
	e := newSiteEnv(t)
	dirs := func(p string) (helperapi.SiteDirsResponse, error) {
		t.Helper()
		return call[helperapi.SiteDirsResponse](t, e.r, helperapi.ActionSiteDirs, helperapi.SiteDirsRequest{Code: "blog", Path: p})
	}
	missing := func(name, p string) {
		t.Helper()
		_, err := dirs(p)
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != helperapi.CodeSiteDirMissing || he.Params["path"] != p {
			t.Errorf("%s (%q): %v", name, p, err)
		}
	}

	// Never applied: nothing to list, and nothing refused.
	if got, err := dirs("public"); err != nil || !got.AppMissing || len(got.Dirs) != 0 {
		t.Fatalf("site without app/: %+v %v", got, err)
	}

	spec := helperapi.SiteSpec{Code: "blog", Type: helperapi.SiteStatic, Domains: []string{"blog.example.com"}, Enabled: true}
	if op, log := e.run(helperapi.ActionSiteApply, spec); op.State != helperapi.OpSucceeded {
		t.Fatalf("apply: %+v\n%s", op.Error, log)
	}
	app := "/srv/www/blog/app"
	for _, d := range []string{"public/css", "public/js", ".output/public", "src", "with space", "real"} {
		e.mkdir(app + "/" + d)
	}
	writeSystemFile(t, e.st.Root, app+"/composer.json", "{}")
	outside := filepath.Join(e.st.Root, "etc", "secret")
	if err := os.MkdirAll(filepath.Join(outside, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"out": outside, "in": filepath.Join(e.st.Root, app, "real"), "rel": "src"} {
		if err := os.Symlink(target, filepath.Join(e.st.Root, app, link)); err != nil {
			t.Fatal(err)
		}
	}

	// Real directories only, sorted: no file, no link (even to a folder
	// inside app/), no name a site's settings cannot hold.
	got, err := dirs("")
	if err != nil || got.AppMissing || got.Truncated || !slices.Equal(got.Dirs, []string{".output", "public", "real", "src"}) {
		t.Fatalf("app/: %+v %v", got, err)
	}
	if got, err := dirs("public"); err != nil || !slices.Equal(got.Dirs, []string{"css", "js"}) {
		t.Fatalf("public/: %+v %v", got, err)
	}
	if got, err := dirs("public/css"); err != nil || got.Dirs == nil || len(got.Dirs) != 0 {
		t.Fatalf("empty folder: %+v %v", got, err)
	}

	// Refused: missing, a file, a link at the end or on the way, wherever
	// it points.
	missing("missing", "pubic")
	missing("file", "composer.json")
	missing("link out of app/", "out")
	missing("through a link out of app/", "out/inner")
	missing("link inside app/", "in")
	missing("relative link", "rel")

	// Paths are checked as the settings are.
	for _, p := range []string{"../blog", "/etc", "public/", "a/../b"} {
		if _, err := dirs(p); err == nil {
			t.Errorf("path %q accepted", p)
		}
	}

	// A bounded answer.
	for i := range helperapi.MaxSiteDirs + 2 {
		e.mkdir(fmt.Sprintf("%s/many/d%04d", app, i))
	}
	if got, err := dirs("many"); err != nil || !got.Truncated || len(got.Dirs) != helperapi.MaxSiteDirs || got.Dirs[0] != "d0000" {
		t.Fatalf("many: %d dirs, truncated %v, %v", len(got.Dirs), got.Truncated, err)
	}
}
