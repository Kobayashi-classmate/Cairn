// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// auditedDrops returns the db.anonymous_drop entries: result, user and
// parameters.
func (e *env) auditedDrops() []map[string]any {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT result, username, source, params FROM audit_log WHERE action = 'db.anonymous_drop' ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var result, user, source, params string
		if err := rows.Scan(&result, &user, &source, &params); err != nil {
			e.t.Fatal(err)
		}
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(params), &entry); err != nil {
			e.t.Fatal(err)
		}
		entry["_result"], entry["_user"], entry["_source"] = result, user, source
		out = append(out, entry)
	}
	return out
}

// The anonymous accounts the helper dropped right after installing
// MariaDB or MySQL are audited for whoever installed it, listed; a failed
// drop is audited with its error and what is left; a server without any
// leaves no entry.
func TestInstallAuditsTheAnonymousAccounts(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionPkgInstall, helperapi.OpRef{ID: opID})
	e.helper.respond(helperapi.ActionPkgInstallSet, helperapi.OpRef{ID: opID})
	install := func(anon *helperapi.AnonymousCleanup) string {
		t.Helper()
		result, _ := json.Marshal(helperapi.InstallResult{Software: "mariadb", Line: "11.8", Method: "system",
			Packages: []helperapi.InstalledPackage{{Name: "mariadb-server", Version: "1:11.8.3-0+deb13u1"}}, Anonymous: anon})
		e.helper.respond(helperapi.ActionOpGet, helperapi.OpGetResponse{Op: helperapi.Op{ID: opID, State: helperapi.OpSucceeded, Result: result}})
		return admin.runJob(admin.expect(admin.do("POST", "/api/v1/software/mariadb/install", map[string]any{"line": "11.8"}), 202, ""))["id"].(string)
	}
	both := []string{"''@'localhost'", "''@'srv1'"}

	job := install(&helperapi.AnonymousCleanup{Found: both, Dropped: both})
	got := e.auditedDrops()
	if len(got) != 1 {
		t.Fatalf("entries %v", got)
	}
	if g := got[0]; g["_result"] != "ok" || g["_user"] != "admin" || g["_source"] != "web" || g["accounts"] != "''@'localhost', ''@'srv1'" ||
		g["engine"] != "mysql" || g["software"] != "mariadb" || g["name"] != "MariaDB" || g["line"] != "11.8" || g["job"] != job || g["left"] != nil {
		t.Fatalf("entry %v", g)
	}

	install(&helperapi.AnonymousCleanup{Found: both, Dropped: both[:1], Left: both[1:],
		Error: &helperapi.Error{Code: helperapi.CodeDBQuery, Params: map[string]any{"detail": "ERROR 1396"}}})
	got = e.auditedDrops()
	if len(got) != 2 {
		t.Fatalf("entries %v", got)
	}
	if g := got[1]; g["_result"] != helperapi.CodeDBQuery || g["accounts"] != "''@'localhost', ''@'srv1'" || g["dropped"] != "''@'localhost'" || g["left"] != "''@'srv1'" {
		t.Fatalf("failed entry %v", g)
	}

	// None found, or none looked for (data from before, no systemd).
	install(&helperapi.AnonymousCleanup{Found: []string{}, Dropped: []string{}})
	install(nil)
	if got := e.auditedDrops(); len(got) != 2 {
		t.Fatalf("entries without accounts: %v", got)
	}

	// The wizard's install set.
	set, _ := json.Marshal(helperapi.InstallSetResult{Items: []helperapi.InstallSetItem{
		{Software: "nginx", Line: "1.26", Result: &helperapi.InstallResult{Software: "nginx", Line: "1.26", Method: "system"}},
		{Software: "mariadb", Line: "11.8", Result: &helperapi.InstallResult{Software: "mariadb", Line: "11.8", Method: "system",
			Anonymous: &helperapi.AnonymousCleanup{Found: both[:1], Dropped: both[:1]}}},
	}})
	e.helper.respond(helperapi.ActionOpGet, helperapi.OpGetResponse{Op: helperapi.Op{ID: opID, State: helperapi.OpSucceeded, Result: set}})
	admin.runJob(admin.expect(admin.do("POST", "/api/v1/software/install", map[string]any{"items": []map[string]any{
		{"software": "nginx", "line": "1.26"}, {"software": "mariadb", "line": "11.8"}}}), 202, ""))
	got = e.auditedDrops()
	if len(got) != 3 || got[2]["_result"] != "ok" || got[2]["accounts"] != "''@'localhost'" || got[2]["name"] != "MariaDB" {
		t.Fatalf("install set entries %v", got)
	}
}

// The database page gets the anonymous accounts of the server as the
// helper reports them, for the notice that says how to remove them.
func TestDatabasesListAnonymousAccounts(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	st := mysqlStatus(nil, []helperapi.DBUserInfo{{Name: "far", Hosts: []string{"%"}}})
	st.Engines[0].AnonymousAccounts = []string{"''@'localhost'", "''@'srv1'"}
	e.helper.respond(helperapi.ActionDBStatus, st)
	engine := admin.expect(admin.do("GET", "/api/v1/databases", nil), 200, "").body["engines"].([]any)[0].(map[string]any)
	list, _ := engine["anonymousAccounts"].([]any)
	var accounts []string
	for _, a := range list {
		accounts = append(accounts, a.(string))
	}
	if !slices.Equal(accounts, []string{"''@'localhost'", "''@'srv1'"}) {
		t.Fatalf("engine %v", engine)
	}
	// They are not users of the list.
	for _, u := range engine["users"].([]any) {
		if name := u.(map[string]any)["name"].(string); strings.TrimSpace(name) == "" {
			t.Fatalf("users %v", engine["users"])
		}
	}

	e.helper.respond(helperapi.ActionDBStatus, mysqlStatus(nil, nil))
	engine = admin.expect(admin.do("GET", "/api/v1/databases", nil), 200, "").body["engines"].([]any)[0].(map[string]any)
	if _, ok := engine["anonymousAccounts"]; ok {
		t.Fatalf("none: %v", engine)
	}
}
