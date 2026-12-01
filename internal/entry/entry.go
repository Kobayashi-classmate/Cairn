// SPDX-License-Identifier: AGPL-3.0-only

// Package entry hides the panel behind its secret entry path (security.entry
// in the configuration). With an entry set, cairn-web answers a browser only
// once it has opened https://<panel>/<entry>: that address gives it the entry
// cookie and sends it on to the panel. Every other request without the
// cookie gets a plain 404 that says nothing about what answers, the API's
// metadata and the web UI's files included, so that a scanner that finds the
// port cannot tell it is a panel. Scripts with an API token need no cookie.
//
// The cookie is a MAC over the entry and the time it was issued, under a key
// derived from the installation's master key: changing the entry makes every
// cookie given out before worthless at once, and nothing is stored.
package entry

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
)

const (
	// CookieName uses the __Host- prefix like the panel's other cookies:
	// Secure, Path=/ and no Domain are enforced by the browser.
	CookieName = "__Host-cairn_entry"
	// Lifetime is how long a cookie stays good without being used; every
	// use after renewAfter gives the browser a new one.
	Lifetime   = 30 * 24 * time.Hour
	renewAfter = 24 * time.Hour
	// skew tolerates a clock that was set back a little since the cookie
	// was issued.
	skew = 5 * time.Minute
	// MACPurpose names the key the cookies are signed with: pass it to
	// secrets.Box.MACKey for New's key.
	MACPurpose = "entry-cookie"
)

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
	// gen counts the changes of path (see Watch).
	gen uint64
}

// New returns a gate for the entry path ("" lets everything through). key
// signs the cookies (secrets.Box.MACKey(MACPurpose)); tokenOK, which may be
// nil, recognizes requests with a valid API token.
func New(key []byte, path string, tokenOK func(*http.Request) bool) *Gate {
	g := &Gate{key: key, tokenOK: tokenOK, now: time.Now}
	g.Set(path)
	return g
}

// Path returns the current entry path, "" when there is none.
func (g *Gate) Path() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.path
}

// Set changes the entry path at once: from now on only the new path gives
// cookies, and only cookies for it are accepted.
func (g *Gate) Set(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.setLocked(path)
}

func (g *Gate) setLocked(path string) {
	g.path, g.sum = path, sha256.Sum256([]byte(path))
	g.gen++
}

func (g *Gate) state() (string, [sha256.Size]byte, uint64) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.path, g.sum, g.gen
}

// setIfUnchanged sets path unless Set ran since generation gen was read.
func (g *Gate) setIfUnchanged(gen uint64, path string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gen != gen {
		return false
	}
	if path != g.path {
		g.setLocked(path)
	}
	return true
}

// Handler puts the gate in front of next.
func (g *Gate) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, sum, _ := g.state()
		if path == "" {
			next.ServeHTTP(w, r)
			return
		}
		if isEntry(r.URL.Path, sum) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				NotFound(w)
				return
			}
			g.grant(w, path)
			// The query goes along: the setup link is /<entry>?token=...,
			// and the web UI takes the token from the address it lands on.
			// "/?..." stays on this host whatever the query holds.
			loc := "/"
			if r.URL.RawQuery != "" {
				loc += "?" + r.URL.RawQuery
			}
			w.Header().Set("Location", loc)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusSeeOther)
			return
		}
		if issued, ok := g.cookieValid(r, path); ok {
			// A WebSocket handshake answers with 101 and headers of its
			// own: the next ordinary request renews the cookie instead.
			if g.now().Sub(issued) > renewAfter && r.Header.Get("Upgrade") == "" {
				g.grant(w, path)
			}
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && isBearer(r) && g.tokenOK != nil && g.tokenOK(r) {
			next.ServeHTTP(w, r)
			return
		}
		NotFound(w)
	})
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

// NotFound is the answer to everyone who has not come through the entry:
// the shortest 404 there is, the same for every path and method.
func NotFound(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, "404 page not found\n")
}

// Grant gives the browser of the request a cookie for the current entry, or
// takes it away when there is none: for the answer to a change of the entry,
// so that the browser that made it stays in.
func (g *Gate) Grant(w http.ResponseWriter) {
	path, _, _ := g.state()
	if path == "" {
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1,
			Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		return
	}
	g.grant(w, path)
}

// grant sets the entry cookie. SameSite=Lax rather than Strict: the cookie
// only hides the panel, it signs nobody in, and a link to the panel from
// elsewhere (a notification e-mail, a bookmark manager) must not end in a
// 404 for a browser that has passed the entry.
func (g *Gate) grant(w http.ResponseWriter, path string) {
	issued := g.now().Unix()
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: strconv.FormatInt(issued, 10) + "." + g.mac(path, issued), Path: "/",
		MaxAge: int(Lifetime / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (g *Gate) mac(path string, issued int64) string {
	h := hmac.New(sha256.New, g.key)
	h.Write([]byte("entry\x00" + path + "\x00" + strconv.FormatInt(issued, 10)))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// cookieValid reports whether the request carries a cookie for path that
// has not expired, and when it was issued. A website on the panel's host
// name can set a cookie of the same name: every one is tried.
func (g *Gate) cookieValid(r *http.Request, path string) (time.Time, bool) {
	now := g.now()
	for _, c := range r.CookiesNamed(CookieName) {
		ts, sig, ok := strings.Cut(c.Value, ".")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(ts, 10, 64)
		if err != nil {
			continue
		}
		issued := time.Unix(n, 0)
		if age := now.Sub(issued); age < -skew || age > Lifetime {
			continue
		}
		if hmac.Equal([]byte(sig), []byte(g.mac(path, n))) {
			return issued, true
		}
	}
	return time.Time{}, false
}

// Watch follows the configuration file at path, checking every interval
// whether it changed: an entry set or removed outside the panel (cairn
// reset-entry, an edit by hand) takes effect without a restart. A file that
// cannot be read keeps the entry as it is.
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
		_, _, gen := g.state()
		cfg, err := config.Load(path)
		if err != nil {
			log.Warn("the configuration file changed but could not be read; the entry address stays as it was", "err", err)
			last = st
			continue
		}
		before := g.Path()
		if !g.setIfUnchanged(gen, cfg.Security.Entry) {
			// The panel changed the entry meanwhile: look again next
			// time rather than undo it with what was read before.
			last = nil
			continue
		}
		last = st
		if before != cfg.Security.Entry {
			// Never the path itself: the journal is readable by more
			// people than the panel's administrators.
			log.Info("the entry address changed in the configuration file", "set", cfg.Security.Entry != "")
		}
	}
}
