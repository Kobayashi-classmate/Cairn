// SPDX-License-Identifier: AGPL-3.0-only

package entry

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A request with a forwarding header is not the update's health check,
// even from the loopback: a reverse proxy on this machine connects from
// there for every client it forwards.
func TestHealthCheckNotThroughAProxy(t *testing.T) {
	g, _, c := basicGate(t, nil)
	probe := httptest.NewRequest("GET", "/api/v1/meta", nil)
	probe.RemoteAddr = "127.0.0.1:40000"
	probe.Header.Set("User-Agent", HealthCheckAgent)
	probe.AddCookie(c)
	if !healthCheck(probe) {
		t.Fatal("the probe's own request")
	}
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", "CF-Connecting-IP", "True-Client-IP", "Via",
		"X-Forwarded-Proto", "X-Forwarded-Host", "X-Forwarded-Port", "X-Forwarded-Server", "X-Forwarded-Anything", "CF-Ray",
		"X-Client-IP", "X-Cluster-Client-IP", "Fastly-Client-IP", "X-Original-Forwarded-For", "X-Envoy-External-Address", "x-forwarded-proto"} {
		r := httptest.NewRequest("GET", "/api/v1/meta", nil)
		r.RemoteAddr = "127.0.0.1:40000"
		r.Header.Set("User-Agent", HealthCheckAgent)
		r.Header[h] = []string{"203.0.113.9"}
		r.AddCookie(c)
		w := httptest.NewRecorder()
		g.Handler(panel).ServeHTTP(w, r)
		if !isAsked(w) {
			t.Errorf("%s: %d", h, w.Code)
		}
		if healthCheck(r) {
			t.Errorf("%s: a health check", h)
		}
	}
	// Not the probe's shape.
	for name, change := range map[string]func(*http.Request){
		"no agent":      func(r *http.Request) { r.Header.Del("User-Agent") },
		"other agent":   func(r *http.Request) { r.Header.Set("User-Agent", "curl/8.0") },
		"authorization": func(r *http.Request) { r.Header.Set("Authorization", "Basic eDp5") },
		"other cookie":  func(r *http.Request) { r.Header.Add("Cookie", "session=x") },
		"head":          func(r *http.Request) { r.Method = http.MethodHead },
		"query":         func(r *http.Request) { r.URL.RawQuery = "x=1" },
	} {
		r := probe.Clone(probe.Context())
		r.Header = probe.Header.Clone()
		change(r)
		if healthCheck(r) {
			t.Errorf("%s: a health check", name)
		}
	}
}
