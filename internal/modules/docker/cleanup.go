// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"net/http"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Cleanup: the engine's disk usage and what each cleanup would free, for
// everyone who sees Docker; the cleanup itself, a job audited as
// docker.prune, for those who manage it. Volumes go only when asked for.

func (m *Module) cleanupRoutes(r *api.Router) {
	r.Handle("GET /api/v1/docker/cleanup", m.cleanupUsage, api.Require(Read),
		doc("Docker's disk usage by kind (containers, images, volumes, build cache) and what each cleanup would remove now"),
		api.Returns(200, helperapi.DockerDiskUsage{}))
	r.Handle("POST /api/v1/docker/cleanup", m.cleanup, api.Require(Manage), api.Body(helperapi.DockerPruneRequest{}),
		doc("Remove stopped containers, unused networks, dangling or all unused images, the build cache not in use and, only when asked, unused volumes (anonymous ones, or all); the job's log lists what went and the space freed (starts a job)"),
		api.Returns(202, jobResponse{}))
}

func (m *Module) cleanupUsage(w http.ResponseWriter, r *http.Request) error {
	var du helperapi.DockerDiskUsage
	if err := m.call(r, helperapi.ActionDockerDiskUsage, nil, &du, volumeListLimit); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, du)
}

func (m *Module) cleanup(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerPruneRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"containers": q.Containers, "networks": q.Networks, "images": q.Images, "buildCache": q.BuildCache, "volumes": q.Volumes}
	return m.start(w, r, "docker.prune", params, helperapi.ActionDockerPrune, q)
}
