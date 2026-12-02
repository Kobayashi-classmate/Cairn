// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// DockerFirewall is the firewall's side of the ports containers publish
// (DockerPorts): which host ports they may take, the managed rules that
// open them, and what the firewall does with each (the firewall page).
type DockerFirewall struct {
	Firewall *Firewall
	// Sites knows the apps' and the stream proxies' ports (nil: none).
	Sites *Sites
	// Docker reaches the engine (nil: no engine to ask).
	Docker *Docker
	// Root prefixes /proc and the projects' directory (tests).
	Root string
}

// composeProjectLabel is the label Compose puts on a project's containers.
const composeProjectLabel = "com.docker.compose.project"

// dockerOwnProcesses hold the published ports for Docker itself: a port
// another container takes is Docker's to refuse.
var dockerOwnProcesses = []string{"docker-proxy", "dockerd"}

// RegisterDockerFirewall adds the firewall's Docker actions.
func RegisterDockerFirewall(r *Registry, df *DockerFirewall) {
	Register(r, helperapi.ActionFirewallDockerPorts, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.FirewallDockerPorts, error) {
		return df.Ports(ctx), nil
	})
	Register(r, helperapi.ActionFirewallDockerOpen, func(ctx context.Context, c helperapi.Caller, q helperapi.FirewallDockerPortRequest) (helperapi.FirewallChange, error) {
		return df.change(ctx, c, q, true)
	})
	Register(r, helperapi.ActionFirewallDockerClose, func(ctx context.Context, c helperapi.Caller, q helperapi.FirewallDockerPortRequest) (helperapi.FirewallChange, error) {
		return df.change(ctx, c, q, false)
	})
	Register(r, helperapi.ActionFirewallDockerSync, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.FirewallDockerSync, error) {
		return df.Sync(ctx, io.Discard)
	})
}

// Port checks -------------------------------------------------------------------

func portErr(code string, p helperapi.DockerPublish, more map[string]any) error {
	params := map[string]any{"port": p.HostPort, "protocol": p.Protocol}
	for k, v := range more {
		params[k] = v
	}
	return &helperapi.Error{Code: code, Params: params}
}

