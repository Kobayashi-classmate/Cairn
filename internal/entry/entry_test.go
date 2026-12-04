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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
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

// isHidden checks the unentered answer of the default style through a
// writer that cannot be taken over (as over HTTP/2): nginx's 404 and its
// headers, nothing else (no cookie, none of the panel's headers).
func isHidden(w *httptest.ResponseRecorder) bool {
	h := w.Header()
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return w.Code == http.StatusNotFound && w.Body.String() == realNginxBody() &&
		slices.Equal(keys, []string{"Content-Length", "Content-Type", "Date", "Server"}) &&
		h.Get("Server") == "nginx" && h.Get("Content-Type") == "text/html" && h.Get("Content-Length") == "146"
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
				c.MaxAge != config.DefaultEntryHours*3600 {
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

	// The cookie lets its browser in for the hours from when it was
	// issued, however much it is used meanwhile: no request gives it anew,
	// a WebSocket handshake neither.
	issued := now
	for _, at := range []time.Duration{time.Hour, 6 * time.Hour, config.DefaultEntryHours*time.Hour - time.Second} {
		now = issued.Add(at)
		for _, p := range []string{"/", "/api/v1/meta", "/api/v1/auth/login"} {
			if w := serve(g, "GET", p, []*http.Cookie{c}, nil); w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
				t.Fatalf("%s after %s: %d %v", p, at, w.Code, w.Header())
			}
		}
		if w := serve(g, "GET", "/api/v1/terminal/ws", []*http.Cookie{c}, map[string]string{"Upgrade": "websocket"}); w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("websocket after %s: %d %v", at, w.Code, w.Header())
		}
	}
	now = issued.Add(config.DefaultEntryHours*time.Hour + time.Second)
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); !isHidden(w) {
		t.Fatalf("expired: %d", w.Code)
	}
	// Opening the entry again gives a new one.
	again := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	if w := serve(g, "GET", "/", []*http.Cookie{again}, nil); w.Code != 200 {
		t.Fatalf("the new cookie: %d", w.Code)
	}
	// Issued in the future (a forged time) is no good either.
	future := New(testKey, "secret-Entry_1", nil)
	future.now = func() time.Time { return now.Add(time.Hour) }
	bad("from the future", entryCookie(t, serve(future, "GET", "/secret-Entry_1", nil, nil)).Value)
}

// The hours are those set now, for every cookie: a shorter time turns older
// cookies away at once, a longer one lets them in again (the browser drops
// a cookie by its Max-Age, which follows the setting for new cookies).
// Values out of range are ignored.
func TestHoursFollowTheSetting(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	now := time.Unix(1_800_000_000, 0)
	g.now = func() time.Time { return now }
	if g.Hours() != config.DefaultEntryHours {
		t.Fatalf("default hours: %d", g.Hours())
	}
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	now = now.Add(5 * time.Hour)
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); w.Code != 200 {
		t.Fatalf("five hours later: %d", w.Code)
	}
	g.SetHours(4)
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); !isHidden(w) {
		t.Fatalf("after shortening to four hours: %d", w.Code)
	}
	fresh := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	if fresh.MaxAge != 4*3600 {
		t.Fatalf("Max-Age after shortening: %d", fresh.MaxAge)
	}
	now = now.Add(4*time.Hour - time.Second)
	if w := serve(g, "GET", "/", []*http.Cookie{fresh}, nil); w.Code != 200 {
		t.Fatalf("within the four hours: %d", w.Code)
	}
	now = now.Add(2 * time.Second)
	if w := serve(g, "GET", "/", []*http.Cookie{fresh}, nil); !isHidden(w) {
		t.Fatalf("after the four hours: %d", w.Code)
	}
	g.SetHours(config.EntryHoursMax)
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); w.Code != 200 {
		t.Fatalf("after lengthening: %d", w.Code)
	}
	if c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil)); c.MaxAge != config.EntryHoursMax*3600 {
		t.Fatalf("Max-Age after lengthening: %d", c.MaxAge)
	}
	for _, bad := range []int{0, -1, config.EntryHoursMax + 1} {
		g.SetHours(bad)
		if g.Hours() != config.EntryHoursMax {
			t.Fatalf("took %d hours: %d", bad, g.Hours())
		}
	}
}

// The panel's answer to a shorter time (core: setEntryHours) asks Entered
// before the change and grants after it: the browser that made the change
// stays in with a cookie for the new time, though its own was older.
func TestShorterHoursKeepTheChanger(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	now := time.Unix(1_800_000_000, 0)
	g.now = func() time.Time { return now }
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	now = now.Add(5 * time.Hour)
	r := httptest.NewRequest("PUT", "/api/v1/settings/entry-hours", nil)
	r.AddCookie(c)
	entered := g.Entered(r)
	g.SetHours(2)
	w := httptest.NewRecorder()
	if entered {
		g.Grant(w)
	}
	if !entered || g.Entered(r) {
		t.Fatalf("entered before %v, after %v", entered, g.Entered(r))
	}
	granted := entryCookie(t, w)
	if granted.MaxAge != 2*3600 {
		t.Fatalf("granted: %+v", granted)
	}
	if w := serve(g, "GET", "/", []*http.Cookie{granted}, nil); w.Code != 200 {
		t.Fatalf("the granted cookie: %d", w.Code)
	}
}

