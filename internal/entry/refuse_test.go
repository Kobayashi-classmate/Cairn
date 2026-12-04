// SPDX-License-Identifier: AGPL-3.0-only

package entry

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A refused request gets the unentered answer before anything else, on
// every path, the entry and a valid token included, and the Outcome says
// so; the others are marked unentered only when they were.
func TestRefuseAndOutcome(t *testing.T) {
	tokenAsked := false
	g := New(testKey, "secret-entry", func(*http.Request) bool { tokenAsked = true; return true })
	refuse := false
	g.SetRefuse(func(*http.Request) bool { return refuse })
	h := g.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("panel")) }))
	do := func(method, path string, header ...string) (*httptest.ResponseRecorder, *Outcome) {
		r := httptest.NewRequest(method, path, nil)
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		r, o := WithOutcome(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w, o
	}
	if w, o := do("GET", "/secret-entry"); w.Code != http.StatusSeeOther || o.Unentered || o.Refused {
		t.Fatalf("entry %d %+v", w.Code, o)
	}
	if w, o := do("GET", "/guess"); !isHidden(w) || !o.Unentered || o.Refused {
		t.Fatalf("guess %d %+v", w.Code, o)
	}
	if w, o := do("POST", "/secret-entry"); !isHidden(w) || !o.Unentered {
		t.Fatalf("POST to the entry %d %+v", w.Code, o)
	}
	if w, o := do("GET", "/api/v1/x", "Authorization", "Bearer cairn_x"); w.Body.String() != "panel" || o.Unentered {
		t.Fatalf("token %d %+v", w.Code, o)
	}
	refuse, tokenAsked = true, false
	for _, c := range [][]string{{"GET", "/secret-entry"}, {"GET", "/guess"}, {"GET", "/api/v1/x", "Authorization", "Bearer cairn_x"}} {
		w, o := do(c[0], c[1], c[2:]...)
		if !isHidden(w) || !o.Refused || o.Unentered {
			t.Fatalf("%v refused: %d %+v", c, w.Code, o)
		}
	}
	if tokenAsked {
		t.Fatal("the token was looked up for a refused request")
	}
	// Without an entry, nothing is unentered.
	g.Set("")
	refuse = false
	if w, o := do("GET", "/x"); w.Body.String() != "panel" || o.Unentered {
		t.Fatalf("no entry %d %+v", w.Code, o)
	}
	// A request without an Outcome is served as ever.
	r := httptest.NewRequest("GET", "/x", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Body.String() != "panel" {
		t.Fatal("without an Outcome")
	}
}