// CheckPublish implements DockerPorts: a host port a container would
// publish may not be the panel's (both while it moves), an SSH port, in the
// range apps get their ports from or an app's port outside it (TCP, which
// they all are), a stream proxy's or a port forward's for the same
// protocol, nor one another program listens on (Docker's own listeners
// aside: it refuses a port another container holds itself, and a project
// deployed again takes its own ports back).
func (df *DockerFirewall) CheckPublish(ctx context.Context, ports []helperapi.DockerPublish) error {
	f := df.Firewall
	f.mu.Lock()
	cfg, _ := f.load()
	f.mu.Unlock()
	panel := f.panelPorts()
	ssh := f.sshKept(ctx, cfg).ports
	apps := map[int]string{}
	var streams map[string]helperapi.StreamSpec
	if df.Sites != nil {
		if states, err := df.Sites.states(); err == nil {
			for code, s := range states {
				if s.Spec.Type == helperapi.SiteApp && s.Spec.App != nil {
					apps[s.Spec.App.Port] = code
				}
			}
		}
		streams, _ = df.Sites.streamStates()
	}
	codes := make([]string, 0, len(streams))
	for code := range streams {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, p := range ports {
		if err := p.Validate(); err != nil {
			return &helperapi.Error{Code: "validation.invalid", Params: map[string]any{"field": "ports", "rule": "port"}}
		}
		tcp := p.Protocol == helperapi.ProtoTCP
		switch {
		case tcp && slices.Contains(panel, p.HostPort):
			return portErr(helperapi.CodeDockerPortPanel, p, nil)
		case tcp && slices.Contains(ssh, p.HostPort):
			return portErr(helperapi.CodeDockerPortSSH, p, nil)
		case tcp && apps[p.HostPort] != "":
			return portErr(helperapi.CodeDockerPortApp, p, map[string]any{"site": apps[p.HostPort]})
		case tcp && p.HostPort >= helperapi.AppPortMin && p.HostPort <= helperapi.AppPortMax:
			return portErr(helperapi.CodeDockerPortAppRange, p, map[string]any{"min": helperapi.AppPortMin, "max": helperapi.AppPortMax})
		}
		for _, code := range codes {
			if s := streams[code]; s.Port == p.HostPort && s.Protocol == p.Protocol {
				return portErr(helperapi.CodeDockerPortStream, p, map[string]any{"stream": code})
			}
		}
		for _, fw := range cfg.Forwards {
			if fw.Port == p.HostPort && sharesProtocol(fw.Protocol, p.Protocol) {
				return portErr(helperapi.CodeDockerPortForward, p, nil)
			}
		}
		if process, taken := portHolder(df.Root, p); taken {
			return portErr(helperapi.CodeDockerPortInUse, p, map[string]any{"process": process})
		}
	}
	return nil
}

// publishAddr is the address a port is published on ("" is every IPv4
// address).
func publishAddr(p helperapi.DockerPublish) netip.Addr {
	if a, err := netip.ParseAddr(p.HostIP); err == nil {
		return a.Unmap()
	}
	return netip.IPv4Unspecified()
}

// portHolder names the program, other than Docker's own, that listens on
// the port of p (TCP) or holds it (UDP) on an address p would take too.
func portHolder(root string, p helperapi.DockerPublish) (string, bool) {
	addr := publishAddr(p)
	udp := p.Protocol == helperapi.ProtoUDP
	var inodes []uint64
	for _, s := range procSockets(root, udp) {
		if int(s.local.Port()) != p.HostPort || !udp && s.state != tcpListen {
			continue
		}
		if l := s.local.Addr(); !l.IsUnspecified() && !addr.IsUnspecified() && l != addr {
			continue
		}
		inodes = append(inodes, s.inode)
	}
	if len(inodes) == 0 {
		return "", false
	}
	owner := map[uint64]string{}
	for _, pid := range procPIDs(root) {
		for _, inode := range procSocketInodes(root, pid) {
			if slices.Contains(inodes, inode) {
				comm, _ := procStat(root, pid)
				owner[inode] = comm
			}
		}
	}
	for _, inode := range inodes {
		if comm, ok := owner[inode]; !ok || !slices.Contains(dockerOwnProcesses, comm) {
			return plainName(comm), true
		}
	}
	return "", false
}

// Managed rules -----------------------------------------------------------------

// portSpecs writes ports as rule ports: sorted, runs of neighbors as
// ranges ("8000-8003").
func portSpecs(ports []int) []string {
	ports = slices.Compact(slices.Sorted(slices.Values(ports)))
	var out []string
	for i := 0; i < len(ports); {
		j := i
		for j+1 < len(ports) && ports[j+1] == ports[j]+1 {
			j++
		}
		if j > i {
			out = append(out, strconv.Itoa(ports[i])+"-"+strconv.Itoa(ports[j]))
		} else {
			out = append(out, strconv.Itoa(ports[i]))
		}
		i = j + 1
	}
	return out
}

// specPorts reads rule ports back into port numbers.
func specPorts(specs []string) []int {
	var out []int
	for _, s := range specs {
		if lo, hi, ok := helperapi.ParsePortRange(s); ok {
			for p := lo; p <= hi; p++ {
				out = append(out, p)
			}
		}
	}
	return out
}

// ownedPorts are the ports owner's rules open, by protocol.
func ownedPorts(cfg fwConfig, owner string) map[string][]int {
	out := map[string][]int{}
	for _, r := range cfg.Rules {
		if r.Owner != owner {
			continue
		}
		for _, proto := range protocols(r.Protocol) {
			out[proto] = append(out[proto], specPorts(r.Ports)...)
		}
	}
	return out
}

// setOwned gives owner rules that open ports (by protocol; none: owner has
// no rules), at most FirewallMaxPorts ports or ranges each, in place of the
// ones it has. A rule kept for a protocol keeps its ID and the sources an
// administrator limited it to. It reports whether anything changed.
func setOwned(cfg *fwConfig, owner string, ports map[string][]int) bool {
	var old, others []helperapi.FirewallRule
	at := -1
	for _, r := range cfg.Rules {
		if r.Owner == owner {
			if at < 0 {
				at = len(others)
			}
			old = append(old, r)
			continue
		}
		others = append(others, r)
	}
	var rules []helperapi.FirewallRule
	for _, proto := range []string{helperapi.ProtoTCP, helperapi.ProtoUDP} {
		specs := portSpecs(ports[proto])
		var reuse []helperapi.FirewallRule
		for _, r := range old {
			if r.Protocol == proto {
				reuse = append(reuse, r)
			}
		}
		for i := 0; len(specs) > 0; i++ {
			n := min(len(specs), helperapi.FirewallMaxPorts)
			r := helperapi.FirewallRule{Action: helperapi.FirewallAllow, Protocol: proto, Ports: specs[:n:n], Owner: owner}
			if i < len(reuse) {
				r.ID, r.Sources, r.Note = reuse[i].ID, reuse[i].Sources, reuse[i].Note
			} else {
				r.ID = newHexID("r")
				if len(reuse) > 0 {
					r.Sources = slices.Clone(reuse[0].Sources)
				}
			}
			rules = append(rules, r)
			specs = specs[n:]
		}
	}
	if slices.EqualFunc(old, rules, func(a, b helperapi.FirewallRule) bool {
		return a.ID == b.ID && a.Protocol == b.Protocol && slices.Equal(a.Ports, b.Ports)
	}) {
		return false
	}
	if at < 0 {
		at = len(others)
	}
	cfg.Rules = slices.Concat(others[:at], rules, others[at:])
	return true
}

// publishedPorts groups the ports published on addresses other hosts
// reach by protocol.
func publishedPorts(ports []helperapi.DockerPublish) map[string][]int {
	out := map[string][]int{}
	for _, p := range ports {
		if p.Validate() == nil && !p.Local() {
			out[p.Protocol] = append(out[p.Protocol], p.HostPort)
		}
	}
	return out
}

// OpenPublished implements DockerPorts: owner's rules
// ("docker:container:<name>", "docker:compose:<project>") open the ports
// of ports published on addresses other hosts reach, and only those (the
// ones opened before for owner and not among them close). Like the rules
// of stream proxies and databases it needs no confirmation.
func (df *DockerFirewall) OpenPublished(ctx context.Context, owner string, ports []helperapi.DockerPublish) error {
	if !helperapi.ValidDockerOwner(owner) {
		return &helperapi.Error{Code: "validation.invalid", Params: map[string]any{"field": "owner", "rule": "oneof"}}
	}
	want := publishedPorts(ports)
	return df.Firewall.setManaged(ctx, io.Discard, fmt.Sprintf("Opening the published ports of %s in the firewall.\n", owner),
		func(c *fwConfig) bool { return setOwned(c, owner, want) })
}

// ClosePublished implements DockerPorts: owner's rules go.
func (df *DockerFirewall) ClosePublished(ctx context.Context, owner string) error {
	if !helperapi.ValidDockerOwner(owner) {
		return &helperapi.Error{Code: "validation.invalid", Params: map[string]any{"field": "owner", "rule": "oneof"}}
	}
	return df.Firewall.setManaged(ctx, io.Discard, fmt.Sprintf("Closing the firewall for %s.\n", owner),
		func(c *fwConfig) bool { return setOwned(c, owner, nil) })
}

// The engine ----------------------------------------------------------------------

// dockerContainer is what the firewall reads of a container in the
// engine's list (GET /containers/json).
type dockerContainer struct {
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
	Ports  []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
}

func (c dockerContainer) name() string {
	for _, n := range c.Names {
		// The others are links of other containers' ("/web/db").
		if n = strings.TrimPrefix(n, "/"); !strings.Contains(n, "/") {
			return n
		}
	}
	return ""
}

// dockerInspect is what the firewall reads of one container
// (GET /containers/{name}/json): its ports, published and configured.
type dockerInspect struct {
	Name   string `json:"Name"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		PortBindings map[string][]dockerBinding `json:"PortBindings"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]dockerBinding `json:"Ports"`
	} `json:"NetworkSettings"`
}

type dockerBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// engineState tells whether the engine may be asked: never while its
// service is stopped, or its socket would start it.
func (df *DockerFirewall) engineState(ctx context.Context) (string, *docker.Client) {
	if df.Docker == nil || !dockerPresent(df.Firewall.Root) {
		return helperapi.DockerEngineAbsent, nil
	}
	if systemdRunning() && unitActive(ctx, dockerUnit) != "active" {
		return helperapi.DockerEngineStopped, nil
	}
	return helperapi.DockerEngineRunning, df.Docker.Client()
}

// containers lists the engine's containers (all: with stopped ones too).
func (df *DockerFirewall) containers(ctx context.Context, c *docker.Client, all bool) ([]dockerContainer, error) {
	ctx, cancel := context.WithTimeout(ctx, dockerAskLimit)
	defer cancel()
	q := url.Values{}
	if all {
		q.Set("all", "1")
	}
	var list []dockerContainer
	err := c.GetJSON(ctx, "/containers/json", q, &list)
	return list, err
}

// Exposure --------------------------------------------------------------------------

// dockerExposure works out what the firewall does with a published port:
// on whether the firewall is on, guarded whether its guard is in force,
// rules those in force. It returns the rule that lets every host in (or
// the first that lets some in), and whether one of owner's rules opens the
// port.
func dockerExposure(p helperapi.FirewallDockerPort, on, guarded bool, rules []helperapi.FirewallRule) (exposure, rule string, managed bool) {
	opens := func(r helperapi.FirewallRule) bool {
		return r.Action == helperapi.FirewallAllow && slices.Contains(protocols(r.Protocol), p.Protocol) && portsCover(r.Ports, p.HostPort)
	}
	for _, r := range rules {
		if opens(r) && r.Owner == p.Owner {
			managed = true
		}
	}
	if (helperapi.DockerPublish{HostIP: p.HostIP}).Local() {
		return helperapi.DockerExposureLocal, "", managed
	}
	if !on {
		return helperapi.DockerExposureOff, "", managed
	}
	if !guarded {
		return helperapi.DockerExposureUnguarded, "", managed
	}
	exposure = helperapi.DockerExposureClosed
	for _, r := range rules {
		if !opens(r) {
			continue
		}
		if len(r.Sources) == 0 {
			return helperapi.DockerExposureOpen, r.ID, managed
		}
		if exposure == helperapi.DockerExposureClosed {
			exposure, rule = helperapi.DockerExposureLimited, r.ID
		}
	}
	return exposure, rule, managed
}