// A sign-in renews the cookie of a browser that came in with one (Renew),
// for the hours set now; a request that came with an API token alone, an
// expired cookie or none gets nothing, and so does a gate without entry.
func TestRenew(t *testing.T) {
	g := New(testKey, "secret-Entry_1", func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer good" })
	now := time.Unix(1_800_000_000, 0)
	g.now = func() time.Time { return now }
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	renew := func(cookies []*http.Cookie, header map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/auth/login", nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		g.Renew(w, r)
		if entered := g.Entered(r); entered != (w.Header().Get("Set-Cookie") != "") {
			t.Fatalf("Entered %v, renewed %v", entered, w.Header())
		}
		return w
	}
	now = now.Add(11 * time.Hour)
	renewed := entryCookie(t, renew([]*http.Cookie{c}, nil))
	if renewed.Value == c.Value || renewed.MaxAge != config.DefaultEntryHours*3600 {
		t.Fatalf("renewed: %+v", renewed)
	}
	// The old one runs out on time, the new one counts from the sign-in.
	now = now.Add(2 * time.Hour)
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); !isHidden(w) {
		t.Fatalf("the old cookie: %d", w.Code)
	}
	if w := serve(g, "GET", "/", []*http.Cookie{renewed}, nil); w.Code != 200 {
		t.Fatalf("the renewed cookie: %d", w.Code)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"no cookie":      renew(nil, nil),
		"an API token":   renew(nil, map[string]string{"Authorization": "Bearer good"}),
		"expired cookie": renew([]*http.Cookie{c}, nil),
		"forged cookie":  renew([]*http.Cookie{sent("1800000000.forged")}, nil),
	} {
		if w.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: %v", name, w.Header())
		}
	}
	g.Set("")
	if w := renew([]*http.Cookie{renewed}, nil); w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("without an entry: %v", w.Header())
	}
}

// A WebSocket handshake to the entry path gets the 404 and no cookie: a
// browser opens the entry as a page.
func TestEntryIsNoWebSocket(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	if w := serve(g, "GET", "/secret-Entry_1", nil, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}); !isHidden(w) {
		t.Fatalf("handshake at the entry: %d %v", w.Code, w.Header())
	}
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

func writeConfig(t *testing.T, path, entry string, hours ...int) {
	t.Helper()
	body := "[server]\nlisten = \"0.0.0.0:28443\"\n[security]\n"
	if entry != "" {
		body += "entry = \"" + entry + "\"\n"
	}
	for _, h := range hours {
		body += "entry_hours = " + strconv.Itoa(h) + "\n"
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

	// The hours follow the file too; without them, the default.
	waitHours := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for g.Hours() != want {
			if time.Now().After(deadline) {
				t.Fatalf("hours %d, want %d", g.Hours(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	writeConfig(t, path, "third-entry", 3)
	waitHours(3)
	// Out of range: the file is not taken, entry and hours stay.
	writeConfig(t, path, "fourth-entry", config.EntryHoursMax+1)
	time.Sleep(100 * time.Millisecond)
	if g.Path() != "third-entry" || g.Hours() != 3 {
		t.Fatalf("took an invalid file: %q %d", g.Path(), g.Hours())
	}
	writeConfig(t, path, "third-entry")
	waitHours(config.DefaultEntryHours)
}

// A change by the panel itself is never undone by what the watcher read
// before it.
func TestSetWinsOverAnOlderRead(t *testing.T) {
	g := New(testKey, "first-entry", nil)
	_, gen := g.current()
	g.Set("panel-set")
	if g.setIfUnchanged(gen, "first-entry", 12, Basic{}) || g.Path() != "panel-set" {
		t.Fatalf("an older read won: %q", g.Path())
	}
	_, gen = g.current()
	g.SetHours(5)
	if g.setIfUnchanged(gen, "panel-set", 12, Basic{}) || g.Hours() != 5 {
		t.Fatalf("an older read won over the hours: %d", g.Hours())
	}
	_, gen = g.current()
	g.SetBasic(gateBasic)
	if g.setIfUnchanged(gen, "panel-set", 5, Basic{}) || g.BasicUser() != gateBasic.User {
		t.Fatalf("an older read won over Basic Auth: %q", g.BasicUser())
	}
	_, gen = g.current()
	if !g.setIfUnchanged(gen, "from-file", 7, Basic{}) || g.Path() != "from-file" || g.Hours() != 7 || g.BasicUser() != "" {
		t.Fatalf("a current read lost: %q %d %q", g.Path(), g.Hours(), g.BasicUser())
	}
}
