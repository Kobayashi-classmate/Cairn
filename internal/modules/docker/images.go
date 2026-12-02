// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"net/http"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Images: the list and an image's details (docker.read); pulling (a job,
// with the registry login the helper keeps), removing and pruning
// (docker.manage). Every change is audited.

func (m *Module) imageRoutes(r *api.Router) {
	job := api.Returns(202, jobResponse{})
	r.Handle("GET /api/v1/docker/images", m.images, api.Require(Read),
		doc("Every image: its tags, digests, size, when it was built and how many containers use it"), api.Returns(200, helperapi.DockerImages{}))
	r.Handle("GET /api/v1/docker/images/{image}", m.imageInspect, api.Require(Read),
		doc("An image's details and history, by ID or reference (URL-encoded); its environment shows names only without docker.manage"),
		api.Returns(200, helperapi.DockerImageDetail{}))
	r.Handle("POST /api/v1/docker/images/pull", m.imagePull, api.Require(Manage), api.Body(helperapi.DockerImagePullRequest{}),
		doc("Pull an image by tag or digest (\"latest\" when it has neither), with the registry login saved for its registry (starts a job)"), job)
	r.Handle("DELETE /api/v1/docker/images/{image}", m.imageRemove, api.Require(Manage),
		doc("Remove an image: every tag of it by ID, one tag by reference; one that containers use only with ?force=1"),
		api.Returns(200, helperapi.DockerImageRemoved{}))
	r.Handle("POST /api/v1/docker/images/prune", m.imagePrune, api.Require(Manage), api.Body(helperapi.DockerImagePruneRequest{}),
		doc("Remove the images without a tag that no container uses, or with all every image no container uses (starts a job)"), job)
}

// imageRef is the image a route names.
func imageRef(r *http.Request) (string, error) {
	ref := r.PathValue("image")
	if !helperapi.ValidImageTarget(ref) {
		return "", api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "image", "rule": "pattern"})
	}
	return ref, nil
}

func (m *Module) images(w http.ResponseWriter, r *http.Request) error {
	var list helperapi.DockerImages
	if err := m.call(r, helperapi.ActionDockerImages, nil, &list, 30*time.Second); err != nil {
		return err
	}
	if list.Images == nil {
		list.Images = []helperapi.DockerImage{}
	}
	return api.WriteJSON(w, http.StatusOK, list)
}

func (m *Module) imageInspect(w http.ResponseWriter, r *http.Request) error {
	ref, err := imageRef(r)
	if err != nil {
		return err
	}
	var d helperapi.DockerImageDetail
	if err := m.call(r, helperapi.ActionDockerImageInspect, helperapi.DockerImageRef{Image: ref}, &d, 30*time.Second); err != nil {
		return err
	}
	if d.Env == nil {
		d.Env = []string{}
	}
	if !canManage(r) {
		d.Env, d.EnvHidden = hideEnv(d.Env), true
	}
	return api.WriteJSON(w, http.StatusOK, d)
}

func (m *Module) imagePull(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerImagePullRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	return m.start(w, r, "docker.image.pull", map[string]any{"image": q.Image}, helperapi.ActionDockerImagePull, q)
}

func (m *Module) imageRemove(w http.ResponseWriter, r *http.Request) error {
	ref, err := imageRef(r)
	if err != nil {
		return err
	}
	q := helperapi.DockerImageRemoveRequest{Image: ref, Force: queryFlag(r, "force")}
	var out helperapi.DockerImageRemoved
	err = m.audited(r, "docker.image.remove", map[string]any{"image": ref, "force": q.Force}, func() error {
		return m.call(r, helperapi.ActionDockerImageRemove, q, &out, 6*time.Minute)
	})
	if err != nil {
		return err
	}
	if out.Untagged == nil {
		out.Untagged = []string{}
	}
	if out.Deleted == nil {
		out.Deleted = []string{}
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) imagePrune(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerImagePruneRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	return m.start(w, r, "docker.image.prune", map[string]any{"all": q.All}, helperapi.ActionDockerImagePrune, q)
}
