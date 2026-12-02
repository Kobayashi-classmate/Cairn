// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Containers: the list and a container's details, logs, resources and
// processes; starting, stopping and the rest (synchronous: one request to
// the engine each); creating one from a typed spec (an operation: the
// image may have to be pulled first). A new container is checked against
// the locked server's rules (CheckRootAccess) and its published ports
// against the panel's (CheckPublish) before the engine sees it.

const (
	// containerLogsBudget bounds the log lines kept for one answer (the
	// newest are kept), containerLogsReadMax what is read of the engine's
	// answer at all, and containerLogLineMax one line.
	containerLogsBudget  = 4 << 20
	containerLogsReadMax = 128 << 20
	containerLogLineMax  = 16 << 10
	// containerLogFrameMax bounds one frame of a multiplexed log stream (the
	// engine writes a line, at most 16 KiB of it, per frame).
	containerLogFrameMax = 1 << 20
	// containerTopMax bounds the processes listed.
	containerTopMax = 2000
	// containerCallLimit bounds a request to the engine that answers at once.
	containerCallLimit = 30 * time.Second
)

func registerDockerContainers(r *Registry, o *Ops, d *Docker) {
	Register(r, helperapi.ActionDockerContainers, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerContainers, error) {
		return d.containerList(ctx)
	})
	Register(r, helperapi.ActionDockerContainerInspect, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerContainerRef) (helperapi.DockerContainerDetail, error) {
		return d.containerDetail(ctx, q.Container)
	})
	Register(r, helperapi.ActionDockerContainerLogs, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerLogsRequest) (helperapi.DockerLogs, error) {
		return d.containerLogs(ctx, q)
	})
	Register(r, helperapi.ActionDockerContainerStats, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerContainerRef) (helperapi.DockerContainerStats, error) {
		return d.containerStats(ctx, q.Container)
	})
	Register(r, helperapi.ActionDockerContainerTop, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerContainerRef) (helperapi.DockerContainerTop, error) {
		return d.containerTop(ctx, q.Container)
	})
	Register(r, helperapi.ActionDockerContainerAction, d.containerAction)
	Register(r, helperapi.ActionDockerContainerRename, d.containerRename)
	Register(r, helperapi.ActionDockerContainerRemove, d.containerRemove)
	// Creating takes the docker lock: a prune between the pull and the
	// create would remove the image just pulled.
	RegisterOp(r, o, helperapi.ActionDockerContainerCreate, OpSpec[helperapi.DockerContainerCreate]{
		Locks: func(helperapi.DockerContainerCreate) []string { return []string{LockDocker} }, Run: d.containerCreate})
}

// containerOwner names the firewall rules of a container's published ports
// (see DockerPorts); Compose projects' are "docker:compose:<name>".
func containerOwner(name string) string { return "docker:container:" + name }

// containerOpenedPorts reads the ports a container had opened in the
// firewall when it was created (helperapi.DockerOpenedLabel), for a rename
// to open them again under the new name. Entries that are not ports on
// other hosts' reach are left out.
func containerOpenedPorts(labels map[string]string) []helperapi.DockerPublish {
	raw := labels[helperapi.DockerOpenedLabel]
	if raw == "" {
		return nil
	}
	var list []helperapi.DockerPublish
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	out := list[:0]
	for _, p := range list {
		if p.Validate() == nil && !p.Local() {
			out = append(out, p)
		}
	}
	return out
}

// containerEngineErr reports an engine error about a container: one that does
// not exist, or one in the wrong state for the request, else
// docker.engine_error.
func containerEngineErr(err error, ref string) error {
	switch {
	case docker.IsNotFound(err):
		return dockerErr(helperapi.CodeDockerContainerNotFound, map[string]any{"container": ref})
	case errors.Is(err, context.DeadlineExceeded):
		return dockerErr(helperapi.CodeDockerUnreachable, nil)
	}
	return engineErr(err)
}

// The engine's container list entry, the fields the panel reads.
type containerListEntry struct {
	ID              string              `json:"Id"`
	Names           []string            `json:"Names"`
	Image           string              `json:"Image"`
	ImageID         string              `json:"ImageID"`
	Command         string              `json:"Command"`
	Created         int64               `json:"Created"`
	State           string              `json:"State"`
	Status          string              `json:"Status"`
	Ports           []containerListPort `json:"Ports"`
	Labels          map[string]string   `json:"Labels"`
	NetworkSettings struct {
		Networks map[string]struct{} `json:"Networks"`
	} `json:"NetworkSettings"`
}

type containerListPort struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}

// containerNameOf is a container's own name from the engine's names
// ("/web"; a legacy link adds "/other/web").
func containerNameOf(names []string) string {
	for _, n := range names {
		n = strings.TrimPrefix(n, "/")
		if !strings.Contains(n, "/") {
			return n
		}
	}
	if len(names) > 0 {
		return strings.TrimPrefix(names[0], "/")
	}
	return ""
}

