// SPDX-License-Identifier: AGPL-3.0-only

package terminal

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Hub keeps open terminals and joins them to browsers over WebSockets:
// the login shells of this module, and the shells in containers of the
// Docker page, each module with a hub of its own. A terminal is a file
// the root helper handed over (a pseudo-terminal's master side, or the
// connection the Docker engine took over for a shell in a container),
// how to resize it, and how to end what still runs in it once it is
// closed. It outlives a closed tab for a few minutes, so a reload picks
// it up again with its recent output; it ends with the browser session
// that opened it, and with the account's access (RevokeUser).
type Hub struct {
	DB  *sql.DB
	Log *slog.Logger
	// Lifetimes returns the current session lifetimes (the panel's
	// security settings): a terminal ends with its browser session.
	Lifetimes func() auth.Lifetimes
	// Blocked, when set, reports whether an account may use nothing but
	// the enrolment any more (the two-step verification requirement past
	// its grace period, core.Settings.SecondFactorBlocked): its terminals
	// end at the next sweep, like those of an ended session.
	Blocked func(ctx context.Context, userID int64) bool
	// MaxPerUser bounds each account's open terminals.
	MaxPerUser int
	// NotFound is the error code of a terminal that is not there (or not
	// the caller's).
	NotFound string

	mu       sync.Mutex
	sessions map[string]*Session
	// opening counts each account's terminals being opened, so the limit
	// holds while the helper starts them.
	opening map[int64]int
	// revoked counts RevokeUser calls per account: a terminal whose
	// opening saw an earlier count is not kept.
	revoked map[int64]uint64
	// stopping counts the Stop calls of closed terminals still running.
	stopping sync.WaitGroup
}

// Terminal is what opening one gives the hub.
type Terminal struct {
	// File is read for output and written with input.
	File *os.File
	// Resize sets the terminal's size (already checked: 10 to 1000
	// columns, 2 to 500 rows).
	Resize func(cols, rows int) error
	// Stop ends what may still run once the terminal is closed (a shell
	// that ignores the hang-up). It runs in the background; nil for
	// nothing.
	Stop func()
	// Info is the module's own description of it.
	Info any
}

// Session is an open terminal.
type Session struct {
	ID string
	// Owner is the account that opened it, AuthSession the browser
	// session: the terminal ends with it.
	Owner       int64
	AuthSession string
	Created     time.Time
	Info        any

	hub    *Hub
	file   *os.File
	resize func(cols, rows int) error
	stop   func()

	mu       sync.Mutex
	buf      []byte // the last output, replayed on attach
	clients  map[chan []byte]struct{}
	detached time.Time
	done     chan struct{}
	once     sync.Once
}

const (
	scrollback   = 256 << 10
	readLimit    = 64 << 10
	detachedTTL  = 5 * time.Minute
	reapInterval = 30 * time.Second
)

// UnitRuntime is how long the unit of a terminal the browser session
// authSession opens now may run (helperapi.TermRuntime): what is left of
// the end the session was given at sign-in, which it never outlives, plus
// a margin; where that end cannot be read, the absolute session lifetime
// in force plus the margin.
func (h *Hub) UnitRuntime(ctx context.Context, authSession string) time.Duration {
	end, err := auth.SessionExpiresAt(ctx, h.DB, authSession)
	if err == nil {
		return helperapi.TermRuntime(time.Until(time.Unix(end, 0)))
	}
	if !errors.Is(err, auth.ErrSessionInvalid) {
		h.Log.Warn("terminal: reading its session's end failed; the lifetime in force bounds it", "err", err)
	}
	return helperapi.TermRuntime(h.Lifetimes().Absolute)
}

