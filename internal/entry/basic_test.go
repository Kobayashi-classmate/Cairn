// SPDX-License-Identifier: AGPL-3.0-only

package entry

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
)

// The hashes have the form of internal/auth's; the checks here are fakes,
// so they are never computed.
var (
	gateBasic  = Basic{User: "gate-keeper", Hash: "$argon2id$v=19$m=65536,t=3,p=1$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"}
	otherBasic = Basic{User: "gate-keeper", Hash: "$argon2id$v=19$m=65536,t=3,p=1$b3RoZXJzYWx0b3RoZXJzYQ$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"}
)

const rightPassword = "the right password"

// fakeCheck stands for core's CheckBasic: the right password for the user
// name configured, every call counted.
type fakeCheck struct{ calls int }

func (f *fakeCheck) check(_ *http.Request, user, password string, want Basic) bool {
	f.calls++
	return user == want.User && password == rightPassword
}

// basicGate is a gate with an entry path and Basic Auth on, and the entry
// cookie of a browser that opened the path.
func basicGate(t *testing.T, tokenOK func(*http.Request) bool) (*Gate, *fakeCheck, *http.Cookie) {
	t.Helper()
	g := New(testKey, "secret-Entry_1", tokenOK)
	f := &fakeCheck{}
	g.SetBasic(gateBasic)
	g.SetBasicCheck(f.check)
	return g, f, entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
}

func basicHeader(user, password string) map[string]string {
	r := httptest.NewRequest("GET", "/", nil)
	r.SetBasicAuth(user, password)
	return map[string]string{"Authorization": r.Header.Get("Authorization")}
}

// serveFrom is serve from a peer address of the test's choosing, and with
// the address the connection came in on when local is set.
func serveFrom(g *Gate, remote, local, method, target string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = remote
	r.Header.Set("User-Agent", HealthCheckAgent)
	if local != "" {
		addr, err := net.ResolveTCPAddr("tcp", local)
		if err != nil {
			panic(err)
		}
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	g.Handler(panel).ServeHTTP(w, r)
	return w
}

// isAsked checks Basic Auth's 401: the browser is asked for credentials
// for a realm that names nothing, and the plain body the web UI knows.
func isAsked(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusUnauthorized && w.Body.String() == UnauthorizedBody &&
		w.Header().Get("WWW-Authenticate") == `Basic realm="Restricted", charset="UTF-8"` &&
		strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") && w.Header().Get("Set-Cookie") == "" &&
		!strings.Contains(strings.ToLower(w.Body.String()+w.Header().Get("WWW-Authenticate")), "cairn")
}

func basicCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == BasicCookieName {
			return c
		}
	}
	t.Fatalf("no Basic Auth cookie in %v", w.Header())
	return nil
}

