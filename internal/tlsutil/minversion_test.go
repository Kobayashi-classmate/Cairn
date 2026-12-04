// SPDX-License-Identifier: AGPL-3.0-only

package tlsutil

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// minServer serves "ok" over TLS the way cairn-web does (ServeTLS, HTTP/2
// on) with its lowest version taken from *min for every handshake.
func minServer(t *testing.T, min *atomic.Value) (string, *x509.CertPool) {
	t.Helper()
	dir := t.TempDir()
	c, err := RegenerateSelfSigned(dir, "panel.example.com", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, SelfCertFile), filepath.Join(dir, SelfKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(c)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, NextProtos: []string{"h2", "http/1.1"}}
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig:         WithMinVersion(base, func() string { return min.Load().(string) }),
		// Refused handshakes are what the tests make.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeTLS(HandshakeOnly(ln), "", "")
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return ln.Addr().String(), roots
}

// tlsConn is a client connection for HTTP/1.1 requests.
type tlsConn struct {
	*tls.Conn
	r *bufio.Reader
}

func dialTLS(addr string, roots *x509.CertPool, maxVersion uint16, cache tls.ClientSessionCache, protos ...string) (*tlsConn, error) {
	if len(protos) == 0 {
		protos = []string{"http/1.1"}
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	c, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: "panel.example.com", RootCAs: roots, MinVersion: tls.VersionTLS12,
		MaxVersion: maxVersion, ClientSessionCache: cache, NextProtos: protos})
	if err != nil {
		return nil, err
	}
	return &tlsConn{Conn: c, r: bufio.NewReader(c)}, nil
}

// get asks for / over the connection and reads the answer: it also takes
// in the session tickets a TLS 1.3 server sends after the handshake.
func (c *tlsConn) get(t *testing.T) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: panel.example.com\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(c.r, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(body) != "ok" {
		t.Fatalf("answer %q", body)
	}
}

// A minimum of 1.3 refuses clients that go no higher than 1.2 and lets
// 1.3 through; 1.2 takes both. A change applies to the next handshake
// without a restart; a connection made before it goes on. HTTP/2 is
// still offered.
func TestMinVersionFollowsTheSetting(t *testing.T) {
	var min atomic.Value
	min.Store(MinVersion12)
	addr, roots := minServer(t, &min)

	old, err := dialTLS(addr, roots, tls.VersionTLS12, nil)
	if err != nil {
		t.Fatalf("1.2 under 1.2: %v", err)
	}
	defer func() { _ = old.Close() }()
	old.get(t)
	if v := old.ConnectionState().Version; v != tls.VersionTLS12 {
		t.Fatalf("version %x", v)
	}
	h2, err := dialTLS(addr, roots, 0, nil, "h2", "http/1.1")
	if err != nil || h2.ConnectionState().NegotiatedProtocol != "h2" || h2.ConnectionState().Version != tls.VersionTLS13 {
		t.Fatalf("h2 under 1.2: %v", err)
	}
	_ = h2.Close()

	min.Store(MinVersion13)
	if c, err := dialTLS(addr, roots, tls.VersionTLS12, nil); err == nil {
		_ = c.Close()
		t.Fatal("1.2 accepted under 1.3")
	} else if !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("1.2 under 1.3: %v", err)
	}
	c, err := dialTLS(addr, roots, 0, nil, "h2", "http/1.1")
	if err != nil || c.ConnectionState().Version != tls.VersionTLS13 || c.ConnectionState().NegotiatedProtocol != "h2" {
		t.Fatalf("1.3 under 1.3: %v", err)
	}
	_ = c.Close()
	// The connection made under 1.2 is not cut.
	old.get(t)

	min.Store(MinVersion12)
	c, err = dialTLS(addr, roots, tls.VersionTLS12, nil)
	if err != nil {
		t.Fatalf("1.2 under 1.2 again: %v", err)
	}
	_ = c.Close()
}

// Sessions resume as before, across changes of the minimum (the ticket
// keys are the server's, not those of the configuration of the moment);
// a TLS 1.2 session never resumes under a minimum of 1.3: the version is
// refused before the ticket is looked at.
func TestMinVersionResumption(t *testing.T) {
	var min atomic.Value
	min.Store(MinVersion12)
	addr, roots := minServer(t, &min)
	connect := func(maxVersion uint16, cache tls.ClientSessionCache) (bool, error) {
		c, err := dialTLS(addr, roots, maxVersion, cache)
		if err != nil {
			return false, err
		}
		defer func() { _ = c.Close() }()
		c.get(t)
		return c.ConnectionState().DidResume, nil
	}
	// The client drops a session whose handshake failed: kept here, the
	// refused attempt below still offers its ticket.
	cache12 := stickyCache{tls.NewLRUClientSessionCache(4)}
	if resumed, err := connect(tls.VersionTLS12, cache12); err != nil || resumed {
		t.Fatalf("first 1.2: %v %v", resumed, err)
	}
	if resumed, err := connect(tls.VersionTLS12, cache12); err != nil || !resumed {
		t.Fatalf("1.2 again: resumed %v, %v", resumed, err)
	}
	cache13 := tls.NewLRUClientSessionCache(4)
	if _, err := connect(0, cache13); err != nil {
		t.Fatal(err)
	}

	min.Store(MinVersion13)
	if _, err := connect(tls.VersionTLS12, cache12); err == nil {
		t.Fatal("a TLS 1.2 session resumed under a minimum of 1.3")
	}
	if resumed, err := connect(0, cache13); err != nil || !resumed {
		t.Fatalf("1.3 under 1.3: resumed %v, %v", resumed, err)
	}

	min.Store(MinVersion12)
	if resumed, err := connect(tls.VersionTLS12, cache12); err != nil || !resumed {
		t.Fatalf("1.2 back under 1.2: resumed %v, %v", resumed, err)
	}
	if resumed, err := connect(0, cache13); err != nil || !resumed {
		t.Fatalf("1.3 under 1.2: resumed %v, %v", resumed, err)
	}
}

// stickyCache is a client's session cache that keeps a session when the
// client would drop it.
type stickyCache struct{ tls.ClientSessionCache }

func (c stickyCache) Put(key string, s *tls.ClientSessionState) {
	if s != nil {
		c.ClientSessionCache.Put(key, s)
	}
}

func TestVersionName(t *testing.T) {
	for v, want := range map[uint16]string{tls.VersionTLS12: "1.2", tls.VersionTLS13: "1.3", tls.VersionTLS11: "", 0: ""} {
		if got := VersionName(v); got != want {
			t.Errorf("%x: %q", v, got)
		}
	}
}
