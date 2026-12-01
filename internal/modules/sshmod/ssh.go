// SPDX-License-Identifier: AGPL-3.0-only

// Package sshmod serves the SSH page: login settings, the port (moved in
// two steps), authorized keys, the login log and who is signed in now
// (any of them can be ended). Successful logins become notifications.
package sshmod

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/jobs"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// Permissions of this module.
const (
	Read   authz.Permission = "ssh.read"
	Manage authz.Permission = "ssh.manage"
)

const checkEvery = time.Minute

// Module implements module.Module.
type Module struct {
	Jobs   *jobs.Manager
	Helper jobs.HelperClient
	DB     *sql.DB
	Events *events.Bus
	Log    *slog.Logger

	cursor string // the newest login already reported
}

// ID implements module.Module.
func (m *Module) ID() string { return "ssh" }

// Info implements module.Describer.
func (m *Module) Info() module.Info {
	return module.Info{
		Optional: true,
		Permissions: []module.Permission{
			{Name: Read, Roles: []authz.Role{authz.Operator, authz.Auditor}},
			{Name: Manage},
		},
		Nav: []module.NavItem{
			{Key: "ssh", LabelKey: "common.nav.ssh", Icon: "key", Route: "ssh", Permission: Read, Group: module.GroupSecurity, Order: 25},
		},
	}
}

type jobResponse struct {
	Job jobs.Record `json:"job"`
}

type keyResponse struct {
	Key helperapi.SSHKey `json:"key"`
}

// Routes implements module.Module.
func (m *Module) Routes(r *api.Router) {
	doc := func(s string) api.RouteOption { return api.Doc("ssh", s) }
	job := api.Returns(202, jobResponse{})
	r.Handle("GET /api/v1/ssh", m.status, api.Require(Read), doc("The SSH server: ports, login settings, users"), api.Returns(200, helperapi.SSHStatus{}))
	r.Handle("PUT /api/v1/ssh/settings", m.settings, api.Require(Manage), api.StepUp(), api.Body(helperapi.SSHSettingsRequest{}),
		doc("Password and root login (starts a job)"), job)
	r.Handle("POST /api/v1/ssh/port", m.port, api.Require(Manage), api.StepUp(), api.Body(helperapi.SSHPortRequest{}),
		doc("Listen on a new port too; the old ones close later (starts a job)"), job)
	r.Handle("POST /api/v1/ssh/port/finish", m.portStep(helperapi.ActionSSHPortFinish, "ssh.port_finish"), api.Require(Manage), api.StepUp(), api.NoBody(),
		doc("Close the old ports now (starts a job)"), job)
	r.Handle("POST /api/v1/ssh/port/cancel", m.portStep(helperapi.ActionSSHPortCancel, "ssh.port_cancel"), api.Require(Manage), api.StepUp(), api.NoBody(),
		doc("Keep the old ports and drop the new one (starts a job)"), job)
	r.Handle("GET /api/v1/ssh/port/random", m.randomPort, api.Require(Manage),
		doc("A random free port to move SSH to, clear of other services' ports; changes nothing"), api.Returns(200, helperapi.SSHRandomPort{}))
	r.Handle("GET /api/v1/ssh/keys", m.keys, api.Require(Read), doc("A user's authorized keys: ?user="), api.Returns(200, helperapi.SSHKeys{}))
	r.Handle("POST /api/v1/ssh/keys", m.addKey, api.Require(Manage), api.StepUp(), api.Body(helperapi.SSHKeyAddRequest{}),
		doc("Authorize a public key"), api.Returns(200, keyResponse{}))
	r.Handle("POST /api/v1/ssh/keys/generate", m.generateKey, api.Require(Manage), api.StepUp(), api.Body(keyGenerateRequest{}),
		doc("Generate a key pair and authorize its public key; the private key is returned once and not kept"),
		api.Returns(201, keyGenerateResponse{}))
	r.Handle("DELETE /api/v1/ssh/keys", m.deleteKey, api.Require(Manage), api.StepUp(),
		doc("Remove a key: ?user=&fingerprint="), api.Returns(200, struct{}{}))
	r.Handle("GET /api/v1/ssh/logins", m.logins, api.Require(Read),
		doc("Login attempts, newest first: ?limit=&before=, filtered by ?result= (accepted, failed, invalid_user), ?method= (publickey, password, ...) and ?query= (in the user or the address)"),
		api.Returns(200, helperapi.SSHLogins{}))
	r.Handle("GET /api/v1/ssh/sessions", m.sessions, api.Require(Read),
		doc("Who is signed in over SSH now, oldest first; sameAddress marks a session from the address of this request, tunnel one that forwards this request's connection"),
		api.Returns(200, sessionsResponse{}))
	r.Handle("DELETE /api/v1/ssh/sessions/{id}", m.endSession, api.Require(Manage), api.StepUp(),
		doc("End an SSH session by its ID in the list: its connection closes and what runs in it ends"),
		api.Returns(200, sessionEndResponse{}))
}

