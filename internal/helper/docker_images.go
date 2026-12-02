// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Images: the list, an image's details and history, pulls (an operation:
// the progress goes to its log, the registry login from the helper's store
// with it), removals, and pruning what no container uses. Pulls and prunes
// take the docker lock: a prune must not remove what a pull or a new
// container is about to use.

const (
	// imagePullLimit bounds a pull (a large image over a slow link).
	imagePullLimit = time.Hour
	// imagePullStep is how often a layer's download or extraction is logged,
	// in percent.
	imagePullStep = 25
)

func registerDockerImages(r *Registry, o *Ops, d *Docker) {
	Register(r, helperapi.ActionDockerImages, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerImages, error) {
		return d.imageList(ctx)
	})
	Register(r, helperapi.ActionDockerImageInspect, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerImageRef) (helperapi.DockerImageDetail, error) {
		return d.imageDetail(ctx, q.Image)
	})
	Register(r, helperapi.ActionDockerImageRemove, d.imageRemove)
	RegisterOp(r, o, helperapi.ActionDockerImagePull, OpSpec[helperapi.DockerImagePullRequest]{
		Locks: func(helperapi.DockerImagePullRequest) []string { return []string{LockDocker} }, CancelWhileRunning: true,
		Run: func(ctx context.Context, c helperapi.Caller, req helperapi.DockerImagePullRequest, log io.Writer) (any, error) {
			cl, err := d.Engine(ctx)
			if err != nil {
				return nil, err
			}
			res, err := d.pullImage(ctx, cl, req.Image, log)
			if err == nil {
				d.Log.Info("image pulled", "image", res.Image, "by", c.Username, "remote", c.Remote)
			}
			return res, err
		}})
	RegisterOp(r, o, helperapi.ActionDockerImagePrune, OpSpec[helperapi.DockerImagePruneRequest]{
		Locks: func(helperapi.DockerImagePruneRequest) []string { return []string{LockDocker} }, Run: d.imagePrune})
}

func imageEngineErr(err error, ref string) error {
	if docker.IsNotFound(err) {
		return dockerErr(helperapi.CodeDockerImageNotFound, map[string]any{"image": ref})
	}
	return engineErr(err)
}

// The engine's image list entry.
type imageListEntry struct {
	ID          string   `json:"Id"`
	RepoTags    []string `json:"RepoTags"`
	RepoDigests []string `json:"RepoDigests"`
	Created     int64    `json:"Created"`
	Size        int64    `json:"Size"`
}

// imageTags leaves out the "<none>:<none>" older engines list for an image
// without tags.
func imageTags(tags []string) []string {
	out := []string{}
	for _, t := range tags {
		if t != "" && !strings.HasPrefix(t, "<none>") {
			out = append(out, t)
		}
	}
	return out
}

func imageDigests(digests []string) []string {
	out := []string{}
	for _, d := range digests {
		if d != "" && !strings.HasPrefix(d, "<none>") {
			out = append(out, d)
		}
	}
	return out
}

// imageUsers maps image IDs to the names of the containers made from them.
func imageUsers(ctx context.Context, cl *docker.Client) (map[string][]string, error) {
	list, err := engineContainerList(ctx, cl)
	if err != nil {
		return nil, err
	}
	users := map[string][]string{}
	for _, c := range list {
		users[c.ImageID] = append(users[c.ImageID], containerNameOf(c.Names))
	}
	for _, names := range users {
		sort.Strings(names)
	}
	return users, nil
}

func (d *Docker) imageList(ctx context.Context) (helperapi.DockerImages, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerImages{}, err
	}
	var list []imageListEntry
	if err := cl.GetJSON(ctx, "/images/json", nil, &list); err != nil {
		return helperapi.DockerImages{}, engineErr(err)
	}
	users, err := imageUsers(ctx, cl)
	if err != nil {
		return helperapi.DockerImages{}, err
	}
	out := helperapi.DockerImages{Images: make([]helperapi.DockerImage, 0, len(list))}
	for _, i := range list {
		tags := imageTags(i.RepoTags)
		out.Images = append(out.Images, helperapi.DockerImage{ID: i.ID, Tags: tags, Digests: imageDigests(i.RepoDigests), Size: i.Size,
			Created: i.Created, Containers: len(users[i.ID]), Dangling: len(tags) == 0})
	}
	sort.Slice(out.Images, func(a, b int) bool {
		x, y := out.Images[a], out.Images[b]
		if len(x.Tags) == 0 || len(y.Tags) == 0 {
			if len(x.Tags) != len(y.Tags) {
				return len(x.Tags) > 0
			}
			return x.Created > y.Created
		}
		return x.Tags[0] < y.Tags[0]
	})
	return out, nil
}

