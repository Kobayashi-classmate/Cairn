// SPDX-License-Identifier: AGPL-3.0-only

package entry

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

// panel answers 200 "panel" for anything that gets past the gate.
var panel = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "panel") })

func serve(g *Gate, method, target string, cookies []*http.Cookie, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.Handler(panel).ServeHTTP(w, r)
	return w
}

func entryCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName {
			return c
		}
	}
	t.Fatalf("no entry cookie in %v", w.Header())
	return nil
}

// sent is a cookie as a browser sends it back (the attributes stay with
// the browser; they are set here only to keep the linter content).
func sent(value string) *http.Cookie {
	return &http.Cookie{Name: CookieName, Value: value, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

func isHidden(w *httptest.ResponseRecorder) bool {
	body := w.Body.String()
	return w.Code == http.StatusNotFound && body == "404 page not found\n" &&
		strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") && w.Header().Get("Set-Cookie") == ""
}

func TestNoEntryLetsEverythingThrough(t *testing.T) {
	g := New(testKey, "", nil)
	for _, p := range []string{"/", "/api/v1/meta", "/login", "/assets/x.js"} {
		if w := serve(g, "GET", p, nil, nil); w.Code != 200 || w.Body.String() != "panel" {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestGateHidesEverythingWithoutTheCookie(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	for _, p := range []string{"/", "/api/v1/meta", "/login", "/setup?token=x", "/assets/index.js", "/theme-boot.js",
		"/secret-Entry_", "/secret-Entry_12", "/SECRET-ENTRY_1", "/secret-Entry_1/x", "/x/secret-Entry_1", "/secret-Entry_1//"} {
		if w := serve(g, "GET", p, nil, nil); !isHidden(w) {
			t.Errorf("%s: %d %q %v", p, w.Code, w.Body.String(), w.Header())
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "OPTIONS"} {
		if w := serve(g, m, "/api/v1/auth/login", nil, nil); !isHidden(w) {
			t.Errorf("%s: %d", m, w.Code)
		}
		// Only GET and HEAD at the entry itself.
		if w := serve(g, m, "/secret-Entry_1", nil, nil); !isHidden(w) {
			t.Errorf("%s at the entry: %d", m, w.Code)
		}
	}
}

func TestEntrySetsTheCookieAndRedirects(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	for target, loc := range map[string]string{
		"/secret-Entry_1":                     "/",
		"/secret-Entry_1/":                    "/",
		"/secret-Entry_1?token=abc":           "/?token=abc",
		"/secret-Entry_1/?token=a%2Fb&x=1":    "/?token=a%2Fb&x=1",
		"/secret-Entry_1?redirect=//evil.com": "/?redirect=//evil.com",
	} {
		for _, m := range []string{"GET", "HEAD"} {
			w := serve(g, m, target, nil, nil)
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != loc || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s: %d %q", m, target, w.Code, w.Header().Get("Location"))
			}
			c := entryCookie(t, w)
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" ||
				c.MaxAge != int(Lifetime/time.Second) {
				t.Fatalf("cookie %+v", c)
			}
			if w := serve(g, "GET", "/api/v1/meta", []*http.Cookie{c}, nil); w.Code != 200 {
				t.Fatalf("with the cookie: %d", w.Code)
			}
		}
	}
}

func TestCookieChecks(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	now := time.Unix(1_800_000_000, 0)
	g.now = func() time.Time { return now }
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))

	bad := func(name, value string) {
		t.Helper()
		if w := serve(g, "GET", "/", []*http.Cookie{sent(value)}, nil); !isHidden(w) {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	ts, sig, _ := strings.Cut(c.Value, ".")
	bad("empty", "")
	bad("no signature", ts)
	bad("tampered time", "1800000001."+sig)
	bad("tampered signature", ts+"."+strings.Repeat("A", len(sig)))
	bad("garbage", "not-a-cookie")

	// Another key (another installation) signs other cookies.
	other := New([]byte("another key, another installation"), "secret-Entry_1", nil)
	other.now = g.now
	bad("another key", entryCookie(t, serve(other, "GET", "/secret-Entry_1", nil, nil)).Value)

	// A website on the panel's host name may set a cookie of the same
	// name: the right one still counts.
	w := serve(g, "GET", "/", []*http.Cookie{sent("planted"), c}, nil)
	if w.Code != 200 {
		t.Fatalf("planted cookie first: %d", w.Code)
	}

	// Within a day of use the cookie is not given anew; after that, every
	// use renews it; after its lifetime it is worth nothing.
	now = now.Add(time.Hour)
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("an hour later: %d %v", w.Code, w.Header())
	}
	now = now.Add(2 * 24 * time.Hour)
	w = serve(g, "GET", "/", []*http.Cookie{c}, nil)
	renewed := entryCookie(t, w)
	if w.Code != 200 || renewed.Value == c.Value {
		t.Fatalf("not renewed: %d", w.Code)
	}
	// A WebSocket handshake is not the answer to renew it with.
	if w := serve(g, "GET", "/api/v1/terminal/ws", []*http.Cookie{c}, map[string]string{"Upgrade": "websocket"}); w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("websocket: %d %v", w.Code, w.Header())
	}
	now = now.Add(Lifetime)
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); !isHidden(w) {
		t.Fatalf("expired: %d", w.Code)
	}
	if w := serve(g, "GET", "/", []*http.Cookie{renewed}, nil); w.Code != 200 {
		t.Fatalf("the renewed cookie: %d", w.Code)
	}
	// Issued in the future (a forged time) is no good either.
	future := New(testKey, "secret-Entry_1", nil)
	future.now = func() time.Time { return now.Add(time.Hour) }
	bad("from the future", entryCookie(t, serve(future, "GET", "/secret-Entry_1", nil, nil)).Value)
}

// A new entry path takes effect at once: the old path is gone and every
// cookie given for it with it. Grant gives the browser that made the
// change a cookie for the new path, or takes it away when there is none.
func TestChangingTheEntryInvalidatesCookies(t *testing.T) {
	g := New(testKey, "first-entry", nil)
	old := entryCookie(t, serve(g, "GET", "/first-entry", nil, nil))
	g.Set("second-entry")
	if w := serve(g, "GET", "/", []*http.Cookie{old}, nil); !isHidden(w) {
		t.Fatalf("old cookie: %d", w.Code)
	}
	if w := serve(g, "GET", "/first-entry", nil, nil); !isHidden(w) {
		t.Fatalf("old path: %d", w.Code)
	}
	w := httptest.NewRecorder()
	g.Grant(w)
	granted := entryCookie(t, w)
	if w := serve(g, "GET", "/", []*http.Cookie{granted}, nil); w.Code != 200 {
		t.Fatalf("granted cookie: %d", w.Code)
	}
	// No entry any more: the answer takes the cookie back.
	g.Set("")
	w = httptest.NewRecorder()
	g.Grant(w)
	if c := entryCookie(t, w); c.MaxAge >= 0 || c.Value != "" {
		t.Fatalf("taken back: %+v", c)
	}
}

// Requests with a valid API token reach the API without the cookie; bad
// tokens and other paths get the 404.
func TestAPITokensPass(t *testing.T) {
	g := New(testKey, "secret-Entry_1", func(r *http.Request) bool {
		return r.Header.Get("Authorization") == "Bearer good"
	})
	if w := serve(g, "GET", "/api/v1/system/overview", nil, map[string]string{"Authorization": "Bearer good"}); w.Code != 200 {
		t.Fatalf("valid token: %d", w.Code)
	}
	if w := serve(g, "POST", "/api/v1/sites", nil, map[string]string{"Authorization": "Bearer good"}); w.Code != 200 {
		t.Fatalf("valid token, POST: %d", w.Code)
	}
	for target, auth := range map[string]string{
		"/api/v1/system/overview": "Bearer bad",
		"/":                       "Bearer good",
		"/login":                  "Bearer good",
		"/api/v1/meta":            "Basic good",
	} {
		if w := serve(g, "GET", target, nil, map[string]string{"Authorization": auth}); !isHidden(w) {
			t.Errorf("%s with %q: %d", target, auth, w.Code)
		}
	}
	// Without a token check, no token passes.
	g = New(testKey, "secret-Entry_1", nil)
	if w := serve(g, "GET", "/api/v1/system/overview", nil, map[string]string{"Authorization": "Bearer good"}); !isHidden(w) {
		t.Fatalf("no token check: %d", w.Code)
	}
}

func writeConfig(t *testing.T, path, entry string) {
	t.Helper()
	body := "[server]\nlisten = \"0.0.0.0:28443\"\n"
	if entry != "" {
		body += "[security]\nentry = \"" + entry + "\"\n"
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// The gate follows the configuration file: cairn reset-entry (through the
// helper, which replaces the file) and edits by hand take effect without a
// restart; a file that does not load keeps the entry.
func TestWatchFollowsTheConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeConfig(t, path, "first-entry")
	g := New(testKey, "first-entry", nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		g.Watch(ctx, path, 10*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })

	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for g.Path() != want {
			if time.Now().After(deadline) {
				t.Fatalf("entry %q, want %q", g.Path(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	writeConfig(t, path, "second-entry")
	wait("second-entry")
	writeConfig(t, path, "")
	wait("")
	// Not a valid entry: the file is not taken, the gate stays open.
	writeConfig(t, path, "bad/entry")
	time.Sleep(100 * time.Millisecond)
	if g.Path() != "" {
		t.Fatalf("took an invalid file: %q", g.Path())
	}
	writeConfig(t, path, "third-entry")
	wait("third-entry")
}

// A change by the panel itself is never undone by what the watcher read
// before it.
func TestSetWinsOverAnOlderRead(t *testing.T) {
	g := New(testKey, "first-entry", nil)
	_, _, gen := g.state()
	g.Set("panel-set")
	if g.setIfUnchanged(gen, "first-entry") || g.Path() != "panel-set" {
		t.Fatalf("an older read won: %q", g.Path())
	}
	_, _, gen = g.state()
	if !g.setIfUnchanged(gen, "from-file") || g.Path() != "from-file" {
		t.Fatalf("a current read lost: %q", g.Path())
	}
}