// containerHealth reads the health check's state out of the engine's status
// words ("Up 2 minutes (healthy)").
func containerHealth(status string) string {
	switch {
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	}
	return ""
}

// engineContainerList asks the engine for every container.
func engineContainerList(ctx context.Context, cl *docker.Client) ([]containerListEntry, error) {
	var list []containerListEntry
	if err := cl.GetJSON(ctx, "/containers/json", url.Values{"all": {"1"}}, &list); err != nil {
		return nil, engineErr(err)
	}
	return list, nil
}

func (d *Docker) containerList(ctx context.Context) (helperapi.DockerContainers, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerContainers{}, err
	}
	list, err := engineContainerList(ctx, cl)
	if err != nil {
		return helperapi.DockerContainers{}, err
	}
	out := helperapi.DockerContainers{Containers: make([]helperapi.DockerContainer, 0, len(list))}
	for _, c := range list {
		row := helperapi.DockerContainer{ID: c.ID, Name: containerNameOf(c.Names), Image: c.Image, ImageID: c.ImageID, Command: c.Command,
			Created: c.Created, State: c.State, Status: c.Status, Health: containerHealth(c.Status), Ports: []helperapi.DockerPort{},
			Labels: c.Labels, Networks: []string{}}
		if row.Labels == nil {
			row.Labels = map[string]string{}
		}
		row.Project, row.Service = row.Labels[helperapi.ComposeProjectLabel], row.Labels[helperapi.ComposeServiceLabel]
		for _, p := range c.Ports {
			row.Ports = append(row.Ports, helperapi.DockerPort{IP: p.IP, PrivatePort: p.PrivatePort, PublicPort: p.PublicPort, Type: p.Type})
		}
		for n := range c.NetworkSettings.Networks {
			row.Networks = append(row.Networks, n)
		}
		sort.Strings(row.Networks)
		out.Containers = append(out.Containers, row)
	}
	sort.Slice(out.Containers, func(i, j int) bool { return out.Containers[i].Name < out.Containers[j].Name })
	return out, nil
}

