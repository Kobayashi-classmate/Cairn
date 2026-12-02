// SPDX-License-Identifier: AGPL-3.0-only

// Package tlsutil provides the panel's first certificate: a self-signed
// ECDSA P-256 certificate covering the host name and local addresses. It is
// replaced once the administrator configures an ACME certificate.
//
// The self-signed certificate names nothing but its host (or the name the
// administrator gave it), like a distribution's default "snakeoil"
// certificate: whoever connects without the panel's secret entry path
// should not learn from the TLS handshake which software answers.
package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// The certificate the root helper deploys for the panel, in the TLS
// directory: the key and the chain in one file, so that both are replaced
// by a single rename and the panel never finds the key of one certificate
// with another. Earlier versions wrote two files, LegacyCertFile and
// LegacyKeyFile, which are still served until a certificate is deployed
// again.
const (
	DeployedFile   = "panel.pem"
	LegacyCertFile = "panel.crt"
	LegacyKeyFile  = "panel.key"
)

// The self-signed pair in the TLS directory, and NameFile: the name the
// administrator gave it, kept for the pairs made later on their own (when
// the files are missing or do not load). Without NameFile the certificate
// is named after the host.
const (
	SelfCertFile = "cert.pem"
	SelfKeyFile  = "key.pem"
	NameFile     = "self-signed-name"
)

// MaxNameLength is the longest name the self-signed certificate takes, in
// characters: the upper bound X.509 sets for a common name (RFC 5280,
// ub-common-name).
const MaxNameLength = 64

// Dir is the TLS directory inside the panel's data directory.
func Dir(dataDir string) string { return filepath.Join(dataDir, "tls") }

// NameError says why a name for the self-signed certificate is refused.
// Rule is "max_length" (longer than MaxNameLength) or "printable" (a
// control or format character, or not UTF-8).
type NameError struct{ Rule string }

func (e *NameError) Error() string {
	if e.Rule == "max_length" {
		return fmt.Sprintf("the certificate name is longer than %d characters", MaxNameLength)
	}
	return "the certificate name may contain only printable characters"
}

// CleanName trims a name for the self-signed certificate and checks it:
// at most MaxNameLength characters, all of them printable (no control or
// format characters, so no line breaks and no bidirectional overrides that
// would make the name read differently in a certificate viewer). An empty
// name stands for the host name.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) {
		return "", &NameError{Rule: "printable"}
	}
	if utf8.RuneCountInString(name) > MaxNameLength {
		return "", &NameError{Rule: "max_length"}
	}
	if strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", &NameError{Rule: "printable"}
	}
	return name, nil
}

// StoredName returns the name the administrator gave the self-signed
// certificate in dir, "" when there is none or the file does not hold a
// valid one (the host name is used then).
func StoredName(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, NameFile)) //nolint:gosec // G304: inside the configured data directory.
	if err != nil {
		return ""
	}
	name, err := CleanName(string(data))
	if err != nil {
		return ""
	}
	return name
}

// HostName is what the self-signed certificate is named after when the
// administrator chose no name: the system's host name, or "localhost".
func HostName() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "localhost"
}

// EnsureSelfSigned returns cert and key paths inside dir, generating a new
// self-signed pair when either file is missing. A pair already there is
// kept whatever it says: an upgrade never makes browsers warn again.
func EnsureSelfSigned(dir string) (certFile, keyFile string, err error) {
	certFile, keyFile = selfSignedFiles(dir)
	if exists(certFile) && exists(keyFile) {
		return certFile, keyFile, nil
	}
	if _, err := newSelfSigned(dir, StoredName(dir)); err != nil {
		return "", "", err
	}
	return certFile, keyFile, nil
}