// Ports lists the ports the running containers publish, with what the
// firewall does with each.
func (df *DockerFirewall) Ports(ctx context.Context) helperapi.FirewallDockerPorts {
	f := df.Firewall
	f.mu.Lock()
	cfg, _ := f.load()
	f.mu.Unlock()
	sys := f.detect(ctx, cfg)
	out := helperapi.FirewallDockerPorts{Ports: []helperapi.FirewallDockerPort{}}
	ssh := f.sshKept(ctx, cfg).ports
	out.Guard = f.dockerGuardStatus(ctx, cfg, sys, ssh)
	on := sys.conflict == "" && !cfg.Lost && f.active(ctx, &cfg, sys) && f.inForce(ctx, sys)
	out.Firewall = on
	rules := f.render(cfg, ssh).Rules
	var c *docker.Client
	out.Engine, c = df.engineState(ctx)
	if c == nil {
		return out
	}
	list, err := df.containers(ctx, c, false)
	if err != nil {
		out.Engine = helperapi.DockerEngineUnreachable
		return out
	}
	guarded := out.Guard.Active && out.Guard.Reason == ""
	for _, ct := range list {
		name := ct.name()
		if name == "" {
			continue
		}
		project := ct.Labels[composeProjectLabel]
		if !helperapi.ValidComposeProject(project) {
			project = ""
		}
		for _, pp := range ct.Ports {
			if pp.PublicPort == 0 || (pp.Type != helperapi.ProtoTCP && pp.Type != helperapi.ProtoUDP) {
				continue
			}
			p := helperapi.FirewallDockerPort{Container: name, Project: project, HostIP: pp.IP, HostPort: pp.PublicPort,
				ContainerPort: pp.PrivatePort, Protocol: pp.Type, Owner: helperapi.DockerOwner(name, project)}
			p.Exposure, p.Rule, p.Managed = dockerExposure(p, on, guarded, rules)
			out.Ports = append(out.Ports, p)
		}
	}
	slices.SortFunc(out.Ports, func(a, b helperapi.FirewallDockerPort) int {
		if a.HostPort != b.HostPort {
			return a.HostPort - b.HostPort
		}
		return strings.Compare(a.Protocol+a.HostIP+a.Container, b.Protocol+b.HostIP+b.Container)
	})
	return out
}