func sentBasic(value string) *http.Cookie {
	return &http.Cookie{Name: BasicCookieName, Value: value, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

// A browser without the entry cookie gets the unentered 404 whatever it sends,
// right credentials included: never a 401 or a WWW-Authenticate header,
// which would give the panel away. Its credentials are not even checked.
func TestBasicIsBehindTheEntry(t *testing.T) {
	g, f, _ := basicGate(t, nil)
	for _, p := range []string{"/", "/login", "/api/v1/meta", "/api/v1/auth/me", "/secret-Entry_", "/assets/index.js"} {
		for _, h := range []map[string]string{nil, basicHeader(gateBasic.User, rightPassword), basicHeader("x", "y")} {
			if w := serve(g, "GET", p, nil, h); !isHidden(w) || w.Header().Get("WWW-Authenticate") != "" {
				t.Errorf("%s %v: %d %v", p, h, w.Code, w.Header())
			}
		}
	}
	// The health check's address on this machine does not open the entry.
	if w := serveFrom(g, "127.0.0.1:40000", "", "GET", "/api/v1/meta", nil); !isHidden(w) {
		t.Errorf("loopback without the entry: %d %v", w.Code, w.Header())
	}
	if f.calls != 0 {
		t.Fatalf("credentials checked before the entry: %d", f.calls)
	}
	// The entry path itself answers as ever.
	if w := serve(g, "GET", "/secret-Entry_1", nil, nil); w.Code != http.StatusSeeOther || basicCookieSet(w) {
		t.Fatalf("the entry: %d %v", w.Code, w.Header())
	}
}

func basicCookieSet(w *httptest.ResponseRecorder) bool {
	for _, c := range w.Result().Cookies() {
		if c.Name == BasicCookieName {
			return true
		}
	}
	return false
}

// Off (the default), a browser past the entry goes straight on.
func TestBasicOffLetsTheEntryThrough(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	f := &fakeCheck{}
	g.SetBasicCheck(f.check)
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	for _, p := range []string{"/", "/api/v1/auth/me"} {
		if w := serve(g, "GET", p, []*http.Cookie{c}, nil); w.Code != 200 || basicCookieSet(w) {
			t.Fatalf("%s: %d %v", p, w.Code, w.Header())
		}
	}
	// Half a credential is no credential: off.
	g.SetBasic(Basic{User: "only-a-name"})
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); w.Code != 200 || g.BasicUser() != "" {
		t.Fatalf("half set: %d %q", w.Code, g.BasicUser())
	}
	if f.calls != 0 {
		t.Fatalf("checked: %d", f.calls)
	}
}

// Past the entry, a browser is asked for the credentials; wrong ones are
// asked for again, the right ones pass and bring a cookie that lets the
// browser in from then on without them being checked again.
func TestBasicCredentialsAndCookie(t *testing.T) {
	g, f, _ := basicGate(t, nil)
	now := time.Unix(1_800_000_000, 0)
	g.now = func() time.Time { return now }
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	entered := []*http.Cookie{c}
	for _, p := range []string{"/", "/login", "/api/v1/meta", "/api/v1/auth/me", "/assets/index.js"} {
		for _, m := range []string{"GET", "HEAD", "POST", "DELETE"} {
			if w := serve(g, m, p, entered, nil); !isAsked(w) {
				t.Errorf("%s %s: %d %v", m, p, w.Code, w.Header())
			}
		}
	}
	if w := serve(g, "GET", "/api/v1/terminal/ws", entered, map[string]string{"Upgrade": "websocket"}); !isAsked(w) {
		t.Fatalf("websocket: %d", w.Code)
	}
	for _, h := range []map[string]string{
		basicHeader(gateBasic.User, "wrong password"),
		basicHeader("someone-else", rightPassword),
		basicHeader(strings.ToUpper(gateBasic.User), rightPassword),
		{"Authorization": "Basic not-base64!"},
		{"Authorization": "Digest username=\"gate-keeper\""},
		{"Authorization": "Bearer cairn_x"},
	} {
		if w := serve(g, "GET", "/", entered, h); !isAsked(w) {
			t.Errorf("%v: %d %v", h, w.Code, w.Header())
		}
	}
	if f.calls != 3 {
		t.Fatalf("checks of wrong credentials: %d, want 3 (malformed headers are not checked)", f.calls)
	}

	w := serve(g, "GET", "/api/v1/auth/me", entered, basicHeader(gateBasic.User, rightPassword))
	if w.Code != 200 || w.Body.String() != "panel" {
		t.Fatalf("right credentials: %d %q", w.Code, w.Body.String())
	}
	bc := basicCookie(t, w)
	if !bc.HttpOnly || !bc.Secure || bc.SameSite != http.SameSiteLaxMode || bc.Path != "/" || bc.Domain != "" ||
		bc.MaxAge != config.DefaultEntryHours*3600 || strings.Contains(bc.Value, gateBasic.User) {
		t.Fatalf("cookie %+v", bc)
	}
	checks := f.calls
	both := []*http.Cookie{c, bc}
	for _, p := range []string{"/", "/api/v1/auth/me", "/api/v1/sites"} {
		if w := serve(g, "GET", p, both, nil); w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("%s with the cookie: %d %v", p, w.Code, w.Header())
		}
	}
	// A browser sends the credentials it was given with every request:
	// with the cookie, they are not checked again, wrong ones neither.
	for _, h := range []map[string]string{basicHeader(gateBasic.User, rightPassword), basicHeader(gateBasic.User, "stale")} {
		if w := serve(g, "GET", "/", both, h); w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("cookie and %v: %d", h, w.Code)
		}
	}
	if w := serve(g, "GET", "/api/v1/terminal/ws", both, map[string]string{"Upgrade": "websocket"}); w.Code != 200 {
		t.Fatalf("websocket with the cookie: %d", w.Code)
	}
	if f.calls != checks {
		t.Fatalf("the cookie's requests were checked: %d", f.calls-checks)
	}
	// The cookie alone, without the entry's, is still the 404.
	if w := serve(g, "GET", "/", []*http.Cookie{bc}, nil); !isHidden(w) {
		t.Fatalf("Basic Auth cookie without the entry's: %d", w.Code)
	}

	// It lasts the entry's hours from when it was given, checked against
	// the hours set now: a shorter time turns it away at once, a longer
	// one lets it in again.
	issued := now
	now = issued.Add(config.DefaultEntryHours*time.Hour - time.Minute)
	if w := serve(g, "GET", "/", both, nil); w.Code != 200 {
		t.Fatalf("before the end: %d", w.Code)
	}
	now = issued.Add(config.DefaultEntryHours*time.Hour + time.Second)
	fresh := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	if w := serve(g, "GET", "/", []*http.Cookie{fresh, bc}, nil); !isAsked(w) {
		t.Fatalf("after the end: %d", w.Code)
	}
	bc = basicCookie(t, serve(g, "GET", "/", []*http.Cookie{fresh}, basicHeader(gateBasic.User, rightPassword)))
	now = now.Add(2 * time.Hour)
	g.SetHours(1)
	fresh = entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	if w := serve(g, "GET", "/", []*http.Cookie{fresh, bc}, nil); !isAsked(w) {
		t.Fatalf("after shortening to an hour: %d", w.Code)
	}
	g.SetHours(3)
	if w := serve(g, "GET", "/", []*http.Cookie{fresh, bc}, nil); w.Code != 200 {
		t.Fatalf("after lengthening to three hours: %d", w.Code)
	}
}

