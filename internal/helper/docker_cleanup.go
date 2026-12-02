// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Cleaning up Docker: the engine's disk usage by kind ("docker system
// df") with what each cleanup would free, and the cleanup itself, an
// operation that removes the kinds asked for in the order "docker system
// prune" does (containers first: they hold the rest), reporting what went
// and the space the engine freed. Volumes go only when asked for: their
// data is gone with them.

// dockerPruneLimit bounds one kind's cleanup (removing many images takes
// a while).
const dockerPruneLimit = 30 * time.Minute

// dockerPruneLogMax bounds the objects a cleanup names in its log, per
// kind.
const dockerPruneLogMax = 100

func registerDockerCleanup(r *Registry, o *Ops, d *Docker) {
	Register(r, helperapi.ActionDockerDiskUsage, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerDiskUsage, error) {
		return d.cleanupPreview(ctx)
	})
	RegisterOp(r, o, helperapi.ActionDockerPrune, OpSpec[helperapi.DockerPruneRequest]{
		Locks: func(helperapi.DockerPruneRequest) []string { return []string{LockDocker} }, Run: d.cleanup})
}

// dfSummary is the engine's summary of one kind (API 1.52 and later).
type dfSummary struct {
	ActiveCount int64 `json:"ActiveCount"`
	TotalCount  int64 `json:"TotalCount"`
	Reclaimable int64 `json:"Reclaimable"`
	TotalSize   int64 `json:"TotalSize"`
}

// dfImage, dfContainer and dfCache are the disk usage's items, the fields
// the panel reads.
type dfImage struct {
	ID         string   `json:"Id"`
	RepoTags   []string `json:"RepoTags"`
	Size       int64    `json:"Size"`
	SharedSize int64    `json:"SharedSize"`
	Containers int64    `json:"Containers"`
}

type dfContainer struct {
	ID     string `json:"Id"`
	State  string `json:"State"`
	SizeRw int64  `json:"SizeRw"`
}

type dfCache struct {
	ID     string `json:"ID"`
	InUse  bool   `json:"InUse"`
	Shared bool   `json:"Shared"`
	Size   int64  `json:"Size"`
}

// engineDF is the engine's disk usage (GET /system/df?verbose=1) in both
// of its shapes: API 1.52 and later sum each kind up (ImageUsage, ...,
// with their items when verbose); older engines list the items only
// (LayersSize, Images, ...), which 1.52 still sends without verbose and
// later versions not at all.
type engineDF struct {
	ImageUsage *struct {
		dfSummary
		Items []dfImage `json:"Items"`
	} `json:"ImageUsage"`
	ContainerUsage *struct {
		dfSummary
		Items []dfContainer `json:"Items"`
	} `json:"ContainerUsage"`
	VolumeUsage *struct {
		dfSummary
		Items []volObject `json:"Items"`
	} `json:"VolumeUsage"`
	BuildCacheUsage *struct {
		dfSummary
		Items []dfCache `json:"Items"`
	} `json:"BuildCacheUsage"`

	LayersSize int64         `json:"LayersSize"`
	Images     []dfImage     `json:"Images"`
	Containers []dfContainer `json:"Containers"`
	Volumes    []volObject   `json:"Volumes"`
	BuildCache []dfCache     `json:"BuildCache"`
}

// getDiskUsage asks the engine for its disk usage, of some kinds only
// ("image", "container", "volume", "build-cache"; all without).
func getDiskUsage(ctx context.Context, c *docker.Client, kinds ...string) (engineDF, error) {
	var df engineDF
	q := url.Values{"verbose": {"1"}}
	if len(kinds) > 0 {
		q["type"] = kinds
	}
	if err := c.GetJSON(ctx, "/system/df", q, &df); err != nil {
		return df, engineErr(err)
	}
	return df, nil
}

func (df engineDF) images() []dfImage {
	if df.ImageUsage != nil && len(df.ImageUsage.Items) > 0 {
		return df.ImageUsage.Items
	}
	return df.Images
}

func (df engineDF) containers() []dfContainer {
	if df.ContainerUsage != nil && len(df.ContainerUsage.Items) > 0 {
		return df.ContainerUsage.Items
	}
	return df.Containers
}

