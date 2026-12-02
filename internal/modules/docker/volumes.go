// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"net/http"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Volumes: listed with their sizes and the containers that use them for
// everyone who sees Docker; created (local driver, no options) and
// removed by those who manage it. Every change is audited
// (docker.volume.*).

// volumeListLimit bounds the volume list: the engine measures every
// volume for it.
const volumeListLimit = 3 * time.Minute

func (m *Module) volumeRoutes(r *api.Router) {
	r.Handle("GET /api/v1/docker/volumes", m.listVolumes, api.Require(Read),
		doc("Volumes with their size, the count of containers referencing them and the containers that mount them"),
		api.Returns(200, helperapi.DockerVolumes{}))
	r.Handle("GET /api/v1/docker/volumes/{name}", m.getVolume, api.Require(Read),
		doc("One volume, with its driver options and the containers that mount it"),
		api.Returns(200, helperapi.DockerVolumeDetail{}))
	r.Handle("POST /api/v1/docker/volumes", m.createVolume, api.Require(Manage), api.Body(helperapi.DockerVolumeCreate{}),
		doc("Create a volume with the local driver and no driver options; its name must not be taken"),
		api.Returns(201, helperapi.DockerVolume{}))
	r.Handle("DELETE /api/v1/docker/volumes/{name}", m.removeVolume, api.Require(Manage),
		doc("Remove a volume no container uses, running or stopped, with its data"),
		api.Returns(200, struct{}{}))
}

func (m *Module) listVolumes(w http.ResponseWriter, r *http.Request) error {
	var list helperapi.DockerVolumes
	if err := m.call(r, helperapi.ActionDockerVolumes, nil, &list, volumeListLimit); err != nil {
		return err
	}
	if list.Volumes == nil {
		list.Volumes = []helperapi.DockerVolume{}
	}
	return api.WriteJSON(w, http.StatusOK, list)
}

func (m *Module) getVolume(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.DockerVolumeRef{Name: r.PathValue("name")}
	if err := validation(q); err != nil {
		return err
	}
	var v helperapi.DockerVolumeDetail
	if err := storageNotFound(m.call(r, helperapi.ActionDockerVolumeInspect, q, &v, volumeListLimit)); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, v)
}

func (m *Module) createVolume(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerVolumeCreate
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"name": q.Name}
	if len(q.Labels) > 0 {
		params["labels"] = len(q.Labels)
	}
	var v helperapi.DockerVolume
	if err := m.auditedStorage(r, "docker.volume.create", params, func() error {
		return m.call(r, helperapi.ActionDockerVolumeCreate, q, &v, storageCallLimit)
	}); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusCreated, v)
}

func (m *Module) removeVolume(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.DockerVolumeRef{Name: r.PathValue("name")}
	if err := validation(q); err != nil {
		return err
	}
	if err := m.auditedStorage(r, "docker.volume.remove", map[string]any{"name": q.Name}, func() error {
		return m.call(r, helperapi.ActionDockerVolumeRemove, q, nil, storageCallLimit)
	}); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}