// The engine's image details, the fields the panel reads.
type imageInspectEntry struct {
	ID           string   `json:"Id"`
	RepoTags     []string `json:"RepoTags"`
	RepoDigests  []string `json:"RepoDigests"`
	Created      string   `json:"Created"`
	Size         int64    `json:"Size"`
	Architecture string   `json:"Architecture"`
	Variant      string   `json:"Variant"`
	Os           string   `json:"Os"`
	Author       string   `json:"Author"`
	Config       struct {
		Cmd          []string            `json:"Cmd"`
		Entrypoint   []string            `json:"Entrypoint"`
		Env          []string            `json:"Env"`
		WorkingDir   string              `json:"WorkingDir"`
		User         string              `json:"User"`
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
		Volumes      map[string]struct{} `json:"Volumes"`
		Labels       map[string]string   `json:"Labels"`
	} `json:"Config"`
}

func imageKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (d *Docker) imageDetail(ctx context.Context, ref string) (helperapi.DockerImageDetail, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerImageDetail{}, err
	}
	var i imageInspectEntry
	if err := cl.GetJSON(ctx, "/images/"+ref+"/json", nil, &i); err != nil {
		return helperapi.DockerImageDetail{}, imageEngineErr(err, ref)
	}
	var history []struct {
		ID        string   `json:"Id"`
		Created   int64    `json:"Created"`
		CreatedBy string   `json:"CreatedBy"`
		Size      int64    `json:"Size"`
		Comment   string   `json:"Comment"`
		Tags      []string `json:"Tags"`
	}
	if err := cl.GetJSON(ctx, "/images/"+i.ID+"/history", nil, &history); err != nil {
		return helperapi.DockerImageDetail{}, imageEngineErr(err, ref)
	}
	users, err := imageUsers(ctx, cl)
	if err != nil {
		return helperapi.DockerImageDetail{}, err
	}
	arch := i.Architecture
	if i.Variant != "" {
		arch += "/" + i.Variant
	}
	out := helperapi.DockerImageDetail{ID: i.ID, Tags: imageTags(i.RepoTags), Digests: imageDigests(i.RepoDigests), Created: i.Created, Size: i.Size,
		Architecture: arch, Os: i.Os, Author: i.Author, Entrypoint: containerStrings(i.Config.Entrypoint), Cmd: containerStrings(i.Config.Cmd),
		Env: containerStrings(i.Config.Env), WorkingDir: i.Config.WorkingDir, User: i.Config.User, ExposedPorts: imageKeys(i.Config.ExposedPorts),
		Volumes: imageKeys(i.Config.Volumes), Labels: i.Config.Labels, History: []helperapi.DockerImageLayer{}, Containers: containerStrings(users[i.ID])}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	for _, h := range history {
		layer := helperapi.DockerImageLayer{ID: h.ID, Created: h.Created, CreatedBy: tailString(h.CreatedBy, 4000), Size: h.Size, Comment: h.Comment,
			Tags: imageTags(h.Tags)}
		if layer.ID == "<missing>" {
			layer.ID = ""
		}
		out.History = append(out.History, layer)
	}
	return out, nil
}

// imagePullRef splits a reference into what the engine's pull takes: the name
// (with the digest, when there is one) and the tag. A reference with
// neither tag nor digest pulls "latest": the engine would pull every tag.
func imagePullRef(ref string) (from, tag string) {
	if strings.Contains(ref, "@") {
		return ref, ""
	}
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		return ref[:colon], ref[colon+1:]
	}
	return ref, "latest"
}

// A message of the engine's pull stream.
type imagePullMessage struct {
	Status         string `json:"status"`
	ID             string `json:"id"`
	ProgressDetail struct {
		Current int64 `json:"current"`
		Total   int64 `json:"total"`
	} `json:"progressDetail"`
	Error       string `json:"error"`
	ErrorDetail struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
}