func (df engineDF) volumes() []volObject {
	if df.VolumeUsage != nil && len(df.VolumeUsage.Items) > 0 {
		return df.VolumeUsage.Items
	}
	return df.Volumes
}

func dfKind(s dfSummary) helperapi.DockerDiskUsageKind {
	return helperapi.DockerDiskUsageKind{Count: s.TotalCount, Active: s.ActiveCount, Size: s.TotalSize, Reclaimable: max(s.Reclaimable, 0)}
}

// dfKnown is a size the engine knows (it says -1 when it does not).
func dfKnown(n int64) int64 { return max(n, 0) }

// dfDangling reports an image without a tag.
func dfDangling(img dfImage) bool {
	for _, tag := range img.RepoTags {
		if tag != "" && tag != "<none>:<none>" {
			return false
		}
	}
	return true
}

// summary sums the disk usage up by kind: the engine's own sums where it
// gives them (API 1.52 and later), else as the docker command sums the
// items up.
func (df engineDF) summary() (images, containers, volumes, cache helperapi.DockerDiskUsageKind) {
	if df.ImageUsage != nil {
		images = dfKind(df.ImageUsage.dfSummary)
	} else {
		var used int64
		for _, img := range df.Images {
			images.Count++
			if img.Containers > 0 {
				images.Active++
				if img.Size >= 0 && img.SharedSize >= 0 {
					used += img.Size - img.SharedSize
				}
			}
		}
		images.Size = dfKnown(df.LayersSize)
		images.Reclaimable = max(images.Size-used, 0)
	}
	if df.ContainerUsage != nil {
		containers = dfKind(df.ContainerUsage.dfSummary)
	} else {
		for _, ctr := range df.Containers {
			containers.Count++
			containers.Size += dfKnown(ctr.SizeRw)
			if hasEndpoints(ctr.State) {
				containers.Active++
			} else {
				containers.Reclaimable += dfKnown(ctr.SizeRw)
			}
		}
	}
	if df.VolumeUsage != nil {
		volumes = dfKind(df.VolumeUsage.dfSummary)
	} else {
		for _, v := range df.Volumes {
			volumes.Count++
			var size, refs int64 = -1, -1
			if v.UsageData != nil {
				size, refs = v.UsageData.Size, v.UsageData.RefCount
			}
			volumes.Size += dfKnown(size)
			if refs > 0 {
				volumes.Active++
			} else if refs == 0 {
				volumes.Reclaimable += dfKnown(size)
			}
		}
	}
	if df.BuildCacheUsage != nil {
		cache = dfKind(df.BuildCacheUsage.dfSummary)
	} else {
		var inUse int64
		for _, bc := range df.BuildCache {
			cache.Count++
			if bc.InUse {
				cache.Active++
			}
			if !bc.Shared {
				cache.Size += dfKnown(bc.Size)
				if bc.InUse {
					inUse += dfKnown(bc.Size)
				}
			}
		}
		cache.Reclaimable = max(cache.Size-inUse, 0)
	}
	return images, containers, volumes, cache
}

// preview is what each cleanup would remove now; networks is the count of
// networks it would remove (the disk usage has none).
func (df engineDF) preview(networks int64) helperapi.DockerDiskUsage {
	out := helperapi.DockerDiskUsage{}
	out.Images, out.Containers, out.Volumes, out.BuildCache = df.summary()
	p := &out.Prune
	p.Networks.Count = networks

	if items := df.containers(); len(items) > 0 {
		for _, ctr := range items {
			if !hasEndpoints(ctr.State) {
				p.Containers.Count++
				p.Containers.Size += dfKnown(ctr.SizeRw)
			}
		}
	} else {
		p.Containers = helperapi.DockerPrunable{Count: out.Containers.Count - out.Containers.Active, Size: out.Containers.Reclaimable}
	}

	// All unused images free what the engine says; dangling ones at least
	// their own layers (a layer only they share goes too).
	p.UnusedImages = helperapi.DockerPrunable{Count: out.Images.Count - out.Images.Active, Size: out.Images.Reclaimable}
	for _, img := range df.images() {
		if img.Containers == 0 && dfDangling(img) {
			p.DanglingImages.Count++
			own := dfKnown(img.Size)
			if img.SharedSize > 0 {
				own = max(own-img.SharedSize, 0)
			}
			p.DanglingImages.Size += own
		}
	}

	p.BuildCache = helperapi.DockerPrunable{Count: out.BuildCache.Count - out.BuildCache.Active, Size: out.BuildCache.Reclaimable}

	if items := df.volumes(); len(items) > 0 {
		for _, v := range items {
			if v.UsageData == nil || v.UsageData.RefCount != 0 {
				continue
			}
			p.UnusedVolumes.Count++
			p.UnusedVolumes.Size += dfKnown(v.UsageData.Size)
			if v.anonymous() {
				p.AnonymousVolumes.Count++
				p.AnonymousVolumes.Size += dfKnown(v.UsageData.Size)
			}
		}
	} else {
		p.UnusedVolumes = helperapi.DockerPrunable{Count: out.Volumes.Count - out.Volumes.Active, Size: out.Volumes.Reclaimable}
	}
	return out
}