// Cookies that are not the gate's own do not pass: tampered, from another
// installation, the entry's cookie under the Basic Auth cookie's name (and
// the other way round), or a website's planted next to the right one,
// which still counts.
func TestBasicCookieChecks(t *testing.T) {
	g, _, c := basicGate(t, nil)
	bc := basicCookie(t, serve(g, "GET", "/", []*http.Cookie{c}, basicHeader(gateBasic.User, rightPassword)))
	ts, sig, _ := strings.Cut(bc.Value, ".")
	for name, value := range map[string]string{
		"empty": "", "no signature": ts, "tampered time": "1." + sig, "tampered signature": ts + "." + strings.Repeat("A", len(sig)),
		"the entry's": c.Value,
	} {
		if w := serve(g, "GET", "/", []*http.Cookie{c, sentBasic(value)}, nil); !isAsked(w) {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := serve(g, "GET", "/", []*http.Cookie{sent(bc.Value)}, nil); !isHidden(w) {
		t.Errorf("Basic Auth's value as the entry cookie: %d", w.Code)
	}
	other := New([]byte("another key, another installation"), "secret-Entry_1", nil)
	other.SetBasic(gateBasic)
	other.SetBasicCheck((&fakeCheck{}).check)
	oc := entryCookie(t, serve(other, "GET", "/secret-Entry_1", nil, nil))
	foreign := basicCookie(t, serve(other, "GET", "/", []*http.Cookie{oc}, basicHeader(gateBasic.User, rightPassword)))
	if w := serve(g, "GET", "/", []*http.Cookie{c, sentBasic(foreign.Value)}, nil); !isAsked(w) {
		t.Errorf("another installation's: %d", w.Code)
	}
	if w := serve(g, "GET", "/", []*http.Cookie{c, sentBasic("planted"), bc}, nil); w.Code != 200 {
		t.Errorf("planted first: %d", w.Code)
	}
}

// New credentials make every cookie given before worthless at once: a new
// password (a new hash) for the same user name, or another user name.
// GrantBasic gives the browser that made the change a cookie for the new
// ones, or takes it away when Basic Auth is off.
func TestBasicChangeInvalidatesCookies(t *testing.T) {
	g, _, c := basicGate(t, nil)
	old := basicCookie(t, serve(g, "GET", "/", []*http.Cookie{c}, basicHeader(gateBasic.User, rightPassword)))
	for _, b := range []Basic{otherBasic, {User: "new-name", Hash: gateBasic.Hash}} {
		g.SetBasic(b)
		if g.BasicUser() != b.User {
			t.Fatalf("user %q", g.BasicUser())
		}
		if w := serve(g, "GET", "/", []*http.Cookie{c, old}, nil); !isAsked(w) {
			t.Fatalf("%+v: the old cookie: %d", b, w.Code)
		}
		w := httptest.NewRecorder()
		g.GrantBasic(w)
		granted := basicCookie(t, w)
		if granted.MaxAge != config.DefaultEntryHours*3600 {
			t.Fatalf("granted %+v", granted)
		}
		if w := serve(g, "GET", "/", []*http.Cookie{c, granted}, nil); w.Code != 200 {
			t.Fatalf("%+v: the granted cookie: %d", b, w.Code)
		}
		old = granted
	}
	g.SetBasic(Basic{})
	if g.BasicUser() != "" {
		t.Fatalf("off: %q", g.BasicUser())
	}
	if w := serve(g, "GET", "/", []*http.Cookie{c}, nil); w.Code != 200 {
		t.Fatalf("off: %d", w.Code)
	}
	w := httptest.NewRecorder()
	g.GrantBasic(w)
	if taken := basicCookie(t, w); taken.MaxAge >= 0 || taken.Value != "" {
		t.Fatalf("taken back: %+v", taken)
	}
	// On again, with the credentials of before: a new hash all the same
	// (internal/auth salts every one), so the old cookies stay worthless.
	g.SetBasic(gateBasic)
	if w := serve(g, "GET", "/", []*http.Cookie{c, old}, nil); !isAsked(w) {
		t.Fatalf("on again: %d", w.Code)
	}
}

// Requests to the API with a valid API token pass without Basic Auth,
// with or without the entry cookie, and the token is looked up once.
// Outside the API, or with a bad token, they are asked.
func TestBasicTokensPass(t *testing.T) {
	lookups := 0
	g, f, c := basicGate(t, func(r *http.Request) bool {
		lookups++
		return r.Header.Get("Authorization") == "Bearer good"
	})
	good := map[string]string{"Authorization": "Bearer good"}
	for _, cookies := range [][]*http.Cookie{nil, {c}} {
		for _, m := range []string{"GET", "POST"} {
			lookups = 0
			if w := serve(g, m, "/api/v1/system/overview", cookies, good); w.Code != 200 || basicCookieSet(w) {
				t.Fatalf("%s with %d cookies: %d", m, len(cookies), w.Code)
			}
			if lookups != 1 {
				t.Fatalf("%s with %d cookies: %d lookups", m, len(cookies), lookups)
			}
		}
	}
	if w := serve(g, "GET", "/", []*http.Cookie{c}, good); !isAsked(w) {
		t.Fatalf("a token outside the API: %d", w.Code)
	}
	if w := serve(g, "GET", "/api/v1/system/overview", []*http.Cookie{c}, map[string]string{"Authorization": "Bearer bad"}); !isAsked(w) {
		t.Fatalf("a bad token: %d", w.Code)
	}
	// Without an entry path the token is looked up by Basic Auth alone.
	g.Set("")
	lookups = 0
	if w := serve(g, "GET", "/api/v1/system/overview", nil, good); w.Code != 200 || lookups != 1 {
		t.Fatalf("no entry: %d, %d lookups", w.Code, lookups)
	}
	if f.calls != 0 {
		t.Fatalf("checked: %d", f.calls)
	}
}

// The update's health check (a GET of the metadata from this machine with
// the probe's User-Agent, through the entry) passes without Basic Auth; nothing else on
// the loopback does, and the metadata from anywhere else does not.
func TestBasicLetsTheHealthCheckThrough(t *testing.T) {
	g, _, c := basicGate(t, nil)
	entered := []*http.Cookie{c}
	for _, tc := range []struct {
		remote, local, method, target string
		pass                          bool
	}{
		{"127.0.0.1:40000", "", "GET", "/api/v1/meta", true},
		{"127.0.0.1:40000", "", "HEAD", "/api/v1/meta", false},
		{"127.8.9.10:40000", "", "GET", "/api/v1/meta", true},
		{"[::1]:40000", "", "GET", "/api/v1/meta", true},
		{"[::ffff:127.0.0.1]:40000", "", "GET", "/api/v1/meta", true},
		// A panel that listens on one address: the check comes from it.
		{"203.0.113.5:40000", "203.0.113.5:28443", "GET", "/api/v1/meta", true},
		{"[2001:db8::5]:40000", "[2001:db8::5]:28443", "GET", "/api/v1/meta", true},
		{"203.0.113.6:40000", "203.0.113.5:28443", "GET", "/api/v1/meta", false},
		{"192.0.2.1:40000", "", "GET", "/api/v1/meta", false},
		{"10.0.0.1:40000", "127.0.0.1:28443", "GET", "/api/v1/meta", false},
		{"127.0.0.1:40000", "", "POST", "/api/v1/meta", false},
		{"127.0.0.1:40000", "", "GET", "/api/v1/meta/", false},
		{"127.0.0.1:40000", "", "GET", "/api/v1/meta?x=1", false},
		{"127.0.0.1:40000", "", "GET", "/api/v1/auth/me", false},
		{"127.0.0.1:40000", "", "GET", "/api/v1/settings", false},
		{"127.0.0.1:40000", "", "GET", "/", false},
		{"127.0.0.1:40000", "", "GET", "/login", false},
		{"not an address", "", "GET", "/api/v1/meta", false},
	} {
		w := serveFrom(g, tc.remote, tc.local, tc.method, tc.target, entered)
		if tc.pass && (w.Code != 200 || basicCookieSet(w)) || !tc.pass && !isAsked(w) {
			t.Errorf("%s (at %s) %s %s: %d %v", tc.remote, tc.local, tc.method, tc.target, w.Code, w.Header())
		}
	}
}

// Without an entry path Basic Auth applies all the same: there is nothing
// to hide then.
func TestBasicWithoutEntry(t *testing.T) {
	g := New(testKey, "", nil)
	g.SetBasic(gateBasic)
	g.SetBasicCheck((&fakeCheck{}).check)
	if w := serve(g, "GET", "/", nil, nil); !isAsked(w) {
		t.Fatalf("no credentials: %d", w.Code)
	}
	w := serve(g, "GET", "/", nil, basicHeader(gateBasic.User, rightPassword))
	if w.Code != 200 {
		t.Fatalf("right credentials: %d", w.Code)
	}
	if w := serve(g, "GET", "/api/v1/auth/me", []*http.Cookie{basicCookie(t, w)}, nil); w.Code != 200 {
		t.Fatalf("the cookie: %d", w.Code)
	}
}

// Until the panel says how to check credentials, none pass.
func TestBasicWithoutCheckRefuses(t *testing.T) {
	g := New(testKey, "secret-Entry_1", nil)
	g.SetBasic(gateBasic)
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	if w := serve(g, "GET", "/", []*http.Cookie{c}, basicHeader(gateBasic.User, rightPassword)); !isAsked(w) {
		t.Fatalf("no check: %d", w.Code)
	}
}

// A sign-in renews the Basic Auth cookie of a browser that came in with a
// valid one (Renew), as it does the entry's; PassedBasic tells whether a
// request had one.
func TestBasicRenew(t *testing.T) {
	g, _, _ := basicGate(t, nil)
	now := time.Unix(1_800_000_000, 0)
	g.now = func() time.Time { return now }
	c := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	bc := basicCookie(t, serve(g, "GET", "/", []*http.Cookie{c}, basicHeader(gateBasic.User, rightPassword)))
	renew := func(cookies ...*http.Cookie) (*httptest.ResponseRecorder, bool) {
		r := httptest.NewRequest("POST", "/api/v1/auth/login", nil)
		for _, k := range cookies {
			r.AddCookie(k)
		}
		w := httptest.NewRecorder()
		passed := g.PassedBasic(r)
		g.Renew(w, r)
		return w, passed
	}
	now = now.Add(11 * time.Hour)
	w, passed := renew(c, bc)
	if !passed {
		t.Fatal("PassedBasic with the cookie")
	}
	renewed := basicCookie(t, w)
	if renewed.Value == bc.Value || renewed.MaxAge != config.DefaultEntryHours*3600 {
		t.Fatalf("renewed %+v", renewed)
	}
	now = now.Add(2 * time.Hour)
	entryAgain := entryCookie(t, serve(g, "GET", "/secret-Entry_1", nil, nil))
	if w := serve(g, "GET", "/", []*http.Cookie{entryAgain, bc}, nil); !isAsked(w) {
		t.Fatalf("the old cookie: %d", w.Code)
	}
	if w := serve(g, "GET", "/", []*http.Cookie{entryAgain, renewed}, nil); w.Code != 200 {
		t.Fatalf("the renewed cookie: %d", w.Code)
	}
	for name, cookies := range map[string][]*http.Cookie{
		"none": {entryAgain}, "expired": {entryAgain, bc}, "forged": {entryAgain, sentBasic("1800000000.forged")},
	} {
		w, passed := renew(cookies...)
		if passed || basicCookieSet(w) {
			t.Errorf("%s: passed %v, %v", name, passed, w.Header())
		}
	}
	g.SetBasic(Basic{})
	if w, passed := renew(entryAgain, renewed); passed || basicCookieSet(w) {
		t.Fatalf("off: passed %v, %v", passed, w.Header())
	}
}

// The gate follows Basic Auth in the configuration file: cairn basic-auth
// off (through the helper, which replaces the file) takes effect without
// a restart; a file that does not load keeps it as it is.
func TestWatchFollowsBasicAuth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	write := func(security string) {
		t.Helper()
		tmp := path + ".new"
		if err := os.WriteFile(tmp, []byte("[server]\nlisten = \"0.0.0.0:28443\"\n[security]\nentry = \"first-entry\"\n"+security), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}
	on := "basic_auth_user = \"" + gateBasic.User + "\"\nbasic_auth_hash = '" + gateBasic.Hash + "'\n"
	write("")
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
		for g.BasicUser() != want {
			if time.Now().After(deadline) {
				t.Fatalf("user %q, want %q", g.BasicUser(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	write(on)
	wait(gateBasic.User)
	// A user name without a hash: the file is not taken.
	write("basic_auth_user = \"someone\"\n")
	time.Sleep(100 * time.Millisecond)
	if g.BasicUser() != gateBasic.User {
		t.Fatalf("took an invalid file: %q", g.BasicUser())
	}
	write("")
	wait("")
	if g.Path() != "first-entry" {
		t.Fatalf("entry %q", g.Path())
	}
}
