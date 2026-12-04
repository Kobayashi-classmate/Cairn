// SPDX-License-Identifier: AGPL-3.0-only

// Package entry hides the panel behind its secret entry path (security.entry
// in the configuration). With an entry set, cairn-web answers a browser only
// once it has opened https://<panel>/<entry>: that address gives it the entry
// cookie and sends it on to the panel. Every other request without the
// cookie gets an answer that says nothing about what answers, the API's
// metadata and the web UI's files included, so that a scanner that finds the
// port cannot tell it is a panel: by default the 404 of an nginx with no
// site, without any of the panel's headers (see Unentered and
// SetUnentered). Scripts with an API token need no cookie.
//
// The cookie is a MAC over the entry and the time it was issued, under a key
// derived from the installation's master key: changing the entry makes every
// cookie given out before worthless at once, and nothing is stored. It lets
// its browser in for the configured number of hours (security.entry_hours)
// from when it was issued, not from when it was last used: opening the entry
// path again, or signing in, gives a new one.
//
// Behind the entry, HTTP Basic Auth can ask a browser for a user name and
// password before the panel's own sign-in (security.basic_auth_user and
// basic_auth_hash; see SetBasic). Only a browser past the entry is asked:
// one without its cookie still gets the unentered answer, never a 401 that
// would give the panel away. Once a browser's credentials were right, it gets a
// cookie of its own, a MAC over the user name and the password's hash
// (which changes with every new password) and the time it was issued,
// that lets it in for the entry's hours without the password being
// checked again. Requests with a valid API token and the update's health
// check of the metadata from this machine pass without it.
package entry

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
)

const (
	// CookieName uses the __Host- prefix like the panel's other cookies:
	// Secure, Path=/ and no Domain are enforced by the browser.
	CookieName = "__Host-cairn_entry"
	// skew tolerates a clock that was set back a little since the cookie
	// was issued.
	skew = 5 * time.Minute
	// MACPurpose names the key the cookies are signed with: pass it to
	// secrets.Box.MACKey for New's key.
	MACPurpose = "entry-cookie"
	// BasicCookieName is the cookie of a browser that passed Basic Auth.
	BasicCookieName = "__Host-cairn_basic"
	// basicRealm is what a browser's prompt says the credentials are for:
	// nothing that tells what answers.
	basicRealm = "Restricted"
	// UnauthorizedBody is the body of Basic Auth's 401: plain text, which
	// the web UI tells apart from the API's own 401s (JSON).
	UnauthorizedBody = "401 Unauthorized\n"
	// metaPath is the API's metadata, which the update's health check asks
	// for from this machine (internal/helper: panelProbe).
	metaPath = "/api/v1/meta"
)

// Basic is HTTP Basic Auth's user name and the argon2id hash of its
// password (internal/auth); the zero value is off.
type Basic struct {
	User string
	Hash string
}

// On reports whether Basic Auth is on.
func (b Basic) On() bool { return b.User != "" && b.Hash != "" }

// BasicCheck checks the credentials of a request that sent them with Basic
// Auth against want (see SetBasicCheck): user and password are what the
// request sent. It throttles the client before it computes any hash, and
// reports whether the request may pass.
type BasicCheck func(r *http.Request, user, password string, want Basic) bool

// Gate is the entry check in front of every handler of cairn-web.
type Gate struct {
	key []byte
	// tokenOK reports whether a request authenticates with a valid API
	// token; such requests to the API pass without the cookie.
	tokenOK func(*http.Request) bool
	now     func() time.Time

	mu   sync.RWMutex
	path string
	// sum is the SHA-256 of path: request paths are compared by their
	// hash, in constant time, so that how fast a 404 comes says nothing
	// about how much of the entry a guess got right.
	sum [sha256.Size]byte
	// hours is how long a cookie lets its browser in after it was issued.
	hours int
	// basic is Basic Auth behind the entry, off when zero; check checks
	// the credentials a request sends (nil refuses them all).
	basic Basic
	check BasicCheck
	// gen counts the changes of path, hours and basic (see Watch).
	gen uint64
	// headers sets the panel's own headers on an answer to a request the
	// gate lets through (or answers knowing the entry: its redirect, the
	// Basic Auth 401); style says how to answer the others (Unentered).
	// Either may be nil: no headers, the default style.
	headers func(http.Header)
	style   func() string
	// log hears of a panic in the gate (SetLogger; nil: slog's default).
	log *slog.Logger
	// refuse says whether a request is refused before anything else
	// (SetRefuse; nil refuses nothing).
	refuse func(*http.Request) bool
}