// The engine's container details, the fields the panel reads.
type containerInspectEntry struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	Created      string `json:"Created"`
	Image        string `json:"Image"`
	Platform     string `json:"Platform"`
	RestartCount int    `json:"RestartCount"`
	State        struct {
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		Paused     bool   `json:"Paused"`
		Restarting bool   `json:"Restarting"`
		OOMKilled  bool   `json:"OOMKilled"`
		Dead       bool   `json:"Dead"`
		Pid        int    `json:"Pid"`
		ExitCode   int    `json:"ExitCode"`
		Error      string `json:"Error"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		Health     *struct {
			Status        string `json:"Status"`
			FailingStreak int    `json:"FailingStreak"`
			Log           []struct {
				Output string `json:"Output"`
			} `json:"Log"`
		} `json:"Health"`
	} `json:"State"`
	Config struct {
		Image        string              `json:"Image"`
		Cmd          []string            `json:"Cmd"`
		Entrypoint   []string            `json:"Entrypoint"`
		Env          []string            `json:"Env"`
		WorkingDir   string              `json:"WorkingDir"`
		User         string              `json:"User"`
		Hostname     string              `json:"Hostname"`
		Tty          bool                `json:"Tty"`
		Labels       map[string]string   `json:"Labels"`
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode   string `json:"NetworkMode"`
		RestartPolicy struct {
			Name              string `json:"Name"`
			MaximumRetryCount int    `json:"MaximumRetryCount"`
		} `json:"RestartPolicy"`
		Memory     int64 `json:"Memory"`
		NanoCpus   int64 `json:"NanoCpus"`
		Privileged bool  `json:"Privileged"`
		LogConfig  struct {
			Type string `json:"Type"`
		} `json:"LogConfig"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		Mode        string `json:"Mode"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Ports    map[string][]containerPortBinding `json:"Ports"`
		Networks map[string]struct {
			IPAddress         string   `json:"IPAddress"`
			GlobalIPv6Address string   `json:"GlobalIPv6Address"`
			Gateway           string   `json:"Gateway"`
			MacAddress        string   `json:"MacAddress"`
			Aliases           []string `json:"Aliases"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

type containerPortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// name is the container's name without the engine's "/".
func (i containerInspectEntry) name() string { return strings.TrimPrefix(i.Name, "/") }

// running reports a container that has processes (paused ones too).
func (i containerInspectEntry) running() bool { return i.State.Running || i.State.Restarting }

func engineContainerInspect(ctx context.Context, cl *docker.Client, ref string) (containerInspectEntry, error) {
	var info containerInspectEntry
	if err := cl.GetJSON(ctx, "/containers/"+url.PathEscape(ref)+"/json", nil, &info); err != nil {
		return info, containerEngineErr(err, ref)
	}
	return info, nil
}

// containerPorts lists the container's ports from its "80/tcp" keys: the
// published ones with each host binding, the others alone.
func containerPorts(bindings map[string][]containerPortBinding) []helperapi.DockerPort {
	out := []helperapi.DockerPort{}
	for key, list := range bindings {
		port, proto, _ := strings.Cut(key, "/")
		n, err := strconv.Atoi(port)
		if err != nil {
			continue
		}
		if proto == "" {
			proto = "tcp"
		}
		if len(list) == 0 {
			out = append(out, helperapi.DockerPort{PrivatePort: n, Type: proto})
			continue
		}
		for _, b := range list {
			public, _ := strconv.Atoi(b.HostPort)
			out = append(out, helperapi.DockerPort{IP: b.HostIP, PrivatePort: n, PublicPort: public, Type: proto})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.PrivatePort != b.PrivatePort {
			return a.PrivatePort < b.PrivatePort
		}
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		return a.IP < b.IP
	})
	return out
}

func (d *Docker) containerDetail(ctx context.Context, ref string) (helperapi.DockerContainerDetail, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerContainerDetail{}, err
	}
	i, err := engineContainerInspect(ctx, cl, ref)
	if err != nil {
		return helperapi.DockerContainerDetail{}, err
	}
	out := helperapi.DockerContainerDetail{ID: i.ID, Name: i.name(), Image: i.Config.Image, ImageID: i.Image, Created: i.Created,
		Platform: i.Platform, RestartCount: i.RestartCount,
		Entrypoint: containerStrings(i.Config.Entrypoint), Cmd: containerStrings(i.Config.Cmd), Env: containerStrings(i.Config.Env),
		WorkingDir: i.Config.WorkingDir, User: i.Config.User, Hostname: i.Config.Hostname, Tty: i.Config.Tty, Labels: i.Config.Labels,
		Mounts: []helperapi.DockerMount{}, NetworkMode: i.HostConfig.NetworkMode, Networks: []helperapi.DockerContainerNetwork{},
		Ports: containerPorts(i.NetworkSettings.Ports), RestartPolicy: i.HostConfig.RestartPolicy.Name,
		RestartRetries: i.HostConfig.RestartPolicy.MaximumRetryCount, Memory: i.HostConfig.Memory, NanoCPUs: i.HostConfig.NanoCpus,
		Privileged: i.HostConfig.Privileged, LogDriver: i.HostConfig.LogConfig.Type}
	s := i.State
	out.State = helperapi.DockerContainerState{Status: s.Status, Running: s.Running, Paused: s.Paused, Restarting: s.Restarting,
		OOMKilled: s.OOMKilled, Dead: s.Dead, Pid: s.Pid, ExitCode: s.ExitCode, Error: s.Error, StartedAt: s.StartedAt, FinishedAt: s.FinishedAt}
	if h := s.Health; h != nil {
		out.State.Health = &helperapi.DockerHealth{Status: h.Status, FailingStreak: h.FailingStreak}
		if n := len(h.Log); n > 0 {
			out.State.Health.Output = tailString(strings.TrimSpace(h.Log[n-1].Output), 2000)
		}
	}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	out.Project, out.Service = out.Labels[helperapi.ComposeProjectLabel], out.Labels[helperapi.ComposeServiceLabel]
	if out.RestartPolicy == "" {
		out.RestartPolicy = helperapi.DockerRestartNo
	}
	for _, m := range i.Mounts {
		out.Mounts = append(out.Mounts, helperapi.DockerMount{Type: m.Type, Name: m.Name, Source: m.Source, Destination: m.Destination, Mode: m.Mode, RW: m.RW})
	}
	for name, n := range i.NetworkSettings.Networks {
		out.Networks = append(out.Networks, helperapi.DockerContainerNetwork{Name: name, IPAddress: n.IPAddress, IPv6Address: n.GlobalIPv6Address,
			Gateway: n.Gateway, MacAddress: n.MacAddress, Aliases: n.Aliases})
	}
	sort.Slice(out.Networks, func(a, b int) bool { return out.Networks[a].Name < out.Networks[b].Name })
	return out, nil
}

func containerStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// containerAction starts, stops, restarts, kills, pauses or unpauses a
// container. One already in the state asked for is no error.
func (d *Docker) containerAction(ctx context.Context, c helperapi.Caller, req helperapi.DockerContainerActionRequest) (helperapi.Empty, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.Empty{}, err
	}
	q := url.Values{}
	limit := containerCallLimit
	if req.Action == helperapi.DockerStop || req.Action == helperapi.DockerRestart {
		// The container's own stop timeout applies when none is given; it
		// is 10 seconds unless the container says otherwise.
		limit = 2 * time.Minute
		if req.Timeout != nil {
			q.Set("t", strconv.Itoa(*req.Timeout))
			limit = time.Duration(*req.Timeout)*time.Second + time.Minute
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err = cl.PostJSON(ctx, "/containers/"+url.PathEscape(req.Container)+"/"+req.Action, q, nil, nil)
	switch {
	case err == nil, docker.StatusOf(err) == http.StatusNotModified:
	case docker.IsConflict(err) && (req.Action == helperapi.DockerKill || req.Action == helperapi.DockerPause):
		return helperapi.Empty{}, dockerErr(helperapi.CodeDockerContainerNotRunning, map[string]any{"container": req.Container})
	default:
		return helperapi.Empty{}, containerEngineErr(err, req.Container)
	}
	d.Log.Info("container "+req.Action, "container", req.Container, "by", c.Username, "remote", c.Remote)
	return helperapi.Empty{}, nil
}

// containerRename renames a container. The firewall rules of its ports go
// with the old name, and the ports it had opened when it was created are
// opened again under the new one.
func (d *Docker) containerRename(ctx context.Context, c helperapi.Caller, req helperapi.DockerContainerRenameRequest) (helperapi.Empty, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.Empty{}, err
	}
	info, err := engineContainerInspect(ctx, cl, req.Container)
	if err != nil {
		return helperapi.Empty{}, err
	}
	old := info.name()
	if old == req.Name {
		return helperapi.Empty{}, nil
	}
	err = cl.PostJSON(ctx, "/containers/"+url.PathEscape(info.ID)+"/rename", url.Values{"name": {req.Name}}, nil, nil)
	switch {
	case err == nil:
	case docker.IsConflict(err):
		return helperapi.Empty{}, dockerErr(helperapi.CodeDockerNameTaken, map[string]any{"name": req.Name})
	default:
		return helperapi.Empty{}, containerEngineErr(err, req.Container)
	}
	d.Log.Info("container renamed", "container", old, "name", req.Name, "by", c.Username, "remote", c.Remote)
	// The container has its new name already: a failure here is the
	// firewall's, reported as such.
	if err := d.ClosePublished(ctx, containerOwner(old)); err != nil {
		return helperapi.Empty{}, err
	}
	if opened := containerOpenedPorts(info.Config.Labels); len(opened) > 0 {
		if err := d.OpenPublished(ctx, containerOwner(req.Name), opened); err != nil {
			return helperapi.Empty{}, err
		}
	}
	return helperapi.Empty{}, nil
}

// containerRemove removes a container (a running one only when forced),
// and the firewall rules of its ports.
func (d *Docker) containerRemove(ctx context.Context, c helperapi.Caller, req helperapi.DockerContainerRemoveRequest) (helperapi.Empty, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.Empty{}, err
	}
	info, err := engineContainerInspect(ctx, cl, req.Container)
	if err != nil {
		return helperapi.Empty{}, err
	}
	if info.running() && !req.Force {
		return helperapi.Empty{}, dockerErr(helperapi.CodeDockerContainerRunning, map[string]any{"container": info.name()})
	}
	q := url.Values{}
	if req.Force {
		q.Set("force", "1")
	}
	if req.Volumes {
		q.Set("v", "1")
	}
	ctx2, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := cl.Delete(ctx2, "/containers/"+url.PathEscape(info.ID), q); err != nil && !docker.IsNotFound(err) {
		return helperapi.Empty{}, containerEngineErr(err, req.Container)
	}
	d.Log.Info("container removed", "container", info.name(), "volumes", req.Volumes, "by", c.Username, "remote", c.Remote)
	if err := d.ClosePublished(ctx, containerOwner(info.name())); err != nil {
		// The container is gone; the firewall's cleanup drops the rules of
		// containers that no longer exist.
		d.Log.Warn("closing the firewall rules of a removed container failed", "container", info.name(), "err", err)
	}
	return helperapi.Empty{}, nil
}

// containerLogs reads the last lines of a container's log, each with its
// time.
func (d *Docker) containerLogs(ctx context.Context, req helperapi.DockerLogsRequest) (helperapi.DockerLogs, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerLogs{}, err
	}
	info, err := engineContainerInspect(ctx, cl, req.Container)
	if err != nil {
		return helperapi.DockerLogs{}, err
	}
	tail := req.Tail
	if tail == 0 {
		tail = helperapi.DockerLogTailDefault
	}
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}, "tail": {strconv.Itoa(tail)}}
	var since time.Time
	if req.Since != "" {
		since, _ = time.Parse(time.RFC3339Nano, req.Since)
		q.Set("since", fmt.Sprintf("%d.%09d", since.Unix(), since.Nanosecond()))
	}
	ctx, cancel := context.WithTimeout(ctx, containerCallLimit)
	defer cancel()
	body, err := cl.Stream(ctx, http.MethodGet, "/containers/"+url.PathEscape(info.ID)+"/logs", q, nil, nil)
	if err != nil {
		return helperapi.DockerLogs{}, containerEngineErr(err, req.Container)
	}
	defer func() { _ = body.Close() }()
	lines, truncated, err := containerLogLines(body, info.Config.Tty, containerLogsBudget)
	if err != nil {
		return helperapi.DockerLogs{}, err
	}
	if !since.IsZero() {
		// The engine counts a line at the very time asked for as after it;
		// a poll that asks from its last line would get that line again.
		kept := lines[:0]
		for _, l := range lines {
			if t, err := time.Parse(time.RFC3339Nano, l.Time); err != nil || t.After(since) {
				kept = append(kept, l)
			}
		}
		lines = kept
	}
	return helperapi.DockerLogs{Lines: lines, Truncated: truncated}, nil
}

