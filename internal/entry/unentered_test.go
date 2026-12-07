// SPDX-License-Identifier: AGPL-3.0-only

package entry

import (
	"bytes"
	"crypto/tls"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// syncBuffer is a log both the server and the test touch.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// panelServer is the gate as cairn-web puts it together (Recover outside,
// the gate, the panel's headers through SetHeaders, the style from a
// setting read on every request), over TLS on a real listener. Its logs,
// the handlers' and net/http's, go to the returned buffer.
type panelServer struct {
	*httptest.Server
	gate  *Gate
	style atomic.Value
	logs  *syncBuffer
}

const goodToken = "Bearer cairn_good"

func startPanel(t *testing.T, h2 bool) *panelServer {
	t.Helper()
	p := &panelServer{logs: &syncBuffer{}}
	p.style.Store(StyleNginx)
	p.gate = New(testKey, "secret-Entry_1", func(r *http.Request) bool { return r.Header.Get("Authorization") == goodToken })
	p.gate.SetHeaders(api.SetSecurityHeaders)
	p.gate.SetUnentered(func() string { return p.style.Load().(string) })
	logger := slog.New(slog.NewTextHandler(p.logs, nil))
	p.Server = httptest.NewUnstartedServer(api.Recover(logger, p.gate.Handler(panel)))
	p.Config.ErrorLog = log.New(p.logs, "", 0)
	p.Config.DisableGeneralOptionsHandler = true
	p.EnableHTTP2 = h2
	p.StartTLS()
	t.Cleanup(p.Close)
	return p
}

// raw sends req over a new HTTP/1.1 TLS connection and returns all the
// server sends until it closes the connection.
func (p *panelServer) raw(t *testing.T, req string) ([]byte, error) {
	t.Helper()
	conn, err := tls.Dial("tcp", p.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}) //nolint:gosec // the test server's certificate
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	return io.ReadAll(conn)
}

var dateLine = regexp.MustCompile(`(?m)^Date: (Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d\d (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{4} \d\d:\d\d:\d\d GMT\r$`)

// masked puts "Date: *" for the one Date line of an answer.
func masked(t *testing.T, b []byte) string {
	t.Helper()
	if n := len(dateLine.FindAllIndex(b, -1)); n != 1 {
		t.Fatalf("%d well-formed Date lines in %q", n, b)
	}
	return dateLine.ReplaceAllString(string(b), "Date: *\r")
}

