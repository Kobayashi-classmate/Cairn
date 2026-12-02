// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Networks, volumes and the cleanup: operators and auditors see them;
// only administrators change them (no re-authentication: the owner's
// decision keeps that for containers, Compose, terminals and the engine's
// settings); requests are checked before the helper; every change is
// audited, refused ones with their error; a missing network or volume is
// 404.
func TestDockerNetworksVolumesCleanupAPI(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.opsSucceed(helperapi.ActionDockerPrune)
	e.helper.respond(helperapi.ActionDockerNetworks, helperapi.DockerNetworks{Networks: []helperapi.DockerNetwork{{Name: "bridge", Builtin: true}}})
	e.helper.respond(helperapi.ActionDockerNetworkInspect, helperapi.DockerNetworkDetail{DockerNetwork: helperapi.DockerNetwork{Name: "lan"}})
	e.helper.respond(helperapi.ActionDockerNetworkCreate, helperapi.DockerNetwork{ID: "abc", Name: "apps", Driver: "bridge"})
	e.helper.respond(helperapi.ActionDockerVolumes, helperapi.DockerVolumes{SizesKnown: true})
	e.helper.respond(helperapi.ActionDockerVolumeInspect, helperapi.DockerVolumeDetail{DockerVolume: helperapi.DockerVolume{Name: "data", Size: 10}})
	e.helper.respond(helperapi.ActionDockerVolumeCreate, helperapi.DockerVolume{Name: "data", Driver: "local", Size: -1})
	e.helper.respond(helperapi.ActionDockerDiskUsage, helperapi.DockerDiskUsage{Images: helperapi.DockerDiskUsageKind{Count: 3, Reclaimable: 100},
		Prune: helperapi.DockerPrunePreview{UnusedVolumes: helperapi.DockerPrunable{Count: 2, Size: 50}}})

	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	op, aud := e.client(), e.client()
	op.expect(op.login("oper", pw), 200, "")
	aud.expect(aud.login("aud", pw), 200, "")
	for _, c := range []*client{op, aud} {
		nets := c.expect(c.do("GET", "/api/v1/docker/networks", nil), 200, "")
		if list := nets.body["networks"].([]any); len(list) != 1 || list[0].(map[string]any)["builtin"] != true {
			t.Fatalf("networks: %v", nets.body)
		}
		c.expect(c.do("GET", "/api/v1/docker/networks/lan", nil), 200, "")
		if vols := c.expect(c.do("GET", "/api/v1/docker/volumes", nil), 200, ""); vols.body["volumes"] == nil || vols.body["sizesKnown"] != true {
			t.Fatalf("volumes: %v", vols.body)
		}
		c.expect(c.do("GET", "/api/v1/docker/volumes/data", nil), 200, "")
		du := c.expect(c.do("GET", "/api/v1/docker/cleanup", nil), 200, "")
		if du.obj("images")["reclaimable"] != float64(100) || du.obj("prune")["unusedVolumes"].(map[string]any)["count"] != float64(2) {
			t.Fatalf("disk usage: %v", du.body)
		}
		c.expect(c.do("POST", "/api/v1/docker/networks", map[string]any{"name": "apps"}), 403, "auth.forbidden")
		c.expect(c.do("DELETE", "/api/v1/docker/networks/lan", nil), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/networks/lan/connect", map[string]any{"container": "web"}), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/networks/lan/disconnect", map[string]any{"container": "web"}), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/volumes", map[string]any{"name": "data"}), 403, "auth.forbidden")
		c.expect(c.do("DELETE", "/api/v1/docker/volumes/data", nil), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/docker/cleanup", map[string]any{"containers": true}), 403, "auth.forbidden")
	}

	// Checked here before the helper hears of it.
	for _, bad := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/docker/networks", map[string]any{"name": "apps", "subnet": "10.0.0.1/24"}},
		{"POST", "/api/v1/docker/networks", map[string]any{"name": "apps", "gateway": "10.0.0.1"}},
		{"POST", "/api/v1/docker/networks", map[string]any{"name": "apps", "labels": map[string]string{"com.docker.compose.project": "x"}}},
		{"POST", "/api/v1/docker/networks/bridge/connect", map[string]any{"container": "web", "alias": "api"}},
		{"POST", "/api/v1/docker/networks/lan/connect", map[string]any{"container": "web;id"}},
		{"POST", "/api/v1/docker/networks/lan/disconnect", map[string]any{"container": "web", "alias": "api"}},
		{"POST", "/api/v1/docker/volumes", map[string]any{"name": "x"}},
		{"POST", "/api/v1/docker/cleanup", map[string]any{}},
		{"POST", "/api/v1/docker/cleanup", map[string]any{"volumes": "named"}},
	} {
		admin.expect(admin.do(bad.method, bad.path, bad.body), 400, "validation.invalid")
	}
	admin.expect(admin.do("DELETE", "/api/v1/docker/volumes/a%20b", nil), 400, "validation.invalid")
	for _, a := range []string{helperapi.ActionDockerNetworkCreate, helperapi.ActionDockerNetworkConnect, helperapi.ActionDockerNetworkDisconnect,
		helperapi.ActionDockerVolumeCreate, helperapi.ActionDockerVolumeRemove, helperapi.ActionDockerPrune} {
		if e.helper.called(a) {
			t.Fatalf("a bad request reached the helper: %s", a)
		}
	}

	// Networks.
	created := admin.expect(admin.do("POST", "/api/v1/docker/networks", map[string]any{"name": "apps", "subnet": "172.30.0.0/24",
		"gateway": "172.30.0.1", "internal": true, "labels": map[string]string{"team": "web"}}), 201, "")
	if created.body["name"] != "apps" {
		t.Fatalf("created: %v", created.body)
	}
	if q := sentAs[helperapi.DockerNetworkCreate](t, e, helperapi.ActionDockerNetworkCreate); q.Subnet != "172.30.0.0/24" || q.Gateway != "172.30.0.1" ||
		!q.Internal || q.Labels["team"] != "web" {
		t.Fatalf("sent: %+v", q)
	}
	e.helper.fail(helperapi.ActionDockerNetworkCreate, &helperapi.Error{Code: helperapi.CodeDockerSubnetHost, Params: map[string]any{"subnet": "10.0.2.0/24", "host": "10.0.2.0/24"}})
	r := admin.expect(admin.do("POST", "/api/v1/docker/networks", map[string]any{"name": "apps2", "subnet": "10.0.2.0/24"}), 409, helperapi.CodeDockerSubnetHost)
	if r.params()["host"] != "10.0.2.0/24" {
		t.Fatalf("params: %v", r.body)
	}
	got := dockerAudit(t, e, "docker.network.create")
	if len(got) != 2 || !strings.HasPrefix(got[0], "ok ") || !strings.Contains(got[0], `"subnet":"172.30.0.0/24"`) || !strings.Contains(got[0], `"labels":1`) ||
		!strings.Contains(got[0], `"internal":true`) || !strings.HasPrefix(got[1], helperapi.CodeDockerSubnetHost+" ") {
		t.Fatalf("create audit: %v", got)
	}

	admin.expect(admin.do("POST", "/api/v1/docker/networks/apps/connect", map[string]any{"container": "web", "alias": "api"}), 200, "")
	if q := sentAs[helperapi.DockerNetworkConnect](t, e, helperapi.ActionDockerNetworkConnect); q.Network != "apps" || q.Container != "web" || q.Alias != "api" {
		t.Fatalf("connect: %+v", q)
	}
	admin.expect(admin.do("POST", "/api/v1/docker/networks/apps/disconnect", map[string]any{"container": "web"}), 200, "")
	if q := sentAs[helperapi.DockerNetworkDisconnect](t, e, helperapi.ActionDockerNetworkDisconnect); q.Network != "apps" || q.Container != "web" {
		t.Fatalf("disconnect: %+v", q)
	}
	if got := dockerAudit(t, e, "docker.network.connect"); len(got) != 1 || !strings.Contains(got[0], `"alias":"api"`) || !strings.Contains(got[0], `"container":"web"`) {
		t.Fatalf("connect audit: %v", got)
	}
	if got := dockerAudit(t, e, "docker.network.disconnect"); len(got) != 1 || !strings.Contains(got[0], `"network":"apps"`) {
		t.Fatalf("disconnect audit: %v", got)
	}

	admin.expect(admin.do("DELETE", "/api/v1/docker/networks/apps", nil), 200, "")
	e.helper.fail(helperapi.ActionDockerNetworkRemove, &helperapi.Error{Code: helperapi.CodeDockerNetworkInUse, Params: map[string]any{"name": "lan",
		"containers": "worker", "count": 1}})
	admin.expect(admin.do("DELETE", "/api/v1/docker/networks/lan", nil), 409, helperapi.CodeDockerNetworkInUse)
	e.helper.fail(helperapi.ActionDockerNetworkRemove, &helperapi.Error{Code: helperapi.CodeDockerNetworkNotFound, Params: map[string]any{"name": "gone"}})
	admin.expect(admin.do("DELETE", "/api/v1/docker/networks/gone", nil), 404, helperapi.CodeDockerNetworkNotFound)
	e.helper.fail(helperapi.ActionDockerNetworkInspect, &helperapi.Error{Code: helperapi.CodeDockerNetworkNotFound, Params: map[string]any{"name": "gone"}})
	admin.expect(admin.do("GET", "/api/v1/docker/networks/gone", nil), 404, helperapi.CodeDockerNetworkNotFound)
	if got := dockerAudit(t, e, "docker.network.remove"); len(got) != 3 || !strings.HasPrefix(got[0], "ok ") ||
		!strings.HasPrefix(got[1], helperapi.CodeDockerNetworkInUse) || !strings.HasPrefix(got[2], helperapi.CodeDockerNetworkNotFound) {
		t.Fatalf("remove audit: %v", got)
	}

	// Volumes.
	admin.expect(admin.do("POST", "/api/v1/docker/volumes", map[string]any{"name": "data", "labels": map[string]string{"backup": "daily"}}), 201, "")
	admin.expect(admin.do("DELETE", "/api/v1/docker/volumes/data", nil), 200, "")
	e.helper.fail(helperapi.ActionDockerVolumeRemove, &helperapi.Error{Code: helperapi.CodeDockerVolumeInUse, Params: map[string]any{"name": "data",
		"containers": "web", "count": 1}})
	admin.expect(admin.do("DELETE", "/api/v1/docker/volumes/data", nil), 409, helperapi.CodeDockerVolumeInUse)
	e.helper.fail(helperapi.ActionDockerVolumeInspect, &helperapi.Error{Code: helperapi.CodeDockerVolumeNotFound, Params: map[string]any{"name": "gone"}})
	admin.expect(admin.do("GET", "/api/v1/docker/volumes/gone", nil), 404, helperapi.CodeDockerVolumeNotFound)
	if got := dockerAudit(t, e, "docker.volume.create"); len(got) != 1 || !strings.Contains(got[0], `"name":"data"`) || !strings.Contains(got[0], `"labels":1`) {
		t.Fatalf("volume create audit: %v", got)
	}
	if got := dockerAudit(t, e, "docker.volume.remove"); len(got) != 2 || !strings.HasPrefix(got[1], helperapi.CodeDockerVolumeInUse) {
		t.Fatalf("volume remove audit: %v", got)
	}

	// The cleanup: a job; volumes only when asked.
	admin.runJob(admin.expect(admin.do("POST", "/api/v1/docker/cleanup", map[string]any{"containers": true, "networks": true, "images": "dangling",
		"buildCache": true}), 202, ""))
	if q := sentAs[helperapi.DockerPruneRequest](t, e, helperapi.ActionDockerPrune); !q.Containers || !q.Networks || q.Images != "dangling" ||
		!q.BuildCache || q.Volumes != "" {
		t.Fatalf("prune sent: %+v", q)
	}
	if got := dockerAudit(t, e, "docker.prune"); len(got) != 1 || !strings.Contains(got[0], `"volumes":""`) || !strings.Contains(got[0], `"images":"dangling"`) {
		t.Fatalf("prune audit: %v", got)
	}

	// API tokens with docker.manage: these changes need no re-authentication.
	tok := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"docker.read", "docker.manage"},
		"expiresInDays": 30}), 201, "")
	token := tok.body["token"].(string)
	if r := e.bearer(token, "POST", "/api/v1/docker/volumes", map[string]any{"name": "data2"}); r.status != 201 {
		t.Fatalf("token volume: %d %v", r.status, r.body)
	}
	if r := e.bearer(token, "POST", "/api/v1/docker/cleanup", map[string]any{"volumes": "all"}); r.status != 202 {
		t.Fatalf("token cleanup: %d %v", r.status, r.body)
	}
}