// containerLogCollector splits a log stream into lines and keeps the newest of
// them within a budget of bytes.
type containerLogCollector struct {
	lines   []helperapi.DockerLogLine
	size    int
	budget  int
	dropped bool
	partial [3][]byte
}

func (l *containerLogCollector) add(stream int, data []byte) {
	buf := append(l.partial[stream], data...)
	for {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			break
		}
		l.line(stream, buf[:i])
		buf = buf[i+1:]
	}
	if len(buf) > containerLogFrameMax {
		// A line without an end: keep what can be shown of it.
		l.line(stream, buf)
		buf = nil
	}
	l.partial[stream] = slices.Clone(buf)
}

func (l *containerLogCollector) flush() {
	for s := range l.partial {
		if len(l.partial[s]) > 0 {
			l.line(s, l.partial[s])
			l.partial[s] = nil
		}
	}
}

// line keeps one line: its time (the engine's prefix, with timestamps on)
// and its text, without a carriage return at the end, cut to
// containerLogLineMax.
func (l *containerLogCollector) line(stream int, raw []byte) {
	text := strings.TrimSuffix(string(raw), "\r")
	stamp := ""
	if first, rest, ok := strings.Cut(text, " "); ok {
		if _, err := time.Parse(time.RFC3339Nano, first); err == nil {
			stamp, text = first, rest
		}
	} else if _, err := time.Parse(time.RFC3339Nano, text); err == nil {
		stamp, text = text, ""
	}
	if len(text) > containerLogLineMax {
		text = text[:containerLogLineMax]
	}
	name := "stdout"
	if stream == 2 {
		name = "stderr"
	}
	l.lines = append(l.lines, helperapi.DockerLogLine{Time: stamp, Stream: name, Text: text})
	l.size += len(text) + len(stamp) + 16
	drop := 0
	for l.size > l.budget && drop < len(l.lines)-1 {
		old := l.lines[drop]
		l.size -= len(old.Text) + len(old.Time) + 16
		drop++
	}
	if drop > 0 {
		l.lines = slices.Delete(l.lines, 0, drop)
		l.dropped = true
	}
}

// containerLogLines reads a log answer: the raw stream of a container with a
// TTY, else the engine's multiplexed frames (an 8-byte header: the stream,
// 1 stdout or 2 stderr, three zero bytes and the length, big-endian). The
// newest lines within budget bytes are kept; truncated reports that older
// ones were left out.
func containerLogLines(r io.Reader, tty bool, budget int) (lines []helperapi.DockerLogLine, truncated bool, err error) {
	col := &containerLogCollector{budget: budget}
	cr := &io.LimitedReader{R: r, N: containerLogsReadMax}
	if tty {
		buf := make([]byte, 32<<10)
		for {
			n, rerr := cr.Read(buf)
			col.add(1, buf[:n])
			if rerr != nil {
				break
			}
		}
	} else {
		br := bufio.NewReaderSize(cr, 64<<10)
		var hdr [8]byte
		for {
			if _, rerr := io.ReadFull(br, hdr[:]); rerr != nil {
				if !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
					return nil, false, rerr
				}
				break
			}
			stream, size := int(hdr[0]), binary.BigEndian.Uint32(hdr[4:])
			if stream > 2 || size > containerLogFrameMax {
				return nil, false, fmt.Errorf("docker: a log frame of stream %d and %d bytes", stream, size)
			}
			if stream == 0 {
				stream = 1
			}
			frame := make([]byte, size)
			n, rerr := io.ReadFull(br, frame)
			col.add(stream, frame[:n])
			if rerr != nil {
				break
			}
		}
	}
	col.flush()
	if col.lines == nil {
		col.lines = []helperapi.DockerLogLine{}
	}
	return col.lines, col.dropped || cr.N <= 0, nil
}