// realNginx is an answer of a real nginx, captured once (testdata,
// README.md there), its Date masked as masked masks it.
func realNginx(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "nginx-"+name+".raw"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// realNginxBody is the body of nginx's 404, from the captured answer.
var realNginxBody = sync.OnceValue(func() string {
	b, err := os.ReadFile(filepath.Join("testdata", "nginx-get.raw"))
	if err != nil {
		panic(err)
	}
	_, body, ok := strings.Cut(string(b), "\r\n\r\n")
	if !ok {
		panic("testdata/nginx-get.raw has no body")
	}
	return body
})

// closing is a captured answer where nginx kept the connection, as the
// gate gives it: the one deliberate difference is that the gate closes
// every connection after its answer, and says so (net/http cannot take
// back a connection it gave away, and the next request on it might come
// through the entry).
func closing(t *testing.T, answer string) string {
	t.Helper()
	if !strings.Contains(answer, "\r\nConnection: keep-alive\r\n") {
		t.Fatalf("not a keep-alive answer: %q", answer)
	}
	return strings.Replace(answer, "\r\nConnection: keep-alive\r\n", "\r\nConnection: close\r\n", 1)
}

// The answers of Go's own style over HTTP/1.1, byte for byte (Date masked).
var (
	// plainHead answers a request that asked to close the connection
	// (otherwise Go keeps it open and adds no Connection header).
	plainHead = "HTTP/1.1 404 Not Found\r\n" +
		"Cache-Control: no-store\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Date: *\r\n" +
		"Content-Length: 19\r\n" +
		"Connection: close\r\n" +
		"\r\n"
)

// unenteredRequests are requests that did not come through the entry:
// every one gets the same answer.
func unenteredRequests() map[string]string {
	h := "Host: panel.example\r\nUser-Agent: probe/1.0\r\nAccept: */*\r\n"
	return map[string]string{
		"GET /":  "GET / HTTP/1.1\r\n" + h + "\r\n",
		"HEAD /": "HEAD / HTTP/1.1\r\n" + h + "\r\n",
		// The requests of test/vm/security.sh that differ from the others.
		"HEAD /login, short":   "HEAD /login HTTP/1.1\r\nHost: x\r\n\r\n",
		"POST, two bytes":      "POST /api/v1/auth/login HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}",
		"GET / HTTP/1.0":       "GET / HTTP/1.0\r\n\r\n",
		"POST sign-in":         "POST /api/v1/auth/login HTTP/1.1\r\n" + h + "Content-Type: application/json\r\nContent-Length: 34\r\n\r\n{\"username\":\"a\",\"password\":\"b12\"}\n",
		"long path":            "GET /" + strings.Repeat("a/", 2000) + "x?y=" + strings.Repeat("z", 500) + " HTTP/1.1\r\n" + h + "\r\n",
		"API":                  "GET /api/v1/meta HTTP/1.1\r\n" + h + "\r\n",
		"API, invalid token":   "GET /api/v1/system/overview HTTP/1.1\r\n" + h + "Authorization: Bearer cairn_bad\r\n\r\n",
		"valid token, not API": "GET / HTTP/1.1\r\n" + h + "Authorization: " + goodToken + "\r\n\r\n",
		"asset":                "GET /assets/index-3f2a1b.js HTTP/1.1\r\n" + h + "\r\n",
		"theme script":         "GET /theme-boot.js HTTP/1.1\r\n" + h + "\r\n",
		"icon":                 "GET /favicon.svg HTTP/1.1\r\n" + h + "\r\n",
		"bad entry cookie":     "GET / HTTP/1.1\r\n" + h + "Cookie: " + CookieName + "=1.x\r\n\r\n",
		"POST at the entry":    "POST /secret-Entry_1 HTTP/1.1\r\n" + h + "Content-Length: 0\r\n\r\n",
		"WebSocket at the entry": "GET /secret-Entry_1 HTTP/1.1\r\n" + h + "Connection: Upgrade\r\nUpgrade: websocket\r\n" +
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n",
		"OPTIONS *": "OPTIONS * HTTP/1.1\r\n" + h + "\r\n",
	}
}

// Byte for byte, the unentered answer of each style over HTTP/1.1, for
// every method and path: nginx's 404 (written on the connection, then
// closed), Go's own 404 text, or nothing at all.
func TestUnenteredOverHTTP1(t *testing.T) {
	p := startPanel(t, false)
	for _, style := range Styles {
		p.style.Store(style)
		for name, req := range unenteredRequests() {
			head := strings.HasPrefix(req, "HEAD ")
			if style == StylePlain {
				// Go keeps the connection: ask it to close it.
				req = strings.Replace(req, "\r\n\r\n", "\r\nConnection: close\r\n\r\n", 1)
			}
			got, err := p.raw(t, req)
			switch style {
			case StyleNginx:
				// nginx said "Connection: close" when it was captured
				// because the request asked for it; the gate always
				// does (see closing).
				want := realNginx(t, "get")
				if head {
					want = realNginx(t, "head")
				}
				if err != nil || masked(t, got) != want {
					t.Errorf("%s %s: %v\n%q\nwant\n%q", style, name, err, got, want)
				}
			case StylePlain:
				want := plainHead
				if !head {
					want += PlainNotFound
				}
				if strings.HasSuffix(name, "HTTP/1.0") {
					// Go answers HTTP/1.0 in HTTP/1.0 and closes without
					// saying so.
					want = strings.Replace(strings.Replace(want, "HTTP/1.1 ", "HTTP/1.0 ", 1), "Connection: close\r\n", "", 1)
				}
				if err != nil || masked(t, got) != want {
					t.Errorf("%s %s: %v\n%q\nwant\n%q", style, name, err, got, want)
				}
			case StyleClose:
				if len(got) != 0 {
					t.Errorf("%s %s: %q", style, name, got)
				}
			}
		}
	}
	// No log of a panic or of anything else: the close style is not a
	// crash, and none of these is an error.
	if logs := p.logs.String(); logs != "" {
		t.Fatalf("logs: %s", logs)
	}
}

// missingPanelHeaders reports which of the panel's security headers h lacks.
func missingPanelHeaders(h http.Header) []string {
	var missing []string
	for _, k := range api.SecurityHeaderNames {
		if h.Get(k) == "" {
			missing = append(missing, k)
		}
	}
	return missing
}

// The unentered answers have none of the panel's headers, whatever the
// style; the answers past the gate have all of them, as before: the
// panel's own pages, an API token's, the entry's redirect and Basic
// Auth's 401, and the update's health check from this machine.
func TestPanelHeadersOnlyPastTheGate(t *testing.T) {
	p := startPanel(t, false)
	c := p.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	type answer struct {
		StatusCode int
		Header     http.Header
		cookies    []*http.Cookie
	}
	get := func(target string, header ...string) answer {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, p.URL+target, nil)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		_, _ = io.Copy(io.Discard, res.Body)
		return answer{StatusCode: res.StatusCode, Header: res.Header, cookies: res.Cookies()}
	}
	for _, style := range []string{StyleNginx, StylePlain} {
		p.style.Store(style)
		res := get("/api/v1/meta")
		if res.StatusCode != http.StatusNotFound || len(missingPanelHeaders(res.Header)) != len(api.SecurityHeaderNames) ||
			res.Header.Get("Set-Cookie") != "" {
			t.Fatalf("%s: %d %v", style, res.StatusCode, res.Header)
		}
	}
	p.style.Store(StyleNginx)

	// The entry: a redirect with the panel's headers and the cookie.
	res := get("/secret-Entry_1")
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/" || len(missingPanelHeaders(res.Header)) != 0 {
		t.Fatalf("the entry: %d %v", res.StatusCode, res.Header)
	}
	var cookie *http.Cookie
	for _, k := range res.cookies {
		if k.Name == CookieName {
			cookie = k
		}
	}
	if cookie == nil {
		t.Fatalf("no entry cookie: %v", res.Header)
	}
	entered := CookieName + "=" + cookie.Value
	if res := get("/", "Cookie", entered); res.StatusCode != 200 || len(missingPanelHeaders(res.Header)) != 0 || res.Header.Get("Server") != "" {
		t.Fatalf("with the cookie: %d %v", res.StatusCode, res.Header)
	}
	if res := get("/api/v1/system/overview", "Authorization", goodToken); res.StatusCode != 200 || len(missingPanelHeaders(res.Header)) != 0 {
		t.Fatalf("with a token: %d %v", res.StatusCode, res.Header)
	}

	// Basic Auth behind the entry: its 401 has the panel's headers; the
	// health check of the metadata from this machine (the probe's exact
	// request, see healthCheck) passes with them.
	p.gate.SetBasic(gateBasic)
	p.gate.SetBasicCheck(func(*http.Request, string, string, Basic) bool { return false })
	if res := get("/", "Cookie", entered); res.StatusCode != http.StatusUnauthorized || len(missingPanelHeaders(res.Header)) != 0 ||
		res.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("Basic Auth: %d %v", res.StatusCode, res.Header)
	}
	if res := get("/api/v1/meta", "Cookie", entered, "User-Agent", HealthCheckAgent); res.StatusCode != 200 || len(missingPanelHeaders(res.Header)) != 0 {
		t.Fatalf("the health check from the loopback: %d %v", res.StatusCode, res.Header)
	}
	// Without the entry's cookie, Basic Auth or not: the unentered answer.
	if res := get("/api/v1/meta"); res.StatusCode != http.StatusNotFound || res.Header.Get("Server") != "nginx" ||
		res.Header.Get("WWW-Authenticate") != "" || len(missingPanelHeaders(res.Header)) != len(api.SecurityHeaderNames) {
		t.Fatalf("Basic Auth without the entry: %d %v", res.StatusCode, res.Header)
	}
}

