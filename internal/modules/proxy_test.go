// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// trust puts trusted proxies in force, as a change through the API does.
func (e *env) trust(header string, nets ...string) {
	e.t.Helper()
	reg := e.settings.Security()
	d, _ := reg.Def(secset.TrustedProxies)
	list, err := d.List(nets)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := reg.Apply(context.Background(), e.db, map[string]*string{secset.TrustedProxies: &list, secset.ClientIPHeader: &header}); err != nil {
		e.t.Fatal(err)
	}
}

// auditAddresses lists the addresses of the audit entries of an action.
func auditAddresses(t *testing.T, e *env, action string) []string {
	t.Helper()
	rows, err := e.db.Query(`SELECT remote_addr FROM audit_log WHERE action = ? ORDER BY id`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

const xff = "X-Forwarded-For"

// Behind a trusted proxy, sign-in throttling counts by the client the
// proxy names: two clients behind one proxy do not share a lockout, and a
// client cannot get out of its own by writing another address in front of
// the one the proxy appends. A client that reaches the panel directly
// cannot choose its address with the header at all. The failed sign-in
// log line (what intrusion prevention reads) and the audit log carry the
// client's address.
func TestSignInThrottleBehindProxy(t *testing.T) {
	e := newEnv(t)
	e.setupAdmin("admin")
	e.trust("x-forwarded-for", "127.0.7.1")

	alice := e.clientFrom("127.0.7.1")
	bob := e.clientFrom("127.0.7.1")
	const wrong = "wrong password 1234"
	// Other names each time: only the address's counter fills up.
	for i := range 5 {
		alice.expect(alice.do("POST", "/api/v1/auth/login", map[string]any{"username": fmt.Sprintf("nobody%d", i), "password": wrong},
			xff, "203.0.113.1"), 401, "auth.invalid_credentials")
	}
	alice.expect(alice.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "203.0.113.1"), 429, "auth.rate_limited")
	// The classic forgery: a made-up address in front of the real one.
	alice.expect(alice.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "198.51.100.50, 203.0.113.1"), 429, "auth.rate_limited")
	alice.expect(alice.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "127.0.7.1, 203.0.113.1"), 429, "auth.rate_limited")
	// Another client behind the same proxy is not locked out.
	bob.expect(bob.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": wrong}, xff, "203.0.113.2"), 401, "auth.invalid_credentials")
	bob.expect(bob.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "203.0.113.2"), 200, "")

	// Directly, the header changes nothing: the lockout is the peer's.
	direct := e.clientFrom("127.0.7.2")
	for i := range 5 {
		direct.expect(direct.do("POST", "/api/v1/auth/login", map[string]any{"username": fmt.Sprintf("other%d", i), "password": wrong},
			xff, fmt.Sprintf("192.0.2.%d", i+1)), 401, "auth.invalid_credentials")
	}
	direct.expect(direct.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}, xff, "192.0.2.99"), 429, "auth.rate_limited")

	log := e.coreLog.String()
	for _, want := range []string{
		`msg="sign-in failed" remote=203.0.113.1 reason=credentials user=nobody0`,
		`msg="sign-in failed" remote=203.0.113.1 reason=locked user=admin`,
		`msg="sign-in failed" remote=203.0.113.2 reason=credentials user=admin`,
		`msg="sign-in failed" remote=127.0.7.2 reason=credentials user=other0`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %s:\n%s", want, log)
		}
	}
	for _, never := range []string{"remote=198.51.100.50", "remote=192.0.2.", "remote=127.0.7.1 "} {
		if strings.Contains(log, never) {
			t.Errorf("log has %s:\n%s", never, log)
		}
	}
	got := strings.Join(auditAddresses(t, e, "auth.login"), " ")
	if !strings.Contains(got, "203.0.113.1") || !strings.Contains(got, "203.0.113.2") || !strings.Contains(got, "127.0.7.2") ||
		strings.Contains(got, "127.0.7.1") || strings.Contains(got, "198.51.100.50") || strings.Contains(got, "192.0.2.") {
		t.Fatalf("audit addresses: %s", got)
	}
}

