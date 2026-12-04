// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// An administrator past the grace period of the two-step requirement is
// still kept out of intrusion prevention's bans: the guard's authenticator
// runs before the router refuses the request, so every address they come
// from can reach the enrolment, whatever else blocks it. The guard's own
// routes are refused like every other one but the enrolment routes.
func TestBlockedAdministratorStaysExempt(t *testing.T) {
	e, m := newGuardEnv(t)
	e.helper.respond(helperapi.ActionGuardStatus, guardStatus())
	admin := e.setupAdmin("admin")
	e.trust("x-forwarded-for", "127.0.0.1")
	m.Check(t.Context())
	admin.setSecurity(map[string]any{secset.Require2FA: "admins", secset.Require2FAGraceDays: 0})

	exempted := func(want int) []string {
		t.Helper()
		got := func() []string {
			var out []string
			for _, req := range e.helper.sentAll(helperapi.ActionGuardExempt) {
				var q helperapi.GuardExemptRequest
				_ = json.Unmarshal(req, &q)
				out = append(out, q.Address)
			}
			return out
		}
		deadline := time.Now().Add(5 * time.Second)
		for len(got()) < want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		return got()
	}

	c := e.client()
	r := c.expect(c.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "198.51.100.71"), 200, "")
	if st := r.obj("secondFactor"); st["blocked"] != true {
		t.Fatalf("not blocked: %v", r.body)
	}
	if got := exempted(1); !slices.Contains(got, "198.51.100.71") {
		t.Fatalf("the sign-in did not exempt: %v", got)
	}
	// A refused request still exempts its address.
	c.expect(c.do("GET", "/api/v1/guard", nil, xff, "198.51.100.72"), 403, "auth.second_factor_required")
	if got := exempted(2); !slices.Contains(got, "198.51.100.72") {
		t.Fatalf("a refused request did not exempt: %v", got)
	}
	// An enrolment route from a third address: answered, and exempted.
	c.expect(c.do("GET", "/api/v1/auth/me", nil, xff, "198.51.100.73"), 200, "")
	if got := exempted(3); !slices.Contains(got, "198.51.100.73") {
		t.Fatalf("an enrolment request did not exempt: %v", got)
	}

	// Every route of the guard module is refused for this account.
	n := 0
	for _, rt := range e.router.Routes() {
		if rt.Module != "guard" {
			continue
		}
		n++
		if rt.Enrolment {
			t.Errorf("%s %s is open during enrolment", rt.Method, rt.Path)
			continue
		}
		path := pathParam.ReplaceAllString(rt.Path, "1")
		if r := c.do(rt.Method, path, nil, xff, "198.51.100.73"); r.status != 403 || r.code() != "auth.second_factor_required" {
			t.Errorf("%s %s: %d %s", rt.Method, rt.Path, r.status, r.raw)
		}
	}
	if n == 0 {
		t.Fatal("no routes of the guard module")
	}
}
