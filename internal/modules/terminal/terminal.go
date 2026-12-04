// SPDX-License-Identifier: AGPL-3.0-only

// Package terminal is the web terminal. The root helper starts a login
// shell on a new pseudo-terminal, as a site owner or an ordinary user
// (root only when an administrator switched it on), and hands over the
// terminal's master side; this module keeps it as a session and joins it
// to the browser over a WebSocket (Hub, which the Docker page's container
// terminals use too). A session outlives a closed tab for a few minutes,
// so a reload picks it up again with its recent output.
package terminal

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/jobs"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// Permissions of this module.
const (
	Use authz.Permission = "terminal.use"
	// Admin opens terminals as root and as users that are not site owners
	// (on cloud images the default user can sudo without a password), and
	// switches root terminals on (administrators).
	Admin authz.Permission = "terminal.admin"
)

const maxPerUser = 8

// Helper is what the module needs from the root helper.
type Helper interface {
	jobs.HelperClient
	CallFD(ctx context.Context, action string, caller helperapi.Caller, req, resp any) (*os.File, error)
}

// Module implements module.Module.
type Module struct {
	Helper Helper
	DB     *sql.DB
	Log    *slog.Logger
	// Lifetimes returns the current session lifetimes: a terminal ends
	// with the browser session that opened it.
	Lifetimes func() auth.Lifetimes
	// Blocked reports whether an account past the grace period of the
	// two-step verification requirement (its terminals end); nil: never.
	Blocked func(ctx context.Context, userID int64) bool

	hubOnce sync.Once
	terms   *Hub
}

// ID implements module.Module.
func (m *Module) ID() string { return "terminal" }

// Info implements module.Describer.
func (m *Module) Info() module.Info {
	return module.Info{
		Optional: true,
		Permissions: []module.Permission{
			{Name: Use, Roles: []authz.Role{authz.Operator}},
			{Name: Admin},
		},
		Nav: []module.NavItem{
			{Key: "terminal", LabelKey: "common.nav.terminal", Icon: "terminal", Route: "terminal", Permission: Use, Group: module.GroupOps, Order: 20},
		},
	}
}

// Routes implements module.Module.
func (m *Module) Routes(r *api.Router) {
	doc := func(s string) api.RouteOption { return api.Doc("terminal", s) }
	r.Handle("GET /api/v1/terminal/users", m.users, api.Require(Use), doc("Who a terminal can run as"), api.Returns(200, helperapi.TermUsers{}))
	r.Handle("PUT /api/v1/terminal/settings", m.settings, api.Require(Admin), api.StepUp(), api.Body(settingsRequest{}),
		doc("Allow root terminals or not"), api.Returns(200, helperapi.AccessSettings{}))
	r.Handle("GET /api/v1/terminal/sessions", m.list, api.Require(Use), doc("Your terminal sessions"), api.Returns(200, sessionsResponse{}))
	r.Handle("POST /api/v1/terminal/sessions", m.open, api.Require(Use), api.StepUp(), api.Body(openRequest{}),
		doc("Open a terminal (attach to it with the WebSocket)"), api.Returns(201, sessionView{}))
	r.Handle("DELETE /api/v1/terminal/sessions/{id}", m.close, api.Require(Use), doc("Close a terminal"), api.Returns(204, nil))
	// A browser's WebSocket handshake cannot carry the session key: it
	// brings a one-time ticket.
	r.Handle("GET /api/v1/terminal/sessions/{id}/ws", m.attach, api.Require(Use), api.Ticket(),
		doc("Attach to a terminal: binary messages carry input and output, text messages {\"type\":\"resize\",\"cols\",\"rows\"}"))
	m.snippetRoutes(r, doc)
}

type settingsRequest struct {
	RootTerminal bool `json:"rootTerminal"`
}