// An API token's source addresses are checked against the client a
// trusted proxy names, not against the proxy, and not against a header a
// direct client sends.
func TestTokenSourcesBehindProxy(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	e.trust("x-forwarded-for", "127.0.7.1")
	token := func(allowed string) string {
		r := admin.expect(admin.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci " + allowed, "permissions": []string{"system.read"},
			"expiresInDays": 1, "allowedIps": []string{allowed}}), 201, "")
		return r.body["token"].(string)
	}
	client, proxy := token("203.0.113.5"), token("127.0.7.1")

	via := e.clientFrom("127.0.7.1")
	via.expect(via.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+client, xff, "203.0.113.5"), 200, "")
	via.expect(via.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+client, xff, "203.0.113.5, 203.0.113.6"), 401, "auth.token_invalid")
	via.expect(via.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+proxy, xff, "203.0.113.6"), 401, "auth.token_invalid")
	// The proxy's own requests (no header) are the proxy's.
	via.expect(via.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+proxy), 200, "")

	direct := e.clientFrom("127.0.7.2")
	direct.expect(direct.do("GET", "/api/v1/system/overview", nil, "Authorization", "Bearer "+client, xff, "203.0.113.5"), 401, "auth.token_invalid")
}

// The update's health check (the metadata from this machine) passes Basic
// Auth by the connection's peer; a request with a forwarding header came
// through a proxy, and a proxy on this machine connects from the loopback
// for every client: it is asked, whether the proxy is trusted or not.
func TestHealthCheckNotThroughProxy(t *testing.T) {
	e := newEnv(t)
	e.setupAdmin("admin")
	e.gate.SetBasic(entry.Basic{User: "gate-keeper", Hash: "$argon2id$not-checked-here"})
	probe := e.client()
	agent := []string{"User-Agent", entry.HealthCheckAgent}
	if r := probe.do("GET", "/api/v1/meta", nil, agent...); r.status != 200 || r.body["version"] == nil {
		t.Fatalf("the health check: %d %q", r.status, r.raw)
	}
	asked(t, "another agent", probe.do("GET", "/api/v1/meta", nil))
	for _, trusted := range []bool{false, true} {
		if trusted {
			e.trust("x-forwarded-for", "127.0.0.1")
		}
		for _, h := range []string{xff, "X-Real-IP", "Forwarded", "CF-Connecting-IP", "True-Client-IP"} {
			v := "203.0.113.9"
			if h == "Forwarded" {
				v = "for=203.0.113.9"
			}
			asked(t, fmt.Sprintf("trusted %v, %s", trusted, h), probe.do("GET", "/api/v1/meta", nil, append(agent, h, v)...))
		}
	}
}

