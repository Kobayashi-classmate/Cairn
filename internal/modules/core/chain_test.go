// SPDX-License-Identifier: AGPL-3.0-only

package core_test

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
)

// The order of cairn-web's chain: the client is resolved before the
// gate's token and Basic Auth checks see the request, also for a request
// that gets the unentered answer; that answer has none of the panel's
// headers; Recover catches a panic of the panel's handlers below the
// gate; and the panel sees the client too.
func TestChainOrder(t *testing.T) {
	var clients api.ClientResolver
	p, err := api.NewProxies([]string{"127.0.0.1"}, api.HeaderXForwardedFor)
	if err != nil {
		t.Fatal(err)
	}
	clients.Set(p)

	var mu sync.Mutex
	seen := map[string]string{}
	saw := func(where string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen[where] = api.ClientIP(r)
	}
	gate := entry.New([]byte("0123456789abcdef0123456789abcdef"), "chainentry1", func(r *http.Request) bool {
		saw("token", r)
		return false
	})
	gate.SetHeaders(api.SetSecurityHeaders)
	gate.SetBasic(entry.Basic{User: "gate-keeper", Hash: "$argon2id$not-checked-here"})
	gate.SetBasicCheck(func(r *http.Request, _, _ string, _ entry.Basic) bool {
		saw("basic", r)
		return true
	})
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	panel := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw("panel", r)
		if r.URL.Path == "/api/v1/panic" {
			panic("boom")
		}
		_, _ = io.WriteString(w, "panel")
	})
	h := core.Chain(&clients, gate, log, panel)
	do := func(target string, cookies []*http.Cookie, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.RemoteAddr = "127.0.0.1:40000"
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Not through the entry, with a token the gate looks up: the token's
	// check sees the client; the answer is the unentered one.
	w := do("/api/v1/system/overview", nil, "Authorization", "Bearer x")
	if w.Code != http.StatusNotFound || w.Header().Get("Server") != "nginx" {
		t.Fatalf("unentered: %d %v", w.Code, w.Header())
	}
	for _, name := range api.SecurityHeaderNames {
		if w.Header().Get(name) != "" {
			t.Errorf("the unentered answer has %s", name)
		}
	}
	if seen["token"] != "203.0.113.9" {
		t.Fatalf("the token's check saw %q", seen["token"])
	}
	// One line for intrusion prevention: the probe, with the client's
	// address and nothing else (not the token's failure besides).
	if got := logged.String(); !strings.HasSuffix(got, ` level=WARN msg="entry probe" remote=203.0.113.9`+"\n") || strings.Count(got, "\n") != 1 {
		t.Fatalf("logged for an unentered request:\n%s", got)
	}
	logged.Reset()

	// Through the entry, Basic Auth's check sees the client, and so does
	// the panel.
	w = do("/chainentry1", nil)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || len(cookies) == 0 {
		t.Fatalf("entry: %d %v", w.Code, w.Header())
	}
	w = do("/api/v1/meta", cookies, "Authorization", "Basic Z2F0ZS1rZWVwZXI6eA==")
	if w.Code != http.StatusOK || seen["basic"] != "203.0.113.9" || seen["panel"] != "203.0.113.9" {
		t.Fatalf("past the gate: %d, saw %v", w.Code, seen)
	}
	if w.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("the panel's answer lacks its headers")
	}

	// A panic below the gate: Recover's 500, with the panel's headers.
	cookies = append(cookies, w.Result().Cookies()...)
	w = do("/api/v1/panic", cookies)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "internal.error") ||
		w.Header().Get("Content-Security-Policy") == "" || !strings.Contains(logged.String(), "panic serving request") {
		t.Fatalf("panic: %d %q %v\n%s", w.Code, w.Body.String(), w.Header(), logged.String())
	}
}