// The style is read on every request: a change applies to the next one,
// without a restart.
func TestUnenteredStyleChangesAtOnce(t *testing.T) {
	p := startPanel(t, false)
	req := "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
	got, _ := p.raw(t, req)
	if !bytes.Contains(got, []byte("Server: nginx\r\n")) {
		t.Fatalf("nginx: %q", got)
	}
	p.style.Store(StylePlain)
	if got, _ := p.raw(t, req); !bytes.HasSuffix(got, []byte("\r\n\r\n"+PlainNotFound)) {
		t.Fatalf("plain: %q", got)
	}
	p.style.Store(StyleClose)
	if got, _ := p.raw(t, req); len(got) != 0 {
		t.Fatalf("close: %q", got)
	}
	// A value the gate does not know is the default.
	p.style.Store("bogus")
	if got, _ := p.raw(t, req); !bytes.Contains(got, []byte("Server: nginx\r\n")) {
		t.Fatalf("unknown style: %q", got)
	}
	// So is no setting at all.
	p.gate.SetUnentered(nil)
	if got, _ := p.raw(t, req); !bytes.Contains(got, []byte("Server: nginx\r\n")) {
		t.Fatalf("no setting: %q", got)
	}
}

// Over HTTP/2: the same status, headers and body through the writer (the
// header names in lower case on the wire, as HTTP/2 has them, without
// Connection); "close" resets the stream, and nothing is logged.
func TestUnenteredOverHTTP2(t *testing.T) {
	p := startPanel(t, true)
	c := p.Client()
	type answer struct {
		StatusCode int
		Header     http.Header
	}
	do := func(method string) (answer, []byte, error) {
		t.Helper()
		req, _ := http.NewRequest(method, p.URL+"/api/v1/system/overview", nil)
		req.Header.Set("Authorization", "Bearer cairn_bad")
		res, err := c.Do(req)
		if err != nil {
			return answer{}, nil, err
		}
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		if res.ProtoMajor != 2 {
			t.Fatalf("%s: %s", method, res.Proto)
		}
		return answer{StatusCode: res.StatusCode, Header: res.Header}, body, err
	}
	keys := func(h http.Header) []string {
		var k []string
		for name := range h {
			k = append(k, name)
		}
		slices.Sort(k)
		return k
	}
	for _, style := range Styles {
		p.style.Store(style)
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
			res, body, err := do(method)
			switch style {
			case StyleNginx:
				want := realNginxBody()
				if method == http.MethodHead {
					want = ""
				}
				if err != nil || res.StatusCode != 404 || string(body) != want ||
					!slices.Equal(keys(res.Header), []string{"Content-Length", "Content-Type", "Date", "Server"}) ||
					res.Header.Get("Server") != "nginx" || res.Header.Get("Content-Type") != "text/html" || res.Header.Get("Content-Length") != "146" ||
					!dateLine.MatchString("Date: "+res.Header.Get("Date")+"\r") {
					t.Errorf("%s %s: %v %v %q", style, method, err, res, body)
				}
			case StylePlain:
				want := PlainNotFound
				if method == http.MethodHead {
					want = ""
				}
				if err != nil || res.StatusCode != 404 || string(body) != want ||
					!slices.Equal(keys(res.Header), []string{"Cache-Control", "Content-Length", "Content-Type", "Date"}) {
					t.Errorf("%s %s: %v %v %q", style, method, err, res, body)
				}
			case StyleClose:
				if err == nil || !strings.Contains(err.Error(), "INTERNAL_ERROR") {
					t.Errorf("%s %s: not reset: %v %v", style, method, err, res)
				}
			}
		}
	}
	if logs := p.logs.String(); logs != "" {
		t.Fatalf("logs: %s", logs)
	}
}