// Changes from the firewall page ----------------------------------------------------

// published looks up a container's port: whether it publishes it on an
// address other hosts reach, now or when it runs, and the owner of its
// rules.
func (df *DockerFirewall) published(ctx context.Context, q helperapi.FirewallDockerPortRequest) (owner string, ok bool, err error) {
	state, c := df.engineState(ctx)
	switch {
	case state == helperapi.DockerEngineAbsent:
		return "", false, &helperapi.Error{Code: helperapi.CodeDockerNotInstalled}
	case c == nil:
		return "", false, &helperapi.Error{Code: helperapi.CodeDockerUnreachable}
	}
	ask, cancel := context.WithTimeout(ctx, dockerAskLimit)
	defer cancel()
	var in dockerInspect
	if err := c.GetJSON(ask, "/containers/"+url.PathEscape(q.Container)+"/json", nil, &in); err != nil {
		if docker.IsNotFound(err) {
			return helperapi.DockerOwner(q.Container, ""), false, nil
		}
		return "", false, engineErr(err)
	}
	project := in.Config.Labels[composeProjectLabel]
	if !helperapi.ValidComposeProject(project) {
		project = ""
	}
	owner = helperapi.DockerOwner(strings.TrimPrefix(in.Name, "/"), project)
	key := strconv.Itoa(q.Port)
	for _, bindings := range []map[string][]dockerBinding{in.NetworkSettings.Ports, in.HostConfig.PortBindings} {
		for spec, list := range bindings {
			// The container's port and protocol ("80/tcp").
			if _, proto, _ := strings.Cut(spec, "/"); proto != q.Protocol {
				continue
			}
			for _, b := range list {
				if b.HostPort == key && !(helperapi.DockerPublish{HostIP: b.HostIP}).Local() {
					return owner, true, nil
				}
			}
		}
	}
	return owner, false, nil
}