// A panic while the gate decides still gets the unentered answer with the
// resolver around the gate, and is the gate's (one line), not Recover's.
func TestChainPanicInTheGate(t *testing.T) {
	var clients api.ClientResolver
	gate := entry.New([]byte("0123456789abcdef0123456789abcdef"), "chainentry1", func(*http.Request) bool { panic("token check") })
	gate.SetHeaders(api.SetSecurityHeaders)
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	gate.SetLogger(log)
	h := core.Chain(&clients, gate, log, http.NotFoundHandler())
	r := httptest.NewRequest(http.MethodGet, "/api/v1/system/overview", nil)
	r.Header.Set("Authorization", "Bearer x")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound || w.Header().Get("Server") != "nginx" || w.Header().Get("Content-Security-Policy") != "" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if n := strings.Count(logged.String(), "panic in the entry gate"); n != 1 || strings.Contains(logged.String(), "panic serving request") {
		t.Fatalf("log:\n%s", logged.String())
	}
}

// Which requests write the probe line: those that got the unentered
// answer for not coming through the entry, in every style (close too),
// from an address the guard could ban; not those the guard's ban refused,
// nor those past the entry, nor any while no entry is set.
func TestChainProbeLines(t *testing.T) {
	var clients api.ClientResolver
	p, err := api.NewProxies([]string{"10.0.0.0/8", "127.0.0.1"}, api.HeaderXForwardedFor)
	if err != nil {
		t.Fatal(err)
	}
	clients.Set(p)
	gate := entry.New([]byte("0123456789abcdef0123456789abcdef"), "chainentry1", func(*http.Request) bool { return false })
	style := entry.StyleNginx
	var mu sync.Mutex
	gate.SetUnentered(func() string { mu.Lock(); defer mu.Unlock(); return style })
	refused := ""
	gate.SetRefuse(func(r *http.Request) bool { return api.ClientIP(r) == refused })
	logged := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logged, nil))
	h := core.Chain(&clients, gate, log, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "panel") }))
	srv := httptest.NewServer(h)
	defer srv.Close()
	do := func(method, path, remote string, cookies []*http.Cookie, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = remote
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	probes := func() []string {
		var out []string
		for line := range strings.SplitSeq(logged.String(), "\n") {
			if strings.Contains(line, `msg="entry probe"`) {
				out = append(out, line[strings.Index(line, "level="):])
			}
		}
		logged.Reset()
		return out
	}
	expect := func(what string, want ...string) {
		t.Helper()
		got := probes()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}

	do("GET", "/wp-login.php", "203.0.113.7:1000", nil)
	expect("a guess", `level=WARN msg="entry probe" remote=203.0.113.7`)
	// The probe's line holds nothing of the request: no path, no header.
	do("GET", "/chainentry", "203.0.113.8:1000", nil, "User-Agent", "evil remote=1.2.3.4")
	expect("a near miss", `level=WARN msg="entry probe" remote=203.0.113.8`)
	// Behind a trusted proxy: the client.
	do("GET", "/x", "10.0.0.5:1000", nil, "X-Forwarded-For", "198.51.100.9")
	expect("behind the proxy", `level=WARN msg="entry probe" remote=198.51.100.9`)
	// From this machine without a proxy (the helper's health check, local
	// tools), and a proxy on it that is not trusted: nothing to ban.
	do("GET", "/x", "127.0.0.1:1000", nil)
	do("GET", "/x", "[::1]:1000", nil, "X-Forwarded-For", "198.51.100.9")
	expect("loopback")
	// A POST to the entry is answered as a stranger is, and counts.
	do("POST", "/chainentry1", "203.0.113.10:1000", nil)
	expect("a POST to the entry", `level=WARN msg="entry probe" remote=203.0.113.10`)
	// Through the entry: no line, then or after.
	w := do("GET", "/chainentry1", "203.0.113.11:1000", nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("entry %d", w.Code)
	}
	if w := do("GET", "/api/v1/meta", "203.0.113.11:1000", w.Result().Cookies()); w.Body.String() != "panel" {
		t.Fatalf("past the entry %d", w.Code)
	}
	expect("through the entry")
	// Refused by a ban: the unentered answer, no line.
	refused = "198.51.100.66"
	w = do("GET", "/chainentry1", "10.0.0.5:1000", nil, "X-Forwarded-For", "198.51.100.66")
	if w.Code != http.StatusNotFound || w.Header().Get("Server") != "nginx" {
		t.Fatalf("refused: %d %v", w.Code, w.Header())
	}
	do("GET", "/x", "10.0.0.5:1000", nil, "X-Forwarded-For", "198.51.100.66")
	expect("refused")
	// The style "close" answers nothing, and writes the line all the same
	// (a real connection: the recorder cannot be taken over).
	mu.Lock()
	style = entry.StyleClose
	mu.Unlock()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/y", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.13")
	resp, err := srv.Client().Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("close answered")
	}
	// Written once the handler returns, which may be after the client saw
	// the connection close.
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logged.String(), "203.0.113.13") && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	expect("close", `level=WARN msg="entry probe" remote=203.0.113.13`)
	mu.Lock()
	style = entry.StyleNginx
	mu.Unlock()
	// No entry set: nothing is unentered, nothing written.
	gate.Set("")
	do("GET", "/x", "203.0.113.12:1000", nil)
	expect("no entry")
}