// Recover lets the close style's abort through to net/http: no logged
// crash, no 500 written instead.
func TestRecoverLetsTheAbortThrough(t *testing.T) {
	var logs bytes.Buffer
	h := api.Recover(slog.New(slog.NewTextHandler(&logs, nil)), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Unentered(w, r, StyleClose)
	}))
	w := httptest.NewRecorder()
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler { //nolint:errorlint // the sentinel itself, as net/http compares it
				t.Fatalf("recovered %v", v)
			}
		}()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if logs.Len() != 0 || w.Code != 200 || w.Body.Len() != 0 || len(w.Header()) != 0 {
		t.Fatalf("logged %q, wrote %d %v %q", logs.String(), w.Code, w.Header(), w.Body.String())
	}
}

// The setting's options are the gate's styles, its default the gate's
// default.
func TestStylesAreTheSettingsOptions(t *testing.T) {
	d, ok := secset.Panel().Def(secset.UnenteredResponse)
	if !ok || d.Kind != secset.KindEnum || d.Group != secset.GroupAccess || !slices.Equal(d.Options, Styles) || d.Default != Styles[0] {
		t.Fatalf("%+v", d)
	}
}

// A request body still on its way does not keep the nginx answer from
// the client: the body is read before the answer, and the connection
// closed only after the client has had it.
func TestNginxAnswerReachesAnUploadingClient(t *testing.T) {
	p := startPanel(t, false)
	conn, err := tls.Dial("tcp", p.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}) //nolint:gosec // the test server's certificate
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	body := strings.Repeat("x", 48<<10)
	go func() {
		_, _ = io.WriteString(conn, "POST /upload HTTP/1.1\r\nHost: x\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n")
		for i := 0; i < len(body); i += 4096 {
			_, _ = io.WriteString(conn, body[i:i+4096])
			time.Sleep(5 * time.Millisecond)
		}
	}()
	got, err := io.ReadAll(conn)
	if err != nil || masked(t, got) != realNginx(t, "get") {
		t.Fatalf("%v %q", err, got)
	}
}

