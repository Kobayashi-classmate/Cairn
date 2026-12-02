// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

// Docker volumes: listed with their size and the containers that use
// them, created with the local driver, removed when no container uses
// them. Driver options are not offered: the local driver's can bind any
// directory of the host, which a locked server forbids and the panel's
// form does not need.
const (
	ActionDockerVolumes       = "docker.volumes"        // synchronous: the volumes, their sizes and users
	ActionDockerVolumeInspect = "docker.volume.inspect" // synchronous: one volume in detail
	ActionDockerVolumeCreate  = "docker.volume.create"  // synchronous: create a local volume
	ActionDockerVolumeRemove  = "docker.volume.remove"  // synchronous: remove a volume no container uses
)

// Error codes of the volume actions.
const (
	// CodeDockerVolumeNotFound: no volume of this name (params name).
	CodeDockerVolumeNotFound = "docker.volume_not_found"
	// CodeDockerVolumeExists: a volume of this name exists already (params
	// name). The engine would hand back the existing one.
	CodeDockerVolumeExists = "docker.volume_exists"
	// CodeDockerVolumeInUse: containers, running or stopped, use the
	// volume; remove them first (params name, containers, count).
	CodeDockerVolumeInUse = "docker.volume_in_use"
)

// DockerVolumeCreate creates a volume with the local driver.
type DockerVolumeCreate struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerVolumeCreate) Validate() error {
	if !ValidVolumeName(r.Name) {
		return invalid("name", "pattern")
	}
	return checkObjectLabels(r.Labels)
}

// DockerVolumeRef names a volume.
type DockerVolumeRef struct {
	Name string `json:"name"`
}

// Validate implements the helper's request validation hook. Anonymous
// volumes are named by 64 hex digits, which the name rule takes.
func (r DockerVolumeRef) Validate() error {
	if !ValidVolumeName(r.Name) {
		return invalid("name", "pattern")
	}
	return nil
}

// DockerVolumeUser is a container that mounts a volume.
type DockerVolumeUser struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	// Destination is where the container mounts it.
	Destination string `json:"destination"`
	ReadOnly    bool   `json:"readOnly"`
}

// DockerVolume is a volume as the list shows it.
type DockerVolume struct {
	Name       string `json:"name"`
	Driver     string `json:"driver"`
	Mountpoint string `json:"mountpoint"`
	Scope      string `json:"scope"`
	Created    string `json:"created,omitempty"`
	// Project is the Compose project the volume belongs to.
	Project string            `json:"project,omitempty"`
	Labels  map[string]string `json:"labels"`
	// Anonymous volumes were made by the engine for a container's
	// anonymous mount (DockerLabelAnonymousVolume).
	Anonymous bool `json:"anonymous"`
	// Size in bytes and the count of containers that reference it, as the
	// engine's disk usage has them: -1 when it does not know (another
	// driver, or the disk usage did not answer).
	Size     int64              `json:"size"`
	RefCount int64              `json:"refCount"`
	Users    []DockerVolumeUser `json:"users"`
}

// DockerVolumes lists the volumes.
type DockerVolumes struct {
	Volumes []DockerVolume `json:"volumes"`
	// SizesKnown is false when the engine's disk usage did not answer in
	// time: sizes and reference counts are then -1.
	SizesKnown bool `json:"sizesKnown"`
}

// DockerVolumeDetail is one volume in detail.
type DockerVolumeDetail struct {
	DockerVolume
	// Options are the driver's options it was created with.
	Options map[string]string `json:"options"`
}