// lockedBuffer is a log written by the server's goroutines and read by
// the test's.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// Only a request that looks like someone asking for a page on their own
// is a probe (review H1, M1, M2): no Sec-Fetch-Site, or "none" for a page;
// never what another web page makes the browser send (cross-site,
// same-site), a stale tab of the panel (same-origin), a prefetch, the
// favicon a browser asks for by itself, a request a proxy that is not
// trusted forwarded, or an address the quiet hook names (an
// administrator's).
func TestChainProbeFetchMetadata(t *testing.T) {
	var clients api.ClientResolver
	gate := entry.New([]byte("0123456789abcdef0123456789abcdef"), "chainentry1", func(*http.Request) bool { return false })
	logged := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logged, nil))
	admin := netip.MustParseAddr("198.51.100.99")
	h := core.Chain(&clients, gate, log, http.NotFoundHandler(), core.QuietProbes(func(a netip.Addr) bool { return a == admin }))
	clock := 0
	do := func(remote string, header ...string) bool {
		t.Helper()
		logged.Reset()
		// A new address each time: the once-a-second limit is not tested here.
		clock++
		r := httptest.NewRequest("GET", "/x", nil)
		r.RemoteAddr = remote
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		return strings.Contains(logged.String(), `msg="entry probe"`)
	}
	for i, c := range []struct {
		header []string
		want   bool
	}{
		{nil, true},
		{[]string{"Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "document", "Sec-Fetch-Mode", "navigate"}, true},
		{[]string{"Sec-Fetch-Site", "none"}, true},
		{[]string{"Sec-Fetch-Site", "None", "Sec-Fetch-Dest", "empty"}, true},
		// Another page's image, script, frame: never.
		{[]string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Dest", "image"}, false},
		{[]string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"}, false},
		{[]string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "script"}, false},
		// A stale tab of the panel.
		{[]string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty"}, false},
		// The favicon, and prefetches.
		{[]string{"Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "image"}, false},
		{[]string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "image"}, false},
		{[]string{"Sec-Purpose", "prefetch"}, false},
		{[]string{"Purpose", "prefetch"}, false},
		{[]string{"Sec-Fetch-Site", "none", "Sec-Purpose", "prefetch;prerender"}, false},
		// A proxy that is not trusted.
		{[]string{"X-Forwarded-For", "203.0.113.200"}, false},
		{[]string{"Via", "1.1 lb"}, false},
	} {
		if got := do(fmt.Sprintf("203.0.113.%d:1000", i+1), c.header...); got != c.want {
			t.Errorf("%v: %v, want %v", c.header, got, c.want)
		}
	}
	// An administrator's address: no line, with or without the header.
	if do("198.51.100.99:1000") || do("198.51.100.99:1000", "Sec-Fetch-Site", "none") {
		t.Error("an administrator's address wrote a probe line")
	}
}
