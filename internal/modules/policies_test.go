// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// setSecurity changes security settings through the API, re-authenticating
// first.
func (c *client) setSecurity(values map[string]any) reply {
	c.e.t.Helper()
	c.elevate("")
	return c.expect(c.do("PUT", "/api/v1/settings/security", map[string]any{"values": values}), 200, "")
}

// The sign-in limits are read where they apply: a change takes effect with
// the next attempt, without a restart.
func TestSignInLimitsFollowTheSettings(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.setSecurity(map[string]any{secset.SignInFreeFailures: 3, secset.SignInLockBase: 600, secset.SignInLockMaxAddress: 7200})
	c := e.clientFrom("127.0.3.1")
	for i := 0; i < 3; i++ {
		c.expect(c.login("admin", "definitely wrong"), 401, "auth.invalid_credentials")
	}
	r := c.expect(c.login("admin", pw), 429, "auth.rate_limited")
	if s, _ := r.params()["retryAfterSeconds"].(float64); s < 590 || s > 600 {
		t.Fatalf("retryAfterSeconds %v, want about 600", r.params())
	}
	// Back to the defaults: five failures pass again, from a new address.
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{
		secset.SignInFreeFailures: nil, secset.SignInLockBase: nil, secset.SignInLockMaxAddress: nil}}), 200, "")
	d := e.clientFrom("127.0.3.2")
	for i := 0; i < 4; i++ {
		d.expect(d.login("nobody", "definitely wrong"), 401, "auth.invalid_credentials")
	}
	d.expect(d.login("nobody", "definitely wrong"), 401, "auth.invalid_credentials")
	r = d.expect(d.login("nobody", "definitely wrong"), 429, "auth.rate_limited")
	if s, _ := r.params()["retryAfterSeconds"].(float64); s < 1 || s > 60 {
		t.Fatalf("default lock: %v", r.params())
	}
}

// The shortest password applies to every new password, and only to new
// ones: existing passwords keep working.
func TestPasswordMinLengthPolicy(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	if n := admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "").body["passwordMinLength"]; n != float64(12) {
		t.Fatalf("default passwordMinLength %v", n)
	}
	short := "only 13 chars" // 13 characters, enough by default
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "ops", "password": short, "role": "operator"}), 201, "")
	admin.setSecurity(map[string]any{secset.PasswordMinLength: 30})
	if n := admin.expect(admin.do("GET", "/api/v1/auth/me", nil), 200, "").body["passwordMinLength"]; n != float64(30) {
		t.Fatalf("passwordMinLength %v", n)
	}
	minLength := func(r reply, field string) {
		t.Helper()
		if r.status != 400 || r.code() != "validation.invalid" || r.params()["field"] != field || r.params()["rule"] != "min_length" || r.params()["min"] != float64(30) {
			t.Fatalf("want min_length 30 on %s: %d %v", field, r.status, r.body)
		}
	}
	long := strings.Repeat("x", 30)
	minLength(admin.do("POST", "/api/v1/users", map[string]any{"username": "dev", "password": pw, "role": "operator"}), "password")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "dev", "password": long, "role": "operator"}), 201, "")
	minLength(admin.do("PUT", "/api/v1/users/2/password", map[string]any{"password": pw}), "password")
	admin.expect(admin.do("PUT", "/api/v1/users/2/password", map[string]any{"password": long}), 204, "")
	minLength(admin.do("PUT", "/api/v1/me/password", map[string]any{"currentPassword": pw, "newPassword": pw + "!"}), "newPassword")
	// The existing, shorter password still signs in.
	c := e.client()
	c.expect(c.login("admin", pw), 200, "")
}

