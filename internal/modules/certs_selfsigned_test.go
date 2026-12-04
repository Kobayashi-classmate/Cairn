// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// servedCert is the certificate the panel's TLS hands out now: its
// common name and SHA-256 fingerprint.
func (e *env) servedCert() (string, string) {
	e.t.Helper()
	c, err := e.tls.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || c == nil {
		e.t.Fatalf("no certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		e.t.Fatal(err)
	}
	sum := sha256.Sum256(leaf.Raw)
	return leaf.Subject.CommonName, hex.EncodeToString(sum[:])
}

// selfSignedAudit returns the cert.panel_self_signed entries, oldest first:
// their parameters, with the user and the source.
func (e *env) selfSignedAudit() []map[string]any {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT username, source, result, params FROM audit_log WHERE action = 'cert.panel_self_signed' ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var user, source, result, params string
		if err := rows.Scan(&user, &source, &result, &params); err != nil {
			e.t.Fatal(err)
		}
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(params), &entry); err != nil {
			e.t.Fatal(err)
		}
		entry["_user"], entry["_source"], entry["_result"] = user, source, result
		out = append(out, entry)
	}
	return out
}

// legacySelfSigned puts in place a self-signed pair like the ones earlier
// versions made, whose subject named Cairn.
func (e *env) legacySelfSigned() {
	e.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
		Subject:  pkix.Name{CommonName: tlsutil.HostName(), Organization: []string{"Cairn self-signed"}},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		e.t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		e.t.Fatal(err)
	}
	dir := tlsutil.Dir(e.dataDir)
	if err := os.WriteFile(filepath.Join(dir, tlsutil.SelfKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, tlsutil.SelfCertFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		e.t.Fatal(err)
	}
	if err := e.tls.Reload(); err != nil {
		e.t.Fatal(err)
	}
}