// cleanupNetCount counts the networks a network cleanup removes: not the
// engine's own, and without a running container (the engine removes a
// network whose containers are all stopped).
func cleanupNetCount(nets []netObject, refs []ctrRefs) int64 {
	var n int64
	for _, net := range nets {
		if helperapi.DockerBuiltinNetwork(net.Name) || net.Scope == "swarm" {
			continue
		}
		used := false
		for _, m := range netMembers(net, refs) {
			if hasEndpoints(m.State) {
				used = true
				break
			}
		}
		if !used {
			n++
		}
	}
	return n
}

// cleanupPreview is the engine's disk usage and what each cleanup would
// remove.
func (d *Docker) cleanupPreview(ctx context.Context) (helperapi.DockerDiskUsage, error) {
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerDiskUsage{}, err
	}
	nets, err := getNetObjects(ctx, c)
	if err != nil {
		return helperapi.DockerDiskUsage{}, err
	}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		return helperapi.DockerDiskUsage{}, err
	}
	ask, cancel := context.WithTimeout(ctx, dockerUsageLimit)
	defer cancel()
	df, err := getDiskUsage(ask, c)
	if err != nil {
		return helperapi.DockerDiskUsage{}, err
	}
	return df.preview(cleanupNetCount(nets, refs)), nil
}

// cleanupFilters is the filters query of a cleanup ({"all":["true"]}).
func cleanupFilters(f map[string][]string) url.Values {
	if len(f) == 0 {
		return nil
	}
	b, _ := json.Marshal(f)
	return url.Values{"filters": {string(b)}}
}

// cleanupAnswer is the engine's answer to a cleanup of any kind.
type cleanupAnswer struct {
	ContainersDeleted []string `json:"ContainersDeleted"`
	NetworksDeleted   []string `json:"NetworksDeleted"`
	VolumesDeleted    []string `json:"VolumesDeleted"`
	ImagesDeleted     []struct {
		Untagged string `json:"Untagged"`
		Deleted  string `json:"Deleted"`
	} `json:"ImagesDeleted"`
	CachesDeleted  []string `json:"CachesDeleted"`
	SpaceReclaimed int64    `json:"SpaceReclaimed"`
}

