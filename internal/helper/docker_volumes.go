// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Docker volumes: listed with their size and reference count (the
// engine's disk usage) and the containers that mount them, created with
// the local driver and no options (the local driver's options can bind
// any directory of the host), removed once no container, running or
// stopped, uses them.

// dockerUsageLimit bounds the engine's disk usage: it measures every
// volume, which takes a while on a busy host.
const dockerUsageLimit = 2 * time.Minute

func registerDockerVolumes(r *Registry, d *Docker) {
	Register(r, helperapi.ActionDockerVolumes, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerVolumes, error) {
		return d.volList(ctx)
	})
	Register(r, helperapi.ActionDockerVolumeInspect, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerVolumeRef) (helperapi.DockerVolumeDetail, error) {
		return d.volDetail(ctx, q.Name)
	})
	Register(r, helperapi.ActionDockerVolumeCreate, d.volCreate)
	Register(r, helperapi.ActionDockerVolumeRemove, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerVolumeRef) (helperapi.Empty, error) {
		return helperapi.Empty{}, d.volRemove(ctx, q.Name)
	})
}

// volObject is a volume as the engine describes it (GET /volumes,
// GET /volumes/{name}, the items of GET /system/df), the fields the panel
// reads.
type volObject struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Mountpoint string            `json:"Mountpoint"`
	CreatedAt  string            `json:"CreatedAt"`
	Labels     map[string]string `json:"Labels"`
	Scope      string            `json:"Scope"`
	Options    map[string]string `json:"Options"`
	// UsageData is in the disk usage only.
	UsageData *struct {
		Size     int64 `json:"Size"`
		RefCount int64 `json:"RefCount"`
	} `json:"UsageData"`
}

// anonymous reports a volume the engine made for a container's anonymous
// mount.
func (v volObject) anonymous() bool {
	_, ok := v.Labels[helperapi.DockerLabelAnonymousVolume]
	return ok
}

// volUsers are the containers that mount volume name.
func volUsers(name string, refs []ctrRefs) []helperapi.DockerVolumeUser {
	out := []helperapi.DockerVolumeUser{}
	for _, c := range refs {
		for _, m := range c.Mounts {
			if m.Type == "volume" && m.Name == name {
				out = append(out, helperapi.DockerVolumeUser{ID: c.ID, Name: c.name(), State: c.State, Destination: m.Destination, ReadOnly: !m.RW})
			}
		}
	}
	slices.SortFunc(out, func(a, b helperapi.DockerVolumeUser) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// volOf is a volume as the list shows it; usage is its disk usage,
// nil when unknown.
func volOf(v volObject, usage *volObject, refs []ctrRefs) helperapi.DockerVolume {
	out := helperapi.DockerVolume{Name: v.Name, Driver: v.Driver, Mountpoint: v.Mountpoint, Scope: v.Scope, Created: v.CreatedAt,
		Project: v.Labels[helperapi.DockerLabelComposeProject], Labels: v.Labels, Anonymous: v.anonymous(), Size: -1, RefCount: -1,
		Users: volUsers(v.Name, refs)}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	if usage != nil && usage.UsageData != nil {
		out.Size, out.RefCount = usage.UsageData.Size, usage.UsageData.RefCount
	}
	return out
}

// volUsage asks the engine's disk usage for the volumes' sizes and
// reference counts, by name; nil when it does not answer in time (the
// volumes are listed all the same).
func (d *Docker) volUsage(ctx context.Context, c *docker.Client) map[string]*volObject {
	ctx, cancel := context.WithTimeout(ctx, dockerUsageLimit)
	defer cancel()
	df, err := getDiskUsage(ctx, c, "volume")
	if err != nil {
		d.Log.Warn("docker volume sizes unavailable", "err", err)
		return nil
	}
	out := map[string]*volObject{}
	for _, v := range df.volumes() {
		out[v.Name] = &v
	}
	return out
}

// volList lists the volumes with their sizes and users.
func (d *Docker) volList(ctx context.Context) (helperapi.DockerVolumes, error) {
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerVolumes{}, err
	}
	var list struct {
		Volumes []volObject `json:"Volumes"`
	}
	if err := c.GetJSON(ctx, "/volumes", nil, &list); err != nil {
		return helperapi.DockerVolumes{}, engineErr(err)
	}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		return helperapi.DockerVolumes{}, err
	}
	usage := d.volUsage(ctx, c)
	out := helperapi.DockerVolumes{Volumes: make([]helperapi.DockerVolume, 0, len(list.Volumes)), SizesKnown: usage != nil}
	for _, v := range list.Volumes {
		out.Volumes = append(out.Volumes, volOf(v, usage[v.Name], refs))
	}
	slices.SortFunc(out.Volumes, func(a, b helperapi.DockerVolume) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// getVolObject asks the engine for one volume.
func getVolObject(ctx context.Context, c *docker.Client, name string) (volObject, error) {
	var v volObject
	if err := c.GetJSON(ctx, "/volumes/"+url.PathEscape(name), nil, &v); err != nil {
		if docker.IsNotFound(err) {
			return v, dockerErr(helperapi.CodeDockerVolumeNotFound, map[string]any{"name": name})
		}
		return v, engineErr(err)
	}
	return v, nil
}

// volDetail describes one volume.
func (d *Docker) volDetail(ctx context.Context, name string) (helperapi.DockerVolumeDetail, error) {
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerVolumeDetail{}, err
	}
	v, err := getVolObject(ctx, c, name)
	if err != nil {
		return helperapi.DockerVolumeDetail{}, err
	}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		return helperapi.DockerVolumeDetail{}, err
	}
	out := helperapi.DockerVolumeDetail{DockerVolume: volOf(v, d.volUsage(ctx, c)[v.Name], refs), Options: v.Options}
	if out.Options == nil {
		out.Options = map[string]string{}
	}
	return out, nil
}

