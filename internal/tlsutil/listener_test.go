// SPDX-License-Identifier: AGPL-3.0-only

package tlsutil

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// tlsServer serves "ok" over TLS on a new loopback listener, wrapped with
// HandshakeOnly when wrap is set, as cairn-web serves (ServeTLS, HTTP/2
// on). It returns the address and a client that trusts the certificate,
// made out to panel.example.com.
func tlsServer(t *testing.T, wrap bool) (string, *x509.CertPool, *lockedBuffer) {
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
	logs := &lockedBuffer{}
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}},
		ErrorLog:          log.New(logs, "", 0),
	}
	l := ln
	if wrap {
		l = HandshakeOnly(ln)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeTLS(l, "", "")
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return ln.Addr().String(), roots, logs
}

// plainHTTP sends a plain HTTP request to addr and returns what comes back
// until the connection is closed.
func plainHTTP(t *testing.T, addr string) []byte {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(conn)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("the connection stayed open: %q", got)
	}
	return got
}

// Plain HTTP to the TLS port: net/http's own 400 without the wrapper,
// nothing at all with it, and the connection closed.
func TestHandshakeOnlyRefusesPlainHTTP(t *testing.T) {
	bare, _, _ := tlsServer(t, false)
	if got := plainHTTP(t, bare); !bytes.Contains(got, []byte("Client sent an HTTP request to an HTTPS server")) {
		t.Fatalf("net/http without the wrapper: %q", got)
	}
	addr, _, logs := tlsServer(t, true)
	for _, probe := range []string{"GET / HTTP/1.1\r\n\r\n", "\x00", "SSH-2.0-OpenSSH_9.6\r\n", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, probe)
		got, err := io.ReadAll(conn)
		_ = conn.Close()
		var ne net.Error
		if len(got) != 0 || (errors.As(err, &ne) && ne.Timeout()) {
			t.Errorf("%q: %q %v", probe, got, err)
		}
	}
	if got := plainHTTP(t, addr); len(got) != 0 {
		t.Fatalf("with the wrapper: %q", got)
	}
	if !strings.Contains(logs.String(), ErrNotTLS.Error()) {
		t.Fatalf("logs: %q", logs.String())
	}
}

// Real TLS clients are not affected, over HTTP/1.1 and HTTP/2, and a
// client that connects and sends nothing holds up nobody: the check is
// made in the connection's read, not in Accept.
func TestHandshakeOnlyPassesTLS(t *testing.T) {
	addr, roots, _ := tlsServer(t, true)
	// Connected, silent.
	for range 3 {
		idle, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer idle.Close()
	}
	for _, h2 := range []bool{false, true} {
		cfg := &tls.Config{RootCAs: roots, ServerName: "panel.example.com", MinVersion: tls.VersionTLS12}
		if !h2 {
			cfg.NextProtos = []string{"http/1.1"}
		}
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: h2}}
		res, err := c.Get("https://" + addr + "/")
		if err != nil {
			t.Fatalf("h2 %v: %v", h2, err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if string(body) != "ok" || (res.ProtoMajor == 2) != h2 {
			t.Fatalf("h2 %v: %s %q", h2, res.Proto, body)
		}
		c.CloseIdleConnections()
	}
}