// The panel's self-signed certificate is named after the host and nothing
// else, and can be made anew with a name of the administrator's choosing
// while the panel serves it: after a step-up, audited, served at once and
// kept for the certificates made later on their own. It is refused while
// a certificate set on the certificates page is in place, and to those
// who may not change certificates.
func TestPanelSelfSignedRegenerate(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	e.helper.respond(helperapi.ActionCertStatus, helperapi.CertStatus{Certs: map[string]helperapi.CertInfo{}})
	const path = "/api/v1/certs/panel/self-signed"
	host := tlsutil.HostName()

	ss := admin.expect(admin.do("GET", "/api/v1/certs", nil), 200, "").obj("selfSigned")
	if fp, _ := ss["fingerprint"].(string); ss["inUse"] != true || ss["name"] != host || ss["customName"] != "" || ss["hostName"] != host ||
		ss["legacy"] != false || len(fp) != 64 {
		t.Fatalf("self-signed certificate: %v", ss)
	}

	// An install from an earlier version keeps its certificate, which
	// names Cairn: the list says so.
	e.legacySelfSigned()
	ss = admin.expect(admin.do("GET", "/api/v1/certs", nil), 200, "").obj("selfSigned")
	first, _ := ss["fingerprint"].(string)
	if ss["legacy"] != true || ss["inUse"] != true {
		t.Fatalf("a certificate of an earlier version: %v", ss)
	}
	if _, fp := e.servedCert(); fp != first {
		t.Fatal("the certificate listed is not the one served")
	}

	// A step-up first; nothing changes without it.
	admin.expect(admin.do("POST", path, map[string]any{"name": "panel.example.com"}), 403, "auth.step_up_required")
	admin.elevate("")
	for _, tc := range []struct{ name, rule string }{
		{strings.Repeat("a", tlsutil.MaxNameLength+1), "max_length"},
		{"two\nlines", "printable"},
		{"evil\u202etxt", "printable"},
		{"esc\x1b[31m", "printable"},
		// No client could match a certificate with such a name.
		{"My server", "cert_name"},
		{"my_host", "cert_name"},
	} {
		r := admin.expect(admin.do("POST", path, map[string]any{"name": tc.name}), 400, "validation.invalid")
		if p := r.params(); p["field"] != "name" || p["rule"] != tc.rule || (tc.rule == "max_length" && p["max"] != float64(tlsutil.MaxNameLength)) {
			t.Fatalf("%q: %v", tc.name, p)
		}
	}
	if _, fp := e.servedCert(); fp != first || len(e.selfSignedAudit()) != 0 {
		t.Fatal("a refused request changed the certificate or was audited as done")
	}

	// A name of one's own, which is a host name: in the common name and
	// the alternative names, served at once, audited, kept.
	r := admin.expect(admin.do("POST", path, map[string]any{"name": " panel.example.com "}), 200, "")
	second, _ := r.body["fingerprint"].(string)
	if r.body["name"] != "panel.example.com" || r.body["customName"] != "panel.example.com" || r.body["inUse"] != true || r.body["legacy"] != false ||
		second == first || len(second) != 64 {
		t.Fatalf("new certificate: %v", r.body)
	}
	if cn, fp := e.servedCert(); cn != "panel.example.com" || fp != second {
		t.Fatalf("served %s %s, want the new certificate %s", cn, fp, second)
	}
	leaf, err := e.tls.SelfSigned()
	if err != nil || !strings.Contains(strings.Join(leaf.DNSNames, " "), "panel.example.com") || len(leaf.Subject.Organization) != 0 {
		t.Fatalf("on disk: %v %v %v", err, leaf.DNSNames, leaf.Subject)
	}
	if got := tlsutil.StoredName(tlsutil.Dir(e.dataDir)); got != "panel.example.com" {
		t.Fatalf("stored name %q", got)
	}
	if ss := admin.expect(admin.do("GET", "/api/v1/certs", nil), 200, "").obj("selfSigned"); ss["fingerprint"] != second || ss["customName"] != "panel.example.com" {
		t.Fatalf("listed after: %v", ss)
	}
	audited := e.selfSignedAudit()
	if len(audited) != 1 {
		t.Fatalf("audit: %v", audited)
	}
	if a := audited[0]; a["name"] != "panel.example.com" || a["custom"] != true || a["fingerprint"] != second ||
		a["_user"] != "admin" || a["_source"] != "web" || a["_result"] != "ok" {
		t.Fatalf("audit entry: %v", a)
	}

	// Empty: back to the host name, and nothing stored any more.
	r = admin.expect(admin.do("POST", path, map[string]any{"name": ""}), 200, "")
	if r.body["name"] != host || r.body["customName"] != "" || r.body["fingerprint"] == second {
		t.Fatalf("back to the host name: %v", r.body)
	}
	if _, err := os.Stat(filepath.Join(tlsutil.Dir(e.dataDir), tlsutil.NameFile)); !os.IsNotExist(err) {
		t.Fatalf("the stored name is left: %v", err)
	}
	if a := e.selfSignedAudit(); len(a) != 2 || a[1]["custom"] != false || a[1]["name"] != host {
		t.Fatalf("audit: %v", a)
	}

	// A certificate set on the certificates page is in place: refused,
	// and the card says so.
	other := t.TempDir()
	if _, err := tlsutil.RegenerateSelfSigned(other, "deployed.example.com", "", nil); err != nil {
		t.Fatal(err)
	}
	pair := append(readTestFile(t, filepath.Join(other, tlsutil.SelfKeyFile)), readTestFile(t, filepath.Join(other, tlsutil.SelfCertFile))...)
	if err := os.WriteFile(filepath.Join(tlsutil.Dir(e.dataDir), tlsutil.DeployedFile), pair, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := e.tls.SelfSigned()
	admin.expect(admin.do("POST", path, map[string]any{"name": "x.example.com"}), 409, "cert.panel_not_self_signed")
	if now, _ := e.tls.SelfSigned(); !now.Equal(before) || len(e.selfSignedAudit()) != 2 {
		t.Fatal("refused, yet the self-signed certificate changed or the request was audited")
	}
	if ss := admin.expect(admin.do("GET", "/api/v1/certs", nil), 200, "").obj("selfSigned"); ss["inUse"] != false {
		t.Fatalf("listed with a deployed certificate: %v", ss)
	}

	// Auditors see it and change nothing.
	admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": "aud", "password": pw, "role": "auditor"}), 201, "")
	aud := e.client()
	aud.expect(aud.login("aud", pw), 200, "")
	if ss := aud.expect(aud.do("GET", "/api/v1/certs", nil), 200, "").obj("selfSigned"); ss["fingerprint"] == nil {
		t.Fatalf("auditor's list: %v", ss)
	}
	aud.expect(aud.do("POST", path, map[string]any{"name": ""}), 403, "auth.forbidden")
}

func readTestFile(t *testing.T, p string) []byte {
	t.Helper()
	data, err := os.ReadFile(p) //nolint:gosec // G304: inside the test's directory.
	if err != nil {
		t.Fatal(err)
	}
	return data
}