// volCreate creates a local volume whose name is not taken: the engine
// would hand back the existing volume as if it were new.
func (d *Docker) volCreate(ctx context.Context, _ helperapi.Caller, q helperapi.DockerVolumeCreate) (helperapi.DockerVolume, error) {
	if strings.Contains(q.Name, "..") {
		// The engine's paths cannot carry it: the panel could not remove
		// the volume again.
		return helperapi.DockerVolume{}, &helperapi.Error{Code: "validation.invalid", Params: map[string]any{"field": "name", "rule": "pattern"}}
	}
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerVolume{}, err
	}
	switch _, err := getVolObject(ctx, c, q.Name); {
	case err == nil:
		return helperapi.DockerVolume{}, dockerErr(helperapi.CodeDockerVolumeExists, map[string]any{"name": q.Name})
	case !isHelperCode(err, helperapi.CodeDockerVolumeNotFound):
		return helperapi.DockerVolume{}, err
	}
	labels := q.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	var v volObject
	body := map[string]any{"Name": q.Name, "Driver": "local", "DriverOpts": map[string]string{}, "Labels": labels}
	if err := c.PostJSON(ctx, "/volumes/create", nil, body, &v); err != nil {
		return helperapi.DockerVolume{}, engineErr(err)
	}
	d.Log.Info("docker volume created", "name", v.Name)
	return volOf(v, nil, nil), nil
}

// volRemove removes a volume no container uses, running or stopped.
func (d *Docker) volRemove(ctx context.Context, name string) error {
	c, err := d.Engine(ctx)
	if err != nil {
		return err
	}
	v, err := getVolObject(ctx, c, name)
	if err != nil {
		return err
	}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		return err
	}
	if users := volUsers(v.Name, refs); len(users) > 0 {
		names := make([]string, 0, len(users))
		for _, u := range users {
			if !slices.Contains(names, u.Name) {
				names = append(names, u.Name)
			}
		}
		return dockerErr(helperapi.CodeDockerVolumeInUse, map[string]any{"name": v.Name, "containers": objNameList(names), "count": len(names)})
	}
	if err := c.Delete(ctx, "/volumes/"+url.PathEscape(v.Name), nil); err != nil {
		if docker.IsNotFound(err) {
			return dockerErr(helperapi.CodeDockerVolumeNotFound, map[string]any{"name": name})
		}
		return engineErr(err)
	}
	d.Log.Info("docker volume removed", "name", v.Name)
	return nil
}

// isHelperCode reports a helper error of this code.
func isHelperCode(err error, want string) bool {
	he, ok := helperapi.AsError(err)
	return ok && he.Code == want
}
