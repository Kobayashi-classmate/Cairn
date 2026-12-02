// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import "regexp"

// Docker images: the list, an image's details and history, pulling one
// (an operation whose log shows the progress), removing one and pruning
// those no container uses.
const (
	ActionDockerImages       = "docker.images"        // synchronous: every image
	ActionDockerImageInspect = "docker.image.inspect" // synchronous: one image, with its history
	ActionDockerImagePull    = "docker.image.pull"    // operation: pull an image (lock docker)
	ActionDockerImageRemove  = "docker.image.remove"  // synchronous
	ActionDockerImagePrune   = "docker.image.prune"   // operation: remove unused images (lock docker)
)

// Error codes of the image actions.
const (
	// CodeDockerImageNotFound: no such image (params image).
	CodeDockerImageNotFound = "docker.image_not_found"
	// CodeDockerImageInUse: containers use the image; it is removed only
	// when forced (params image, containers).
	CodeDockerImageInUse = "docker.image_in_use"
	// CodeDockerPullFailed: the registry or the engine refused the pull,
	// or it could not be reached (params image, message).
	CodeDockerPullFailed = "docker.pull_failed"
)

// An image's ID, full ("sha256:" and 64 hex digits) or shortened (at
// least 12 hex digits, with or without "sha256:").
var dockerImageIDPattern = regexp.MustCompile(`^(?:sha256:)?[a-f0-9]{12,64}$`)

// ValidDockerImageID reports whether s is an image's ID.
func ValidDockerImageID(s string) bool { return dockerImageIDPattern.MatchString(s) }

// ValidImageTarget reports whether s names an image to inspect or remove:
// its ID or a reference.
func ValidImageTarget(s string) bool { return ValidDockerImageID(s) || ValidImageRef(s) }

// DockerImage is a row of the image list.
type DockerImage struct {
	ID string `json:"id"`
	// Tags are its references ("nginx:1.30"), Digests its digests in
	// registries ("nginx@sha256:...").
	Tags    []string `json:"tags"`
	Digests []string `json:"digests"`
	Size    int64    `json:"size"`
	// Created is a Unix time.
	Created int64 `json:"created"`
	// Containers counts the containers made from it, running or not.
	Containers int `json:"containers"`
	// Dangling is an image without tags (left behind when a newer one
	// took its tag).
	Dangling bool `json:"dangling"`
}

// DockerImages lists the images.
type DockerImages struct {
	Images []DockerImage `json:"images"`
}

// DockerImageRef names an image: its ID or a reference.
type DockerImageRef struct {
	Image string `json:"image"`
}

// Validate implements the helper's request validation hook.
func (r DockerImageRef) Validate() error {
	if !ValidImageTarget(r.Image) {
		return invalid("image", "pattern")
	}
	return nil
}

// DockerImageLayer is a step of an image's history.
type DockerImageLayer struct {
	ID        string   `json:"id"`
	Created   int64    `json:"created"`
	CreatedBy string   `json:"createdBy"`
	Size      int64    `json:"size"`
	Comment   string   `json:"comment,omitempty"`
	Tags      []string `json:"tags,omitempty"`
}

// DockerImageDetail is what the panel shows of an image.
type DockerImageDetail struct {
	ID           string   `json:"id"`
	Tags         []string `json:"tags"`
	Digests      []string `json:"digests"`
	Created      string   `json:"created"`
	Size         int64    `json:"size"`
	Architecture string   `json:"architecture"`
	Os           string   `json:"os"`
	Author       string   `json:"author,omitempty"`
	Entrypoint   []string `json:"entrypoint"`
	Cmd          []string `json:"cmd"`
	// Env is KEY=VALUE; EnvHidden as in DockerContainerDetail.
	Env          []string           `json:"env"`
	EnvHidden    bool               `json:"envHidden,omitempty"`
	WorkingDir   string             `json:"workingDir,omitempty"`
	User         string             `json:"user,omitempty"`
	ExposedPorts []string           `json:"exposedPorts"`
	Volumes      []string           `json:"volumes"`
	Labels       map[string]string  `json:"labels"`
	History      []DockerImageLayer `json:"history"`
	// Containers are the names of the containers made from it.
	Containers []string `json:"containers"`
}

// DockerImagePullRequest pulls an image: a reference with a tag or a
// digest ("latest" when it has neither).
type DockerImagePullRequest struct {
	Image string `json:"image"`
}

// Validate implements the helper's request validation hook.
func (r DockerImagePullRequest) Validate() error {
	if !ValidImageRef(r.Image) {
		return invalid("image", "pattern")
	}
	return nil
}

// DockerImagePulled is the result of a docker.image.pull operation.
type DockerImagePulled struct {
	// Image is the reference pulled (with its tag), ID the image's ID.
	Image  string `json:"image"`
	ID     string `json:"id"`
	Digest string `json:"digest,omitempty"`
}

// DockerImageRemoveRequest removes an image, every tag of it when it is
// named by ID, one tag when it is named by a reference. An image that
// containers use is removed only when forced (the engine still refuses
// to remove one a running container uses).
type DockerImageRemoveRequest struct {
	Image string `json:"image"`
	Force bool   `json:"force,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerImageRemoveRequest) Validate() error {
	if !ValidImageTarget(r.Image) {
		return invalid("image", "pattern")
	}
	return nil
}

// DockerImageRemoved says what a removal did: the tags taken off and the
// images (and layers) deleted.
type DockerImageRemoved struct {
	Untagged []string `json:"untagged"`
	Deleted  []string `json:"deleted"`
}

// DockerImagePruneRequest removes unused images: the dangling ones
// (without tags, not used), or with All every image no container uses.
type DockerImagePruneRequest struct {
	All bool `json:"all,omitempty"`
}

// DockerImagePruned is the result of a docker.image.prune operation.
type DockerImagePruned struct {
	Deleted        []string `json:"deleted"`
	SpaceReclaimed int64    `json:"spaceReclaimed"`
}