// cleanup removes what was asked for, kind by kind; a kind that fails does
// not stop the others, and the first failure is the operation's error.
func (d *Docker) cleanup(ctx context.Context, _ helperapi.Caller, q helperapi.DockerPruneRequest, log io.Writer) (any, error) {
	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(log, format, a...) }
	c, err := d.Engine(ctx)
	if err != nil {
		return nil, err
	}
	res := helperapi.DockerPruneResult{}
	var first error
	run := func(what, path string, query url.Values, report func(cleanupAnswer)) {
		ask, cancel := context.WithTimeout(ctx, dockerPruneLimit)
		defer cancel()
		logf("Removing %s.\n", what)
		var a cleanupAnswer
		if err := c.PostJSON(ask, path, query, nil, &a); err != nil {
			err = engineErr(err)
			logf("Removing %s failed: %s\n", what, cleanupErrText(err))
			if first == nil {
				first = err
			}
			return
		}
		report(a)
		res.SpaceReclaimed += max(a.SpaceReclaimed, 0)
		logf("  %s freed.\n", cleanupSize(a.SpaceReclaimed))
	}
	if q.Containers {
		names := d.cleanupCtrNames(ctx, c)
		run("stopped containers", "/containers/prune", nil, func(a cleanupAnswer) {
			res.Containers = len(a.ContainersDeleted)
			logCleaned(logf, "container", a.ContainersDeleted, func(id string) string {
				if n, ok := names[id]; ok {
					return n + " (" + objShortID(id) + ")"
				}
				return objShortID(id)
			})
		})
	}
	if q.Networks {
		run("unused networks", "/networks/prune", nil, func(a cleanupAnswer) {
			res.Networks = len(a.NetworksDeleted)
			logCleaned(logf, "network", a.NetworksDeleted, nil)
		})
	}
	if q.Volumes != "" {
		what, query := "unused anonymous volumes", url.Values(nil)
		if q.Volumes == helperapi.DockerPruneAllVolumes {
			// Since API 1.42 (Docker 23) the engine keeps named volumes
			// unless told "all"; the panel needs 1.44 or later.
			what, query = "all unused volumes, named ones too", cleanupFilters(map[string][]string{"all": {"true"}})
		}
		run(what, "/volumes/prune", query, func(a cleanupAnswer) {
			res.Volumes = len(a.VolumesDeleted)
			logCleaned(logf, "volume", a.VolumesDeleted, nil)
		})
	}
	if q.Images != "" {
		what, query := "dangling images", url.Values(nil)
		if q.Images == helperapi.DockerPruneUnused {
			what, query = "all unused images", cleanupFilters(map[string][]string{"dangling": {"false"}})
		}
		run(what, "/images/prune", query, func(a cleanupAnswer) {
			var gone []string
			for _, img := range a.ImagesDeleted {
				switch {
				case img.Untagged != "":
					gone = append(gone, "untagged "+img.Untagged)
				case img.Deleted != "":
					res.Images++
					gone = append(gone, "deleted "+objShortID(img.Deleted))
				}
			}
			logCleaned(logf, "image", gone, nil)
		})
	}
	if q.BuildCache {
		// "all": every record not in use, as the disk usage counts them,
		// not only the dangling ones.
		run("the build cache not in use", "/build/prune", url.Values{"all": {"true"}}, func(a cleanupAnswer) {
			res.BuildCache = len(a.CachesDeleted)
			logf("  %d build cache records removed.\n", len(a.CachesDeleted))
		})
	}
	logf("Freed %s in all.\n", cleanupSize(res.SpaceReclaimed))
	d.Log.Info("docker cleanup", "containers", res.Containers, "networks", res.Networks, "volumes", res.Volumes, "images", res.Images,
		"buildCache", res.BuildCache, "bytes", res.SpaceReclaimed)
	if first != nil {
		return nil, first
	}
	return res, nil
}

// cleanupCtrNames maps the IDs of the stopped containers to their names,
// for the log of a cleanup; empty when the engine does not say.
func (d *Docker) cleanupCtrNames(ctx context.Context, c *docker.Client) map[string]string {
	out := map[string]string{}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		d.Log.Warn("docker containers unavailable", "err", err)
		return out
	}
	for _, r := range refs {
		out[r.ID] = r.name()
	}
	return out
}

// logCleaned logs what a cleanup removed, up to dockerPruneLogMax.
func logCleaned(logf func(string, ...any), kind string, items []string, name func(string) string) {
	if len(items) == 0 {
		logf("  No %s to remove.\n", kind)
		return
	}
	shown := items
	if len(shown) > dockerPruneLogMax {
		shown = shown[:dockerPruneLogMax]
	}
	for _, it := range shown {
		if name != nil {
			it = name(it)
		}
		logf("  - %s\n", it)
	}
	if more := len(items) - len(shown); more > 0 {
		logf("  ... and %d more\n", more)
	}
}

// cleanupErrText is the engine's reason a cleanup failed, for the log.
func cleanupErrText(err error) string {
	if he, ok := helperapi.AsError(err); ok {
		if msg, _ := he.Params["message"].(string); msg != "" {
			return msg
		}
		return he.Code
	}
	return err.Error()
}

// cleanupSize writes a size as the docker command does ("1.5 GB", decimal
// units).
func cleanupSize(n int64) string {
	units := []string{"B", "kB", "MB", "GB", "TB"}
	f := float64(max(n, 0))
	i := 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", max(n, 0))
	}
	s := strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%.2f", f), "0"), ".0")
	return s + " " + units[i]
}