type sessionView struct {
	ID    string `json:"id"`
	User  string `json:"user"`
	Shell string `json:"shell"`
	Home  string `json:"home"`
	// Dir is where the shell started, when it was not its home.
	Dir       string `json:"dir,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	Attached  bool   `json:"attached"`
}

type sessionsResponse struct {
	Sessions []sessionView `json:"sessions"`
}

func callerOf(r *http.Request) helperapi.Caller {
	who := modutil.ActorOf(r)
	return helperapi.Caller{UserID: who.UserID, Username: who.Username, Remote: api.ClientIP(r), Source: who.Source}
}

func helperError(err error) error {
	if he, ok := helperapi.AsError(err); ok {
		status := http.StatusConflict
		if he.Code == helperapi.CodeInvalidRequest || he.Code == "validation.invalid" {
			status = http.StatusBadRequest
		}
		return api.NewError(status, he.Code, he.Params)
	}
	return err
}

func (m *Module) termUsers(r *http.Request) (helperapi.TermUsers, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var resp helperapi.TermUsers
	if err := m.Helper.Call(ctx, helperapi.ActionTermUsers, callerOf(r), nil, &resp); err != nil {
		return resp, helperError(err)
	}
	return resp, nil
}

// privileged reports whether a terminal of this kind needs Admin: anything
// but a site owner, which has no sudo. Unknown kinds count as privileged.
func privileged(kind string) bool { return kind != helperapi.TermUserSite }

func (m *Module) users(w http.ResponseWriter, r *http.Request) error {
	resp, err := m.termUsers(r)
	if err != nil {
		return err
	}
	// Others than site owners are for administrators.
	if p, ok := api.PrincipalFrom(r.Context()); !ok || !p.Can(Admin) {
		users := resp.Users[:0]
		for _, u := range resp.Users {
			if !privileged(u.Kind) {
				users = append(users, u)
			}
		}
		resp.Users = users
	}
	if resp.Users == nil {
		resp.Users = []helperapi.TermUser{}
	}
	return api.WriteJSON(w, http.StatusOK, resp)
}

func (m *Module) settings(w http.ResponseWriter, r *http.Request) error {
	var req settingsRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var cur helperapi.FileRoots
	if err := m.Helper.Call(ctx, helperapi.ActionFileRoots, callerOf(r), nil, &cur); err != nil {
		return helperError(err)
	}
	s := cur.Settings
	s.RootTerminal = req.RootTerminal
	if err := m.Helper.Call(ctx, helperapi.ActionAccessSet, callerOf(r), s, &s); err != nil {
		return helperError(err)
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "terminal.root", "ok", map[string]any{"enabled": req.RootTerminal})
	return api.WriteJSON(w, http.StatusOK, s)
}

// termInfo is what this module knows of a terminal: who the shell runs
// as and where.
type termInfo struct {
	user, shell, home string
	// dir is where the shell started, "" for its home.
	dir string
	// kind is who the shell runs as (helperapi.TermUser*).
	kind string
}

// hub keeps the open terminals.
func (m *Module) hub() *Hub {
	m.hubOnce.Do(func() {
		m.terms = &Hub{DB: m.DB, Log: m.Log, Lifetimes: m.Lifetimes, Blocked: m.Blocked, MaxPerUser: maxPerUser, NotFound: "terminal.not_found"}
	})
	return m.terms
}

func view(s *Session) sessionView {
	info := s.Info.(termInfo)
	return sessionView{ID: s.ID, User: info.user, Shell: info.shell, Home: info.home, Dir: info.dir, CreatedAt: s.Created.Unix(), Attached: s.Attached()}
}

// ptyResize sets a pseudo-terminal's size.
func ptyResize(master *os.File, cols, rows int) error {
	raw, err := master.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := raw.Control(func(fd uintptr) {
		ierr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)}) //nolint:gosec // G115: checked by the hub.
	}); err != nil {
		return err
	}
	return ierr
}

// Sweep ends the terminals whose browser session is gone (see Hub.Sweep).
func (m *Module) Sweep(ctx context.Context) { m.hub().Sweep(ctx) }

// Run closes terminals nobody attached to for a while, and those whose
// browser session is gone.
func (m *Module) Run(ctx context.Context) { m.hub().Run(ctx) }

// RevokeUser ends every terminal of an account. The users module calls it
// when the account is disabled, deleted, changes role or gets a new
// password: a shell is checked only when it is opened and attached, and an
// attached one would otherwise outlive the account's access (and a deleted
// account's ID can be given to the next one created).
func (m *Module) RevokeUser(userID int64) { m.hub().RevokeUser(userID) }

func (m *Module) find(r *http.Request) (*Session, error) {
	return m.hub().Find(r.PathValue("id"), modutil.ActorOf(r).UserID)
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) error {
	resp := sessionsResponse{Sessions: []sessionView{}}
	for _, s := range m.hub().List(modutil.ActorOf(r).UserID) {
		resp.Sessions = append(resp.Sessions, view(s))
	}
	return api.WriteJSON(w, http.StatusOK, resp)
}

// openRequest opens a terminal (helperapi.TermOpenRequest without what
// the panel decides itself).
type openRequest struct {
	User string `json:"user"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	// Dir is where the shell starts: an absolute, clean path to a
	// directory ("" for the user's home).
	Dir string `json:"dir,omitempty"`
}