// imagePullLog turns the engine's pull messages into log lines a person can
// follow: each layer's steps once, its download and extraction every
// imagePullStep percent (the engine sends a message every few kilobytes).
type imagePullLog struct {
	w io.Writer
	// last is the last status logged per layer, step the last progress
	// step logged per layer and status.
	last   map[string]string
	step   map[string]int64
	digest string
}

// message logs one message; the pull failed when it carries an error.
func (p *imagePullLog) message(m imagePullMessage) error {
	if m.Error != "" || m.ErrorDetail.Message != "" {
		msg := m.ErrorDetail.Message
		if msg == "" {
			msg = m.Error
		}
		return errors.New(msg)
	}
	if rest, ok := strings.CutPrefix(m.Status, "Digest: "); ok {
		p.digest = strings.TrimSpace(rest)
	}
	if m.ID == "" {
		if m.Status != "" {
			_, _ = fmt.Fprintln(p.w, m.Status)
		}
		return nil
	}
	if total := m.ProgressDetail.Total; total > 0 && (m.Status == "Downloading" || m.Status == "Extracting") {
		pct := m.ProgressDetail.Current * 100 / total
		key := m.ID + " " + m.Status
		step := pct / imagePullStep * imagePullStep
		if seen, ok := p.step[key]; ok && step <= seen {
			return nil
		}
		p.step[key] = step
		p.last[m.ID] = m.Status
		_, _ = fmt.Fprintf(p.w, "%s: %s %d%% of %s\n", m.ID, m.Status, step, pullSize(total))
		return nil
	}
	if p.last[m.ID] == m.Status {
		return nil
	}
	p.last[m.ID] = m.Status
	_, _ = fmt.Fprintf(p.w, "%s: %s\n", m.ID, m.Status)
	return nil
}

// followImagePull reads a pull's answer to its end and logs it.
func followImagePull(r io.Reader, log io.Writer) (digest string, err error) {
	p := &imagePullLog{w: log, last: map[string]string{}, step: map[string]int64{}}
	dec := json.NewDecoder(r)
	for {
		var m imagePullMessage
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				return p.digest, nil
			}
			return p.digest, err
		}
		if err := p.message(m); err != nil {
			return p.digest, err
		}
	}
}

// pullSize writes a size the way the engine's progress does (12.3MB).
func pullSize(n int64) string {
	units := []string{"B", "kB", "MB", "GB", "TB"}
	v, i := float64(n), 0
	for v >= 1000 && i < len(units)-1 {
		v /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d%s", n, units[0])
	}
	return fmt.Sprintf("%.1f%s", v, units[i])
}

// pullImage pulls ref with the registry login the helper keeps for its
// registry, logging the progress.
func (d *Docker) pullImage(ctx context.Context, cl *docker.Client, ref string, log io.Writer) (helperapi.DockerImagePulled, error) {
	from, tag := imagePullRef(ref)
	full := from
	if tag != "" {
		full += ":" + tag
	}
	fail := func(msg string) error {
		return dockerErr(helperapi.CodeDockerPullFailed, map[string]any{"image": full, "message": tailString(msg, 600)})
	}
	header := http.Header{}
	auth, err := d.RegistryAuth(ref)
	if err != nil {
		return helperapi.DockerImagePulled{}, err
	}
	if auth != "" {
		header.Set(docker.AuthHeader, auth)
		_, _ = fmt.Fprintf(log, "Pulling %s (with the saved login for %s)\n", full, helperapi.ImageRegistry(ref))
	} else {
		_, _ = fmt.Fprintf(log, "Pulling %s\n", full)
	}
	q := url.Values{"fromImage": {from}}
	if tag != "" {
		q.Set("tag", tag)
	}
	ctx, cancel := context.WithTimeout(ctx, imagePullLimit)
	defer cancel()
	body, err := cl.Stream(ctx, http.MethodPost, "/images/create", q, nil, header)
	if err != nil {
		var de *docker.Error
		if errors.As(err, &de) {
			return helperapi.DockerImagePulled{}, fail(de.Message)
		}
		return helperapi.DockerImagePulled{}, engineErr(err)
	}
	defer func() { _ = body.Close() }()
	digest, err := followImagePull(body, log)
	if err != nil {
		if ctx.Err() != nil {
			return helperapi.DockerImagePulled{}, ctx.Err()
		}
		return helperapi.DockerImagePulled{}, fail(err.Error())
	}
	var info struct {
		ID string `json:"Id"`
	}
	if err := cl.GetJSON(ctx, "/images/"+full+"/json", nil, &info); err != nil {
		return helperapi.DockerImagePulled{}, fail("the image is not there after the pull: " + err.Error())
	}
	_, _ = fmt.Fprintf(log, "Pulled %s (%s)\n", full, dockerShortID(info.ID))
	return helperapi.DockerImagePulled{Image: full, ID: info.ID, Digest: digest}, nil
}