// The setup takes the policy too (set from the console before it).
func TestSetupTakesThePasswordPolicy(t *testing.T) {
	e := newEnv(t)
	v := "40"
	if _, err := e.settings.Security().Apply(t.Context(), e.db, map[string]*string{secset.PasswordMinLength: &v}); err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateSetupToken(t.Context(), e.db, auth.SetupTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	c := e.client()
	r := c.do("POST", "/api/v1/setup", map[string]any{"token": token, "username": "admin", "password": pw, "locale": "en"})
	if r.status != 400 || r.params()["rule"] != "min_length" || r.params()["min"] != float64(40) {
		t.Fatalf("setup with a short password: %d %v", r.status, r.body)
	}
	c.expect(c.do("POST", "/api/v1/setup", map[string]any{"token": token, "username": "admin", "password": strings.Repeat("y", 40), "locale": "en"}), 200, "")
}

// Token lifetimes are limited for new tokens only; an idle token is
// refused with its own code until its owner takes it back into use.
func TestTokenPolicies(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	create := func(days int) reply {
		return admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": fmt.Sprintf("t%d", days), "permissions": []string{"system.read"}, "expiresInDays": days})
	}
	never := admin.expect(create(0), 201, "").body["token"].(string)
	list := admin.expect(admin.do("GET", "/api/v1/me/tokens", nil), 200, "")
	if p := list.obj("policy"); p["maxDays"] != float64(0) || p["defaultDays"] != float64(30) || p["idleDays"] != float64(0) {
		t.Fatalf("default policy %v", list.body)
	}

	admin.setSecurity(map[string]any{secset.TokenMaxDays: 90, secset.TokenDefaultDays: 30})
	for _, days := range []int{0, 91} {
		r := create(days)
		if r.status != 400 || r.params()["field"] != "expiresInDays" || r.params()["rule"] != "max_days" || r.params()["max"] != float64(90) {
			t.Fatalf("%d days under a 90-day limit: %d %v", days, r.status, r.body)
		}
	}
	admin.expect(create(90), 201, "")
	// The token made before the limit keeps working.
	if r := e.bearer(never, "GET", "/api/v1/auth/me", nil); r.status != 200 {
		t.Fatalf("existing token under a lifetime limit: %d %s", r.status, r.raw)
	}

	admin.setSecurity(map[string]any{secset.TokenIdleDays: 30})
	if _, err := e.db.Exec(`UPDATE api_tokens SET created_at = ?, last_used_at = ? WHERE name = 't0'`,
		time.Now().AddDate(0, 0, -100).Unix(), time.Now().AddDate(0, 0, -31).Unix()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r := e.bearer(never, "GET", "/api/v1/auth/me", nil); r.status != 401 || r.code() != "auth.token_idle" || r.params()["days"] != float64(30) {
			t.Fatalf("idle token: %d %s", r.status, r.raw)
		}
	}
	// The right secret is no failed attempt: the address is not locked.
	var failures int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM login_failures`).Scan(&failures)
	if failures != 0 {
		t.Fatalf("idle token counted as a failure: %d", failures)
	}
	var id float64
	for _, tok := range admin.expect(admin.do("GET", "/api/v1/me/tokens", nil), 200, "").body["tokens"].([]any) {
		m := tok.(map[string]any)
		if m["name"] == "t0" {
			if m["idle"] != true {
				t.Fatalf("idle token not marked: %v", m)
			}
			id = m["id"].(float64)
		} else if m["idle"] != false {
			t.Fatalf("fresh token marked idle: %v", m)
		}
	}
	path := fmt.Sprintf("/api/v1/me/tokens/%d/reenable", int(id))
	if _, err := e.db.Exec(`UPDATE sessions SET elevated_until = 0`); err != nil {
		t.Fatal(err)
	}
	admin.expect(admin.do("POST", path, nil), 403, "auth.step_up_required")
	if r := e.bearer(never, "POST", path, nil); r.status != 401 {
		t.Fatalf("a token re-enabling itself: %d %s", r.status, r.raw)
	}
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/me/tokens/9999/reenable", nil), 404, "request.not_found")
	admin.expect(admin.do("POST", path, nil), 204, "")
	if r := e.bearer(never, "GET", "/api/v1/auth/me", nil); r.status != 200 {
		t.Fatalf("re-enabled token: %d %s", r.status, r.raw)
	}
	var audited int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'auth.token_reenable' AND result = 'ok' AND params LIKE '%"t0"%'`).Scan(&audited)
	if audited != 1 {
		t.Fatalf("re-enabling audited %d times", audited)
	}
	// Switched off, idle tokens work at once.
	if _, err := e.db.Exec(`UPDATE api_tokens SET reenabled_at = 0, last_used_at = ?`, time.Now().AddDate(0, 0, -31).Unix()); err != nil {
		t.Fatal(err)
	}
	if r := e.bearer(never, "GET", "/api/v1/auth/me", nil); r.status != 401 {
		t.Fatalf("idle again: %d", r.status)
	}
	admin.setSecurity(map[string]any{secset.TokenIdleDays: nil})
	if r := e.bearer(never, "GET", "/api/v1/auth/me", nil); r.status != 200 {
		t.Fatalf("idle limit off: %d %s", r.status, r.raw)
	}
}

