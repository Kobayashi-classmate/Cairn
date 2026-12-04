// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func proxies(t *testing.T, header string, nets ...string) *Proxies {
	t.Helper()
	p, err := NewProxies(nets, header)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// request is a request from peer with the header lines given as
// "Name: value".
func request(peer string, lines ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	r.RemoteAddr = peer
	for _, l := range lines {
		name, value, _ := strings.Cut(l, ":")
		r.Header.Add(name, strings.TrimPrefix(value, " "))
	}
	return r
}

func TestClientIP(t *testing.T) {
	const xff = HeaderXForwardedFor
	local := []string{"127.0.0.1", "::1"}
	chain := []string{"10.0.0.0/8", "192.0.2.10"}
	v6 := []string{"2001:db8:1::/48"}
	long := strings.Repeat("10.0.0.1, ", 40) + "10.0.0.2"
	longClient := "203.0.113.9, " + strings.Repeat("10.0.0.1, ", 31) + "10.0.0.2"
	for _, tc := range []struct {
		name    string
		header  string
		nets    []string
		peer    string
		lines   []string
		want    string
		via     bool
		forward bool
	}{
		// No proxy: the peer, whatever the headers say.
		{"none", xff, nil, "198.51.100.7:4000", nil, "198.51.100.7", false, false},
		{"none forged", xff, nil, "198.51.100.7:4000", []string{"X-Forwarded-For: 1.2.3.4"}, "198.51.100.7", false, true},
		{"none forged real ip", HeaderXRealIP, nil, "198.51.100.7:4000", []string{"X-Real-IP: 1.2.3.4"}, "198.51.100.7", false, true},
		{"none forwarded", xff, nil, "127.0.0.1:4000", []string{"Forwarded: for=1.2.3.4"}, "127.0.0.1", false, true},
		// A peer that is not a trusted proxy: the same.
		{"untrusted forged", xff, local, "198.51.100.7:4000", []string{"X-Forwarded-For: 127.0.0.1"}, "198.51.100.7", false, true},
		{"untrusted cf", HeaderCFConnectingIP, local, "198.51.100.7:4000", []string{"CF-Connecting-IP: 1.2.3.4"}, "198.51.100.7", false, true},
		// One proxy.
		{"one", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 203.0.113.9"}, "203.0.113.9", true, false},
		{"one no header", xff, local, "127.0.0.1:4000", nil, "127.0.0.1", false, false},
		{"one empty header", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: "}, "127.0.0.1", false, false},
		{"one other header only", xff, local, "127.0.0.1:4000", []string{"X-Real-IP: 203.0.113.9"}, "127.0.0.1", false, false},
		// The classic forgery: what the client sent stands left of what
		// the proxy appended.
		{"prepended", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 1.2.3.4, 203.0.113.9"}, "203.0.113.9", true, false},
		{"prepended trusted", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 127.0.0.1, 203.0.113.9"}, "203.0.113.9", true, false},
		{"prepended line", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 1.2.3.4", "X-Forwarded-For: 203.0.113.9"}, "203.0.113.9", true, false},
		{"prepended garbage", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: <script>, unknown, 203.0.113.9"}, "203.0.113.9", true, false},
		// A chain of two trusted proxies.
		{"chain", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: 1.2.3.4, 203.0.113.9, 10.1.2.3"}, "203.0.113.9", true, false},
		{"chain lines", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: 1.2.3.4, 203.0.113.9", "X-Forwarded-For: 10.1.2.3"}, "203.0.113.9", true, false},
		{"chain all trusted", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: 10.0.0.5, 10.1.2.3"}, "10.0.0.5", true, false},
		{"all trusted lines", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: 192.0.2.10", "X-Forwarded-For: 10.0.0.5"}, "192.0.2.10", true, false},
		// What cannot be read ends the walk: never anything left of it.
		{"garbage right", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 203.0.113.9, unknown"}, "127.0.0.1", false, false},
		{"garbage after trusted", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: 203.0.113.9, nope, 10.1.2.3"}, "10.1.2.3", true, false},
		{"empty item", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: 203.0.113.9,, 10.1.2.3"}, "10.1.2.3", true, false},
		{"empty last item", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 203.0.113.9,"}, "127.0.0.1", false, false},
		{"hostname", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: example.com"}, "127.0.0.1", false, false},
		{"quoted", xff, local, "127.0.0.1:4000", []string{`X-Forwarded-For: "203.0.113.9"`}, "127.0.0.1", false, false},
		// Ports, IPv6, mapped addresses, zones: canonical results.
		{"port", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 203.0.113.9:5678"}, "203.0.113.9", true, false},
		{"v6 port", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: [2001:db8::9]:5678"}, "2001:db8::9", true, false},
		{"v6", xff, local, "[::1]:4000", []string{"X-Forwarded-For: 2001:DB8::9"}, "2001:db8::9", true, false},
		{"v6 peer network", xff, v6, "[2001:db8:1::5]:443", []string{"X-Forwarded-For: 203.0.113.9, 2001:db8:1::7"}, "203.0.113.9", true, false},
		{"mapped", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: ::ffff:203.0.113.9"}, "203.0.113.9", true, false},
		{"mapped peer", xff, local, "[::ffff:127.0.0.1]:4000", []string{"X-Forwarded-For: 203.0.113.9"}, "203.0.113.9", true, false},
		{"mapped trusted entry", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: 203.0.113.9, ::ffff:10.1.2.3"}, "203.0.113.9", true, false},
		{"zone", xff, local, "127.0.0.1:4000", []string{"X-Forwarded-For: fe80::1%eth0"}, "fe80::1", true, false},
		{"zone peer", xff, nil, "[fe80::1%eth0]:4000", nil, "fe80::1", false, false},
		// A long header: at most 32 entries are looked at, from the right.
		{"long all trusted", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: " + long}, "10.0.0.1", true, false},
		{"long client beyond", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: " + longClient}, "10.0.0.1", true, false},
		{"long client within", xff, chain, "192.0.2.10:443", []string{"X-Forwarded-For: " + strings.Repeat("1.1.1.1, ", 10000) + "203.0.113.9, 10.0.0.2"}, "203.0.113.9", true, false},
		// The single-address headers: the last line, or the peer.
		{"real ip", HeaderXRealIP, local, "127.0.0.1:4000", []string{"X-Real-IP: 203.0.113.9"}, "203.0.113.9", true, false},
		{"real ip lines", HeaderXRealIP, local, "127.0.0.1:4000", []string{"X-Real-IP: 1.2.3.4", "X-Real-IP: 203.0.113.9"}, "203.0.113.9", true, false},
		{"real ip list", HeaderXRealIP, local, "127.0.0.1:4000", []string{"X-Real-IP: 1.2.3.4, 203.0.113.9"}, "127.0.0.1", false, false},
		{"real ip garbage", HeaderXRealIP, local, "127.0.0.1:4000", []string{"X-Real-IP: nope"}, "127.0.0.1", false, false},
		{"real ip missing", HeaderXRealIP, local, "127.0.0.1:4000", []string{"X-Forwarded-For: 203.0.113.9"}, "127.0.0.1", false, false},
		{"real ip spaces", HeaderXRealIP, local, "127.0.0.1:4000", []string{"X-Real-IP:   203.0.113.9  "}, "203.0.113.9", true, false},
		{"cf", HeaderCFConnectingIP, []string{"173.245.48.0/20"}, "173.245.48.9:443", []string{"CF-Connecting-IP: 2001:db8::9", "X-Forwarded-For: 1.2.3.4"}, "2001:db8::9", true, false},
		{"true client", HeaderTrueClientIP, local, "127.0.0.1:4000", []string{"True-Client-IP: 203.0.113.9"}, "203.0.113.9", true, false},
		// A peer that is no address (a test, a socket): as it is.
		{"odd peer", xff, local, "pipe", []string{"X-Forwarded-For: 203.0.113.9"}, "pipe", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c ClientResolver
			c.Set(proxies(t, tc.header, tc.nets...))
			got := c.Resolve(request(tc.peer, tc.lines...))
			if got.Address != tc.want || got.ViaProxy != tc.via || got.Forwarded != tc.forward {
				t.Fatalf("got %+v, want %s via=%v forwarded=%v", got, tc.want, tc.via, tc.forward)
			}
		})
	}
}

// ClientIP and PeerIP read what the resolver's handler found; without it,
// the peer, as before trusted proxies existed.
func TestClientIPThroughHandler(t *testing.T) {
	var c ClientResolver
	c.Set(proxies(t, HeaderXForwardedFor, "127.0.0.1"))
	var client, peer string
	var found Client
	h := c.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		client, peer, found = ClientIP(r), PeerIP(r), ClientOf(r)
	}))
	h.ServeHTTP(httptest.NewRecorder(), request("127.0.0.1:4000", "X-Forwarded-For: 203.0.113.9"))
	if client != "203.0.113.9" || peer != "127.0.0.1" || !found.ViaProxy || found.Peer != "127.0.0.1" {
		t.Fatalf("%s %s %+v", client, peer, found)
	}
	r := request("127.0.0.1:4000", "X-Forwarded-For: 203.0.113.9")
	if ClientIP(r) != "127.0.0.1" || PeerIP(r) != "127.0.0.1" || !ClientOf(r).Forwarded {
		t.Fatalf("without the handler: %s %+v", ClientIP(r), ClientOf(r))
	}
	if !Forwarded(r) || Forwarded(request("127.0.0.1:4000")) {
		t.Fatal("Forwarded")
	}
}

func TestNewProxies(t *testing.T) {
	if p, err := NewProxies(nil, HeaderXForwardedFor); p != nil || err != nil {
		t.Fatalf("no networks: %v %v", p, err)
	}
	for _, bad := range [][]string{{"nope"}, {"fe80::1%eth0"}} {
		if _, err := NewProxies(bad, HeaderXForwardedFor); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := NewProxies([]string{"127.0.0.1"}, "x-custom"); err == nil {
		t.Error("an unknown header accepted")
	}
	p := proxies(t, HeaderXForwardedFor, "::ffff:192.0.2.1", "10.1.2.3/8")
	for _, a := range []string{"192.0.2.1", "10.200.0.1"} {
		if c := p.resolve(request(a+":1", "X-Forwarded-For: 203.0.113.9")); c.Address != "203.0.113.9" {
			t.Errorf("%s is not trusted: %+v", a, c)
		}
	}
}

// The configuration changes while requests run: every request sees one
// configuration or the other, never a mix (go test -race).
func TestClientResolverChangesWhileServing(t *testing.T) {
	var c ClientResolver
	a := proxies(t, HeaderXForwardedFor, "127.0.0.1")
	b := proxies(t, HeaderXRealIP, "127.0.0.2")
	h := c.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(ClientIP(r)))
	}))
	stop := make(chan struct{})
	switched := make(chan struct{})
	go func() {
		defer close(switched)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			switch i % 3 {
			case 0:
				c.Set(a)
			case 1:
				c.Set(b)
			default:
				c.Set(nil)
			}
		}
	}()
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				peer := "127.0.0." + strconv.Itoa(1+i%2)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, request(peer+":4000", "X-Forwarded-For: 203.0.113.1", "X-Real-IP: 203.0.113.2"))
				got := rec.Body.String()
				// The peer, or the header of the configuration that
				// trusts this peer: never the other one's.
				named := map[string]string{"127.0.0.1": "203.0.113.1", "127.0.0.2": "203.0.113.2"}[peer]
				if got != peer && got != named {
					t.Errorf("worker %d: %q from %s", w, got, peer)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	<-switched
}