// Open opens a terminal for the account owner, signed in with the browser
// session authSession, within the account's limit: start asks the helper
// for it. A terminal the account lost access to while it opened is ended
// (api.ErrForbidden).
func (h *Hub) Open(owner int64, authSession string, start func() (Terminal, error)) (*Session, error) {
	// The slot is taken before the helper is asked, so concurrent
	// requests cannot pass the limit together.
	h.mu.Lock()
	if h.sessions == nil {
		h.sessions = map[string]*Session{}
	}
	if h.opening == nil {
		h.opening = map[int64]int{}
	}
	mine := h.opening[owner]
	for _, s := range h.sessions {
		if s.Owner == owner {
			mine++
		}
	}
	if mine >= h.MaxPerUser {
		h.mu.Unlock()
		return nil, api.NewError(http.StatusConflict, helperapi.CodeTermTooMany, map[string]any{"max": h.MaxPerUser})
	}
	h.opening[owner]++
	generation := h.revoked[owner]
	h.mu.Unlock()
	release := func() {
		if h.opening[owner]--; h.opening[owner] <= 0 {
			delete(h.opening, owner)
		}
	}
	t, err := start()
	if err != nil {
		h.mu.Lock()
		release()
		h.mu.Unlock()
		return nil, err
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	s := &Session{ID: hex.EncodeToString(b), Owner: owner, AuthSession: authSession, Created: time.Now(), Info: t.Info,
		hub: h, file: t.File, resize: t.Resize, stop: t.Stop, clients: map[chan []byte]struct{}{}, detached: time.Now(), done: make(chan struct{})}
	h.mu.Lock()
	release()
	if h.revoked[owner] != generation {
		// The account changed while the helper opened it.
		h.mu.Unlock()
		s.End()
		return nil, api.ErrForbidden
	}
	h.sessions[s.ID] = s
	h.mu.Unlock()
	go s.pump()
	return s, nil
}

// Attached reports whether a browser shows the terminal now.
func (s *Session) Attached() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients) > 0
}

// pump reads the terminal until what runs in it ends.
func (s *Session) pump() {
	b := make([]byte, 32<<10)
	for {
		n, err := s.file.Read(b)
		if n > 0 {
			chunk := append([]byte(nil), b[:n]...)
			s.mu.Lock()
			s.buf = trimBacklog(append(s.buf, chunk...), scrollback)
			for c := range s.clients {
				select {
				case c <- chunk:
				default: // a client too slow to keep up is dropped
					delete(s.clients, c)
					close(c)
				}
			}
			s.mu.Unlock()
		}
		if err != nil {
			s.End()
			return
		}
	}
}

// End closes the terminal (hanging up what runs in it) and its clients,
// and has what may still run ended (Terminal.Stop).
func (s *Session) End() {
	s.once.Do(func() {
		_ = s.file.Close()
		s.mu.Lock()
		for c := range s.clients {
			delete(s.clients, c)
			close(c)
		}
		s.mu.Unlock()
		close(s.done)
		if s.stop != nil {
			s.hub.stopping.Add(1)
			go func() {
				defer s.hub.stopping.Done()
				s.stop()
			}()
		}
	})
}

// Ended reports whether the terminal has ended.
func (s *Session) Ended() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *Session) setSize(cols, rows int) error {
	if cols < 10 || cols > 1000 || rows < 2 || rows > 500 {
		return errors.New("bad size")
	}
	if s.resize == nil {
		return nil
	}
	return s.resize(cols, rows)
}

// drop ends a terminal and forgets it.
func (h *Hub) drop(s *Session) {
	s.End()
	h.mu.Lock()
	if h.sessions[s.ID] == s {
		delete(h.sessions, s.ID)
	}
	h.mu.Unlock()
}

// Close ends a terminal at its owner's request.
func (h *Hub) Close(s *Session) { h.drop(s) }

// Find is the caller's terminal of that ID, or the NotFound error.
func (h *Hub) Find(id string, owner int64) (*Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[id]
	if !ok || s.Owner != owner {
		return nil, api.NewError(http.StatusNotFound, h.NotFound, nil)
	}
	return s, nil
}

