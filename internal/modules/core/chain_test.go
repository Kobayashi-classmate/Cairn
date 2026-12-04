// SPDX-License-Identifier: AGPL-3.0-only

package core_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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
	if logged.Len() != 0 {
		t.Fatalf("logged for an unentered request:\n%s", logged.String())
	}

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
