// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// A download with an expected checksum is placed only when it matches: one
// that does not fails the job and leaves nothing in the folder or in the
// uploads directory. The job log has the download's SHA-256 either way.
func TestFetchChecksum(t *testing.T) {
	const (
		body   = "remote file"
		sha256 = "736cf6923460f56b8d6cbae98f1013a53d93e47bca9ef6d76f5a5a3a863217c6"
		md5    = "bf679f2b2858ae818e5f1207197c416a"
	)
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionFileRoots, helperapi.FileRoots{Roots: []helperapi.FileRoot{{ID: "sites", Path: "/srv/www", Available: true}}})
	e.opsSucceed(helperapi.ActionFilePlace)
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
	defer src.Close()
	e.files.HTTP = src.Client()
	fetch := func(extra map[string]any) reply {
		t.Helper()
		req := map[string]any{"root": "sites", "dir": "shop/app", "url": src.URL + "/dl/readme.txt"}
		maps.Copy(req, extra)
		return admin.do("POST", "/api/v1/files/fetch", req)
	}

	// A checksum that cannot be right is refused before any job starts.
	for _, bad := range []map[string]any{
		{"checksum": "not hex"},
		{"checksum": "sha256:" + sha256},
		{"checksum": strings.Repeat("a", 63)},
		{"checksum": md5, "algorithm": "sha256"},
		{"checksum": sha256, "algorithm": "sha512"},
		{"algorithm": "sha256"},
	} {
		admin.expect(fetch(bad), 400, "validation.invalid")
	}
	if e.helper.called(helperapi.ActionFilePlace) {
		t.Fatal("placed before any download")
	}

	// A mismatch: the job fails and the download is not placed.
	job := admin.expect(fetch(map[string]any{"checksum": strings.Repeat("0", 64)}), 202, "").obj("job")
	final, log := waitJob(t, admin, job["id"].(string))
	errInfo, _ := final["error"].(map[string]any)
	params, _ := errInfo["params"].(map[string]any)
	if final["state"] != "failed" || errInfo["code"] != "file.checksum_mismatch" || params["actual"] != sha256 || params["algorithm"] != "SHA-256" {
		t.Fatalf("mismatch %v\n%s", final, log)
	}
	if !strings.Contains(log, "SHA-256: "+sha256) {
		t.Errorf("mismatch log without the SHA-256:\n%s", log)
	}
	if e.helper.called(helperapi.ActionFilePlace) {
		t.Fatal("a download that does not match was placed")
	}
	if left, _ := os.ReadDir(filepath.Join(e.dataDir, "uploads")); len(left) != 0 {
		t.Errorf("left in uploads: %v", left)
	}

	// A match (MD5, in capitals, its algorithm told by the length) is placed.
	final = admin.runJob(fetch(map[string]any{"checksum": strings.ToUpper(md5)}))
	if p, _ := final["params"].(map[string]any); p["checksum"] != "md5:"+md5 {
		t.Errorf("job params %v", final["params"])
	}
	if !e.helper.called(helperapi.ActionFilePlace) {
		t.Fatal("a matching download was not placed")
	}
	_, log = waitJob(t, admin, final["id"].(string))
	if !strings.Contains(log, "SHA-256: "+sha256) || !strings.Contains(log, "The MD5 checksum matches.") {
		t.Errorf("match log:\n%s", log)
	}

	// Without a checksum the SHA-256 is still logged.
	final = admin.runJob(fetch(nil))
	if _, log = waitJob(t, admin, final["id"].(string)); !strings.Contains(log, "SHA-256: "+sha256) {
		t.Errorf("log without a checksum:\n%s", log)
	}
}