// imageRemove removes an image: every tag of it when named by ID, the one
// tag when named by a reference. One that containers use is refused
// unless forced.
func (d *Docker) imageRemove(ctx context.Context, c helperapi.Caller, req helperapi.DockerImageRemoveRequest) (helperapi.DockerImageRemoved, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerImageRemoved{}, err
	}
	var info struct {
		ID string `json:"Id"`
	}
	if err := cl.GetJSON(ctx, "/images/"+req.Image+"/json", nil, &info); err != nil {
		return helperapi.DockerImageRemoved{}, imageEngineErr(err, req.Image)
	}
	users, err := imageUsers(ctx, cl)
	if err != nil {
		return helperapi.DockerImageRemoved{}, err
	}
	if names := users[info.ID]; len(names) > 0 && !req.Force {
		return helperapi.DockerImageRemoved{}, dockerErr(helperapi.CodeDockerImageInUse, map[string]any{"image": req.Image, "containers": strings.Join(names, ", ")})
	}
	// Whether containers use it was checked here: forcing also lets an
	// image with several tags go by its ID. The engine still refuses an
	// image a running container uses.
	var gone []struct {
		Untagged string `json:"Untagged"`
		Deleted  string `json:"Deleted"`
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := cl.DeleteJSON(ctx, "/images/"+req.Image, url.Values{"force": {"1"}}, &gone); err != nil {
		if docker.IsConflict(err) {
			return helperapi.DockerImageRemoved{}, engineErr(err)
		}
		return helperapi.DockerImageRemoved{}, imageEngineErr(err, req.Image)
	}
	out := helperapi.DockerImageRemoved{Untagged: []string{}, Deleted: []string{}}
	for _, g := range gone {
		if g.Untagged != "" {
			out.Untagged = append(out.Untagged, g.Untagged)
		}
		if g.Deleted != "" {
			out.Deleted = append(out.Deleted, g.Deleted)
		}
	}
	d.Log.Info("image removed", "image", req.Image, "force", req.Force, "by", c.Username, "remote", c.Remote)
	return out, nil
}

// imagePrune removes the dangling images, or with All every image no
// container uses, and logs what went.
func (d *Docker) imagePrune(ctx context.Context, c helperapi.Caller, req helperapi.DockerImagePruneRequest, log io.Writer) (any, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return nil, err
	}
	dangling := "true"
	if req.All {
		dangling = "false"
		_, _ = fmt.Fprintln(log, "Removing every image no container uses")
	} else {
		_, _ = fmt.Fprintln(log, "Removing the images without a tag that no container uses")
	}
	filters, _ := json.Marshal(map[string][]string{"dangling": {dangling}})
	var res struct {
		ImagesDeleted []struct {
			Untagged string `json:"Untagged"`
			Deleted  string `json:"Deleted"`
		} `json:"ImagesDeleted"`
		SpaceReclaimed int64 `json:"SpaceReclaimed"`
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if err := cl.PostJSON(ctx, "/images/prune", url.Values{"filters": {string(filters)}}, nil, &res); err != nil {
		return nil, engineErr(err)
	}
	out := helperapi.DockerImagePruned{Deleted: []string{}, SpaceReclaimed: res.SpaceReclaimed}
	for _, g := range res.ImagesDeleted {
		if g.Untagged != "" {
			_, _ = fmt.Fprintf(log, "Untagged %s\n", g.Untagged)
		}
		if g.Deleted != "" {
			_, _ = fmt.Fprintf(log, "Deleted %s\n", g.Deleted)
			out.Deleted = append(out.Deleted, g.Deleted)
		}
	}
	_, _ = fmt.Fprintf(log, "Reclaimed %s\n", pullSize(res.SpaceReclaimed))
	d.Log.Info("images pruned", "all", req.All, "deleted", len(out.Deleted), "by", c.Username, "remote", c.Remote)
	return out, nil
}