// state is what the gate checks a request against.
type state struct {
	path  string
	sum   [sha256.Size]byte
	hours int
	basic Basic
}

// lifetime is how long a cookie issued under st lets its browser in.
func (st state) lifetime() time.Duration { return time.Duration(st.hours) * time.Hour }

// New returns a gate for the entry path ("" lets everything through) whose
// cookies last config.DefaultEntryHours until SetHours says otherwise. key
// signs the cookies (secrets.Box.MACKey(MACPurpose)); tokenOK, which may be
// nil, recognizes requests with a valid API token.
func New(key []byte, path string, tokenOK func(*http.Request) bool) *Gate {
	g := &Gate{key: key, tokenOK: tokenOK, now: time.Now, hours: config.DefaultEntryHours}
	g.Set(path)
	return g
}

// Path returns the current entry path, "" when there is none.
func (g *Gate) Path() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.path
}

// Hours returns how long a browser keeps access after opening the entry.
func (g *Gate) Hours() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.hours
}

// Set changes the entry path at once: from now on only the new path gives
// cookies, and only cookies for it are accepted.
func (g *Gate) Set(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.setLocked(path, g.hours)
}

// SetHours changes how long a browser keeps access after opening the entry
// (config.ValidEntryHours; other values are ignored). It applies to the
// cookies given out before too: their age is checked against it, so that a
// shorter time turns older cookies away at once.
func (g *Gate) SetHours(hours int) {
	if !config.ValidEntryHours(hours) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.setLocked(g.path, hours)
}

// SetBasic changes Basic Auth's credentials at once (the zero Basic turns
// it off): from now on only they are accepted, and only the cookies given
// for them, which every new password hash makes worthless.
func (g *Gate) SetBasic(b Basic) {
	if !b.On() {
		b = Basic{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.basic = b
	g.gen++
}

// BasicUser returns Basic Auth's user name, "" when it is off.
func (g *Gate) BasicUser() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.basic.User
}

// SetBasicCheck sets what checks the credentials a request sends with
// Basic Auth. Until it is set, every request is asked for them again.
func (g *Gate) SetBasicCheck(c BasicCheck) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.check = c
}

// SetHeaders sets what puts the panel's own headers (its security
// headers) on the answers that pass the gate, the entry's redirect and
// Basic Auth's 401 included. The unentered answer never gets them: they
// would tell the panel apart from whatever it pretends to be.
func (g *Gate) SetHeaders(f func(http.Header)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.headers = f
}

// SetUnentered sets what tells the style of the answer to a request that
// did not come through the entry (StyleNginx, StylePlain, StyleClose; see
// Unentered). It is asked on every such request, so that a change of the
// setting applies to the next one. Until it is set, and for a value it
// does not know, the answer is StyleNginx.
func (g *Gate) SetUnentered(f func() string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.style = f
}

// SetLogger sets where a panic in the gate is logged.
func (g *Gate) SetLogger(log *slog.Logger) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.log = log
}

// SetRefuse sets what tells whether a request is refused before the gate
// looks at anything else: the entry path, its cookie, an API token, Basic
// Auth. A refused request gets the unentered answer of the current style,
// whatever its path: intrusion prevention's bans of the panel, enforced by
// the panel itself for clients behind a trusted proxy (whose packets come
// from the proxy, which is never banned). The function is asked on every
// request and must be quick; nil refuses nothing.
func (g *Gate) SetRefuse(f func(*http.Request) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse = f
}

