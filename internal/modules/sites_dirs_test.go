// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/jobs"
)

// The folders of a site's app directory, for its pickers, are for those
// who may change the site, and come from the helper without the files
// module. Saving a site whose web root or working directory is not there
// is refused before anything is stored or a job starts.
func TestSiteDirsAndSaveCheck(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionSiteStatus, helperapi.SiteStatus{Supported: true, PHP: []string{"8.4"}, Sites: map[string]helperapi.SiteState{}})
	e.helper.respond(helperapi.ActionSiteApply, helperapi.OpRef{ID: opID})
	result, _ := json.Marshal(helperapi.SiteResult{Code: "shop", Dir: "/srv/www/shop", Owner: "cw-shop", Runner: "cw-shop-run"})
	e.helper.respond(helperapi.ActionOpGet, helperapi.OpGetResponse{Op: helperapi.Op{ID: opID, State: helperapi.OpSucceeded, Result: result}})
	applies := func() int {
		n := 0
		for _, a := range e.helper.callsOf() {
			if a == helperapi.ActionSiteApply {
				n++
			}
		}
		return n
	}

	// Creating names a web root that does not exist yet: the helper makes it.
	waitJob(t, admin, admin.expect(admin.do("POST", "/api/v1/sites", map[string]any{"code": "shop", "type": "static",
		"domains": []string{"shop.example.com"}, "root": "public"}), 202, "").obj("job")["id"].(string))
	if e.helper.called(helperapi.ActionSiteDirs) {
		t.Fatal("creating a site checked its web root")
	}

	// Listing.
	e.helper.respond(helperapi.ActionSiteDirs, helperapi.SiteDirsResponse{Dirs: []string{"css", "js"}})
	r := admin.expect(admin.do("GET", "/api/v1/sites/shop/dirs?path=public", nil), 200, "")
	if dirs, _ := r.body["dirs"].([]any); len(dirs) != 2 || dirs[0] != "css" {
		t.Fatalf("dirs: %v", r.body)
	}
	var sent helperapi.SiteDirsRequest
	_ = json.Unmarshal([]byte(e.helper.sent(helperapi.ActionSiteDirs)), &sent)
	if sent.Code != "shop" || sent.Path != "public" {
		t.Fatalf("sent: %+v", sent)
	}
	admin.expect(admin.do("GET", "/api/v1/sites/shop/dirs?path=../etc", nil), 400, "validation.invalid")
	admin.expect(admin.do("GET", "/api/v1/sites/nope/dirs", nil), 404, helperapi.CodeSiteNotFound)
	e.helper.fail(helperapi.ActionSiteDirs, &helperapi.Error{Code: helperapi.CodeSiteDirMissing, Params: map[string]any{"path": "pubic"}})
	r = admin.expect(admin.do("GET", "/api/v1/sites/shop/dirs?path=pubic", nil), 409, helperapi.CodeSiteDirMissing)
	if r.params()["path"] != "/srv/www/shop/app/pubic" {
		t.Fatalf("missing folder: %v", r.params())
	}

	// Readers may not list (the files module plays no part either way).
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	aud := e.client()
	aud.expect(aud.login("aud", pw), 200, "")
	aud.expect(aud.do("GET", "/api/v1/sites/shop/dirs", nil), 403, "auth.forbidden")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	oper := e.client()
	oper.expect(oper.login("oper", pw), 200, "")
	e.helper.fail(helperapi.ActionSiteDirs, nil)
	oper.expect(oper.do("GET", "/api/v1/sites/shop/dirs", nil), 200, "")

	// A missing web root is refused on save, with the field and full path;
	// nothing is stored and no job starts.
	before := applies()
	e.helper.fail(helperapi.ActionSiteDirs, &helperapi.Error{Code: helperapi.CodeSiteDirMissing, Params: map[string]any{"path": "pubic"}})
	r = admin.expect(admin.do("PUT", "/api/v1/sites/shop", map[string]any{"type": "static", "domains": []string{"shop.example.com"}, "root": "pubic"}), 409,
		helperapi.CodeSiteDirMissing)
	if r.params()["field"] != "root" || r.params()["path"] != "/srv/www/shop/app/pubic" {
		t.Fatalf("refusal: %v", r.params())
	}
	if site := admin.expect(admin.do("GET", "/api/v1/sites/shop", nil), 200, ""); site.body["root"] != "public" || site.body["state"] != "active" {
		t.Fatalf("stored after a refusal: %v", site.body)
	}
	// Starting and stopping keep the stored settings: nothing to check.
	waitJob(t, admin, admin.expect(admin.do("POST", "/api/v1/sites/shop/stop", nil), 202, "").obj("job")["id"].(string))
	if applies() != before+1 {
		t.Fatalf("applies: %d, want %d", applies(), before+1)
	}

	// An existing folder passes; so does any folder of a site the helper
	// never laid out (its first apply makes it).
	e.helper.fail(helperapi.ActionSiteDirs, nil)
	e.helper.respond(helperapi.ActionSiteDirs, helperapi.SiteDirsResponse{Dirs: []string{}})
	id := admin.expect(admin.do("PUT", "/api/v1/sites/shop", map[string]any{"type": "static", "domains": []string{"shop.example.com"}, "root": "dist"}), 202, "").
		obj("job")["id"].(string)
	if final, _ := waitJob(t, admin, id); final["state"] != jobs.Succeeded {
		t.Fatalf("save: %v", final)
	}
	_ = json.Unmarshal([]byte(e.helper.sent(helperapi.ActionSiteDirs)), &sent)
	if sent.Path != "dist" {
		t.Fatalf("checked %+v", sent)
	}
	e.helper.respond(helperapi.ActionSiteDirs, helperapi.SiteDirsResponse{Dirs: []string{}, AppMissing: true})
	waitJob(t, admin, admin.expect(admin.do("PUT", "/api/v1/sites/shop", map[string]any{"type": "static", "domains": []string{"shop.example.com"}, "root": "web"}), 202, "").
		obj("job")["id"].(string))

	// An app's working directory is checked the same way.
	waitJob(t, admin, admin.expect(admin.do("POST", "/api/v1/sites", map[string]any{"code": "api", "type": "app", "domains": []string{"api.example.com"},
		"app": map[string]any{"command": "./server", "port": 0, "workDir": "current"}}), 202, "").obj("job")["id"].(string))
	e.helper.fail(helperapi.ActionSiteDirs, &helperapi.Error{Code: helperapi.CodeSiteDirMissing, Params: map[string]any{"path": "releases"}})
	r = admin.expect(admin.do("PUT", "/api/v1/sites/api", map[string]any{"type": "app", "domains": []string{"api.example.com"},
		"app": map[string]any{"command": "./server", "port": 0, "workDir": "releases"}}), 409, helperapi.CodeSiteDirMissing)
	if r.params()["field"] != "app.workDir" || r.params()["path"] != "/srv/www/api/app/releases" {
		t.Fatalf("app refusal: %v", r.params())
	}
	// No folder named (app/ itself): nothing to ask.
	calls := len(e.helper.callsOf())
	waitJob(t, admin, admin.expect(admin.do("PUT", "/api/v1/sites/api", map[string]any{"type": "app", "domains": []string{"api.example.com"},
		"app": map[string]any{"command": "./server", "port": 0}}), 202, "").obj("job")["id"].(string))
	if slices.Contains(e.helper.callsOf()[calls:], helperapi.ActionSiteDirs) {
		t.Fatal("checked app/ itself")
	}
}