// RegenerateSelfSigned makes a new self-signed pair in dir named name (""
// for the host name) and keeps the name for the pairs made later on their
// own. The name is checked as CleanName does.
func RegenerateSelfSigned(dir, name string) (*x509.Certificate, error) {
	name, err := CleanName(name)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// The name first: should making the pair fail, the next pair made on
	// its own still takes the name asked for last.
	if name == "" {
		if err := os.Remove(filepath.Join(dir, NameFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	} else if err := writeAtomic(filepath.Join(dir, NameFile), []byte(name+"\n"), 0o600); err != nil {
		return nil, err
	}
	return newSelfSigned(dir, name)
}

func selfSignedFiles(dir string) (certFile, keyFile string) {
	return filepath.Join(dir, SelfCertFile), filepath.Join(dir, SelfKeyFile)
}

// newSelfSigned makes a new self-signed pair in dir, over the old one: its
// subject is the common name alone, name or the host name. The names it
// covers are localhost, the host name and the loopback addresses, and name
// itself when it is a host name or an IP address: a browser matches the
// address it opened against those alone, never against the common name,
// so an administrator who trusts the certificate can open the panel by
// that name without a warning. The machine's other addresses stay out:
// anyone who connects reads the certificate, and the internal addresses
// of the server are none of their business.
func newSelfSigned(dir, name string) (*x509.Certificate, error) {
	certFile, keyFile := selfSignedFiles(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	host := HostName()
	cn := name
	if cn == "" {
		cn = host
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	if host != "localhost" {
		tmpl.DNSNames = append(tmpl.DNSNames, host)
	}
	addSAN(tmpl, name)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	// Each file is replaced whole by a rename: the panel, which reads them
	// every few seconds, never finds one cut short. Between the two renames
	// it finds a key that does not match and keeps what it serves.
	if err := writeAtomic(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return nil, err
	}
	if err := writeAtomic(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

var hostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// addSAN adds the name the administrator chose to the certificate's
// subject alternative names when it is an IP address or a host name (RFC
// 1123 labels, put in lower case) that is not there yet. Anything else
// ("My server") stays in the common name alone.
func addSAN(tmpl *x509.Certificate, n string) {
	if ip := net.ParseIP(n); ip != nil {
		for _, have := range tmpl.IPAddresses {
			if have.Equal(ip) {
				return
			}
		}
		tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		return
	}
	n = strings.ToLower(n)
	if !isHostName(n) {
		return
	}
	for _, have := range tmpl.DNSNames {
		if strings.EqualFold(have, n) {
			return
		}
	}
	tmpl.DNSNames = append(tmpl.DNSNames, n)
}

// isHostName reports whether s is a host name: labels of letters, digits
// and inner hyphens, the last one not all digits (that would be a
// malformed address, not a name).
func isHostName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	for _, l := range labels {
		if !hostLabel.MatchString(l) {
			return false
		}
	}
	_, err := strconv.Atoi(labels[len(labels)-1])
	return err != nil
}

// LocalIPs lists the addresses of up interfaces, loopback included if asked.
func LocalIPs(withLoopback bool) []net.IP {
	var ips []net.IP
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ips
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLinkLocalUnicast() || (!withLoopback && ipn.IP.IsLoopback()) {
			continue
		}
		ips = append(ips, ipn.IP)
	}
	return ips
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// writeAtomic replaces path with data: a new file next to it, given its
// mode, written and synced, then renamed over path.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := writeAndClose(f, data, mode); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}

func writeAndClose(f *os.File, data []byte, mode os.FileMode) error {
	err := f.Chmod(mode)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Holder serves the panel's certificate: the one the root helper deployed
// for it (DeployedFile in the TLS directory, or the two files of earlier
// versions) when present, the self-signed one otherwise. It notices new
// files within a few seconds, so a new or renewed certificate needs no
// restart.
type Holder struct {
	dir               string
	selfCert, selfKey string
	mu                sync.Mutex
	cert              *tls.Certificate
	stamp             string
	checked           time.Time
	CheckEvery        time.Duration
	// regen makes one new self-signed pair at a time.
	regen sync.Mutex
}

// NewHolder prepares the self-signed certificate in dir and loads the
// current one. A deployed certificate that does not load (its key is
// another certificate's, a file was cut short or changed by hand) does not
// keep the panel from starting: the self-signed certificate is served
// instead, and the browser's warning leads to the panel, where another
// certificate can be set. A self-signed pair that does not load is made
// anew, with the name the administrator gave it.
func NewHolder(dir string, log *slog.Logger) (*Holder, error) {
	certFile, keyFile, err := EnsureSelfSigned(dir)
	if err != nil {
		return nil, err
	}
	h := &Holder{dir: dir, selfCert: certFile, selfKey: keyFile, CheckEvery: 5 * time.Second}
	err = h.Reload()
	if err == nil {
		return h, nil
	}
	if c, _ := h.Files(); c != h.selfCert {
		log.Error("the panel's certificate does not load; the panel serves its self-signed certificate until another one is set",
			"file", c, "err", err)
		if err = h.loadSelfSigned(); err == nil {
			return h, nil
		}
	}
	log.Warn("the panel's self-signed certificate does not load; a new one is made", "dir", dir, "err", err)
	if _, err := newSelfSigned(dir, StoredName(dir)); err != nil {
		return nil, err
	}
	if err := h.loadSelfSigned(); err != nil {
		return nil, err
	}
	return h, nil
}

// loadSelfSigned serves the self-signed pair. The files in use are taken
// as seen: Reload tries them again once they change.
func (h *Holder) loadSelfSigned() error {
	stamp := stampOf(h.Files())
	cert, err := tls.LoadX509KeyPair(h.selfCert, h.selfKey)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cert, h.stamp, h.checked = &cert, stamp, time.Now()
	return nil
}

// Files returns the certificate and key files in use.
func (h *Holder) Files() (string, string) {
	if p := filepath.Join(h.dir, DeployedFile); exists(p) {
		return p, p
	}
	c, k := filepath.Join(h.dir, LegacyCertFile), filepath.Join(h.dir, LegacyKeyFile)
	if exists(c) && exists(k) {
		return c, k
	}
	return h.selfCert, h.selfKey
}

// ServesSelfSigned reports whether no deployed certificate is in place:
// the panel serves its self-signed one.
func (h *Holder) ServesSelfSigned() bool {
	c, _ := h.Files()
	return c == h.selfCert
}

// SelfSigned returns the self-signed certificate on disk, in use or not.
func (h *Holder) SelfSigned() (*x509.Certificate, error) {
	data, err := os.ReadFile(h.selfCert)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%s holds no certificate", h.selfCert)
	}
	return x509.ParseCertificate(block.Bytes)
}

// StoredName returns the name the administrator gave the self-signed
// certificate ("" for the host name).
func (h *Holder) StoredName() string { return StoredName(h.dir) }

// ErrDeployed refuses a new self-signed certificate while the panel serves
// a deployed one: nobody would see it.
var ErrDeployed = errors.New("the panel serves a deployed certificate, not its self-signed one")

// RegenerateSelfSigned makes a new self-signed certificate named name (""
// for the host name), keeps the name for the ones made later on their own,
// and serves it at once. It refuses with ErrDeployed while a deployed
// certificate is in place, and with a *NameError for a name CleanName
// refuses.
func (h *Holder) RegenerateSelfSigned(name string) (*x509.Certificate, error) {
	h.regen.Lock()
	defer h.regen.Unlock()
	if _, err := CleanName(name); err != nil {
		return nil, err
	}
	if !h.ServesSelfSigned() {
		return nil, ErrDeployed
	}
	cert, err := RegenerateSelfSigned(h.dir, name)
	if err != nil {
		return nil, err
	}
	return cert, h.reload(true)
}

func stampOf(files ...string) string {
	var b strings.Builder
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d;", f, st.Size(), st.ModTime().UnixNano())
		}
	}
	return b.String()
}

// Reload loads the certificate in use now. A deployed certificate that
// does not load (a half-written file) keeps the previous one.
func (h *Holder) Reload() error { return h.reload(false) }

// reload loads the certificate in use when its files changed, or with
// force whatever they look like (a new pair may have the size and time of
// the old one). A forced load that fails is reported; the previous
// certificate is kept either way.
func (h *Holder) reload(force bool) error {
	certFile, keyFile := h.Files()
	stamp := stampOf(certFile, keyFile)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checked = time.Now()
	if !force && stamp == h.stamp && h.cert != nil {
		return nil
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		if h.cert != nil && !force {
			return nil
		}
		return err
	}
	h.cert, h.stamp = &cert, stamp
	return nil
}

// GetCertificate implements tls.Config.GetCertificate.
func (h *Holder) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	h.mu.Lock()
	due := time.Since(h.checked) > h.CheckEvery
	h.mu.Unlock()
	if due {
		_ = h.Reload()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cert, nil
}