// sessionView is an SSH session as the page shows it.
type sessionView struct {
	helperapi.SSHSession
	// SameAddress: the session comes from the address the request comes
	// from, so it may be the requester's own.
	SameAddress bool `json:"sameAddress"`
}

type sessionsResponse struct {
	Sessions []sessionView `json:"sessions"`
}

type sessionEndResponse struct {
	Session helperapi.SSHSession `json:"session"`
}

func callerOf(r *http.Request) helperapi.Caller {
	who := modutil.ActorOf(r)
	return helperapi.Caller{UserID: who.UserID, Username: who.Username, Remote: api.ClientIP(r), Source: who.Source}
}

func helperError(err error) error {
	he, ok := helperapi.AsError(err)
	if !ok {
		return err
	}
	switch he.Code {
	case helperapi.CodeSSHUserNotFound, helperapi.CodeSSHSessionNotFound:
		return api.NewError(http.StatusNotFound, he.Code, he.Params)
	case "validation.invalid", helperapi.CodeSSHKeyInvalid, helperapi.CodeSSHPortInvalid:
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return api.NewError(http.StatusConflict, he.Code, he.Params)
}

func validation(err error) error {
	var he *helperapi.Error
	if errors.As(err, &he) {
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return err
}

func (m *Module) call(r *http.Request, action string, req, resp any) error {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := m.Helper.Call(ctx, action, callerOf(r), req, resp); err != nil {
		return helperError(err)
	}
	return nil
}

func (m *Module) status(w http.ResponseWriter, r *http.Request) error {
	var st helperapi.SSHStatus
	if err := m.call(r, helperapi.ActionSSHStatus, nil, &st); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, st)
}

func (m *Module) startJob(w http.ResponseWriter, r *http.Request, kind string, params map[string]any, action string, req any) error {
	who := modutil.ActorOf(r)
	job, err := m.Jobs.Start(r.Context(), jobs.Spec{
		Kind: kind, Params: params, Permission: Read, ManagePermission: Manage, Locks: []string{"ssh"},
		Actor: jobs.Actor{UserID: who.UserID, Username: who.Username, Source: who.Source, Remote: api.ClientIP(r)},
	}, func(_ context.Context, j *jobs.Job) error { return j.RunOp(action, req, nil) })
	if err != nil {
		return err
	}
	audit := map[string]any{"job": job.ID}
	for k, v := range params {
		audit[k] = v
	}
	modutil.Audit(r, m.DB, m.Log, who, kind, "ok", audit)
	return api.WriteJSON(w, http.StatusAccepted, jobResponse{Job: job})
}

func (m *Module) settings(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.SSHSettingsRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	return m.startJob(w, r, "ssh.settings", map[string]any{"passwordAuthentication": q.PasswordAuthentication, "permitRootLogin": q.PermitRootLogin},
		helperapi.ActionSSHSettings, q)
}

func (m *Module) port(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.SSHPortRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if q.CloseAfterMinutes == 0 {
		q.CloseAfterMinutes = helperapi.SSHCloseDefault
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	return m.startJob(w, r, "ssh.port", map[string]any{"port": q.Port, "closeAfterMinutes": q.CloseAfterMinutes}, helperapi.ActionSSHPort, q)
}

func (m *Module) randomPort(w http.ResponseWriter, r *http.Request) error {
	var out helperapi.SSHRandomPort
	if err := m.call(r, helperapi.ActionSSHPortRandom, nil, &out); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) portStep(action, kind string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		return m.startJob(w, r, kind, map[string]any{}, action, nil)
	}
}

func (m *Module) keys(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.SSHKeysRequest{User: r.URL.Query().Get("user")}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	var keys helperapi.SSHKeys
	if err := m.call(r, helperapi.ActionSSHKeys, q, &keys); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, keys)
}

func (m *Module) addKey(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.SSHKeyAddRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	var key helperapi.SSHKey
	if err := m.call(r, helperapi.ActionSSHKeyAdd, q, &key); err != nil {
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "ssh.key_add", modutil.ErrorCode(err), map[string]any{"user": q.User})
		return err
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "ssh.key_add", "ok", map[string]any{"user": q.User, "fingerprint": key.Fingerprint})
	return api.WriteJSON(w, http.StatusOK, keyResponse{Key: key})
}

func (m *Module) deleteKey(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.SSHKeyDeleteRequest{User: r.URL.Query().Get("user"), Fingerprint: r.URL.Query().Get("fingerprint")}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	if err := m.call(r, helperapi.ActionSSHKeyDelete, q, nil); err != nil {
		return err
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "ssh.key_delete", "ok", map[string]any{"user": q.User, "fingerprint": q.Fingerprint})
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

func (m *Module) logins(w http.ResponseWriter, r *http.Request) error {
	v := r.URL.Query()
	q := helperapi.SSHLoginsRequest{Before: v.Get("before"), Result: v.Get("result"), Method: v.Get("method"), Query: strings.TrimSpace(v.Get("query"))}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "limit", "rule": "integer"})
		}
		q.Limit = n
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	var out helperapi.SSHLogins
	if err := m.call(r, helperapi.ActionSSHLogins, q, &out); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