// enrolmentRoutes are the routes an account that has to set up two-step
// sign-in may still use once its grace period is over: signing out, its
// profile and the menu (what the page needs to show the enrolment), its
// language and colour scheme, re-authenticating (enrolment is a step-up
// route), and the enrolment itself. Public routes need no account.
var enrolmentRoutes = []string{
	"GET /api/v1/auth/me",
	"GET /api/v1/ui/nav",
	"POST /api/v1/auth/elevate",
	"POST /api/v1/auth/logout",
	"POST /api/v1/me/totp/begin",
	"POST /api/v1/me/totp/confirm",
	"PUT /api/v1/me/locale",
	"PUT /api/v1/me/theme",
}

var pathParam = regexp.MustCompile(`\{[^}]*\}`)

// enrol sets up two-step sign-in for the client's account and returns the
// secret.
func (c *client) enrol() string {
	c.e.t.Helper()
	c.elevate("")
	secret := c.expect(c.do("POST", "/api/v1/me/totp/begin", nil), 200, "").body["secret"].(string)
	c.expect(c.do("POST", "/api/v1/me/totp/confirm", map[string]any{"code": totp(c.e.t, secret, -30*time.Second)}), 200, "")
	return secret
}

func (e *env) requiredSince(username string) int64 {
	e.t.Helper()
	var since int64
	if err := e.db.QueryRow(`SELECT mfa_required_since FROM users WHERE username = ?`, username).Scan(&since); err != nil {
		e.t.Fatal(err)
	}
	return since
}

func (e *env) graceOver(username string) {
	e.t.Helper()
	if _, err := e.db.Exec(`UPDATE users SET mfa_required_since = ? WHERE username = ?`, time.Now().AddDate(0, 0, -8).Unix(), username); err != nil {
		e.t.Fatal(err)
	}
}

func secondFactorOf(t *testing.T, c *client) map[string]any {
	t.Helper()
	return c.expect(c.do("GET", "/api/v1/auth/me", nil), 200, "").obj("secondFactor")
}