// timedRaw is raw, with the time it took the server to answer and close.
func (p *panelServer) timedRaw(t *testing.T, req string) (string, time.Duration) {
	t.Helper()
	t0 := time.Now()
	got, err := p.raw(t, req)
	if err != nil {
		t.Fatalf("%q: %v (%q)", req, err, got)
	}
	return masked(t, got), time.Since(t0)
}

// fast is well under a second: nothing waited for a body, or for a
// timeout.
const fast = 500 * time.Millisecond

// The nginx style against the captured answers of a real nginx (testdata),
// request for request, byte for byte but the Date. Requests whose body is
// declared but never sent (Content-Length, chunked, Expect:
// 100-continue) are answered at once, as nginx does, and never with Go's
// "100 Continue" first. The one deliberate difference, stated per answer:
// where nginx keeps the connection, the gate closes it (closing).
func TestUnenteredMatchesRealNginx(t *testing.T) {
	if NginxNotFound != realNginxBody() {
		t.Fatalf("NginxNotFound is not nginx's page:\n%q\n%q", NginxNotFound, realNginxBody())
	}
	p := startPanel(t, false)
	for _, tc := range []struct {
		name, req   string
		keptByNginx bool
	}{
		{"get", "GET /x HTTP/1.1\r\nHost: probe\r\nConnection: close\r\n\r\n", false},
		{"head", "HEAD /x HTTP/1.1\r\nHost: probe\r\nConnection: close\r\n\r\n", false},
		{"post", "POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 3\r\nConnection: close\r\n\r\nabc", false},
		{"http10", "GET /x HTTP/1.0\r\n\r\n", false},
		{"expect", "POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 10\r\nExpect: 100-continue\r\n\r\n", true},
		{"nobody", "POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 100\r\n\r\n", true},
		{"chunked", "POST /x HTTP/1.1\r\nHost: probe\r\nTransfer-Encoding: chunked\r\n\r\n", true},
	} {
		want := realNginx(t, tc.name)
		if tc.keptByNginx {
			want = closing(t, want)
		}
		got, took := p.timedRaw(t, tc.req)
		if got != want {
			t.Errorf("%s:\n%q\nwant\n%q", tc.name, got, want)
		}
		if took > fast {
			t.Errorf("%s: answered and closed after %v", tc.name, took)
		}
	}
	if logs := p.logs.String(); logs != "" {
		t.Fatalf("logs: %s", logs)
	}
}

