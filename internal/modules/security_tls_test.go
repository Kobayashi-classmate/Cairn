// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"crypto/tls"
	"net/http"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// The security settings tell the page the TLS version of the request's
// connection, next to the lowest version the panel accepts; that setting
// is a choice of 1.2 (the default) and 1.3, changed like any other.
func TestSecurityTLSVersion(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	r := admin.expect(admin.do("GET", "/api/v1/settings/security", nil), 200, "")
	if got := r.obj("client")["tls"]; got != "1.3" {
		t.Fatalf("tls %v", got)
	}
	item := securityItem(t, r, secset.TLSMinVersion)
	if item["value"] != "1.2" || item["default"] != "1.2" || item["group"] != "access" || item["kind"] != "enum" {
		t.Fatalf("item %v", item)
	}

	// A browser that goes no higher than TLS 1.2.
	old := e.client()
	tr := old.hc.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.MaxVersion = tls.VersionTLS12
	old.hc.Transport = tr
	old.expect(old.login("admin", pw), 200, "")
	if got := old.expect(old.do("GET", "/api/v1/settings/security", nil), 200, "").obj("client")["tls"]; got != "1.2" {
		t.Fatalf("tls over 1.2: %v", got)
	}

	admin.elevate("")
	r = admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.TLSMinVersion: "1.3"}}), 200, "")
	if v := securityItem(t, r, secset.TLSMinVersion)["value"]; v != "1.3" || e.settings.Security().String(secset.TLSMinVersion) != "1.3" {
		t.Fatalf("set: %v", v)
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/security", map[string]any{"values": map[string]any{secset.TLSMinVersion: "1.1"}}), 400,
		"settings.security_invalid")
}