// Outcome is what the gate did with a request, for whoever put it in the
// request's context (WithOutcome) and looks at it once the answer is
// done: core.Chain writes a line to the log for a request that got the
// unentered answer, for intrusion prevention to count.
type Outcome struct {
	// Unentered: the request got the unentered answer because it did not
	// come through the entry path (one is set), nor with a valid API
	// token; its path may be a guess at the entry.
	Unentered bool
	// Refused: the request got the unentered answer because SetRefuse's
	// function refused it.
	Refused bool
}

type outcomeKey struct{}

// WithOutcome returns r with an Outcome the gate fills in.
func WithOutcome(r *http.Request) (*http.Request, *Outcome) {
	o := &Outcome{}
	return r.WithContext(context.WithValue(r.Context(), outcomeKey{}, o)), o
}

// outcomeOf is the request's Outcome, or one nobody reads.
func outcomeOf(r *http.Request) *Outcome {
	if o, ok := r.Context().Value(outcomeKey{}).(*Outcome); ok {
		return o
	}
	return &Outcome{}
}

// answers is what the gate answers with besides the panel.
type answers struct {
	headers func(http.Header)
	style   func() string
	log     *slog.Logger
	refuse  func(*http.Request) bool
}

func (g *Gate) answers() answers {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return answers{headers: g.headers, style: g.style, log: g.log, refuse: g.refuse}
}

func (a answers) logger() *slog.Logger {
	if a.log != nil {
		return a.log
	}
	return slog.Default()
}

// panel puts the panel's headers on an answer.
func (a answers) panel(w http.ResponseWriter) {
	if a.headers != nil {
		a.headers(w.Header())
	}
}

// unentered answers a request that did not come through the entry.
func (a answers) unentered(w http.ResponseWriter, r *http.Request) {
	style := StyleNginx
	if a.style != nil {
		style = a.style()
	}
	Unentered(w, r, style)
}

func (g *Gate) setLocked(path string, hours int) {
	g.path, g.sum, g.hours = path, sha256.Sum256([]byte(path)), hours
	g.gen++
}

func (g *Gate) current() (state, uint64) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return state{path: g.path, sum: g.sum, hours: g.hours, basic: g.basic}, g.gen
}

func (g *Gate) basicCheck() BasicCheck {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.check
}

// setIfUnchanged sets path, hours and Basic Auth unless Set, SetHours or
// SetBasic ran since generation gen was read.
func (g *Gate) setIfUnchanged(gen uint64, path string, hours int, basic Basic) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gen != gen {
		return false
	}
	if path != g.path || hours != g.hours {
		g.setLocked(path, hours)
	}
	if basic != g.basic {
		g.basic = basic
		g.gen++
	}
	return true
}

// Handler puts the gate in front of next: the entry first, then Basic
// Auth. It is meant to be the outermost handler but for the recovery from
// panics: the panel's headers (SetHeaders) go only on the answers it lets
// through and on those that only whoever knows the entry sees.
func (g *Gate) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st, _ := g.current()
		ans := g.answers()
		switch g.decide(w, r, st, ans) {
		case toEntry:
			g.enter(w, r, st, ans)
		case toPanel:
			ans.panel(w)
			next.ServeHTTP(w, r)
		case toBasic:
			// Whoever sees Basic Auth's 401 knows the entry.
			ans.panel(w)
			Unauthorized(w)
		case toRefused:
			outcomeOf(r).Refused = true
			ans.unentered(w, r)
		default:
			// Without an entry path nothing is unentered: the answer comes
			// from a panic in the gate.
			outcomeOf(r).Unentered = st.path != ""
			ans.unentered(w, r)
		}
	})
}

// What the gate does with a request (decide).
type verdict int

const (
	toUnentered verdict = iota
	toEntry
	toPanel
	toBasic
	// toRefused: refused before anything else (SetRefuse).
	toRefused
)