// unmapped reads an address, an IPv4 address mapped into IPv6 as IPv4.
func unmapped(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	return a.Unmap(), err == nil
}

func (m *Module) sessions(w http.ResponseWriter, r *http.Request) error {
	// The helper tells which session forwards this request's connection
	// (the panel reached through an SSH tunnel): the one holding a
	// connection from where the request comes from.
	var q helperapi.SSHSessionsRequest
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		q.Client = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()).String()
	}
	var out helperapi.SSHSessions
	if err := m.call(r, helperapi.ActionSSHSessions, q, &out); err != nil {
		return err
	}
	client, known := unmapped(api.ClientIP(r))
	views := make([]sessionView, 0, len(out.Sessions))
	for _, s := range out.Sessions {
		a, ok := unmapped(s.Address)
		views = append(views, sessionView{SSHSession: s, SameAddress: known && ok && a == client})
	}
	return api.WriteJSON(w, http.StatusOK, sessionsResponse{Sessions: views})
}

func (m *Module) endSession(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.SSHSessionEndRequest{ID: r.PathValue("id")}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	who := modutil.ActorOf(r)
	var s helperapi.SSHSession
	if err := m.call(r, helperapi.ActionSSHSessionEnd, q, &s); err != nil {
		modutil.Audit(r, m.DB, m.Log, who, "ssh.session_end", modutil.ErrorCode(err), map[string]any{"session": q.ID})
		return err
	}
	modutil.Audit(r, m.DB, m.Log, who, "ssh.session_end", "ok",
		map[string]any{"session": q.ID, "user": s.User, "address": s.Address, "port": s.Port, "tty": s.TTY})
	return api.WriteJSON(w, http.StatusOK, sessionEndResponse{Session: s})
}

// Run reports successful logins until ctx ends.
func (m *Module) Run(ctx context.Context) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		m.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Check publishes ssh.login for every login since the last check. The
// first check after a start only finds where the log ends.
func (m *Module) Check(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	caller := helperapi.Caller{Source: "system", Username: "cairn"}
	var out helperapi.SSHLogins
	if m.cursor == "" {
		if err := m.Helper.Call(ctx, helperapi.ActionSSHLogins, caller, helperapi.SSHLoginsRequest{Limit: 1}, &out); err == nil {
			m.cursor = out.Latest
			if m.cursor == "" {
				m.cursor = strconv.FormatInt(time.Now().UnixMicro(), 10)
			}
		}
		return
	}
	if err := m.Helper.Call(ctx, helperapi.ActionSSHLogins, caller, helperapi.SSHLoginsRequest{After: m.cursor, Limit: helperapi.SSHLoginsMax}, &out); err != nil {
		return
	}
	if out.Latest != "" {
		m.cursor = out.Latest
	}
	for _, l := range out.Entries {
		// The helper reads the address from sshd's log line; what is not an
		// address does not go out in a notification.
		if _, err := netip.ParseAddr(l.IP); err != nil || l.Result != helperapi.LoginAccepted {
			continue
		}
		m.Events.Publish(events.Event{Type: events.SSHLogin, Level: events.Info,
			Params:    map[string]any{"user": l.User, "ip": l.IP, "method": l.Method},
			DedupeKey: "ssh.login:" + l.User + ":" + l.IP + ":" + strconv.FormatInt(l.Time, 10), TS: l.Time})
	}
}

// Summarize implements module.Summarizer: whether the SSH server accepts
// passwords.
func (m *Module) Summarize(r *http.Request, can func(authz.Permission) bool) (module.Summary, error) {
	if !can(Read) {
		return module.Summary{}, nil
	}
	var st helperapi.SSHStatus
	if err := m.call(r, helperapi.ActionSSHStatus, nil, &st); err != nil {
		return module.Summary{}, err
	}
	if !st.Installed {
		return module.Summary{}, nil
	}
	ports := st.Ports
	if ports == nil {
		ports = []int{}
	}
	c := module.Check{Code: "ssh.keys_only", Status: module.StatusOK, Params: map[string]any{"ports": ports}, Route: "ssh"}
	switch {
	case st.PasswordAuthentication && st.PermitRootLogin == "yes":
		c.Code, c.Status = "ssh.root_password", module.StatusWarn
	case st.PasswordAuthentication:
		c.Code, c.Status = "ssh.password", module.StatusWarn
	}
	checks := []module.Check{c}
	// Off for everyone, but Match blocks let some connections use one.
	if !st.PasswordAuthentication && len(st.PasswordMatches) > 0 {
		blocks := make([]string, 0, len(st.PasswordMatches))
		for _, b := range st.PasswordMatches {
			blocks = append(blocks, "Match "+b.Criteria)
		}
		checks = append(checks, module.Check{Code: "ssh.match_password", Status: module.StatusWarn,
			Params: map[string]any{"count": len(blocks), "blocks": strings.Join(blocks, "; ")}, Route: "ssh"})
	}
	return module.Summary{Checks: checks}, nil
}
