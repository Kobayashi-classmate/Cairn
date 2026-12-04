// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// freePort is a port nothing listens on, on either loopback address.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()
	return port
}

// ipv6Loopback reports whether ::1 can be listened on here.
func ipv6Loopback() bool {
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// panelServer serves "ok" as cairn-web does, on the listeners the
// configuration's scope gives, until the test ends.
func panelServer(t *testing.T, s config.Server, min *atomic.Value) {
	t.Helper()
	h, err := tlsutil.NewHolder(t.TempDir(), "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	listeners, err := listenPanel(s, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if min == nil {
		min = &atomic.Value{}
		min.Store("1.2")
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig:         panelTLS(h.GetCertificate, func() string { return min.Load().(string) }),
	}
	done := make(chan error, 1)
	go func() { done <- serveTLS(srv, listeners) }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("served: %v", err)
		}
	})
}

// answers reports whether the panel answers over TLS at addr.
func answers(addr string, maxVersion uint16) bool {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MaxVersion: maxVersion}, //nolint:gosec // G402: a test of reachability.
		DisableKeepAlives: true,
	}}
	res, err := c.Get("https://" + addr + "/")
	if err != nil {
		return false
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return string(body) == "ok"
}

// The listeners of each scope: 127.0.0.2 stands for an outside address
// (the whole of 127.0.0.0/8 is this machine's). Scope all serves the
// listen address alone; while a switch to local waits, loopback too;
// local serves both loopback families and refuses the outside address.
func TestListenScopes(t *testing.T) {
	v6 := ipv6Loopback()
	for _, tc := range []struct {
		name           string
		scope, pending string
		outside, local bool
	}{
		{"all", "", "", true, false},
		{"switch to local waits", "", "local", true, true},
		{"local", "local", "", false, true},
		{"switch back to all waits", "local", "all", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := freePort(t)
			s := config.Server{Listen: "127.0.0.2:" + port, ListenScope: tc.scope, ListenPending: tc.pending}
			panelServer(t, s, nil)
			if got := answers("127.0.0.2:"+port, 0); got != tc.outside {
				t.Errorf("outside address answers: %v", got)
			}
			if got := answers("127.0.0.1:"+port, 0); got != tc.local {
				t.Errorf("127.0.0.1 answers: %v", got)
			}
			if v6 {
				if got := answers("[::1]:"+port, 0); got != tc.local {
					t.Errorf("::1 answers: %v", got)
				}
			}
		})
	}
}

// A wildcard listen address serves loopback itself: a waiting switch
// adds no listener beside it, and both families answer.
func TestListenWildcardWhileSwitching(t *testing.T) {
	port := freePort(t)
	s := config.Server{Listen: "0.0.0.0:" + port, ListenPending: "local"}
	if n := len(s.ListenAddresses()); n != 1 {
		t.Fatalf("%d addresses", n)
	}
	panelServer(t, s, nil)
	if !answers("127.0.0.1:"+port, 0) {
		t.Fatal("127.0.0.1 does not answer")
	}
	if ipv6Loopback() && !answers("[::1]:"+port, 0) {
		t.Fatal("::1 does not answer")
	}
}

// ::1 is not required: without it (here, taken by something else; on a
// host without IPv6, missing) the panel listens on 127.0.0.1 alone.
// 127.0.0.1 is: without it the panel does not start, and leaves nothing
// open.
func TestListenLocalWithoutOneFamily(t *testing.T) {
	if ipv6Loopback() {
		port := freePort(t)
		taken, err := net.Listen("tcp", "[::1]:"+port)
		if err != nil {
			t.Fatal(err)
		}
		defer taken.Close()
		panelServer(t, config.Server{Listen: "0.0.0.0:" + port, ListenScope: "local"}, nil)
		if !answers("127.0.0.1:"+port, 0) {
			t.Fatal("127.0.0.1 does not answer")
		}
	}
	port := freePort(t)
	taken, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	if _, err := listenPanel(config.Server{Listen: "0.0.0.0:" + port, ListenScope: "local"}, quiet()); err == nil {
		t.Fatal("started without 127.0.0.1")
	}
	if ipv6Loopback() {
		// ::1 was let go again.
		ln, err := net.Listen("tcp", "[::1]:"+port)
		if err != nil {
			t.Fatalf("::1 left open: %v", err)
		}
		_ = ln.Close()
	}
}

// The minimum TLS version applies on every listener, and changes for the
// next connection without a restart.
func TestListenersFollowTheMinimumVersion(t *testing.T) {
	port := freePort(t)
	min := &atomic.Value{}
	min.Store("1.3")
	panelServer(t, config.Server{Listen: "127.0.0.2:" + port, ListenScope: "local", ListenPending: "all"}, min)
	for _, addr := range []string{"127.0.0.2:" + port, "127.0.0.1:" + port} {
		if answers(addr, tls.VersionTLS12) || !answers(addr, 0) {
			t.Fatalf("%s under 1.3", addr)
		}
	}
	min.Store("1.2")
	if !answers("127.0.0.1:"+port, tls.VersionTLS12) {
		t.Fatal("1.2 refused under 1.2")
	}
}

// A confirmed switch to local, as cairn-web lives it: the process that
// served the pending switch (outside address and loopback) stops, the next
// one listens per local alone; the outside address no longer answers,
// loopback does, on the same port.
func TestOutsideListenerClosesAfterConfirmation(t *testing.T) {
	port := freePort(t)
	pending := config.Server{Listen: "127.0.0.2:" + port, ListenPending: "local"}
	h, err := tlsutil.NewHolder(t.TempDir(), "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(s config.Server) (*http.Server, chan error) {
		listeners, err := listenPanel(s, quiet())
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{ReadHeaderTimeout: 5 * time.Second,
			Handler:   http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
			TLSConfig: panelTLS(h.GetCertificate, func() string { return "1.2" })}
		done := make(chan error, 1)
		go func() { done <- serveTLS(srv, listeners) }()
		return srv, done
	}
	srv, done := serve(pending)
	if !answers("127.0.0.2:"+port, 0) || !answers("127.0.0.1:"+port, 0) {
		t.Fatal("not served both ways while the switch waits")
	}
	// The restart: Shutdown, as on SIGTERM, then the new configuration.
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("served: %v", err)
	}
	confirmed := pending
	confirmed.ListenScope, confirmed.ListenPending = "local", ""
	srv, done = serve(confirmed)
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("served: %v", err)
		}
	})
	if answers("127.0.0.2:"+port, 0) {
		t.Fatal("the outside address still answers after the confirmation")
	}
	if !answers("127.0.0.1:"+port, 0) {
		t.Fatal("loopback does not answer after the confirmation")
	}
}

func TestPanelPort(t *testing.T) {
	if got := panelPort("0.0.0.0:28443"); got != 28443 {
		t.Fatal(got)
	}
	if got := panelPort("nonsense"); got != 0 {
		t.Fatal(strconv.Itoa(got))
	}
}
