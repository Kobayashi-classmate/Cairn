// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The containers' published ports on the firewall page: operators and
// auditors see them (on the Docker page too); administrators open and
// close them after a re-authentication, as changes to confirm, audited.
func TestFirewallDockerPorts(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	ports := helperapi.FirewallDockerPorts{Firewall: true, Engine: helperapi.DockerEngineRunning,
		Guard: helperapi.FirewallDockerGuard{Docker: true, Active: true},
		Ports: []helperapi.FirewallDockerPort{{Container: "web", HostIP: "0.0.0.0", HostPort: 8095, ContainerPort: 80, Protocol: "tcp",
			Exposure: helperapi.DockerExposureClosed, Owner: "docker:container:web"}}}
	e.helper.respond(helperapi.ActionFirewallDockerPorts, ports)
	pending := helperapi.FirewallPending{ID: "x0123456789abcd1", Expires: time.Now().Unix() + 60, Kind: "docker.open"}
	e.helper.respond(helperapi.ActionFirewallDockerOpen, helperapi.FirewallChange{Pending: &pending})
	e.helper.respond(helperapi.ActionFirewallDockerClose, helperapi.FirewallChange{Pending: &pending})

	for _, path := range []string{"/api/v1/firewall/docker", "/api/v1/docker/exposure"} {
		got := admin.expect(admin.do("GET", path, nil), 200, "")
		list, _ := got.body["ports"].([]any)
		if len(list) != 1 || got.body["firewall"] != true || got.obj("guard")["active"] != true {
			t.Fatalf("%s: %v", path, got.body)
		}
	}
	// Nothing to list: an empty list, not null.
	e.helper.respond(helperapi.ActionFirewallDockerPorts, helperapi.FirewallDockerPorts{Engine: helperapi.DockerEngineAbsent})
	if got := admin.expect(admin.do("GET", "/api/v1/docker/exposure", nil), 200, ""); got.body["ports"] == nil {
		t.Fatalf("empty: %v", got.body)
	}

	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	op, aud := e.client(), e.client()
	op.expect(op.login("oper", pw), 200, "")
	aud.expect(aud.login("aud", pw), 200, "")
	op.elevate("")
	body := map[string]any{"container": "web", "port": 8095, "protocol": "tcp"}
	for _, c := range []*client{op, aud} {
		c.expect(c.do("GET", "/api/v1/firewall/docker", nil), 200, "")
		c.expect(c.do("GET", "/api/v1/docker/exposure", nil), 200, "")
		c.expect(c.do("POST", "/api/v1/firewall/docker/open", body), 403, "auth.forbidden")
		c.expect(c.do("POST", "/api/v1/firewall/docker/close", body), 403, "auth.forbidden")
	}

	fresh := e.client()
	fresh.expect(fresh.login("admin", pw), 200, "")
	fresh.expect(fresh.do("POST", "/api/v1/firewall/docker/open", body), 403, "auth.step_up_required")
	for _, bad := range []map[string]any{
		{"container": "/etc", "port": 8095, "protocol": "tcp"},
		{"container": "web", "port": 0, "protocol": "tcp"},
		{"container": "web", "port": 8095, "protocol": "both"},
	} {
		admin.expect(admin.do("POST", "/api/v1/firewall/docker/open", bad), 400, "validation.invalid")
	}
	if e.helper.called(helperapi.ActionFirewallDockerOpen) {
		t.Fatal("a bad request reached the helper")
	}
	res := admin.expect(admin.do("POST", "/api/v1/firewall/docker/open", body), 200, "")
	if res.obj("pending")["id"] != pending.ID {
		t.Fatalf("open: %v", res.body)
	}
	if q := sentAs[helperapi.FirewallDockerPortRequest](t, e, helperapi.ActionFirewallDockerOpen); q.Container != "web" || q.Port != 8095 || q.Protocol != "tcp" {
		t.Fatalf("sent %+v", q)
	}
	admin.expect(admin.do("POST", "/api/v1/firewall/docker/close", body), 200, "")
	e.helper.fail(helperapi.ActionFirewallDockerOpen, &helperapi.Error{Code: helperapi.CodeFirewallDockerNotPublished,
		Params: map[string]any{"container": "web", "port": 8097, "protocol": "tcp"}})
	admin.expect(admin.do("POST", "/api/v1/firewall/docker/open", map[string]any{"container": "web", "port": 8097, "protocol": "tcp"}), 409,
		helperapi.CodeFirewallDockerNotPublished)

	for action, want := range map[string]int{"firewall.docker_open": 2, "firewall.docker_close": 1} {
		var n int
		if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil || n != want {
			t.Fatalf("%s audited %d times (%v), want %d", action, n, err, want)
		}
	}
	var params string
	if err := e.db.QueryRow(`SELECT params FROM audit_log WHERE action = 'firewall.docker_open' AND result = 'ok'`).Scan(&params); err != nil ||
		params != `{"container":"web","pending":"x0123456789abcd1","port":8095,"protocol":"tcp"}` {
		t.Fatalf("audit params %q %v", params, err)
	}
}

// The firewall's check every minute has the helper bring the guard up to
// date when it is stale, and remove the rules of containers that are gone,
// which it records in the audit log; a failure to bring the guard up to
// date is not tried again at every check.
func TestFirewallCheckSyncsDocker(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	syncs := func() int {
		n := 0
		for _, a := range e.helper.callsOf() {
			if a == helperapi.ActionFirewallDockerSync {
				n++
			}
		}
		return n
	}
	e.helper.respond(helperapi.ActionFirewallStatus, helperapi.FirewallStatus{Backend: "ufw", Enabled: true, Loaded: true,
		DockerGuard: helperapi.FirewallDockerGuard{Docker: true, Active: true}})
	e.firewall.Check(ctx)
	if syncs() != 0 {
		t.Fatal("a sync with nothing to do")
	}
	e.helper.respond(helperapi.ActionFirewallStatus, helperapi.FirewallStatus{Backend: "ufw", Enabled: true, Loaded: true,
		DockerGuard: helperapi.FirewallDockerGuard{Docker: true, Active: true, Owned: 2}})
	e.helper.respond(helperapi.ActionFirewallDockerSync, helperapi.FirewallDockerSync{Removed: []string{"docker:container:gone"}})
	e.firewall.Check(ctx)
	if syncs() != 1 {
		t.Fatalf("%d syncs", syncs())
	}
	var params, source string
	if err := e.db.QueryRow(`SELECT params, source FROM audit_log WHERE action = 'firewall.docker_cleanup'`).Scan(&params, &source); err != nil ||
		params != `{"owners":"docker:container:gone"}` || source != "system" {
		t.Fatalf("audit %q %q %v", params, source, err)
	}

	e.helper.respond(helperapi.ActionFirewallStatus, helperapi.FirewallStatus{Backend: "ufw", Enabled: true, Loaded: true,
		DockerGuard: helperapi.FirewallDockerGuard{Docker: true, Stale: true}})
	e.helper.fail(helperapi.ActionFirewallDockerSync, &helperapi.Error{Code: helperapi.CodeFirewallApplyFailed})
	e.firewall.Check(ctx)
	e.firewall.Check(ctx)
	if syncs() != 2 {
		t.Fatalf("%d syncs after a failure", syncs())
	}
}