// The two-step sign-in requirement: during the grace period the account
// works and is told the deadline; after it, every route but the enrolment
// routes is refused with auth.second_factor_required, for its sessions and
// its tokens; enrolling ends it.
func TestSecondFactorRequirement(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "ops", "password": pw, "role": "operator"}), 201, "")
	tok := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci", "permissions": []string{"system.read"}, "expiresInDays": 30}), 201, "").body["token"].(string)
	if st := secondFactorOf(t, admin); st["required"] != false || st["blocked"] != false {
		t.Fatalf("policy off: %v", st)
	}

	before := time.Now().Unix()
	admin.setSecurity(map[string]any{secset.Require2FA: "admins"})
	if since := e.requiredSince("admin"); since < before || e.requiredSince("ops") != 0 {
		t.Fatalf("starts: admin %d ops %d", since, e.requiredSince("ops"))
	}
	st := secondFactorOf(t, admin)
	if dl, _ := st["deadline"].(float64); st["required"] != true || st["blocked"] != false || int64(dl) != e.requiredSince("admin")+7*86400 {
		t.Fatalf("within the grace period: %v", st)
	}
	admin.expect(admin.do("GET", "/api/v1/users", nil), 200, "")
	if r := e.bearer(tok, "GET", "/api/v1/auth/me", nil); r.status != 200 {
		t.Fatalf("token within the grace period: %d", r.status)
	}

	e.graceOver("admin")
	if st := secondFactorOf(t, admin); st["blocked"] != true {
		t.Fatalf("after the grace period: %v", st)
	}
	// Every route but the enrolment routes is refused, before its step-up
	// and its handler. The list is exactly enrolmentRoutes.
	var open []string
	for _, rt := range e.router.Routes() {
		if rt.Public {
			continue
		}
		pattern := rt.Method + " " + rt.Path
		if rt.Enrolment {
			open = append(open, pattern)
			continue
		}
		path := pathParam.ReplaceAllString(strings.ReplaceAll(rt.Path, "{$}", ""), "1")
		r := admin.do(rt.Method, path, nil)
		if r.status != 403 || r.code() != "auth.second_factor_required" && rt.Method != "HEAD" {
			t.Errorf("%s: %d %s", pattern, r.status, r.raw)
		}
	}
	slices.Sort(open)
	if !slices.Equal(open, enrolmentRoutes) {
		t.Errorf("enrolment routes:\n%q\nwant\n%q", open, enrolmentRoutes)
	}
	// Its tokens too.
	if r := e.bearer(tok, "GET", "/api/v1/system/overview", nil); r.status != 403 || r.code() != "auth.second_factor_required" {
		t.Fatalf("token after the grace period: %d %s", r.status, r.raw)
	}
	// The operator is not covered.
	ops := e.client()
	ops.expect(ops.login("ops", pw), 200, "")
	ops.expect(ops.do("GET", "/api/v1/me/tokens", nil), 200, "")
	// What enrolment needs works.
	admin.expect(admin.do("PUT", "/api/v1/me/locale", map[string]any{"locale": "zh-CN"}), 204, "")
	admin.expect(admin.do("PUT", "/api/v1/me/theme", map[string]any{"theme": "dark"}), 204, "")
	admin.expect(admin.do("GET", "/api/v1/ui/nav", nil), 200, "")
	secret := admin.enrol()
	if st := secondFactorOf(t, admin); st["required"] != false || st["blocked"] != false || e.requiredSince("admin") != 0 {
		t.Fatalf("enrolled: %v %d", st, e.requiredSince("admin"))
	}
	admin.expect(admin.do("GET", "/api/v1/users", nil), 200, "")
	if r := e.bearer(tok, "GET", "/api/v1/auth/me", nil); r.status != 200 {
		t.Fatalf("token after enrolling: %d", r.status)
	}
	// Turning it off is refused while required.
	admin.elevate(totp(t, secret, 0))
	r := admin.expect(admin.do("DELETE", "/api/v1/me/totp", nil), 409, "auth.second_factor_enforced")
	_ = r

	// A role coming into the covered set starts a grace period now.
	before = time.Now().Unix()
	admin.expect(admin.do("PATCH", "/api/v1/users/2", map[string]any{"role": "admin"}), 200, "")
	if since := e.requiredSince("ops"); since < before {
		t.Fatalf("promoted: start %d", since)
	}
	// Leaving it clears it.
	admin.expect(admin.do("PATCH", "/api/v1/users/2", map[string]any{"role": "operator"}), 200, "")
	if since := e.requiredSince("ops"); since != 0 {
		t.Fatalf("demoted: start %d", since)
	}

	// An administrator resets someone's second factor: a fresh grace
	// period, so the account is not locked out at once.
	admin.expect(admin.do("PATCH", "/api/v1/users/2", map[string]any{"role": "admin"}), 200, "")
	if _, err := e.db.Exec(`UPDATE users SET totp_enabled = 1, mfa_required_since = 0 WHERE username = 'ops'`); err != nil {
		t.Fatal(err)
	}
	before = time.Now().Unix()
	admin.expect(admin.do("DELETE", "/api/v1/users/2/totp", nil), 204, "")
	if since := e.requiredSince("ops"); since < before {
		t.Fatalf("reset: start %d", since)
	}

	// Off: the requirement and every start go, without a restart.
	e.graceOver("ops")
	admin.elevate(totp(t, secret, 30*time.Second))
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.Require2FA: nil}}), 200, "")
	if e.requiredSince("ops") != 0 {
		t.Fatal("policy off kept a start")
	}
	ops = e.client()
	ops.expect(ops.login("ops", pw), 200, "")
	ops.expect(ops.do("GET", "/api/v1/users", nil), 200, "")
	// On again: a new grace period, not the old one.
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.Require2FA: "all"}}), 200, "")
	if st := secondFactorOf(t, ops); st["required"] != true || st["blocked"] != false {
		t.Fatalf("on again: %v", st)
	}
}

// Nothing locks the last administrator out: with the requirement on and no
// grace at all, the only administrator, without a second factor, still
// signs in, sees why, and sets it up.
func TestSecondFactorRequirementKeepsTheLastAdministrator(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.setSecurity(map[string]any{secset.Require2FA: "admins", secset.Require2FAGraceDays: 0})
	admin.expect(admin.do("GET", "/api/v1/users", nil), 403, "auth.second_factor_required")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.Require2FA: "off"}}),
		403, "auth.second_factor_required")
	admin.expect(admin.do("POST", "/api/v1/auth/logout", nil), 204, "")

	c := e.client()
	r := c.expect(c.login("admin", pw), 200, "")
	if st := r.obj("secondFactor"); st["required"] != true || st["blocked"] != true {
		t.Fatalf("sign-in answer: %v", r.body)
	}
	c.expect(c.do("GET", "/api/v1/settings", nil), 403, "auth.second_factor_required")
	c.enrol()
	c.expect(c.do("GET", "/api/v1/users", nil), 200, "")
}

