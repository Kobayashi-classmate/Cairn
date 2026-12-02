// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// Compose projects: the panel's own in /srv/docker/<name> (their files,
// kept versions, deployments) and those the engine runs that the panel
// did not make (start, stop and restart only). Reading is docker.read,
// except .env, which holds the project's secrets and only those who may
// change the project see; starting and stopping existing projects is
// docker.operate; everything else docker.manage, and making, editing,
// deploying and restoring a project need a recent re-authentication
// (plan 2.1). The files' contents never go into the audit log.

func (m *Module) composeRoutes(r *api.Router) {
	job := api.Returns(202, jobResponse{})
	saved := api.Returns(200, helperapi.DockerComposeSaveResult{})
	r.Handle("GET /api/v1/docker/compose", m.composeList, api.Require(Read),
		doc("Compose projects: the panel's, and those the engine runs that the panel did not make, with their services and containers"),
		api.Returns(200, helperapi.DockerComposeProjects{}))
	r.Handle("POST /api/v1/docker/compose", m.composeCreate, api.Require(Manage), api.StepUp(), api.Body(helperapi.DockerComposeCreateRequest{}),
		doc("Make a project in /srv/docker/<name> with its compose.yaml and .env, checked with docker compose config (and the locked server's rules) first"),
		api.Returns(201, helperapi.DockerComposeSaveResult{}))
	r.Handle("GET /api/v1/docker/compose/{name}", m.composeGet, api.Require(Read),
		doc("A project: its services and containers; for the panel's, compose.yaml, its kept versions and, for those with docker.manage, .env"),
		api.Returns(200, helperapi.DockerComposeFiles{}))
	r.Handle("PUT /api/v1/docker/compose/{name}", m.composeSave, api.Require(Manage), api.StepUp(), api.Body(composeSaveBody{}),
		doc("Save a panel project's compose.yaml and .env, checked first; the previous files are kept as a version (base: the hash they were read with)"),
		saved)
	r.Handle("DELETE /api/v1/docker/compose/{name}", m.composeDelete, api.Require(Manage),
		doc("Delete a panel project: down (its volumes too with ?volumes=true), then its directory unless ?keepFiles=true, and its versions (starts a job)"),
		job)
	r.Handle("GET /api/v1/docker/compose/{name}/versions/{version}", m.composeVersion, api.Require(Read),
		doc("A kept version of a panel project's files (.env for those with docker.manage)"),
		api.Returns(200, helperapi.DockerComposeVersionFiles{}))
	r.Handle("POST /api/v1/docker/compose/{name}/versions/{version}/restore", m.composeRestore, api.Require(Manage), api.StepUp(),
		api.Body(composeBaseBody{}), doc("Save a kept version as the project's files again, checked as a save is"), saved)
	r.Handle("GET /api/v1/docker/compose/{name}/logs", m.composeLogs, api.Require(Read),
		doc("The last lines of a project's containers (?tail=, ?service=), with their times; ?since= (the last time seen) for the lines after it"),
		api.Returns(200, helperapi.DockerComposeLogs{}))
	r.Handle("POST /api/v1/docker/compose/{name}/deploy", m.composeDeploy, api.Require(Manage), api.StepUp(), api.Body(composeDeployBody{}),
		doc("Deploy a panel project (docker compose up -d), its images pulled first and its containers recreated when asked; the ports it publishes on all addresses let in through the firewall when asked (starts a job)"),
		job)
	r.Handle("POST /api/v1/docker/compose/{name}/pull", m.composePull, api.Require(Manage), api.StepUp(), api.NoBody(),
		doc("Pull a panel project's images without deploying it (starts a job)"), job)
	r.Handle("POST /api/v1/docker/compose/{name}/control", m.composeControl, api.Require(Operate), api.Body(composeControlBody{}),
		doc("Start, stop or restart a project's containers (starts a job)"), job)
	r.Handle("POST /api/v1/docker/compose/{name}/down", m.composeDown, api.Require(Manage), api.Body(composeDownBody{}),
		doc("Remove a panel project's containers and networks, and its volumes with volumes (starts a job)"), job)
}

// The request bodies of a project's routes (its name is in the path).
type (
	composeSaveBody struct {
		Compose string `json:"compose"`
		Env     string `json:"env"`
		Base    string `json:"base"`
	}
	composeBaseBody struct {
		Base string `json:"base"`
	}
	composeDeployBody struct {
		Pull      bool `json:"pull"`
		Recreate  bool `json:"recreate"`
		OpenPorts bool `json:"openPorts"`
	}
	composeControlBody struct {
		Action string `json:"action"`
	}
	composeDownBody struct {
		Volumes bool `json:"volumes"`
	}
)

// composeTimeout bounds the synchronous Compose actions: a save runs
// docker compose config.
const composeTimeout = 3 * time.Minute

// canManage reports whether the request's user may change projects (and
// so see their .env).
func canManage(r *http.Request) bool {
	p, ok := api.PrincipalFrom(r.Context())
	return ok && p.Can(Manage)
}

// projectName is the project of the path, checked.
func projectName(r *http.Request) (string, error) {
	q := helperapi.DockerComposeName{Name: r.PathValue("name")}
	if err := validation(q); err != nil {
		return "", err
	}
	return q.Name, nil
}

// audited runs a synchronous change and audits it, as it ended.
func (m *Module) audited(r *http.Request, action string, params map[string]any, run func() error) error {
	err := run()
	result := "ok"
	if err != nil {
		result = modutil.ErrorCode(err)
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), action, result, params)
	return err
}