// change opens (open) or closes a published port from the firewall page:
// a change like any other there, with its confirmation. Opening adds the
// port to the rules of the container's owner (its project's, when it is
// in one), closing takes it out of them.
func (df *DockerFirewall) change(ctx context.Context, c helperapi.Caller, q helperapi.FirewallDockerPortRequest, open bool) (helperapi.FirewallChange, error) {
	owner, ok, err := df.published(ctx, q)
	if err != nil {
		return helperapi.FirewallChange{}, err
	}
	notPublished := &helperapi.Error{Code: helperapi.CodeFirewallDockerNotPublished,
		Params: map[string]any{"container": q.Container, "port": q.Port, "protocol": q.Protocol}}
	if open && !ok {
		return helperapi.FirewallChange{}, notPublished
	}
	f := df.Firewall
	f.mu.Lock()
	cfg, err := f.load()
	f.mu.Unlock()
	if err != nil {
		return helperapi.FirewallChange{}, err
	}
	if open && slices.Contains(ownedPorts(cfg, owner)[q.Protocol], q.Port) && cfg.Pending == nil {
		// Opened already: nothing to change, nothing to confirm.
		return helperapi.FirewallChange{}, nil
	}
	kind := "docker.close"
	if open {
		kind = "docker.open"
	}
	return f.change(ctx, c, kind, func(cfg *fwConfig) error {
		ports := ownedPorts(*cfg, owner)
		has := slices.Contains(ports[q.Protocol], q.Port)
		switch {
		case open && has:
			return nil
		case open:
			ports[q.Protocol] = append(ports[q.Protocol], q.Port)
		case !has:
			return &helperapi.Error{Code: helperapi.CodeFirewallNotFound, Params: map[string]any{"owner": owner, "port": q.Port}}
		default:
			ports[q.Protocol] = slices.DeleteFunc(ports[q.Protocol], func(p int) bool { return p == q.Port })
		}
		setOwned(cfg, owner, ports)
		return nil
	})
}

// Cleanup ---------------------------------------------------------------------------

// Sync brings the guard up to date (SyncDockerGuard), and removes the rules
// of containers and projects that are gone: a container's when no
// container has its name, a project's when no container is in it and it
// has no directory of the panel's. The engine is asked only while it runs;
// without an answer, every rule stays.
func (df *DockerFirewall) Sync(ctx context.Context, log io.Writer) (helperapi.FirewallDockerSync, error) {
	var out helperapi.FirewallDockerSync
	changed, gerr := df.Firewall.SyncDockerGuard(ctx, log)
	out.Guard = changed
	f := df.Firewall
	f.mu.Lock()
	cfg, err := f.load()
	f.mu.Unlock()
	if err != nil {
		return out, errors.Join(gerr, err)
	}
	var owners []string
	for _, r := range cfg.Rules {
		if helperapi.ValidDockerOwner(r.Owner) && !slices.Contains(owners, r.Owner) {
			owners = append(owners, r.Owner)
		}
	}
	if len(owners) == 0 {
		return out, gerr
	}
	_, c := df.engineState(ctx)
	if c == nil {
		return out, gerr
	}
	list, err := df.containers(ctx, c, true)
	if err != nil {
		return out, gerr //nolint:nilerr // the engine does not answer: every rule stays
	}
	containers, projects := map[string]bool{}, map[string]bool{}
	for _, ct := range list {
		containers[ct.name()] = true
		if p := ct.Labels[composeProjectLabel]; p != "" {
			projects[p] = true
		}
	}
	var gone []string
	for _, owner := range owners {
		name, project, _ := helperapi.ParseDockerOwner(owner)
		switch {
		case !project && containers[name]:
		case project && (projects[name] || fileExists(filepath.Join(df.Root, DockerProjectsDir, name))):
		default:
			gone = append(gone, owner)
		}
	}
	if len(gone) == 0 {
		return out, gerr
	}
	err = f.setManaged(ctx, log, fmt.Sprintf("Closing the firewall for %s: gone from Docker.\n", strings.Join(gone, ", ")),
		func(c *fwConfig) bool {
			changed := false
			for _, owner := range gone {
				changed = setOwned(c, owner, nil) || changed
			}
			return changed
		})
	if err != nil {
		return out, errors.Join(gerr, err)
	}
	if f.Log != nil {
		f.Log.Info("firewall rules of containers that are gone removed", "owners", gone)
	}
	out.Removed = gone
	return out, gerr
}