// The step-up switch is a security setting: both ways of changing it need
// a fresh re-authentication to turn it off and none to turn it back on;
// each change is audited once and notified once.
func TestStepUpSwitchInTheRegistry(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	changes := e.securityEvents()
	off := map[string]any{"values": map[string]any{secset.StepUp: false}}
	on := map[string]any{"values": map[string]any{secset.StepUp: true}}

	admin.expect(admin.do("PUT", "/api/v1/settings/security", off), 403, "auth.step_up_required")
	admin.elevate("")
	r := admin.expect(admin.do("PUT", "/api/v1/settings/security", off), 200, "")
	if it := securityItem(t, r, secset.StepUp); it["value"] != false || it["default"] != true || it["kind"] != "bool" || it["group"] != secset.GroupSessions {
		t.Fatalf("step_up item %v", it)
	}
	stepUpReported(t, admin, false)
	var value string
	if err := e.db.QueryRow(`SELECT value FROM kv WHERE key = 'security.step_up'`).Scan(&value); err != nil || value != "off" {
		t.Fatalf("stored %q %v", value, err)
	}
	// Back on, without re-authenticating.
	if _, err := e.db.Exec(`UPDATE sessions SET elevated_until = 0`); err != nil {
		t.Fatal(err)
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/security", on), 200, "")
	stepUpReported(t, admin, true)
	if got := securityAudit(t, e); len(got) != 2 {
		t.Fatalf("audit %q", got)
	}
	if got := changes(); len(got) != 2 {
		t.Fatalf("events %v", got)
	}

	// The old route: the same rules, audited as settings.step_up and
	// notified as a change of the setting.
	admin.expect(admin.do("PUT", "/api/v1/settings/step-up", map[string]any{"enabled": false}), 403, "auth.step_up_required")
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/step-up", map[string]any{"enabled": false}), 200, "")
	if _, err := e.db.Exec(`UPDATE sessions SET elevated_until = 0`); err != nil {
		t.Fatal(err)
	}
	r = admin.expect(admin.do("GET", "/api/v1/settings/security", nil), 200, "")
	if it := securityItem(t, r, secset.StepUp); it["value"] != false || it["changed"] != true {
		t.Fatalf("after the old route: %v", it)
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/step-up", map[string]any{"enabled": true}), 200, "")
	// Unchanged: audited as before, not notified.
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/step-up", map[string]any{"enabled": true}), 200, "")
	if got := stepUpAudit(t, e); !slices.Equal(got, []bool{false, true, true}) {
		t.Fatalf("settings.step_up audit %v", got)
	}
	if got := securityAudit(t, e); len(got) != 2 {
		t.Fatalf("settings.security audit grew: %q", got)
	}
	got := changes()
	if len(got) != 4 {
		t.Fatalf("events %d: %v", len(got), got)
	}
	for _, ev := range got[2:] {
		list, _ := ev.Params["changes"].([]map[string]any)
		if ev.Level != events.Warning || len(list) != 1 || list[0]["key"] != secset.StepUp {
			t.Fatalf("event %+v", ev)
		}
	}
}

// While the requirement covers them, administrators cannot remove their
// own second factor through the Users page either (as on their account
// page); another administrator can, which starts a new grace period.
func TestOwnSecondFactorStaysWhileRequired(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "boss", "password": pw, "role": "admin"}), 201, "")
	secret := admin.enrol()
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.Require2FA: "admins"}}), 200, "")
	admin.elevate(totp(t, secret, 30*time.Second))
	admin.expect(admin.do("DELETE", "/api/v1/users/1/totp", nil), 409, "auth.second_factor_enforced")
	admin.expect(admin.do("DELETE", "/api/v1/me/totp", nil), 409, "auth.second_factor_enforced")
	var on bool
	_ = e.db.QueryRow(`SELECT totp_enabled FROM users WHERE id = 1`).Scan(&on)
	if !on {
		t.Fatal("the second factor went")
	}
	// Another administrator resets it: a fresh grace period.
	boss := e.client()
	boss.expect(boss.login("boss", pw), 200, "")
	boss.elevate("")
	before := time.Now().Unix()
	boss.expect(boss.do("DELETE", "/api/v1/users/1/totp", nil), 204, "")
	if since := e.requiredSince("admin"); since < before {
		t.Fatalf("reset by another administrator: start %d", since)
	}
	// Without the requirement, one's own reset works as before.
	boss.expect(boss.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.Require2FA: nil}}), 200, "")
	bossSecret := boss.enrol()
	boss.elevate(totp(t, bossSecret, 30*time.Second))
	boss.expect(boss.do("DELETE", "/api/v1/users/2/totp", nil), 204, "")
}