// List is the account's open terminals, oldest first.
func (h *Hub) List(owner int64) []*Session {
	h.mu.Lock()
	var out []*Session
	for _, s := range h.sessions {
		if s.Owner == owner && !s.Ended() {
			out = append(out, s)
		}
	}
	h.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// Sweep ends the terminals whose browser session is gone, or whose account
// may only enrol a second factor now (Blocked); Run calls it
// every reapInterval. A terminal in use counts as activity of its session,
// so the session does not time out idle while someone types in it.
func (h *Hub) Sweep(ctx context.Context) {
	h.mu.Lock()
	list := make([]*Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		list = append(list, s)
	}
	h.mu.Unlock()
	for _, s := range list {
		alive, err := auth.SessionAlive(ctx, h.DB, h.Lifetimes(), s.AuthSession)
		if err != nil {
			h.Log.Warn("terminal: checking its session failed", "err", err)
			continue
		}
		if !alive {
			h.drop(s)
			continue
		}
		if h.Blocked != nil && h.Blocked(ctx, s.Owner) {
			h.drop(s)
			continue
		}
		if s.Attached() {
			if err := auth.TouchSession(ctx, h.DB, h.Lifetimes(), s.AuthSession); err != nil {
				h.Log.Warn("terminal: touching its session failed", "err", err)
			}
		}
	}
}

// Run closes terminals nobody attached to for a while, and those whose
// browser session is gone; when ctx ends, all of them.
func (h *Hub) Run(ctx context.Context) {
	t := time.NewTicker(reapInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.mu.Lock()
			for _, s := range h.sessions {
				s.End()
			}
			h.mu.Unlock()
			// What runs in them ends too, as far as the helper answers soon.
			done := make(chan struct{})
			go func() { h.stopping.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
			}
			return
		case <-t.C:
			h.reap()
			h.Sweep(ctx)
		}
	}
}

func (h *Hub) reap() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, s := range h.sessions {
		s.mu.Lock()
		idle := len(s.clients) == 0 && time.Since(s.detached) > detachedTTL
		s.mu.Unlock()
		if s.Ended() {
			delete(h.sessions, id)
			continue
		}
		if idle {
			s.End()
			delete(h.sessions, id)
		}
	}
}

// RevokeUser ends every terminal of an account: a terminal is checked
// only when it is opened and attached, and an attached one would
// otherwise outlive the account's access (and a deleted account's ID can
// be given to the next one created).
func (h *Hub) RevokeUser(userID int64) {
	h.mu.Lock()
	if h.revoked == nil {
		h.revoked = map[int64]uint64{}
	}
	h.revoked[userID]++
	var ended []*Session
	for id, s := range h.sessions {
		if s.Owner == userID {
			ended = append(ended, s)
			delete(h.sessions, id)
		}
	}
	h.mu.Unlock()
	for _, s := range ended {
		s.End()
	}
}

type control struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// Attach joins a WebSocket to a terminal: binary messages carry input and
// output, text messages {"type":"resize","cols","rows"} from the browser
// and {"type":"exit"} from here. The caller checked that the account may
// still use it. The WebSocket must come from the panel's own origin (the
// library refuses others), and a browser's brings a ticket only the
// panel's page could get (see api.Ticket).
func (h *Hub) Attach(w http.ResponseWriter, r *http.Request, s *Session) error {
	// A terminal whose browser session is gone ends now, not at the next
	// sweep.
	if alive, err := auth.SessionAlive(r.Context(), h.DB, h.Lifetimes(), s.AuthSession); err != nil {
		return err
	} else if !alive {
		h.drop(s)
		return api.NewError(http.StatusNotFound, h.NotFound, nil)
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil //nolint:nilerr // Accept has answered the request
	}
	c.SetReadLimit(readLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	out := make(chan []byte, 256)
	s.mu.Lock()
	backlog := append([]byte(nil), s.buf...)
	if s.Ended() {
		s.mu.Unlock()
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"exit"}`))
		_ = c.Close(websocket.StatusNormalClosure, "ended")
		return nil
	}
	s.clients[out] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if _, ok := s.clients[out]; ok {
			delete(s.clients, out)
			close(out)
		}
		s.detached = time.Now()
		s.mu.Unlock()
	}()
	if len(backlog) > 0 {
		if err := c.Write(ctx, websocket.MessageBinary, backlog); err != nil {
			return nil //nolint:nilerr // the browser went away
		}
	}
	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := s.file.Write(data); err != nil {
					return
				}
				continue
			}
			var ctl control
			if json.Unmarshal(data, &ctl) == nil && ctl.Type == "resize" {
				_ = s.setSize(ctl.Cols, ctl.Rows)
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			_ = c.Close(websocket.StatusNormalClosure, "")
			return nil
		case chunk, ok := <-out:
			if !ok {
				if s.Ended() {
					_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"exit"}`))
					_ = c.Close(websocket.StatusNormalClosure, "ended")
					return nil
				}
				_ = c.Close(websocket.StatusPolicyViolation, "too slow")
				return nil
			}
			if err := c.Write(ctx, websocket.MessageBinary, chunk); err != nil {
				return nil //nolint:nilerr // the browser went away
			}
		}
	}
}