func (m *Module) open(w http.ResponseWriter, r *http.Request) error {
	var body openRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	p, ok := api.PrincipalFrom(r.Context())
	if !ok {
		return api.ErrForbidden
	}
	// The shell's unit may run as long as this browser session can live,
	// and about an hour more (helperapi.TermRuntime).
	req := helperapi.TermOpenRequest{User: body.User, Cols: body.Cols, Rows: body.Rows, Dir: body.Dir,
		MaxRuntime: int64(m.hub().UnitRuntime(r.Context(), p.SessionID) / time.Second)}
	if err := req.Validate(); err != nil {
		var he *helperapi.Error
		if errors.As(err, &he) {
			return api.NewError(http.StatusBadRequest, he.Code, he.Params)
		}
		return err
	}
	// Who the user is, as the helper lists it: only site owners are open to
	// operators. The helper checks the name against the same list again,
	// and a directory to start in against what that user may enter (a
	// site's owner: its own site only), so a directory widens no one's
	// access.
	kind := helperapi.TermUserRoot
	if req.User != helperapi.TermUserRoot {
		users, err := m.termUsers(r)
		if err != nil {
			return err
		}
		kind = ""
		for _, u := range users.Users {
			if u.Name == req.User {
				kind = u.Kind
			}
		}
	}
	if privileged(kind) && !p.Can(Admin) {
		return api.ErrForbidden
	}
	caller := callerOf(r)
	s, err := m.hub().Open(p.UserID, p.SessionID, func() (Terminal, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var info helperapi.TermSession
		master, err := m.Helper.CallFD(ctx, helperapi.ActionTermOpen, caller, req, &info)
		if err != nil {
			return Terminal{}, helperError(err)
		}
		return Terminal{File: master, Resize: func(cols, rows int) error { return ptyResize(master, cols, rows) },
			Stop: func() { m.stopShell(info, caller) },
			Info: termInfo{user: info.User, kind: kind, shell: info.Shell, home: info.Home, dir: info.Dir}}, nil
	})
	if err != nil {
		return err
	}
	info := s.Info.(termInfo)
	details := map[string]any{"user": info.user, "session": s.ID}
	if info.dir != "" {
		details["dir"] = info.dir
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "terminal.open", "ok", details)
	return api.WriteJSON(w, http.StatusCreated, view(s))
}

// stopShell has the helper end the shell of a closed terminal (the hub
// calls it in the background). Closing the terminal hangs the shell up,
// and one that ignores the hang-up (a trap on HUP, a program run with
// nohup in its place) would run on, as the user it runs as, and keep one
// of the server's terminals taken: the helper limits them for everyone
// together.
func (m *Module) stopShell(info helperapi.TermSession, caller helperapi.Caller) {
	req := helperapi.TermCloseRequest{Unit: info.Unit}
	if req.Unit == "" {
		req.PID = info.PID
	}
	if req.Validate() != nil {
		return // nothing the helper would know it by
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := m.Helper.Call(ctx, helperapi.ActionTermClose, caller, req, nil); err != nil {
		m.Log.Warn("terminal: ending its shell failed", "unit", req.Unit, "pid", req.PID, "err", err)
	}
}

func (m *Module) close(w http.ResponseWriter, r *http.Request) error {
	s, err := m.find(r)
	if err != nil {
		return err
	}
	m.hub().Close(s)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// attach joins a WebSocket to a session (see Hub.Attach).
func (m *Module) attach(w http.ResponseWriter, r *http.Request) error {
	s, err := m.find(r)
	if err != nil {
		return err
	}
	// The session was opened with a second verification; joining it again
	// checks the caller still may run such a shell. An API token never
	// reaches a root (or sudo-capable) shell, whatever its scopes.
	if p, ok := api.PrincipalFrom(r.Context()); !ok || privileged(s.Info.(termInfo).kind) && (!p.Can(Admin) || p.IsToken()) {
		return api.ErrForbidden
	}
	return m.hub().Attach(w, r, s)
}