// The engine's one-shot statistics, the fields the panel reads.
type containerStatsEntry struct {
	CPU    containerCPUStats `json:"cpu_stats"`
	PreCPU containerCPUStats `json:"precpu_stats"`
	Memory struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		Rx uint64 `json:"rx_bytes"`
		Tx uint64 `json:"tx_bytes"`
	} `json:"networks"`
	Blkio struct {
		IOServiceBytesRecursive []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
	PIDs struct {
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
}

type containerCPUStats struct {
	Usage struct {
		Total  uint64   `json:"total_usage"`
		PerCPU []uint64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	System uint64 `json:"system_cpu_usage"`
	Online uint32 `json:"online_cpus"`
}

func statsInt(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// containerStatsOf computes what docker stats shows from one sample: the CPU used
// since the previous sample the engine took, as a share of one CPU; the
// memory used without the page cache the kernel can drop (inactive_file
// on cgroup v2, total_inactive_file on v1); the network and block I/O
// totals; the processes.
func containerStatsOf(s containerStatsEntry, running bool) helperapi.DockerContainerStats {
	out := helperapi.DockerContainerStats{Running: running}
	online := int(s.CPU.Online)
	if online == 0 {
		online = len(s.CPU.Usage.PerCPU)
	}
	out.OnlineCPUs = online
	if s.CPU.Usage.Total > s.PreCPU.Usage.Total && s.CPU.System > s.PreCPU.System && online > 0 {
		cpu := float64(s.CPU.Usage.Total - s.PreCPU.Usage.Total)
		system := float64(s.CPU.System - s.PreCPU.System)
		out.CPUPercent = math.Round(cpu/system*float64(online)*100*100) / 100
	}
	usage := s.Memory.Usage
	inactive, ok := s.Memory.Stats["inactive_file"]
	if !ok {
		inactive = s.Memory.Stats["total_inactive_file"]
	}
	if inactive < usage {
		usage -= inactive
	}
	out.MemoryUsage, out.MemoryLimit = statsInt(usage), statsInt(s.Memory.Limit)
	if s.Memory.Limit > 0 {
		out.MemoryPercent = math.Round(float64(usage)/float64(s.Memory.Limit)*100*100) / 100
	}
	for _, n := range s.Networks {
		out.NetRx += statsInt(n.Rx)
		out.NetTx += statsInt(n.Tx)
	}
	for _, e := range s.Blkio.IOServiceBytesRecursive {
		switch strings.ToLower(e.Op) {
		case "read":
			out.BlockRead += statsInt(e.Value)
		case "write":
			out.BlockWrite += statsInt(e.Value)
		}
	}
	out.PIDs = statsInt(s.PIDs.Current)
	return out
}

func (d *Docker) containerStats(ctx context.Context, ref string) (helperapi.DockerContainerStats, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerContainerStats{}, err
	}
	info, err := engineContainerInspect(ctx, cl, ref)
	if err != nil {
		return helperapi.DockerContainerStats{}, err
	}
	if !info.running() {
		return helperapi.DockerContainerStats{}, nil
	}
	// Not streamed: the engine takes two samples (a second apart) so that
	// the CPU used between them is known.
	ctx, cancel := context.WithTimeout(ctx, containerCallLimit)
	defer cancel()
	var s containerStatsEntry
	if err := cl.GetJSON(ctx, "/containers/"+url.PathEscape(info.ID)+"/stats", url.Values{"stream": {"false"}}, &s); err != nil {
		return helperapi.DockerContainerStats{}, containerEngineErr(err, ref)
	}
	return containerStatsOf(s, true), nil
}

func (d *Docker) containerTop(ctx context.Context, ref string) (helperapi.DockerContainerTop, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerContainerTop{}, err
	}
	var top struct {
		Titles    []string   `json:"Titles"`
		Processes [][]string `json:"Processes"`
	}
	err = cl.GetJSON(ctx, "/containers/"+url.PathEscape(ref)+"/top", nil, &top)
	switch {
	case err == nil:
	case docker.IsConflict(err):
		return helperapi.DockerContainerTop{}, dockerErr(helperapi.CodeDockerContainerNotRunning, map[string]any{"container": ref})
	default:
		return helperapi.DockerContainerTop{}, containerEngineErr(err, ref)
	}
	if len(top.Processes) > containerTopMax {
		top.Processes = top.Processes[:containerTopMax]
	}
	return helperapi.DockerContainerTop{Titles: containerStrings(top.Titles), Processes: append([][]string{}, top.Processes...)}, nil
}

// The engine's request to create a container. It has no field for
// privileges, capabilities, devices, security options or the host's
// namespaces: nothing the spec does not have can be sent.
type containerCreateEntry struct {
	Image        string              `json:"Image"`
	Cmd          []string            `json:"Cmd,omitempty"`
	Env          []string            `json:"Env,omitempty"`
	Labels       map[string]string   `json:"Labels,omitempty"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	HostConfig   containerHostConfig `json:"HostConfig"`
}

type containerHostConfig struct {
	PortBindings  map[string][]containerPortBinding `json:"PortBindings,omitempty"`
	Mounts        []containerMountEntry             `json:"Mounts,omitempty"`
	NetworkMode   string                            `json:"NetworkMode,omitempty"`
	RestartPolicy containerRestartPolicy            `json:"RestartPolicy"`
	Memory        int64                             `json:"Memory,omitempty"`
	NanoCPUs      int64                             `json:"NanoCpus,omitempty"`
}

type containerMountEntry struct {
	Type        string                `json:"Type"`
	Source      string                `json:"Source"`
	Target      string                `json:"Target"`
	ReadOnly    bool                  `json:"ReadOnly,omitempty"`
	BindOptions *containerBindOptions `json:"BindOptions,omitempty"`
}

type containerBindOptions struct {
	// CreateMountpoint makes a missing host directory, as -v does (API
	// 1.44).
	CreateMountpoint bool `json:"CreateMountpoint"`
}

type containerRestartPolicy struct {
	Name              string `json:"Name"`
	MaximumRetryCount int    `json:"MaximumRetryCount,omitempty"`
}

// containerCreateBody turns a spec into the engine's request.
func containerCreateBody(req helperapi.DockerContainerCreate) containerCreateEntry {
	body := containerCreateEntry{Image: req.Image, Cmd: req.Command, Env: req.Env, Labels: req.Labels}
	// The ports to open in the firewall are recorded on the container, so
	// that a rename opens them again under its new name.
	var open []helperapi.DockerPublish
	for _, p := range req.Ports {
		if p.Open && !p.Local() {
			open = append(open, p.DockerPublish)
		}
	}
	if len(open) > 0 {
		raw, _ := json.Marshal(open)
		body.Labels = maps.Clone(req.Labels)
		if body.Labels == nil {
			body.Labels = map[string]string{}
		}
		body.Labels[helperapi.DockerOpenedLabel] = string(raw)
	}
	if len(req.Ports) > 0 {
		body.ExposedPorts = map[string]struct{}{}
		body.HostConfig.PortBindings = map[string][]containerPortBinding{}
		for _, p := range req.Ports {
			key := strconv.Itoa(p.ContainerPort) + "/" + p.Protocol
			body.ExposedPorts[key] = struct{}{}
			body.HostConfig.PortBindings[key] = append(body.HostConfig.PortBindings[key],
				containerPortBinding{HostIP: p.HostIP, HostPort: strconv.Itoa(p.HostPort)})
		}
	}
	for _, m := range req.Mounts {
		em := containerMountEntry{Type: m.Type, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly}
		if m.Type == helperapi.DockerMountBind {
			em.BindOptions = &containerBindOptions{CreateMountpoint: true}
		}
		body.HostConfig.Mounts = append(body.HostConfig.Mounts, em)
	}
	body.HostConfig.NetworkMode = req.Network
	body.HostConfig.RestartPolicy.Name = req.Restart
	if body.HostConfig.RestartPolicy.Name == "" {
		body.HostConfig.RestartPolicy.Name = helperapi.DockerRestartNo
	}
	if req.Restart == helperapi.DockerRestartOnFailure {
		body.HostConfig.RestartPolicy.MaximumRetryCount = req.RestartRetries
	}
	body.HostConfig.Memory = req.Memory
	body.HostConfig.NanoCPUs = int64(math.Round(req.CPUs * 1e9))
	return body
}

// containerHostAccess is what a container created with body asks of the host, for
// CheckRootAccess: its network, its host directories, and the volumes it
// mounts that exist already (their driver, and the host directory a local
// one binds); a volume the engine makes for it is plain.
func containerHostAccess(ctx context.Context, cl *docker.Client, body containerCreateEntry) (DockerHostAccess, error) {
	a := DockerHostAccess{NetworkMode: body.HostConfig.NetworkMode}
	for _, m := range body.HostConfig.Mounts {
		if m.Type == helperapi.DockerMountBind {
			a.Mounts = append(a.Mounts, m.Source)
			continue
		}
		var vol struct {
			Driver  string            `json:"Driver"`
			Options map[string]string `json:"Options"`
		}
		err := cl.GetJSON(ctx, "/volumes/"+url.PathEscape(m.Source), nil, &vol)
		switch {
		case docker.IsNotFound(err):
			continue
		case err != nil:
			return a, engineErr(err)
		}
		a.VolumeDrivers = append(a.VolumeDrivers, vol.Driver)
		if src, ok := volumeBindSource(vol.Options); ok {
			a.Mounts = append(a.Mounts, src)
		}
	}
	return a, nil
}

// containerMountThroughLink reports whether a host path, or one of its parents
// that exists, is a symbolic link (or cannot be looked at). The engine
// makes what is missing below the last existing directory. root prefixes
// the path (tests).
func containerMountThroughLink(root, p string) bool {
	cur := root
	if cur == "" {
		cur = "/"
	}
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Clean(p), "/"), "/") {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return false
		case err != nil:
			return true
		case fi.Mode()&fs.ModeSymlink != 0:
			return true
		}
	}
	return false
}

// checkCreate applies the locked server's rules to a container about to be
// created: what it asks of the host, and on a locked server no host
// directory that is a link or goes through one (a container that can
// write under DockerProjectsDir could have put the link there).
func (d *Docker) checkCreate(ctx context.Context, cl *docker.Client, body containerCreateEntry) error {
	a, err := containerHostAccess(ctx, cl, body)
	if err != nil {
		return err
	}
	if err := d.CheckRootAccess(a); err != nil {
		return err
	}
	if !d.Locked() {
		return nil
	}
	for _, m := range a.Mounts {
		if containerMountThroughLink(d.Root, m) {
			return dockerErr(helperapi.CodeDockerLocked, map[string]any{"what": "mount_link", "path": m})
		}
	}
	return nil
}

// containerCreate creates a container (pulling its image first when it is
// missing), starts it, and opens the ports asked for in the firewall. A
// container that does not start is removed again: the form can be sent
// once more as it is.
func (d *Docker) containerCreate(ctx context.Context, c helperapi.Caller, req helperapi.DockerContainerCreate, log io.Writer) (any, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return nil, err
	}
	if req.Name != "" {
		if _, err := engineContainerInspect(ctx, cl, req.Name); err == nil {
			return nil, dockerErr(helperapi.CodeDockerNameTaken, map[string]any{"name": req.Name})
		} else if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeDockerContainerNotFound {
			return nil, err
		}
	}
	body := containerCreateBody(req)
	if err := d.checkCreate(ctx, cl, body); err != nil {
		return nil, err
	}
	publish := make([]helperapi.DockerPublish, 0, len(req.Ports))
	var open []helperapi.DockerPublish
	for _, p := range req.Ports {
		publish = append(publish, p.DockerPublish)
		if p.Open && !p.Local() {
			open = append(open, p.DockerPublish)
		}
	}
	if err := d.CheckPublish(ctx, publish); err != nil {
		return nil, err
	}
	res := helperapi.DockerContainerCreated{}
	switch err := cl.GetJSON(ctx, "/images/"+req.Image+"/json", nil, &struct{}{}); {
	case docker.IsNotFound(err):
		if _, err := d.pullImage(ctx, cl, req.Image, log); err != nil {
			return nil, err
		}
		res.Pulled = true
	case err != nil:
		return nil, engineErr(err)
	}

	_, _ = fmt.Fprintf(log, "Creating the container from %s\n", req.Image)
	q := url.Values{}
	if req.Name != "" {
		q.Set("name", req.Name)
	}
	var created struct {
		ID       string   `json:"Id"`
		Warnings []string `json:"Warnings"`
	}
	if err := cl.PostJSON(ctx, "/containers/create", q, body, &created); err != nil {
		if docker.IsConflict(err) && req.Name != "" {
			return nil, dockerErr(helperapi.CodeDockerNameTaken, map[string]any{"name": req.Name})
		}
		return nil, engineErr(err)
	}
	for _, w := range created.Warnings {
		_, _ = fmt.Fprintf(log, "Docker: %s\n", w)
	}
	res.ID, res.Name = created.ID, req.Name
	if info, err := engineContainerInspect(ctx, cl, created.ID); err == nil {
		res.Name = info.name()
	}
	_, _ = fmt.Fprintf(log, "Created container %s (%s)\n", res.Name, dockerShortID(created.ID))
	d.Log.Info("container created", "container", res.Name, "image", req.Image, "by", c.Username, "remote", c.Remote)

	if req.Start {
		_, _ = fmt.Fprintf(log, "Starting %s\n", res.Name)
		if err := cl.PostJSON(ctx, "/containers/"+created.ID+"/start", nil, nil, nil); err != nil && docker.StatusOf(err) != http.StatusNotModified {
			msg := err.Error()
			var de *docker.Error
			if errors.As(err, &de) {
				msg = de.Message
			}
			_, _ = fmt.Fprintf(log, "It did not start: %s\nRemoving it again\n", msg)
			if rerr := cl.Delete(context.WithoutCancel(ctx), "/containers/"+created.ID, url.Values{"force": {"1"}, "v": {"1"}}); rerr != nil {
				_, _ = fmt.Fprintf(log, "Removing it failed: %v\n", rerr)
			}
			return nil, dockerErr(helperapi.CodeDockerContainerStartFailed, map[string]any{"name": res.Name, "message": tailString(msg, 600)})
		}
		res.Started = true
	}
	if len(open) > 0 {
		_, _ = fmt.Fprintf(log, "Opening %s in the firewall\n", containerPublishText(open))
		if err := d.OpenPublished(ctx, containerOwner(res.Name), open); err != nil {
			_, _ = fmt.Fprintf(log, "The container is there, but its ports could not be opened in the firewall: %v\n", err)
			return nil, err
		}
		res.Opened = open
	}
	return res, nil
}

// containerPublishText lists ports as "0.0.0.0:8080/tcp, [::]:53/udp".
func containerPublishText(ports []helperapi.DockerPublish) string {
	parts := make([]string, 0, len(ports))
	for _, p := range ports {
		ip := p.HostIP
		switch {
		case ip == "":
			ip = "*"
		case strings.Contains(ip, ":"):
			ip = "[" + ip + "]"
		}
		parts = append(parts, fmt.Sprintf("%s:%d/%s", ip, p.HostPort, p.Protocol))
	}
	return strings.Join(parts, ", ")
}

// dockerShortID is an object's ID as the docker command prints it.
func dockerShortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
