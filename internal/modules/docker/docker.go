// SPDX-License-Identifier: AGPL-3.0-only

// Package docker serves the Docker page: the engine (this module's
// engine.go) and, in files of their own, its containers and images,
// Compose projects, networks and volumes. Access to Docker is access to
// root, so this process never talks to the engine: every request becomes
// one of the root helper's typed Docker actions, checked here and again
// there. Changes are audited (never with registry passwords or the values
// of environment variables), and the sensitive ones need a recent
// re-authentication (plan 2.1).
//
// Adding a part: a file <part>.go with a method m.<part>Routes(r) and its
// handlers, and one line calling it in Routes.
package docker

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/jobs"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/terminal"
)

// Permissions of this module (owner's decision, 2026-12-02).
const (
	// Read shows the engine, containers, images, projects, networks and
	// volumes, and logs.
	Read authz.Permission = "docker.read"
	// Operate starts, stops and restarts existing containers and Compose
	// projects.
	Operate authz.Permission = "docker.operate"
	// Manage is everything else: creating and removing, pulling, Compose
	// deployments and their files, container terminals, networks and
	// volumes, cleaning up, the engine's settings and service, registry
	// logins. It is as good as root, so for administrators only.
	Manage authz.Permission = "docker.manage"
)

// Module implements module.Module.
type Module struct {
	Jobs *jobs.Manager
	// Helper is the root helper; container terminals come from it as
	// file descriptors (CallFD).
	Helper terminal.Helper
	DB     *sql.DB
	Log    *slog.Logger
	// Lifetimes returns the current session lifetimes: a container
	// terminal ends with the browser session that opened it.
	Lifetimes func() auth.Lifetimes
	// Blocked reports whether an account past the grace period of the
	// two-step verification requirement (its shells end); nil: never.
	Blocked func(ctx context.Context, userID int64) bool

	// The container terminals (terminals.go).
	execOnce sync.Once
	execs    *terminal.Hub
}

// ID implements module.Module.
func (m *Module) ID() string { return "docker" }

// Info implements module.Describer.
func (m *Module) Info() module.Info {
	return module.Info{
		Optional: true,
		Permissions: []module.Permission{
			{Name: Read, Roles: []authz.Role{authz.Operator, authz.Auditor}},
			{Name: Operate, Roles: []authz.Role{authz.Operator}},
			{Name: Manage},
		},
		Nav: []module.NavItem{
			{Key: "docker", LabelKey: "common.nav.docker", Icon: "container", Route: "docker", Permission: Read, Group: module.GroupApps, Order: 25},
		},
	}
}

// Routes implements module.Module. Each part of the page adds its routes
// with one line here.
func (m *Module) Routes(r *api.Router) {
	m.engineRoutes(r)
	m.networkRoutes(r)
	m.volumeRoutes(r)
	m.cleanupRoutes(r)
	m.composeRoutes(r)
	m.containerRoutes(r)
	m.imageRoutes(r)
	m.terminalRoutes(r)
	m.exposureRoutes(r)
}

// doc documents a route of this module.
func doc(summary string) api.RouteOption { return api.Doc("docker", summary) }

// jobResponse answers a request that started a job.
type jobResponse struct {
	Job jobs.Record `json:"job"`
}

func callerOf(r *http.Request) helperapi.Caller {
	who := modutil.ActorOf(r)
	return helperapi.Caller{UserID: who.UserID, Username: who.Username, Remote: api.ClientIP(r), Source: who.Source}
}

// helperError maps the helper's errors onto API errors.
func helperError(err error) error {
	he, ok := helperapi.AsError(err)
	if !ok {
		return err
	}
	status := http.StatusConflict
	switch he.Code {
	case helperapi.CodeInvalidRequest, "validation.invalid", helperapi.CodeDockerLoginFailed:
		status = http.StatusBadRequest
	case helperapi.CodeDockerRegistryUnknown:
		status = http.StatusNotFound
	case helperapi.CodeDockerComposeInvalid, helperapi.CodeDockerComposeLocked, helperapi.CodeDockerComposePort:
		status = http.StatusBadRequest
	case helperapi.CodeDockerComposeUnknown, helperapi.CodeDockerComposeVersionUnknown,
		helperapi.CodeDockerContainerNotFound, helperapi.CodeDockerImageNotFound:
		status = http.StatusNotFound
	case helperapi.CodeUnavailable:
		status = http.StatusServiceUnavailable
	}
	return api.NewError(status, he.Code, he.Params)
}

type validator interface{ Validate() error }

// validation checks a request as the helper will, so that a bad one is
// refused before any job starts.
func validation(v validator) error {
	err := v.Validate()
	var he *helperapi.Error
	if errors.As(err, &he) {
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return err
}

// call runs a synchronous helper action.
func (m *Module) call(r *http.Request, action string, req, resp any, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	return helperError(m.Helper.Call(ctx, action, callerOf(r), req, resp))
}

// start starts a job that follows a helper operation, audits it as kind
// with params (never secrets) and answers with the job.
func (m *Module) start(w http.ResponseWriter, r *http.Request, kind string, params map[string]any, action string, req any) error {
	who := modutil.ActorOf(r)
	if params == nil {
		params = map[string]any{}
	}
	job, err := m.Jobs.Start(r.Context(), jobs.Spec{
		Kind: kind, Params: params, Permission: Read, ManagePermission: Manage,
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

// canManage reports whether the request's user may change Docker objects
// (and so see the values of environment variables and .env).
func canManage(r *http.Request) bool {
	p, ok := api.PrincipalFrom(r.Context())
	return ok && p.Can(Manage)
}

// audited runs a synchronous change and audits it, also when it fails.
func (m *Module) audited(r *http.Request, action string, params map[string]any, run func() error) error {
	err := run()
	result := "ok"
	if err != nil {
		result = modutil.ErrorCode(err)
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), action, result, params)
	return err
}
