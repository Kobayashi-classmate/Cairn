// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

// Cleaning up Docker: the engine's disk usage ("docker system df") with
// what each kind of cleanup would free, and the cleanup itself, an
// operation (lock docker) that removes the kinds asked for, volumes only
// when asked for explicitly.
const (
	ActionDockerDiskUsage = "docker.df"    // synchronous: disk usage and what a cleanup would free
	ActionDockerPrune     = "docker.prune" // operation: remove what is unused
)

// Image cleanups (DockerPruneRequest.Images).
const (
	// DockerPruneDangling removes images without a tag that no container
	// uses ("docker image prune").
	DockerPruneDangling = "dangling"
	// DockerPruneUnused removes every image no container uses, tagged or
	// not ("docker image prune --all").
	DockerPruneUnused = "all"
)

// Volume cleanups (DockerPruneRequest.Volumes).
const (
	// DockerPruneAnonymous removes the anonymous volumes no container uses
	// (what "docker volume prune" does since Docker 23).
	DockerPruneAnonymous = "anonymous"
	// DockerPruneAllVolumes removes every volume no container uses, named
	// ones too ("docker volume prune --all"): their data is gone.
	DockerPruneAllVolumes = "all"
)

// DockerPruneRequest says what to clean up: stopped containers, unused
// networks, images (dangling or all unused), the build cache, volumes
// (anonymous or all unused). At least one.
type DockerPruneRequest struct {
	Containers bool   `json:"containers"`
	Networks   bool   `json:"networks"`
	Images     string `json:"images"`
	BuildCache bool   `json:"buildCache"`
	Volumes    string `json:"volumes"`
}

// Validate implements the helper's request validation hook.
func (r DockerPruneRequest) Validate() error {
	switch r.Images {
	case "", DockerPruneDangling, DockerPruneUnused:
	default:
		return invalid("images", "oneof")
	}
	switch r.Volumes {
	case "", DockerPruneAnonymous, DockerPruneAllVolumes:
	default:
		return invalid("volumes", "oneof")
	}
	if !r.Containers && !r.Networks && r.Images == "" && !r.BuildCache && r.Volumes == "" {
		return invalid("kinds", "required")
	}
	return nil
}

// DockerPruneResult is what a cleanup removed: how many of each kind, and
// the space the engine reports it freed.
type DockerPruneResult struct {
	Containers     int   `json:"containers"`
	Networks       int   `json:"networks"`
	Images         int   `json:"images"`
	BuildCache     int   `json:"buildCache"`
	Volumes        int   `json:"volumes"`
	SpaceReclaimed int64 `json:"spaceReclaimed"`
}

// DockerDiskUsageKind is the disk usage of one kind of object: how many
// there are, how many are in use, the space they take and the space the
// engine could free by removing those not in use (bytes).
type DockerDiskUsageKind struct {
	Count       int64 `json:"count"`
	Active      int64 `json:"active"`
	Size        int64 `json:"size"`
	Reclaimable int64 `json:"reclaimable"`
}

// DockerPrunable is what one cleanup would remove: how many objects and
// about how much space (bytes; 0 where the kind takes none, networks).
type DockerPrunable struct {
	Count int64 `json:"count"`
	Size  int64 `json:"size"`
}

// DockerPrunePreview is what each cleanup would remove now.
type DockerPrunePreview struct {
	// Containers are those not running (created, exited, dead).
	Containers DockerPrunable `json:"containers"`
	// Networks are those no running container is on, other than the
	// engine's own (stopped containers lose their place on them).
	Networks DockerPrunable `json:"networks"`
	// DanglingImages are images without a tag that no container uses; the
	// size counts their own layers (shared ones may free more).
	DanglingImages DockerPrunable `json:"danglingImages"`
	// UnusedImages are all images no container uses.
	UnusedImages DockerPrunable `json:"unusedImages"`
	// BuildCache is the build cache not in use.
	BuildCache DockerPrunable `json:"buildCache"`
	// AnonymousVolumes are anonymous volumes no container uses;
	// UnusedVolumes all volumes no container uses.
	AnonymousVolumes DockerPrunable `json:"anonymousVolumes"`
	UnusedVolumes    DockerPrunable `json:"unusedVolumes"`
}

// DockerDiskUsage is the engine's disk usage by kind ("docker system df")
// and what each cleanup would remove.
type DockerDiskUsage struct {
	Containers DockerDiskUsageKind `json:"containers"`
	Images     DockerDiskUsageKind `json:"images"`
	Volumes    DockerDiskUsageKind `json:"volumes"`
	BuildCache DockerDiskUsageKind `json:"buildCache"`
	Prune      DockerPrunePreview  `json:"prune"`
}
