// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// callHelper records every call with its caller.
type callHelper struct {
	mu      sync.Mutex
	calls   []string
	callers []helperapi.Caller
	status  helperapi.GuardStatus
}

func (f *callHelper) Call(_ context.Context, action string, c helperapi.Caller, _, resp any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, action)
	f.callers = append(f.callers, c)
	if action == helperapi.ActionGuardStatus {
		b, _ := json.Marshal(f.status)
		return json.Unmarshal(b, resp)
	}
	return nil
}

// behindProxy is a request of principal p that came through the trusted
// proxy 10.0.0.5 for the client 198.51.100.20.
func behindProxy(t *testing.T, p *api.Principal, method, path, body string) *http.Request {
	t.Helper()
	proxies, err := api.NewProxies([]string{"10.0.0.0/8"}, api.HeaderXForwardedFor)
	if err != nil {
		t.Fatal(err)
	}
	var res api.ClientResolver
	res.Set(proxies)
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = "10.0.0.5:40000"
	r.Header.Set("X-Forwarded-For", "198.51.100.20")
	var got *http.Request
	res.Handler(http.HandlerFunc(func(_ http.ResponseWriter, rr *http.Request) { got = rr })).ServeHTTP(httptest.NewRecorder(), r)
	if api.ClientIP(got) != "198.51.100.20" || api.PeerIP(got) != "10.0.0.5" {
		t.Fatalf("client %s peer %s", api.ClientIP(got), api.PeerIP(got))
	}
	return got.WithContext(api.WithPrincipal(got.Context(), p))
}

var proxyAdmin = &api.Principal{UserID: 1, Username: "root", Role: "admin", SessionID: "s1", Source: "web"}

// Behind a trusted proxy, a manual ban of the proxy (which would cut
// everyone behind it off the panel) or of the client is refused before
// the helper is asked; another address goes to the helper with both
// addresses in the caller, for its own check.
func TestBanBehindProxy(t *testing.T) {
	g := newRig(t)
	h := &callHelper{}
	g.m.Helper = h
	for _, target := range []string{"10.0.0.5", "198.51.100.20"} {
		r := behindProxy(t, proxyAdmin, http.MethodPost, "/api/v1/guard/ban", `{"address":"`+target+`","seconds":3600}`)
		err := g.m.ban(httptest.NewRecorder(), r)
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Code != helperapi.CodeGuardSelfBan || ae.Params["address"] != target {
			t.Fatalf("ban of %s: %v", target, err)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("the helper was asked: %v", h.calls)
	}
	r := behindProxy(t, proxyAdmin, http.MethodPost, "/api/v1/guard/ban", `{"address":"203.0.113.50","seconds":3600}`)
	if err := g.m.ban(httptest.NewRecorder(), r); err != nil {
		t.Fatal(err)
	}
	if len(h.callers) != 1 || h.calls[0] != helperapi.ActionGuardBan || h.callers[0].Remote != "198.51.100.20" || h.callers[0].Peer != "10.0.0.5" {
		t.Fatalf("calls %v callers %+v", h.calls, h.callers)
	}
}

// The status names the proxy to those who manage the guard (the page
// refuses to ban it too), and to nobody else.
func TestStatusNamesTheProxy(t *testing.T) {
	g := newRig(t)
	g.m.Helper = &callHelper{status: running(0, nil, nil)}
	v, err := g.m.view(behindProxy(t, proxyAdmin, http.MethodGet, "/api/v1/guard", ""))
	if err != nil || v.ClientIP != "198.51.100.20" || v.Peer != "10.0.0.5" {
		t.Fatalf("admin view %+v %v", v, err)
	}
	op := &api.Principal{UserID: 2, Username: "op", Role: "operator", SessionID: "s2", Source: "web"}
	v, err = g.m.view(behindProxy(t, op, http.MethodGet, "/api/v1/guard", ""))
	if err != nil || v.ClientIP != "198.51.100.20" || v.Peer != "" {
		t.Fatalf("operator view %+v %v", v, err)
	}
}
