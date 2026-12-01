// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"encoding/json"
	"net/netip"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

const sshSessionsPath = "/api/v1/ssh/sessions"

// sessionEndAudit is what the audit log says about ended SSH sessions,
// oldest first.
type sessionEndAudit struct {
	username, result string
	params           map[string]any
}

func sessionEndAudits(t *testing.T, e *env) []sessionEndAudit {
	t.Helper()
	rows, err := e.db.Query(`SELECT username, result, params FROM audit_log WHERE action = 'ssh.session_end' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []sessionEndAudit
	for rows.Next() {
		var a sessionEndAudit
		var raw string
		if err := rows.Scan(&a.username, &a.result, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), &a.params); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// Who is signed in over SSH: everyone who may read SSH sees it, the
// sessions from the request's own address marked, with what the helper
// needs to find the one carrying the request (an SSH tunnel).
func TestSSHSessionsList(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionSSHSessions, helperapi.SSHSessions{Sessions: []helperapi.SSHSession{
		{ID: "logind-3", User: "alice", Address: "127.0.0.1", Port: 50000, TTY: "pts/0", Started: 1764000000, PID: 4200},
		{ID: "proc-4300-7000", User: "bob", Address: "203.0.113.9", Port: 50001, PID: 4300, Tunnel: true},
		{ID: "logind-7", User: "frank", Address: "gw.example.net", TTY: "pts/9"},
	}})
	list := func(c *client, from string) []map[string]any {
		t.Helper()
		r := c.expect(c.do("GET", sshSessionsPath, nil), 200, "")
		var out []map[string]any
		for _, s := range r.body["sessions"].([]any) {
			out = append(out, s.(map[string]any))
		}
		q := sentAs[helperapi.SSHSessionsRequest](t, e, helperapi.ActionSSHSessions)
		if ap, err := netip.ParseAddrPort(q.Client); err != nil || ap.Addr().String() != from || ap.Port() == 0 {
			t.Fatalf("client %q sent, want %s and a port", q.Client, from)
		}
		return out
	}
	got := list(admin, "127.0.0.1")
	if len(got) != 3 || got[0]["sameAddress"] != true || got[1]["sameAddress"] != false || got[2]["sameAddress"] != false {
		t.Fatalf("sessions %v", got)
	}
	if got[0]["user"] != "alice" || got[0]["tty"] != "pts/0" || got[0]["port"] != float64(50000) || got[1]["tunnel"] != true || got[0]["tunnel"] != false {
		t.Fatalf("sessions %v", got)
	}

	// From another address none is.
	other := e.clientFrom("127.0.0.2")
	other.expect(other.login("admin", pw), 200, "")
	for _, s := range list(other, "127.0.0.2") {
		if s["sameAddress"] != false {
			t.Fatalf("marked from another address: %v", s)
		}
	}

	// Operators and auditors read SSH, and so the sessions; nobody else.
	admin.elevate("")
	for _, role := range []string{"operator", "auditor"} {
		admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": role + "1", "password": pw, "role": role}), 201, "")
		c := e.client()
		c.expect(c.login(role+"1", pw), 200, "")
		if n := len(list(c, "127.0.0.1")); n != 3 {
			t.Fatalf("%s sees %d sessions", role, n)
		}
	}
	anon := e.client()
	anon.expect(anon.do("GET", sshSessionsPath, nil), 401, "auth.unauthenticated")

	e.helper.fail(helperapi.ActionSSHSessions, &helperapi.Error{Code: helperapi.CodeInternal})
	admin.expect(admin.do("GET", sshSessionsPath, nil), 409, helperapi.CodeInternal)
}

// Ending a session takes ssh.manage and a step-up, passes only an ID that
// is one to the helper, and is audited with who ended whose session from
// where, or why it failed.
func TestSSHSessionEnd(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	alice := helperapi.SSHSession{ID: "logind-3", User: "alice", Address: "203.0.113.5", Port: 50000, TTY: "pts/0", PID: 4200}
	e.helper.respond(helperapi.ActionSSHSessionEnd, alice)

	admin.expect(admin.do("DELETE", sshSessionsPath+"/logind-3", nil), 403, "auth.step_up_required")
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "oper", "password": pw, "role": "operator"}), 201, "")
	op := e.client()
	op.expect(op.login("oper", pw), 200, "")
	op.elevate("")
	op.expect(op.do("DELETE", sshSessionsPath+"/logind-3", nil), 403, "auth.forbidden")
	for _, bad := range []string{"12", "pid-1-1", "proc-0-1", "logind-3%20rm", "proc-1"} {
		r := admin.expect(admin.do("DELETE", sshSessionsPath+"/"+bad, nil), 400, "validation.invalid")
		if p := r.params(); p["field"] != "id" {
			t.Errorf("%s: %v", bad, p)
		}
	}
	if e.helper.called(helperapi.ActionSSHSessionEnd) {
		t.Fatal("the helper was asked without a step-up, by an operator or with an invalid ID")
	}

	r := admin.expect(admin.do("DELETE", sshSessionsPath+"/logind-3", nil), 200, "")
	if s := r.obj("session"); s["user"] != "alice" || s["address"] != "203.0.113.5" {
		t.Fatalf("answer %v", r.body)
	}
	if q := sentAs[helperapi.SSHSessionEndRequest](t, e, helperapi.ActionSSHSessionEnd); q.ID != "logind-3" {
		t.Fatalf("sent %+v", q)
	}

	e.helper.fail(helperapi.ActionSSHSessionEnd, &helperapi.Error{Code: helperapi.CodeSSHSessionNotFound})
	admin.expect(admin.do("DELETE", sshSessionsPath+"/proc-4300-7000", nil), 404, helperapi.CodeSSHSessionNotFound)
	e.helper.fail(helperapi.ActionSSHSessionEnd, &helperapi.Error{Code: helperapi.CodeSSHSessionProtected})
	admin.expect(admin.do("DELETE", sshSessionsPath+"/logind-7", nil), 409, helperapi.CodeSSHSessionProtected)

	audits := sessionEndAudits(t, e)
	if len(audits) != 3 {
		t.Fatalf("audit %+v", audits)
	}
	if a := audits[0]; a.username != "admin" || a.result != "ok" || a.params["session"] != "logind-3" || a.params["user"] != "alice" ||
		a.params["address"] != "203.0.113.5" || a.params["port"] != float64(50000) || a.params["tty"] != "pts/0" {
		t.Fatalf("audit %+v", a)
	}
	if a := audits[1]; a.result != helperapi.CodeSSHSessionNotFound || a.params["session"] != "proc-4300-7000" {
		t.Fatalf("audit %+v", a)
	}
	if a := audits[2]; a.result != helperapi.CodeSSHSessionProtected || a.params["session"] != "logind-7" {
		t.Fatalf("audit %+v", a)
	}
}