// The settings API for a list: canonical entries, refused ones named, at
// most 64, back to the default; the answer says where the caller comes
// from, under the settings after the change.
func TestTrustedProxiesSettingAPI(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	changes := e.securityEvents()

	r := admin.expect(admin.do("GET", "/api/v1/settings/security", nil), 200, "")
	raw, _ := json.Marshal(securityItem(t, r, secset.TrustedProxies))
	if want := `{"changed":false,"default":[],"group":"proxy","key":"security.trusted_proxies","kind":"list","max":null,"maxItems":64,"min":null,"name":"trusted_proxies","options":null,"value":[]}`; string(raw) != want {
		t.Fatalf("item %s, want %s", raw, want)
	}
	raw, _ = json.Marshal(securityItem(t, r, secset.ClientIPHeader))
	if want := `{"changed":false,"default":"x-forwarded-for","group":"proxy","key":"security.client_ip_header","kind":"enum","max":null,"maxItems":null,"min":null,"name":"client_ip_header","options":["x-forwarded-for","x-real-ip","cf-connecting-ip","true-client-ip"],"value":"x-forwarded-for"}`; string(raw) != want {
		t.Fatalf("item %s, want %s", raw, want)
	}
	client := func(r reply) string { b, _ := json.Marshal(r.body["client"]); return string(b) }
	if got := client(r); got != `{"address":"127.0.0.1","forwarded":false,"peer":"127.0.0.1","tls":"1.3","viaProxy":false}` {
		t.Fatalf("client %s", got)
	}
	// Forwarding headers from a peer that is not trusted: the page hints
	// at a proxy that is not on the list; the address stays the peer.
	r = admin.expect(admin.do("GET", "/api/v1/settings/security", nil, xff, "203.0.113.9"), 200, "")
	if got := client(r); got != `{"address":"127.0.0.1","forwarded":true,"peer":"127.0.0.1","tls":"1.3","viaProxy":false}` {
		t.Fatalf("client %s", got)
	}

	admin.elevate("")
	put := func(v any, headers ...string) reply {
		return admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.TrustedProxies: v}}, headers...)
	}
	many := make([]any, 65)
	for i := range many {
		many[i] = fmt.Sprintf("192.0.2.%d", i+1)
	}
	for _, tc := range []struct {
		name  string
		value any
		rule  string
		item  any
		max   float64
	}{
		{"string", "127.0.0.1", secset.RuleType, "", 0},
		{"number", []any{1}, secset.RuleType, "", 0},
		{"null entry", []any{nil}, secset.RuleType, "", 0},
		{"object", map[string]any{"a": "127.0.0.1"}, secset.RuleType, "", 0},
		{"everything", []any{"127.0.0.1", "0.0.0.0/0"}, secset.RuleTooWide, "0.0.0.0/0", 0},
		{"everything v6", []any{"::/0"}, secset.RuleTooWide, "::/0", 0},
		{"too wide", []any{"10.0.0.0/7"}, secset.RuleTooWide, "10.0.0.0/7", 0},
		{"not an address", []any{"127.0.0.1", "proxy.example"}, secset.RuleItem, "proxy.example", 0},
		{"zone", []any{"fe80::1%eth0"}, secset.RuleItem, "fe80::1%eth0", 0},
		{"empty", []any{""}, secset.RuleItem, "", 0},
		{"too many", many, secset.RuleCount, "", 64},
	} {
		r := admin.expect(put(tc.value), 400, "settings.security_invalid")
		p := r.params()
		if p["key"] != secset.TrustedProxies || p["rule"] != tc.rule || p["item"] != tc.item || p["max"] != tc.max {
			t.Errorf("%s: %v", tc.name, p)
		}
	}
	r = admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.ClientIPHeader: "x-custom"}}),
		400, "settings.security_invalid")
	if p := r.params(); p["rule"] != secset.RuleOption {
		t.Errorf("custom header: %v", p)
	}
	if len(changes()) != 0 {
		t.Fatal("refused values were notified")
	}

	// Canonical and without duplicates, in the order given. The answer
	// shows the address under the new settings already.
	r = admin.expect(put([]any{"127.0.0.1", " 10.1.2.3/8", "::ffff:127.0.0.1", "127.0.0.1/32", "2001:DB8::/32"}, xff, "203.0.113.9"), 200, "")
	if v, _ := json.Marshal(securityItem(t, r, secset.TrustedProxies)["value"]); string(v) != `["127.0.0.1","10.0.0.0/8","2001:db8::/32"]` {
		t.Fatalf("stored %s", v)
	}
	if got := client(r); got != `{"address":"203.0.113.9","forwarded":false,"peer":"127.0.0.1","tls":"1.3","viaProxy":true}` {
		t.Fatalf("client after the change %s", got)
	}
	log := securityAudit(t, e)
	if want := `ok {"changes":[{"key":"security.trusted_proxies","kind":"list","new":["127.0.0.1","10.0.0.0/8","2001:db8::/32"],"old":[],"reset":false}]}`; log[len(log)-1] != want {
		t.Fatalf("audit %q", log)
	}
	if ev := changes(); len(ev) != 1 {
		t.Fatalf("events %+v", ev)
	}
	// A request has the client it was found to have when it came in: the
	// audit log of the next change has the client the proxy named under
	// the settings then (X-Forwarded-For), its answer the one under the
	// settings it made (X-Real-IP).
	r = admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.ClientIPHeader: "x-real-ip"}},
		xff, "203.0.113.10", "X-Real-IP", "203.0.113.11"), 200, "")
	if got := client(r); got != `{"address":"203.0.113.11","forwarded":false,"peer":"127.0.0.1","tls":"1.3","viaProxy":true}` {
		t.Fatalf("client %s", got)
	}
	if a := auditAddresses(t, e, "settings.security"); a[len(a)-1] != "203.0.113.10" {
		t.Fatalf("audit addresses %q", a)
	}

	// Back to the default: no proxy, the header ignored.
	r = admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.TrustedProxies: nil, secset.ClientIPHeader: nil}},
		"X-Real-IP", "203.0.113.10"), 200, "")
	if it := securityItem(t, r, secset.TrustedProxies); it["changed"] != false || len(it["value"].([]any)) != 0 {
		t.Fatalf("reset %v", it)
	}
	if got := client(r); got != `{"address":"127.0.0.1","forwarded":true,"peer":"127.0.0.1","tls":"1.3","viaProxy":false}` {
		t.Fatalf("client after the reset %s", got)
	}
	log = securityAudit(t, e)
	if want := `"key":"security.trusted_proxies","kind":"list","new":[],"old":["127.0.0.1","10.0.0.0/8","2001:db8::/32"],"reset":true`; !strings.Contains(log[len(log)-1], want) {
		t.Fatalf("audit of the reset %q", log[len(log)-1])
	}
}