// decide tells what to do with a request: the entry first, then Basic
// Auth. A panic in it (in the token's check, say) is no reason to answer
// a stranger with the panel's error: it is logged with its stack and the
// request gets the unentered answer, whatever had been put in w's headers
// meanwhile taken away. A panic once the request went on to the panel is
// Recover's, outside the gate, as before.
func (g *Gate) decide(w http.ResponseWriter, r *http.Request, st state, ans answers) (v verdict) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		// Never the path: it may be the entry, or a guess at it.
		ans.logger().Error("panic in the entry gate; the request gets the unentered answer",
			"panic", p, "stack", string(debug.Stack()))
		clear(w.Header())
		v = toUnentered
	}()
	// Before anything that could tell the panel is there.
	if ans.refuse != nil && ans.refuse(r) {
		return toRefused
	}
	// An API token is looked up once at most: both checks take it.
	var looked, valid bool
	token := func() bool {
		if !looked {
			looked = true
			valid = strings.HasPrefix(r.URL.Path, "/api/") && isBearer(r) && g.tokenOK != nil && g.tokenOK(r)
		}
		return valid
	}
	if st.path != "" {
		if isEntry(r.URL.Path, st.sum) {
			return toEntry
		}
		// The cookie is not renewed on the way: it lets its browser in
		// for the configured hours from when the entry (or a sign-in,
		// see Renew) gave it, however busy the browser is meanwhile.
		if !g.cookieValid(r, st) {
			if token() {
				return toPanel
			}
			return toUnentered
		}
	}
	// Past the entry, or there is none.
	if g.basicPasses(w, r, st, token) {
		return toPanel
	}
	return toBasic
}

// enter answers a request for the entry path. Its redirect carries the
// panel's headers, as it always did: only whoever knows the entry gets it,
// and the browser learns Strict-Transport-Security from it first.
func (g *Gate) enter(w http.ResponseWriter, r *http.Request, st state, ans answers) {
	// Only a page load: no other method, and no WebSocket handshake, which
	// no browser makes to a page's address. Anything else at the entry is
	// answered as on every other path.
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || r.Header.Get("Upgrade") != "" {
		outcomeOf(r).Unentered = true
		ans.unentered(w, r)
		return
	}
	ans.panel(w)
	g.grant(w, st)
	// The query goes along: the setup link is /<entry>?token=..., and the
	// web UI takes the token from the address it lands on. "/?..." stays
	// on this host whatever the query holds.
	loc := "/"
	if r.URL.RawQuery != "" {
		loc += "?" + r.URL.RawQuery
	}
	w.Header().Set("Location", loc)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusSeeOther)
}

// basicPasses reports whether a request past the entry passes Basic Auth:
// it is off, or the request has its cookie, a valid API token, is the
// update's health check, or sends the right credentials (and then gets
// the cookie with the answer).
func (g *Gate) basicPasses(w http.ResponseWriter, r *http.Request, st state, token func() bool) bool {
	if !st.basic.On() || g.basicCookieValid(r, st) || healthCheck(r) || token() {
		return true
	}
	user, password, ok := r.BasicAuth()
	if !ok {
		return false
	}
	check := g.basicCheck()
	if check == nil || !check(r, user, password, st.basic) {
		return false
	}
	// For the credentials just checked: should they have changed
	// meanwhile, the cookie is worthless already.
	g.grantBasic(w, st)
	return true
}

// HealthCheckAgent is the User-Agent of the update's health check
// (internal/helper: panelProbe), part of the shape healthCheck requires.
const HealthCheckAgent = "cairn-update-check"