// Over HTTP/2 the body is never read either: a request whose body never
// comes is answered at once.
func TestUnenteredDoesNotWaitForABodyOverHTTP2(t *testing.T) {
	p := startPanel(t, true)
	for _, style := range []string{StyleNginx, StylePlain} {
		p.style.Store(style)
		body, never := io.Pipe()
		req, _ := http.NewRequest(http.MethodPost, p.URL+"/api/v1/auth/login", body)
		req.ContentLength = 100
		t0 := time.Now()
		res, err := p.Client().Do(req)
		took := time.Since(t0)
		_ = never.Close()
		if err != nil {
			t.Fatalf("%s: %v", style, err)
		}
		_ = res.Body.Close()
		if res.ProtoMajor != 2 || res.StatusCode != http.StatusNotFound || took > fast {
			t.Fatalf("%s: %s %d after %v", style, res.Proto, res.StatusCode, took)
		}
	}
}

// The plain style answers a request whose body never comes at once too
// (net/http would otherwise wait for it before writing the answer, for
// good), and closes the connection after the answer.
func TestPlainDoesNotWaitForABody(t *testing.T) {
	p := startPanel(t, false)
	p.style.Store(StylePlain)
	for _, req := range []string{
		"POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 100\r\n\r\n",
		"POST /x HTTP/1.1\r\nHost: probe\r\nTransfer-Encoding: chunked\r\n\r\n",
		"POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 10\r\nExpect: 100-continue\r\n\r\n",
	} {
		got, took := p.timedRaw(t, req)
		if !strings.HasPrefix(got, "HTTP/1.1 404 Not Found\r\n") || !strings.HasSuffix(got, "\r\n\r\n"+PlainNotFound) ||
			!strings.Contains(got, "\r\nConnection: close\r\n") || strings.Contains(got, "100 Continue") || took > fast {
			t.Errorf("%q: after %v:\n%q", req, took, got)
		}
	}
}

// A panic in the gate's own decision (here the token's check) gives the
// unentered answer of the style in force and one error in the log, with
// the stack: never the panel's JSON error. A panic past the gate is
// Recover's 500 with the panel's headers, as before.
func TestPanicInTheGate(t *testing.T) {
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	g := New(testKey, "secret-Entry_1", func(*http.Request) bool { panic("token store gone") })
	g.SetHeaders(api.SetSecurityHeaders)
	g.SetLogger(logger)
	var style atomic.Value
	style.Store(StyleNginx)
	g.SetUnentered(func() string { return style.Load().(string) })
	boom := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("handler broke") })
	srv := httptest.NewUnstartedServer(api.Recover(logger, g.Handler(boom)))
	srv.Config.ErrorLog = log.New(&logs, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	p := &panelServer{Server: srv, gate: g, logs: &logs}

	got, took := p.timedRaw(t, "GET /api/v1/system/overview HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer cairn_x\r\n\r\n")
	if got != realNginx(t, "get") || took > fast {
		t.Fatalf("after %v:\n%q", took, got)
	}
	l := logs.String()
	if strings.Count(l, "panic in the entry gate") != 1 || !strings.Contains(l, "level=ERROR") ||
		!strings.Contains(l, "token store gone") || !strings.Contains(l, "goroutine") ||
		strings.Contains(l, "panic serving request") || strings.Contains(l, "/api/v1/system/overview") {
		t.Fatalf("logs: %s", l)
	}
	style.Store(StylePlain)
	if got, _ := p.timedRaw(t, "GET /api/x HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer cairn_x\r\nConnection: close\r\n\r\n"); !strings.HasSuffix(got, "\r\n\r\n"+PlainNotFound) ||
		strings.Contains(got, "Content-Security-Policy") {
		t.Fatalf("plain: %q", got)
	}

	// Past the gate (no entry: everything passes, the token is not looked
	// at): Recover's 500, with the panel's headers.
	g.Set("")
	res, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), "internal.error") || len(missingPanelHeaders(res.Header)) != 0 {
		t.Fatalf("past the gate: %d %v %s", res.StatusCode, res.Header, body)
	}
}