// The firewall's view shows the connection's peer (what may reach the
// panel's port); its actions, jobs included, hand the helper both
// addresses for the lock-out checks, and record the client.
func TestFirewallSeesBothAddresses(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	e.trust("x-forwarded-for", "127.0.0.1")
	r := admin.expect(admin.do("GET", "/api/v1/firewall", nil, xff, "203.0.113.9"), 200, "")
	if r.body["clientIp"] != "127.0.0.1" {
		t.Fatalf("clientIp %v", r.body["clientIp"])
	}
	want := helperapi.Caller{UserID: 1, Username: "admin", Remote: "203.0.113.9", Peer: "127.0.0.1", Source: "web"}
	if c := e.helper.callerOf(helperapi.ActionFirewallStatus); c != want {
		t.Fatalf("the helper's caller %+v", c)
	}
	// Directly: one address.
	admin.expect(admin.do("GET", "/api/v1/firewall", nil), 200, "")
	if c := e.helper.callerOf(helperapi.ActionFirewallStatus); c.Remote != "127.0.0.1" || c.Peer != "" {
		t.Fatalf("direct caller %+v", c)
	}

	// A job: the helper gets both, the job and its audit the client.
	var mark int64
	_ = e.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM audit_log`).Scan(&mark)
	change, _ := json.Marshal(helperapi.FirewallChange{})
	e.helper.respond(helperapi.ActionFirewallEnable, helperapi.OpRef{ID: opID})
	e.helper.respond(helperapi.ActionOpGet, helperapi.OpGetResponse{Op: helperapi.Op{ID: opID, State: helperapi.OpSucceeded, Result: change}})
	r = admin.expect(admin.do("POST", "/api/v1/firewall/enable", nil, xff, "203.0.113.9"), 202, "")
	waitJob(t, admin, r.obj("job")["id"].(string))
	if c := e.helper.callerOf(helperapi.ActionFirewallEnable); c != want {
		t.Fatalf("the job's caller %+v", c)
	}
	var remote string
	if err := e.db.QueryRow(`SELECT remote FROM jobs WHERE id = ?`, r.obj("job")["id"]).Scan(&remote); err != nil || remote != "203.0.113.9" {
		t.Fatalf("the job's record: %q %v", remote, err)
	}
	rows, err := e.db.Query(`SELECT action, remote_addr FROM audit_log WHERE id > ?`, mark)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var action, addr string
		if err := rows.Scan(&action, &addr); err != nil {
			t.Fatal(err)
		}
		n++
		if addr != "203.0.113.9" {
			t.Errorf("%s recorded %s", action, addr)
		}
	}
	if n < 2 {
		t.Fatalf("%d audit entries for the job, want its start and its end", n)
	}
}

// A move of the panel's port hands the helper both addresses too.
func TestPanelPortCallerBehindProxy(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	e.trust("x-forwarded-for", "127.0.0.1")
	here := testPort(t, e)
	e.helper.respond(helperapi.ActionPanelPortStatus, helperapi.PanelPortStatus{Port: 28443})
	e.helper.respond(helperapi.ActionPanelPortSet, helperapi.PanelPortChange{
		Pending: helperapi.PanelPortPending{ID: "p0123456789abcde", OldPort: 28443, NewPort: here, Expires: time.Now().Unix() + 120, User: "admin"},
		Token:   strings.Repeat("t", 43)})
	admin.expect(admin.do("PUT", "/api/v1/settings/panel-port", map[string]any{"port": here}, xff, "203.0.113.9"), 200, "")
	if c := e.helper.callerOf(helperapi.ActionPanelPortSet); c.Remote != "203.0.113.9" || c.Peer != "127.0.0.1" {
		t.Fatalf("the helper's caller %+v", c)
	}
}

// Basic Auth's throttle counts by the client a trusted proxy names: the
// gate, in front of the router, sees it too.
func TestBasicAuthThrottleBehindProxy(t *testing.T) {
	e := newEnv(t)
	e.setupAdmin("admin")
	hash, err := auth.HashPassword(context.Background(), basicPassword)
	if err != nil {
		t.Fatal(err)
	}
	e.gate.SetBasic(entry.Basic{User: "gate-keeper", Hash: hash})
	e.trust("x-forwarded-for", "127.0.7.1")
	alice, bob := e.clientFrom("127.0.7.1"), e.clientFrom("127.0.7.1")
	for range 5 {
		asked(t, "a wrong password", alice.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", "wrong"), xff, "203.0.113.1"))
	}
	asked(t, "locked", alice.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", basicPassword), xff, "198.51.100.50, 203.0.113.1"))
	// Another client behind the same proxy is not locked out.
	bob.expect(bob.do("GET", "/api/v1/auth/me", nil, "Authorization", basicAuth("gate-keeper", basicPassword), xff, "203.0.113.2"), 401, "auth.unauthenticated")
	log := e.coreLog.String()
	for _, want := range []string{
		`msg="sign-in failed" remote=203.0.113.1 reason=basic user=gate-keeper`,
		`msg="sign-in failed" remote=203.0.113.1 reason=locked user=gate-keeper`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %s:\n%s", want, log)
		}
	}
	if strings.Contains(log, "remote=127.0.7.1") || strings.Contains(log, "remote=198.51.100.50") || strings.Contains(log, "remote=203.0.113.2") {
		t.Errorf("log:\n%s", log)
	}
}

// Stored trusted proxies are in force from the start, and what the
// command line changes in the table is taken up by the periodic read.
func TestTrustedProxiesLoadedAndReloaded(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	seen := func() string {
		r := admin.expect(admin.do("GET", "/api/v1/settings/security", nil, xff, "203.0.113.9"), 200, "")
		return r.body["client"].(map[string]any)["address"].(string)
	}
	if _, err := e.db.Exec(`INSERT INTO kv(key, value) VALUES('security.trusted_proxies', '127.0.0.1')`); err != nil {
		t.Fatal(err)
	}
	// As at startup.
	if err := e.settings.LoadSecurity(context.Background(), e.db, log); err != nil {
		t.Fatal(err)
	}
	if got := seen(); got != "203.0.113.9" {
		t.Fatalf("after the load: %s", got)
	}
	// cairn security defaults trusted_proxies, found by the periodic read.
	if _, err := e.db.Exec(`DELETE FROM kv WHERE key = 'security.trusted_proxies'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.settings.WatchSecurity(ctx, e.db, 10*time.Millisecond, e.bus, log); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for seen() != "127.0.0.1" {
		if time.Now().After(deadline) {
			t.Fatal("the periodic read did not take the change")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A stored header that is ignored does not leave the list in force with
// the default header: no proxy is trusted until the settings are saved
// again, and a warning says so once.
func TestTrustedProxiesFailClosed(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	seen := func() string {
		r := admin.expect(admin.do("GET", "/api/v1/settings/security", nil, xff, "203.0.113.9", "X-Real-IP", "203.0.113.8"), 200, "")
		return r.body["client"].(map[string]any)["address"].(string)
	}
	if _, err := e.db.Exec(`INSERT INTO kv(key, value) VALUES('security.trusted_proxies', '127.0.0.1'), ('security.client_ip_header', 'x-custom-header')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.settings.LoadSecurity(context.Background(), e.db, log); err != nil {
			t.Fatal(err)
		}
		if got := seen(); got != "127.0.0.1" {
			t.Fatalf("with the header ignored: %s", got)
		}
	}
	if n := strings.Count(buf.String(), "no proxy is trusted"); n != 1 {
		t.Fatalf("%d warnings:\n%s", n, buf.String())
	}
	// Saved again: in force, with the header chosen.
	admin.elevate("")
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.ClientIPHeader: "x-real-ip"}}), 200, "")
	if got := seen(); got != "203.0.113.8" {
		t.Fatalf("after saving: %s", got)
	}
}

// The setting's options are the headers the resolver reads.
func TestClientIPHeaderOptions(t *testing.T) {
	if !slices.Equal(secset.ClientIPHeaders, api.ProxyHeaders) {
		t.Fatalf("setting %q, resolver %q", secset.ClientIPHeaders, api.ProxyHeaders)
	}
}