func (m *Module) composeList(w http.ResponseWriter, r *http.Request) error {
	var out helperapi.DockerComposeProjects
	if err := m.call(r, helperapi.ActionDockerComposeList, nil, &out, composeTimeout); err != nil {
		return err
	}
	if out.Projects == nil {
		out.Projects = []helperapi.DockerComposeProject{}
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) composeCreate(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerComposeCreateRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	var res helperapi.DockerComposeSaveResult
	err := m.audited(r, "docker.compose.create", map[string]any{"name": q.Name}, func() error {
		return m.call(r, helperapi.ActionDockerComposeCreate, q, &res, composeTimeout)
	})
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusCreated, res)
}

func (m *Module) composeGet(w http.ResponseWriter, r *http.Request) error {
	name, err := projectName(r)
	if err != nil {
		return err
	}
	var out helperapi.DockerComposeFiles
	q := helperapi.DockerComposeGetRequest{Name: name, WithEnv: canManage(r)}
	if err := m.call(r, helperapi.ActionDockerComposeGet, q, &out, composeTimeout); err != nil {
		return err
	}
	if out.Versions == nil {
		out.Versions = []helperapi.DockerComposeVersion{}
	}
	if out.Project.Services == nil {
		out.Project.Services = []helperapi.DockerComposeService{}
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) composeSave(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	var body composeSaveBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerComposeSaveRequest{Name: name, Compose: body.Compose, Env: body.Env, Base: body.Base}
	if err := validation(q); err != nil {
		return err
	}
	var res helperapi.DockerComposeSaveResult
	err := m.audited(r, "docker.compose.save", map[string]any{"name": name}, func() error {
		return m.call(r, helperapi.ActionDockerComposeSave, q, &res, composeTimeout)
	})
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, res)
}

func (m *Module) composeVersion(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.DockerComposeVersionRequest{Name: r.PathValue("name"), Version: r.PathValue("version"), WithEnv: canManage(r)}
	if err := validation(q); err != nil {
		return err
	}
	var out helperapi.DockerComposeVersionFiles
	if err := m.call(r, helperapi.ActionDockerComposeVersion, q, &out, composeTimeout); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) composeRestore(w http.ResponseWriter, r *http.Request) error {
	var body composeBaseBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerComposeRestoreRequest{Name: r.PathValue("name"), Version: r.PathValue("version"), Base: body.Base}
	if err := validation(q); err != nil {
		return err
	}
	var res helperapi.DockerComposeSaveResult
	err := m.audited(r, "docker.compose.restore", map[string]any{"name": q.Name, "version": q.Version}, func() error {
		return m.call(r, helperapi.ActionDockerComposeRestore, q, &res, composeTimeout)
	})
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, res)
}

func (m *Module) composeLogs(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	q := helperapi.DockerComposeLogsRequest{Name: r.PathValue("name"), Service: query.Get("service"), Since: query.Get("since")}
	if s := query.Get("tail"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "tail", "rule": "integer"})
		}
		q.Tail = n
	}
	if err := validation(q); err != nil {
		return err
	}
	var out helperapi.DockerComposeLogs
	if err := m.call(r, helperapi.ActionDockerComposeLogs, q, &out, time.Minute); err != nil {
		return err
	}
	if out.Lines == nil {
		out.Lines = []helperapi.DockerComposeLogLine{}
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) composeDeploy(w http.ResponseWriter, r *http.Request) error {
	var body composeDeployBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerComposeDeployRequest{Name: r.PathValue("name"), Pull: body.Pull, Recreate: body.Recreate, OpenPorts: body.OpenPorts}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"name": q.Name, "pull": q.Pull, "recreate": q.Recreate, "openPorts": q.OpenPorts}
	return m.start(w, r, "docker.compose.deploy", params, helperapi.ActionDockerComposeDeploy, q)
}

func (m *Module) composePull(w http.ResponseWriter, r *http.Request) error {
	name, err := projectName(r)
	if err != nil {
		return err
	}
	return m.start(w, r, "docker.compose.pull", map[string]any{"name": name}, helperapi.ActionDockerComposePull, helperapi.DockerComposeName{Name: name})
}

func (m *Module) composeControl(w http.ResponseWriter, r *http.Request) error {
	var body composeControlBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerComposeControlRequest{Name: r.PathValue("name"), Action: body.Action}
	if err := validation(q); err != nil {
		return err
	}
	return m.start(w, r, "docker.compose.control", map[string]any{"name": q.Name, "action": q.Action}, helperapi.ActionDockerComposeControl, q)
}

func (m *Module) composeDown(w http.ResponseWriter, r *http.Request) error {
	var body composeDownBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerComposeDownRequest{Name: r.PathValue("name"), Volumes: body.Volumes}
	if err := validation(q); err != nil {
		return err
	}
	return m.start(w, r, "docker.compose.down", map[string]any{"name": q.Name, "volumes": q.Volumes}, helperapi.ActionDockerComposeDown, q)
}

func (m *Module) composeDelete(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	q := helperapi.DockerComposeDeleteRequest{Name: r.PathValue("name"), Volumes: query.Get("volumes") == "true", KeepFiles: query.Get("keepFiles") == "true"}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"name": q.Name, "volumes": q.Volumes, "keepFiles": q.KeepFiles}
	return m.start(w, r, "docker.compose.delete", params, helperapi.ActionDockerComposeDelete, q)
}