// healthCheck reports whether r is the update's health check: exactly the
// request the helper's probe makes, a GET of the API's metadata without a
// query, with the probe's User-Agent, no credentials and no cookie but
// the entry's, from this machine. It goes by the peer of the connection,
// never by what a header says. The check asks for the address the panel
// listens on, which is the loopback for a panel that listens on every
// address; for one that listens on a single address, the connection comes
// from that very address. A request with a forwarding header (Via,
// X-Forwarded-*, X-Real-IP and the like, see api.Forwarded) is not the
// check, which sends none: it came through a proxy, and a reverse proxy
// on this machine (nginx on 127.0.0.1 in front of the panel) connects
// from the loopback for every client on the Internet. What remains is a
// proxy on this machine that forwards a request exactly of this shape
// and adds no header of its own: it reaches this one read-only answer
// (the version, whether setup is needed) without Basic Auth.
func healthCheck(r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Path != metaPath || r.URL.RawQuery != "" ||
		r.UserAgent() != HealthCheckAgent || r.Header.Get("Authorization") != "" || api.Forwarded(r) {
		return false
	}
	for _, c := range r.Cookies() {
		if c.Name != CookieName {
			return false
		}
	}
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := peer.Addr().Unmap().WithZone("")
	if ip.IsLoopback() {
		return true
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	at, err := netip.ParseAddrPort(local.String())
	return err == nil && at.Addr().Unmap().WithZone("") == ip
}

func isBearer(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// isEntry reports whether the request path is the entry, with or without a
// slash at the end.
func isEntry(p string, sum [sha256.Size]byte) bool {
	p = strings.TrimSuffix(strings.TrimPrefix(p, "/"), "/")
	got := sha256.Sum256([]byte(p))
	return subtle.ConstantTimeCompare(got[:], sum[:]) == 1
}

// Unauthorized is the answer to a browser past the entry that has not
// passed Basic Auth: the browser asks for the credentials. The realm and
// the body name nothing.
func Unauthorized(w http.ResponseWriter) {
	h := w.Header()
	h.Set("WWW-Authenticate", `Basic realm="`+basicRealm+`", charset="UTF-8"`)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, UnauthorizedBody)
}

// Grant gives the browser of the request a cookie for the current entry, or
// takes it away when there is none: for the answer to a change of the entry
// or its hours, so that the browser that made it stays in.
func (g *Gate) Grant(w http.ResponseWriter) {
	st, _ := g.current()
	if st.path == "" {
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1,
			Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		return
	}
	g.grant(w, st)
}

// Entered reports whether r came in with a valid entry cookie (not merely
// with an API token, nor through a gate without an entry path).
func (g *Gate) Entered(r *http.Request) bool {
	st, _ := g.current()
	return st.path != "" && g.cookieValid(r, st)
}

// Renew gives the browser of r a new cookie when it came in with a valid
// one, for the answer to a sign-in: the browser has just passed the entry,
// and its access should not run out in the middle of the session it starts.
// A request that came in with an API token alone gets none; with no entry
// set, nothing happens.
//
// The Basic Auth cookie is renewed the same way, when the request came in
// with a valid one.
func (g *Gate) Renew(w http.ResponseWriter, r *http.Request) {
	// One look at the gate for both: a path changed meanwhile gives no
	// cookie for the new one.
	st, _ := g.current()
	if st.path != "" && g.cookieValid(r, st) {
		g.grant(w, st)
	}
	if g.basicCookieValid(r, st) {
		g.grantBasic(w, st)
	}
}

// GrantBasic gives the browser of the request a Basic Auth cookie for the
// current credentials, or takes it away when Basic Auth is off: for the
// answer to a change of them, so that the browser that made it is not
// asked for them at once.
func (g *Gate) GrantBasic(w http.ResponseWriter) {
	st, _ := g.current()
	if !st.basic.On() {
		http.SetCookie(w, &http.Cookie{Name: BasicCookieName, Value: "", Path: "/", MaxAge: -1,
			Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		return
	}
	g.grantBasic(w, st)
}

// PassedBasic reports whether r came in with a valid Basic Auth cookie.
func (g *Gate) PassedBasic(r *http.Request) bool {
	st, _ := g.current()
	return g.basicCookieValid(r, st)
}

// grant sets the entry cookie, for as long as the gate accepts it.
// SameSite=Lax rather than Strict: the cookie only hides the panel, it
// signs nobody in, and a link to the panel from elsewhere (a notification
// e-mail, a bookmark manager) must not end in a 404 for a browser that has
// passed the entry.
func (g *Gate) grant(w http.ResponseWriter, st state) {
	issued := g.now().Unix()
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: strconv.FormatInt(issued, 10) + "." + g.mac(st.path, issued), Path: "/",
		MaxAge: int(st.lifetime() / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (g *Gate) mac(path string, issued int64) string {
	return g.sign("entry\x00" + path + "\x00" + strconv.FormatInt(issued, 10))
}

// grantBasic sets the Basic Auth cookie for the credentials of st, for as
// long as the entry's cookie lasts. SameSite=Lax for the same reason as
// the entry's.
func (g *Gate) grantBasic(w http.ResponseWriter, st state) {
	issued := g.now().Unix()
	http.SetCookie(w, &http.Cookie{
		Name: BasicCookieName, Value: strconv.FormatInt(issued, 10) + "." + g.basicMAC(st.basic, issued), Path: "/",
		MaxAge: int(st.lifetime() / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

// basicMAC signs the user name and the password's hash: a new password
// (a new hash, with a salt of its own) or user name makes every cookie
// given before worthless. Neither holds a NUL (config.ValidBasicAuth).
func (g *Gate) basicMAC(b Basic, issued int64) string {
	return g.sign("basic\x00" + b.User + "\x00" + b.Hash + "\x00" + strconv.FormatInt(issued, 10))
}

func (g *Gate) sign(msg string) string {
	h := hmac.New(sha256.New, g.key)
	h.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// cookieValid reports whether the request carries a cookie for the entry
// path that has not expired.
func (g *Gate) cookieValid(r *http.Request, st state) bool {
	return g.validCookie(r, CookieName, st, func(issued int64) string { return g.mac(st.path, issued) })
}

// basicCookieValid reports whether Basic Auth is on and the request
// carries a cookie for its credentials that has not expired.
func (g *Gate) basicCookieValid(r *http.Request, st state) bool {
	return st.basic.On() && g.validCookie(r, BasicCookieName, st, func(issued int64) string { return g.basicMAC(st.basic, issued) })
}

// validCookie reports whether the request carries a cookie named name that
// mac signed and that has not expired. Its age is checked against the
// hours set now, not those it was issued under: a shorter time applies to
// it at once. A website on the panel's host name can set a cookie of the
// same name: every one is tried.
func (g *Gate) validCookie(r *http.Request, name string, st state, mac func(issued int64) string) bool {
	now := g.now()
	for _, c := range r.CookiesNamed(name) {
		ts, sig, ok := strings.Cut(c.Value, ".")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(ts, 10, 64)
		if err != nil {
			continue
		}
		if age := now.Sub(time.Unix(n, 0)); age < -skew || age > st.lifetime() {
			continue
		}
		if hmac.Equal([]byte(sig), []byte(mac(n))) {
			return true
		}
	}
	return false
}

// Watch follows the configuration file at path, checking every interval
// whether it changed: an entry, its hours or Basic Auth set outside the
// panel (cairn reset-entry, cairn entry-hours, cairn basic-auth off, an
// edit by hand) take effect without a restart. A file that cannot be read
// keeps them all as they are.
func (g *Gate) Watch(ctx context.Context, path string, every time.Duration, log *slog.Logger) {
	// The first look reads the file whatever it is: it may have changed
	// since the caller loaded it.
	var last os.FileInfo
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		st, err := os.Stat(path)
		if err != nil || (last != nil && os.SameFile(last, st) && st.ModTime().Equal(last.ModTime()) && st.Size() == last.Size()) {
			continue
		}
		before, gen := g.current()
		cfg, err := config.Load(path)
		if err != nil {
			log.Warn("the configuration file changed but could not be read; the entry address stays as it was", "err", err)
			last = st
			continue
		}
		sec := cfg.Security
		basic := Basic{User: sec.BasicAuthUser, Hash: sec.BasicAuthHash}
		if !basic.On() {
			basic = Basic{}
		}
		if !g.setIfUnchanged(gen, sec.Entry, sec.EntryHours, basic) {
			// The panel changed the entry meanwhile: look again next
			// time rather than undo it with what was read before.
			last = nil
			continue
		}
		last = st
		if before.path != sec.Entry {
			// Never the path itself: the journal is readable by more
			// people than the panel's administrators.
			log.Info("the entry address changed in the configuration file", "set", sec.Entry != "")
		}
		if before.hours != sec.EntryHours {
			log.Info("the entry address's access time changed in the configuration file", "hours", sec.EntryHours)
		}
		if before.basic != basic {
			// Neither the user name nor the hash.
			log.Info("Basic Auth changed in the configuration file", "on", basic.On())
		}
	}
}
