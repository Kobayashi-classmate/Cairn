// SPDX-License-Identifier: AGPL-3.0-only

package tlsutil

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	data, err := os.ReadFile(p) //nolint:gosec // G304: inside the test's directory.
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// served is the leaf certificate h hands out.
func served(t *testing.T, h *Holder) *x509.Certificate {
	t.Helper()
	c, err := h.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || c == nil {
		t.Fatalf("no certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func leafOf(t *testing.T, certPEM []byte) *x509.Certificate {
	t.Helper()
	c, err := tls.X509KeyPair(certPEM, certPEM)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

// otherPair is a key and certificate of another self-signed pair, as one
// PEM file (key first, as the helper deploys them).
func otherPair(t *testing.T) (pair, cert, key []byte) {
	t.Helper()
	dir := t.TempDir()
	c, k, err := EnsureSelfSigned(dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	cert, key = readFile(t, c), readFile(t, k)
	return append(append([]byte{}, key...), cert...), cert, key
}

// A deployed certificate is served, from the single file the helper
// writes, and from the two files of earlier versions.
func TestHolderServesDeployedCertificate(t *testing.T) {
	pair, cert, key := otherPair(t)
	want := leafOf(t, pair)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DeployedFile), pair, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := NewHolder(dir, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	if got := served(t, h); !got.Equal(want) {
		t.Fatal("the deployed certificate is not served")
	}

	legacy := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacy, "panel.crt"), cert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "panel.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err = NewHolder(legacy, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	if got := served(t, h); !got.Equal(want) {
		t.Fatal("the deployed certificate of an earlier version is not served")
	}
}

// A deployed pair that does not load (the key of another certificate, a
// file cut short) does not keep the panel from starting: it serves its
// self-signed certificate, says so in its log, and takes a certificate
// deployed later.
func TestHolderFallsBackToSelfSigned(t *testing.T) {
	pair, cert, _ := otherPair(t)
	_, _, strayKey := otherPair(t)
	for name, files := range map[string]map[string][]byte{
		// The key of the next certificate in place before the certificate,
		// the way earlier versions deployed them.
		"mismatched pair": {"panel.crt": cert, "panel.key": strayKey},
		"cut short":       {DeployedFile: pair[:len(pair)/2]},
		"empty":           {DeployedFile: nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			self := selfSigned(t, dir)
			for n, data := range files {
				if err := os.WriteFile(filepath.Join(dir, n), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var log bytes.Buffer
			h, err := NewHolder(dir, "", slog.New(slog.NewTextHandler(&log, nil)))
			if err != nil {
				t.Fatalf("the panel does not start: %v", err)
			}
			if got := served(t, h); !got.Equal(self) {
				t.Fatal("not the self-signed certificate")
			}
			if !strings.Contains(log.String(), "self-signed") {
				t.Fatalf("log:\n%s", log.String())
			}
			// A certificate deployed afterwards is taken up.
			_ = os.Remove(filepath.Join(dir, "panel.crt"))
			_ = os.Remove(filepath.Join(dir, "panel.key"))
			if err := os.WriteFile(filepath.Join(dir, DeployedFile), pair, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := h.Reload(); err != nil {
				t.Fatal(err)
			}
			if got := served(t, h); !got.Equal(leafOf(t, pair)) {
				t.Fatal("the certificate deployed later is not served")
			}
		})
	}
}

// A self-signed pair that does not load is made anew.
func TestHolderRenewsBrokenSelfSigned(t *testing.T) {
	for name, damage := range map[string]func(cert, key string){
		"mismatched": func(_, key string) {
			_, _, k := otherPair(t)
			_ = os.WriteFile(key, k, 0o600)
		},
		"empty certificate": func(cert, _ string) { _ = os.WriteFile(cert, nil, 0o600) },
		"garbage key":       func(_, key string) { _ = os.WriteFile(key, []byte("not a key"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			old := selfSigned(t, dir)
			damage(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
			h, err := NewHolder(dir, "", quiet())
			if err != nil {
				t.Fatalf("the panel does not start: %v", err)
			}
			got := served(t, h)
			if got.Equal(old) {
				t.Fatal("the broken pair is still served")
			}
			if fresh := leafOf(t, append(readFile(t, filepath.Join(dir, "key.pem")), readFile(t, filepath.Join(dir, "cert.pem"))...)); !got.Equal(fresh) {
				t.Fatal("the new pair on disk is not the one served")
			}
		})
	}
}

// selfSigned makes dir's self-signed pair and returns its certificate.
func selfSigned(t *testing.T, dir string) *x509.Certificate {
	t.Helper()
	c, k, err := EnsureSelfSigned(dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return leafOf(t, append(readFile(t, k), readFile(t, c)...))
}

// certOn reads the self-signed certificate in dir.
func certOn(t *testing.T, dir string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(readFile(t, filepath.Join(dir, SelfCertFile)))
	if block == nil {
		t.Fatal("no certificate in cert.pem")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// namesCairn reports whether "cairn" appears anywhere in the certificate,
// in any case, apart from the host name (a test machine may be called so).
func namesCairn(c *x509.Certificate) bool {
	raw := bytes.ToLower(c.Raw)
	if host := strings.ToLower(HostName()); strings.Contains(host, "cairn") {
		raw = bytes.ReplaceAll(raw, []byte(host), nil)
	}
	return bytes.Contains(raw, []byte("cairn"))
}

// The self-signed certificate names its host and nothing else: nothing in
// it (subject, issuer, extensions) says which software made it. It is
// self-signed (subject and issuer are the same name) and covers the host
// name alone: no localhost, no loopback address, none of the machine's
// other addresses.
func TestSelfSignedIsNeutral(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := EnsureSelfSigned(dir, "", nil); err != nil {
		t.Fatal(err)
	}
	c := certOn(t, dir)
	if c.Subject.CommonName != HostName() || c.Subject.String() != "CN="+HostName() {
		t.Fatalf("subject %q, want only CN=%s", c.Subject, HostName())
	}
	if !bytes.Equal(c.RawSubject, c.RawIssuer) {
		t.Fatalf("issuer %q differs from the subject", c.Issuer)
	}
	if namesCairn(c) {
		t.Fatal("the certificate names Cairn")
	}
	if want := hostSANs(); !slices.Equal(c.DNSNames, want) {
		t.Fatalf("names: %v, want %v", c.DNSNames, want)
	}
	if len(c.IPAddresses) != 0 || len(c.EmailAddresses) != 0 || len(c.URIs) != 0 {
		t.Fatalf("addresses: %v %v %v", c.IPAddresses, c.EmailAddresses, c.URIs)
	}
	if exists(filepath.Join(dir, NameFile)) {
		t.Fatal("a name was stored without being asked for")
	}
}

// A pair already there is kept as it is, whatever it says: an upgrade
// from a version that named Cairn in the subject does not make browsers
// warn again.
func TestExistingSelfSignedIsKept(t *testing.T) {
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		Subject:     pkix.Name{CommonName: "old-host", Organization: []string{"Cairn self-signed"}},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, DNSNames: []string{"old-host"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(filepath.Join(dir, SelfCertFile), certPEM, 0o644); err != nil { //nolint:gosec // G306: a certificate, as the panel writes it.
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SelfKeyFile), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := NewHolder(dir, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	if got := served(t, h); !bytes.Equal(got.Raw, der) {
		t.Fatal("the existing self-signed certificate is not served")
	}
	if !bytes.Equal(readFile(t, filepath.Join(dir, SelfCertFile)), certPEM) || !bytes.Equal(readFile(t, filepath.Join(dir, SelfKeyFile)), keyPEM) {
		t.Fatal("the existing pair was replaced")
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "",
		"   ":                        "",
		"  panel.example.com \n":     "panel.example.com",
		"My server":                  "My server",
		strings.Repeat("a", 64):      strings.Repeat("a", 64),
		strings.Repeat("\u9762", 64): strings.Repeat("\u9762", 64),
		"ACME, Inc. = +#":            "ACME, Inc. = +#",
	} {
		if got, err := CleanName(in); err != nil || got != want {
			t.Errorf("CleanName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, rule := range map[string]string{
		strings.Repeat("a", 65):      "max_length",
		strings.Repeat("\u9762", 65): "max_length",
		"two\nlines":                 "printable",
		"tab\there":                  "printable",
		"nul\x00":                    "printable",
		"esc\x1b[31m":                "printable",
		"evil\u202etxt":              "printable",
		"zero\u200bwidth":            "printable",
		"wide\u3000space":            "printable",
		"bad\xffutf8":                "printable",
	} {
		_, err := CleanName(in)
		var ne *NameError
		if !errors.As(err, &ne) || ne.Rule != rule {
			t.Errorf("CleanName(%q): %v, want rule %s", in, err, rule)
		}
	}
}

// hostSANs is what a certificate named after the host covers: the host
// name in lower case when it is one, else nothing.
func hostSANs() []string {
	if h := strings.ToLower(HostName()); isHostName(h) {
		return []string{h}
	}
	return nil
}

// A name that is a host name or an IP address is the certificate's only
// subject alternative name, so that a browser that trusts it accepts it at
// that address. Neither localhost nor the loopback addresses nor the host
// name come along. Any other name is refused: the certificate would cover
// no name at all.
func TestRegenerateSelfSignedNames(t *testing.T) {
	for _, tc := range []struct {
		name, cn string
		dns      string // the one DNS name, "" for none
		ip       string // the one IP address, "" for none
	}{
		{name: "panel.example.com", cn: "panel.example.com", dns: "panel.example.com"},
		{name: " Panel.Example.COM ", cn: "Panel.Example.COM", dns: "panel.example.com"},
		{name: "intranet", cn: "intranet", dns: "intranet"},
		{name: "203.0.113.7", cn: "203.0.113.7", ip: "203.0.113.7"},
		{name: "2001:db8::7", cn: "2001:db8::7", ip: "2001:db8::7"},
	} {
		dir := t.TempDir()
		c, err := RegenerateSelfSigned(dir, tc.name, "", nil)
		if err != nil {
			t.Fatalf("%q: %v", tc.name, err)
		}
		if !c.Equal(certOn(t, dir)) {
			t.Fatalf("%q: the certificate returned is not the one on disk", tc.name)
		}
		if c.Subject.String() != (pkix.Name{CommonName: tc.cn}).String() || c.Subject.CommonName != tc.cn {
			t.Errorf("%q: subject %q", tc.name, c.Subject)
		}
		if (tc.dns == "" && len(c.DNSNames) != 0) || (tc.dns != "" && !slices.Equal(c.DNSNames, []string{tc.dns})) {
			t.Errorf("%q: DNS names %v", tc.name, c.DNSNames)
		}
		if (tc.ip == "" && len(c.IPAddresses) != 0) || (tc.ip != "" && (len(c.IPAddresses) != 1 || !c.IPAddresses[0].Equal(net.ParseIP(tc.ip)))) {
			t.Errorf("%q: IP addresses %v", tc.name, c.IPAddresses)
		}
		if namesCairn(c) {
			t.Errorf("%q: the certificate names Cairn", tc.name)
		}
		if _, err := tls.LoadX509KeyPair(filepath.Join(dir, SelfCertFile), filepath.Join(dir, SelfKeyFile)); err != nil {
			t.Errorf("%q: the new pair does not load: %v", tc.name, err)
		}
	}
	// No name: the host name, as a pair made on its own has it.
	c, err := RegenerateSelfSigned(t.TempDir(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject.CommonName != HostName() || !slices.Equal(c.DNSNames, hostSANs()) || len(c.IPAddresses) != 0 {
		t.Fatalf("no name: %q %v %v", c.Subject, c.DNSNames, c.IPAddresses)
	}
	if _, err := RegenerateSelfSigned(t.TempDir(), "two\nlines", "", nil); err == nil {
		t.Fatal("a name with a line break was taken")
	}
	for _, bad := range []string{"My server", "1.2.3", "under_score.example", "my_host", "\u9762\u677f", "-x.example", "a..b"} {
		dir := t.TempDir()
		var ne *NameError
		if _, err := RegenerateSelfSigned(dir, bad, "", nil); !errors.As(err, &ne) || ne.Rule != "cert_name" {
			t.Errorf("%q: %v", bad, err)
		}
		if exists(filepath.Join(dir, SelfCertFile)) || exists(filepath.Join(dir, NameFile)) {
			t.Errorf("%q: something was written", bad)
		}
	}
}

// A host name that cannot be a certificate's name ("my_host", a common
// default of virtual machines): the certificate made without a name is
// named after the access address when it is known, else after the host
// name as before, which covers nothing, with a warning.
func TestHostNameThatIsNoDNSName(t *testing.T) {
	saved := osHostname
	t.Cleanup(func() { osHostname = saved })
	osHostname = func() (string, error) { return "my_host", nil }

	c, err := RegenerateSelfSigned(t.TempDir(), "", "203.0.113.9", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject.CommonName != "203.0.113.9" || len(c.IPAddresses) != 1 || !c.IPAddresses[0].Equal(net.ParseIP("203.0.113.9")) || len(c.DNSNames) != 0 {
		t.Fatalf("with the access address: %q %v %v", c.Subject, c.DNSNames, c.IPAddresses)
	}

	var log bytes.Buffer
	dir := t.TempDir()
	if _, err := NewHolder(dir, "", slog.New(slog.NewTextHandler(&log, nil))); err != nil {
		t.Fatal(err)
	}
	c = certOn(t, dir)
	if c.Subject.CommonName != "my_host" || len(c.DNSNames) != 0 || len(c.IPAddresses) != 0 {
		t.Fatalf("without it: %q %v %v", c.Subject, c.DNSNames, c.IPAddresses)
	}
	if !strings.Contains(log.String(), "level=WARN") || !strings.Contains(log.String(), "my_host") {
		t.Fatalf("no warning: %s", log.String())
	}

	// A valid host name is used as ever, whatever the access address.
	osHostname = func() (string, error) { return "Web-01", nil }
	if c, err := RegenerateSelfSigned(t.TempDir(), "", "203.0.113.9", nil); err != nil || !slices.Equal(c.DNSNames, []string{"web-01"}) {
		t.Fatalf("a valid host name: %v %v", err, c)
	}
}

func TestAccessAddress(t *testing.T) {
	for listen, want := range map[string]string{
		"0.0.0.0:28443": "", ":28443": "", "[::]:28443": "", "127.0.0.1:28443": "", "[::1]:443": "",
		"192.0.2.10:28443": "192.0.2.10", "[2001:db8::1]:443": "2001:db8::1", "bogus": "", "panel.example:443": "",
	} {
		if got := AccessAddress(listen); got != want {
			t.Errorf("%s: %q, want %q", listen, got, want)
		}
	}
}

// A client that trusts the certificate accepts it at its name and nowhere
// else: not at localhost, not at a loopback address.
func TestSelfSignedVerifiesOnlyAtItsName(t *testing.T) {
	for name, good := range map[string]string{"panel.example.com": "panel.example.com", "203.0.113.7": "203.0.113.7"} {
		c, err := RegenerateSelfSigned(t.TempDir(), name, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(c)
		if _, err := c.Verify(x509.VerifyOptions{Roots: roots, DNSName: good}); err != nil {
			t.Errorf("%s: not accepted at its name: %v", name, err)
		}
		for _, bad := range []string{"localhost", "127.0.0.1", "::1"} {
			if _, err := c.Verify(x509.VerifyOptions{Roots: roots, DNSName: bad}); err == nil {
				t.Errorf("%s: accepted at %s", name, bad)
			}
		}
	}
}

// The name the administrator chose is kept for the pairs made later on
// their own: when the files are missing, and when they do not load. An
// empty name goes back to the host name.
func TestCustomNameSurvivesRegeneration(t *testing.T) {
	dir := t.TempDir()
	first, err := RegenerateSelfSigned(dir, "panel.example.com", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(readFile(t, filepath.Join(dir, NameFile))); got != "panel.example.com\n" {
		t.Fatalf("stored name %q", got)
	}
	if info, err := os.Stat(filepath.Join(dir, NameFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("name file: %v %v", info, err)
	}

	// The files are gone: the next start makes a pair with that name.
	_ = os.Remove(filepath.Join(dir, SelfCertFile))
	h, err := NewHolder(dir, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	second := served(t, h)
	if second.Equal(first) || second.Subject.CommonName != "panel.example.com" || !slices.Contains(second.DNSNames, "panel.example.com") {
		t.Fatalf("after the files went: %q %v", second.Subject, second.DNSNames)
	}

	// The pair does not load: the new one keeps the name too.
	if err := os.WriteFile(filepath.Join(dir, SelfKeyFile), []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err = NewHolder(dir, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	if third := served(t, h); third.Equal(second) || third.Subject.CommonName != "panel.example.com" {
		t.Fatalf("after a broken pair: %q", third.Subject)
	}

	// A name file changed by hand to something refused is ignored.
	if err := os.WriteFile(filepath.Join(dir, NameFile), []byte("esc\x1b[31m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if StoredName(dir) != "" {
		t.Fatal("a refused stored name is used")
	}

	// Back to the host name: the stored name goes.
	if err := os.WriteFile(filepath.Join(dir, NameFile), []byte("panel.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := RegenerateSelfSigned(dir, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject.CommonName != HostName() || exists(filepath.Join(dir, NameFile)) {
		t.Fatalf("back to the host name: %q, name file left: %v", c.Subject, exists(filepath.Join(dir, NameFile)))
	}
	_ = os.Remove(filepath.Join(dir, SelfCertFile))
	if _, _, err := EnsureSelfSigned(dir, "", nil); err != nil {
		t.Fatal(err)
	}
	if c := certOn(t, dir); c.Subject.CommonName != HostName() {
		t.Fatalf("made on its own after going back: %q", c.Subject)
	}
}

// The holder serves the new self-signed certificate at once, without
// waiting for its next look at the files; it refuses while a deployed
// certificate is in place, and changes nothing then or for a refused name.
func TestHolderRegeneratesSelfSigned(t *testing.T) {
	dir := t.TempDir()
	h, err := NewHolder(dir, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	h.CheckEvery = time.Hour
	old := served(t, h)
	if !h.ServesSelfSigned() || h.StoredName() != "" {
		t.Fatal("a new holder does not serve its self-signed certificate")
	}
	c, err := h.RegenerateSelfSigned("panel.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := served(t, h); !got.Equal(c) || got.Equal(old) || got.Subject.CommonName != "panel.example.com" {
		t.Fatalf("served %q after making a new one", got.Subject)
	}
	if mine, err := h.SelfSigned(); err != nil || !mine.Equal(c) || h.StoredName() != "panel.example.com" {
		t.Fatalf("SelfSigned: %v; stored name %q", err, h.StoredName())
	}

	before := readFile(t, filepath.Join(dir, SelfCertFile))
	if _, err := h.RegenerateSelfSigned("bad\nname"); err == nil {
		t.Fatal("a refused name was taken")
	} else if ne := (*NameError)(nil); !errors.As(err, &ne) {
		t.Fatalf("refused name: %v", err)
	}

	pair, _, _ := otherPair(t)
	if err := os.WriteFile(filepath.Join(dir, DeployedFile), pair, 0o600); err != nil {
		t.Fatal(err)
	}
	if h.ServesSelfSigned() {
		t.Fatal("ServesSelfSigned with a deployed certificate")
	}
	if _, err := h.RegenerateSelfSigned("other.example.com"); !errors.Is(err, ErrDeployed) {
		t.Fatalf("with a deployed certificate: %v", err)
	}
	if !bytes.Equal(readFile(t, filepath.Join(dir, SelfCertFile)), before) || h.StoredName() != "panel.example.com" {
		t.Fatal("a refused request changed the self-signed certificate or its name")
	}
}
