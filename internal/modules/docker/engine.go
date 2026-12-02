// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"net/http"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// The engine: its state, its settings (daemon.json), its service and the
// registry logins. Installing it is the software page's.

func (m *Module) engineRoutes(r *api.Router) {
	job := api.Returns(202, jobResponse{})
	r.Handle("GET /api/v1/docker/status", m.status, api.Require(Read),
		doc("The engine: installed or not and from where, whether it runs, its version and what it reports, its settings as they are in effect"),
		api.Returns(200, helperapi.DockerStatus{}))
	r.Handle("PUT /api/v1/docker/settings", m.settings, api.Require(Manage), api.StepUp(), api.Body(helperapi.DockerSettings{}),
		doc("Change the registry mirrors, the log rotation of containers and live restore in /etc/docker/daemon.json, keeping its other keys; checked with dockerd --validate, applied by restarting the engine, the previous file put back if it does not start (starts a job)"),
		job)
	r.Handle("POST /api/v1/docker/service", m.service, api.Require(Manage), api.Body(helperapi.DockerServiceRequest{}),
		doc("Start, stop or restart the engine (docker.service with docker.socket); its containers stop with it unless live restore is on (starts a job)"),
		job)
	r.Handle("GET /api/v1/docker/registries", m.registries, api.Require(Manage),
		doc("Saved registry logins: servers and user names, never passwords"), api.Returns(200, helperapi.DockerRegistries{}))
	r.Handle("POST /api/v1/docker/registries", m.login, api.Require(Manage), api.StepUp(), api.Body(helperapi.DockerLoginRequest{}),
		doc("Log in to a registry (\"docker.io\" or host[:port]): the engine checks the credentials with the registry, the helper keeps them for pulls"),
		api.Returns(200, helperapi.DockerRegistry{}))
	r.Handle("DELETE /api/v1/docker/registries/{server}", m.logout, api.Require(Manage),
		doc("Forget a registry login"), api.Returns(200, struct{}{}))
}

func (m *Module) status(w http.ResponseWriter, r *http.Request) error {
	var st helperapi.DockerStatus
	if err := m.call(r, helperapi.ActionDockerStatus, nil, &st, 30*time.Second); err != nil {
		return err
	}
	if st.Warnings == nil {
		st.Warnings = []string{}
	}
	if st.Settings.RegistryMirrors == nil {
		st.Settings.RegistryMirrors = []string{}
	}
	return api.WriteJSON(w, http.StatusOK, st)
}

func (m *Module) settings(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerSettings
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if q.RegistryMirrors == nil {
		q.RegistryMirrors = []string{}
	}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"registryMirrors": q.RegistryMirrors, "liveRestore": q.LiveRestore}
	if q.LogMaxSize != "" {
		params["logMaxSize"], params["logMaxFiles"] = q.LogMaxSize, q.LogMaxFiles
	}
	return m.start(w, r, "docker.settings", params, helperapi.ActionDockerSettings, q)
}

func (m *Module) service(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerServiceRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	return m.start(w, r, "docker.service", map[string]any{"action": q.Action}, helperapi.ActionDockerService, q)
}

func (m *Module) registries(w http.ResponseWriter, r *http.Request) error {
	var list helperapi.DockerRegistries
	if err := m.call(r, helperapi.ActionDockerRegistries, nil, &list, 30*time.Second); err != nil {
		return err
	}
	if list.Registries == nil {
		list.Registries = []helperapi.DockerRegistry{}
	}
	return api.WriteJSON(w, http.StatusOK, list)
}

func (m *Module) login(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerLoginRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	// The password stays out of the record.
	params := map[string]any{"server": q.Server, "username": q.Username}
	var reg helperapi.DockerRegistry
	// The engine asks the registry, which may take a while.
	if err := m.call(r, helperapi.ActionDockerLogin, q, &reg, 2*time.Minute); err != nil {
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "docker.registry_login", modutil.ErrorCode(err), params)
		return err
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "docker.registry_login", "ok", params)
	return api.WriteJSON(w, http.StatusOK, reg)
}

func (m *Module) logout(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.DockerLogoutRequest{Server: r.PathValue("server")}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"server": q.Server}
	if err := m.call(r, helperapi.ActionDockerLogout, q, nil, 30*time.Second); err != nil {
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "docker.registry_logout", modutil.ErrorCode(err), params)
		return err
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "docker.registry_logout", "ok", params)
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}
