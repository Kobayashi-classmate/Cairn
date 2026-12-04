// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"context"
	"net/http"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/terminal"
)

// Container terminals: a shell in a running container (docker.manage,
// after a re-authentication, audited like a root terminal). The helper
// starts it and hands over the connection the engine took over; the
// terminal module's hub keeps it and joins it to the browser, as it does
// the web terminal's shells: a terminal outlives a closed tab for a few
// minutes and ends with the browser session and with the account's
// access. API tokens never reach one.

// maxExecPerUser bounds each account's open container terminals.
const maxExecPerUser = 8

// execInfo is what the module knows of a container terminal.
type execInfo struct {
	execID, container, name, shell, user string
}

type execOpenBody struct {
	// Shell is what runs (/bin/sh when empty).
	Shell string `json:"shell,omitempty"`
	// User is who it runs as (the container's own user when empty): a
	// name or an ID, with a group perhaps.
	User string `json:"user,omitempty"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

type execView struct {
	ID string `json:"id"`
	// Container is the container's ID, Name its name.
	Container string `json:"container"`
	Name      string `json:"name"`
	Shell     string `json:"shell"`
	User      string `json:"user,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	Attached  bool   `json:"attached"`
}

type execsResponse struct {
	Sessions []execView `json:"sessions"`
}

func (m *Module) terminalRoutes(r *api.Router) {
	r.Handle("POST /api/v1/docker/containers/{id}/terminals", m.execOpen, api.Require(Manage), api.StepUp(), api.Body(execOpenBody{}),
		doc("Open a terminal in a running container: a shell (/bin/sh unless another is named) as the container's user or another one; attach to it with the WebSocket"),
		api.Returns(201, execView{}))
	r.Handle("GET /api/v1/docker/terminals", m.execList, api.Require(Manage), doc("Your container terminals"), api.Returns(200, execsResponse{}))
	r.Handle("DELETE /api/v1/docker/terminals/{sid}", m.execClose, api.Require(Manage), doc("Close a container terminal"), api.Returns(204, nil))
	// A browser's WebSocket handshake cannot carry the session key: it
	// brings a one-time ticket.
	r.Handle("GET /api/v1/docker/terminals/{sid}/ws", m.execAttach, api.Require(Manage), api.Ticket(),
		doc("Attach to a container terminal: binary messages carry input and output, text messages {\"type\":\"resize\",\"cols\",\"rows\"}"))
}

// terms keeps the open container terminals.
func (m *Module) terms() *terminal.Hub {
	m.execOnce.Do(func() {
		m.execs = &terminal.Hub{DB: m.DB, Log: m.Log, Lifetimes: m.Lifetimes, Blocked: m.Blocked, MaxPerUser: maxExecPerUser, NotFound: "docker.terminal_not_found"}
	})
	return m.execs
}

// Run ends the container terminals nobody attached to for a while, and
// those whose browser session is gone.
func (m *Module) Run(ctx context.Context) { m.terms().Run(ctx) }

// RevokeUser ends an account's container terminals (users.Revoker).
func (m *Module) RevokeUser(userID int64) { m.terms().RevokeUser(userID) }

func execViewOf(s *terminal.Session) execView {
	info := s.Info.(execInfo)
	return execView{ID: s.ID, Container: info.container, Name: info.name, Shell: info.shell, User: info.user,
		CreatedAt: s.Created.Unix(), Attached: s.Attached()}
}

func (m *Module) execOpen(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	var body execOpenBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerExecOpenRequest{Container: ref, Shell: body.Shell, User: body.User, Cols: body.Cols, Rows: body.Rows}
	if err := validation(q); err != nil {
		return err
	}
	p, ok := api.PrincipalFrom(r.Context())
	if !ok || p.IsToken() {
		return api.ErrForbidden
	}
	caller := callerOf(r)
	params := map[string]any{"container": ref, "shell": q.Shell, "user": q.User}
	s, err := m.terms().Open(p.UserID, p.SessionID, func() (terminal.Terminal, error) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		var info helperapi.DockerExecSession
		f, err := m.Helper.CallFD(ctx, helperapi.ActionDockerExecOpen, caller, q, &info)
		if err != nil {
			return terminal.Terminal{}, helperError(err)
		}
		return terminal.Terminal{File: f,
			Resize: func(cols, rows int) error { return m.execResize(caller, info.ExecID, cols, rows) },
			Stop:   func() { m.execStop(caller, info.ExecID) },
			Info:   execInfo{execID: info.ExecID, container: info.Container, name: info.Name, shell: info.Shell, user: info.User}}, nil
	})
	if err != nil {
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "docker.container.exec", modutil.ErrorCode(err), params)
		return err
	}
	info := s.Info.(execInfo)
	params["container"], params["shell"], params["session"] = info.name, info.shell, s.ID
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "docker.container.exec", "ok", params)
	return api.WriteJSON(w, http.StatusCreated, execViewOf(s))
}

// execResize sets a container terminal's size through the helper.
func (m *Module) execResize(caller helperapi.Caller, execID string, cols, rows int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return m.Helper.Call(ctx, helperapi.ActionDockerExecResize, caller, helperapi.DockerExecResizeRequest{ExecID: execID, Cols: cols, Rows: rows}, nil)
}

// execStop has the helper end the shell of a closed container terminal:
// the engine leaves it running when its connection goes, and one that
// ignores the hang-up would run on (the hub calls this in the
// background).
func (m *Module) execStop(caller helperapi.Caller, execID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := m.Helper.Call(ctx, helperapi.ActionDockerExecClose, caller, helperapi.DockerExecCloseRequest{ExecID: execID}, nil); err != nil {
		m.Log.Warn("docker: ending a container terminal's shell failed", "exec", execID, "err", err)
	}
}

func (m *Module) execList(w http.ResponseWriter, r *http.Request) error {
	resp := execsResponse{Sessions: []execView{}}
	for _, s := range m.terms().List(modutil.ActorOf(r).UserID) {
		resp.Sessions = append(resp.Sessions, execViewOf(s))
	}
	return api.WriteJSON(w, http.StatusOK, resp)
}

func (m *Module) execClose(w http.ResponseWriter, r *http.Request) error {
	s, err := m.terms().Find(r.PathValue("sid"), modutil.ActorOf(r).UserID)
	if err != nil {
		return err
	}
	m.terms().Close(s)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// execAttach joins a WebSocket to a container terminal. Joining again
// checks that the caller still may run a shell in a container; an API
// token never reaches one.
func (m *Module) execAttach(w http.ResponseWriter, r *http.Request) error {
	s, err := m.terms().Find(r.PathValue("sid"), modutil.ActorOf(r).UserID)
	if err != nil {
		return err
	}
	if p, ok := api.PrincipalFrom(r.Context()); !ok || !p.Can(Manage) || p.IsToken() {
		return api.ErrForbidden
	}
	return m.terms().Attach(w, r, s)
}
