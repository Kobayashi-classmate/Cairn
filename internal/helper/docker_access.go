// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// DockerHostAccess is what a container, or a service of a Compose project,
// asks of the host beyond what a plain container gets: what
// CheckRootAccess judges. Containers fill it from their create request;
// Compose projects from each service of "docker compose config".
type DockerHostAccess struct {
	Privileged bool
	// Namespaces shared with the host: "host" in any of these is the
	// host's.
	NetworkMode, PidMode, IpcMode, UsernsMode, UTSMode, CgroupnsMode string
	// CapAdd are capabilities added to the default set.
	CapAdd []string
	// Devices are host devices made available ("/dev/sda");
	// DeviceRequests counts requests for devices by driver (GPUs).
	Devices        []string
	DeviceRequests int
	// Mounts are the host paths of bind mounts, and of volumes whose
	// driver binds a host directory (local with o=bind, see
	// volumeBindSource).
	Mounts []string
	// VolumeDrivers are the drivers of the named volumes mounted (a
	// plugin's volume may be anything on the host).
	VolumeDrivers []string
	// VolumesFrom are containers whose mounts this one takes over.
	VolumesFrom []string
	// CgroupParent puts the container's control group elsewhere in the
	// tree (into a slice whose sockets the port guard lets through, say).
	CgroupParent string
	// SecurityOpt are the container's security options
	// ("seccomp=unconfined", "label=disable").
	SecurityOpt []string
}

// CheckRootAccess refuses, on a locked server ([security] root_access =
// "never"), what would give root on the host (owner's decision,
// 2026-12-02): privileged containers, the host's network, PID, IPC, UTS,
// user or cgroup namespace, added capabilities, devices (also by driver),
// host directories outside DockerProjectsDir (the engine's socket
// anywhere), volume plugins, another container's mounts, another control
// group parent, and security options other than no-new-privileges and
// SELinux levels. Everything passes on other servers: access to Docker is
// access to root there, and docker.manage is for administrators only.
//
// Callers check every container they create and every Compose project
// they start (after "docker compose config", which resolves variables and
// defaults). A mount path is judged as written and as its links resolve
// now, a path that does not exist yet (the engine makes it) by its nearest
// existing parent; a container that can write under DockerProjectsDir
// could put a link there later, so the caller also refuses a mount source
// that is a link or goes through one (walk it the way openConfDir does)
// before handing it to the engine.
func (d *Docker) CheckRootAccess(a DockerHostAccess) error {
	if !d.Locked() {
		return nil
	}
	refuse := func(what string, extra ...any) error {
		params := map[string]any{"what": what}
		for i := 0; i+1 < len(extra); i += 2 {
			params[extra[i].(string)] = extra[i+1]
		}
		return dockerErr(helperapi.CodeDockerLocked, params)
	}
	switch {
	case a.Privileged:
		return refuse("privileged")
	case isHostMode(a.NetworkMode):
		return refuse("network")
	case isHostMode(a.PidMode):
		return refuse("pid")
	case isHostMode(a.IpcMode):
		return refuse("ipc")
	case isHostMode(a.UsernsMode):
		return refuse("userns")
	case isHostMode(a.UTSMode):
		return refuse("uts")
	case isHostMode(a.CgroupnsMode):
		return refuse("cgroupns")
	case len(a.CapAdd) > 0:
		return refuse("capabilities")
	case len(a.Devices) > 0 || a.DeviceRequests > 0:
		return refuse("devices")
	case len(a.VolumesFrom) > 0:
		return refuse("volumes_from")
	case strings.TrimSpace(a.CgroupParent) != "":
		return refuse("cgroup_parent")
	}
	for _, opt := range a.SecurityOpt {
		if !securityOptAllowed(opt) {
			return refuse("security_opt", "option", opt)
		}
	}
	for _, drv := range a.VolumeDrivers {
		if drv != "" && drv != "local" {
			return refuse("volume_driver", "driver", drv)
		}
	}
	for _, m := range a.Mounts {
		if !mountAllowed(d.Root, m) {
			return refuse("mount", "path", m)
		}
	}
	return nil
}

func isHostMode(mode string) bool { return strings.EqualFold(strings.TrimSpace(mode), "host") }

// securityOptAllowed reports a security option that cannot loosen the
// container's confinement on a locked server: no-new-privileges, and an
// SELinux level, user or role (not its type, not "disable"). seccomp and
// AppArmor profiles, the SELinux type and the masking of /proc and /sys
// stay the engine's defaults.
func securityOptAllowed(opt string) bool {
	k, v, ok := strings.Cut(strings.TrimSpace(opt), "=")
	if !ok {
		k, v, ok = strings.Cut(strings.TrimSpace(opt), ":")
	}
	switch strings.ToLower(k) {
	case "no-new-privileges":
		return !ok || v == "true" || v == "false"
	case "label":
		for _, p := range []string{"level:", "user:", "role:"} {
			if strings.HasPrefix(v, p) {
				return true
			}
		}
	}
	return false
}

// volumeBindSource returns the host directory a local volume's driver
// options bind (type none with o=bind, the way Compose and the docker
// command make one), for DockerHostAccess.Mounts.
func volumeBindSource(opts map[string]string) (string, bool) {
	dev := opts["device"]
	if dev == "" {
		return "", false
	}
	bind := strings.EqualFold(opts["type"], "none") || strings.EqualFold(opts["type"], "bind")
	for _, part := range strings.Split(opts["o"], ",") {
		if p := strings.TrimSpace(part); p == "bind" || p == "rbind" {
			bind = true
		}
	}
	return dev, bind
}

// mountAllowed reports whether a host path may be mounted on a locked
// server: inside DockerProjectsDir as written and with its links followed
// (the engine follows them), never the engine's socket. A path that does
// not exist yet is judged by its nearest existing parent, whose links the
// engine follows when it makes the rest. root prefixes the paths (tests).
func mountAllowed(root, p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	clean := filepath.Clean(p)
	inside := func(q string) bool {
		return strings.HasPrefix(q, DockerProjectsDir+"/") && !strings.HasSuffix(q, ".sock") && filepath.Base(q) != "docker.sock"
	}
	if !inside(clean) {
		return false
	}
	real, ok := resolveExisting(filepath.Join(root, clean))
	if !ok {
		return false
	}
	if root != "" {
		base, ok := resolveExisting(root)
		if !ok {
			return false
		}
		rel, err := filepath.Rel(base, real)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return false
		}
		real = "/" + rel
	}
	return inside(filepath.Clean(real))
}

// resolveExisting follows the links of the longest existing prefix of p
// and appends the rest.
func resolveExisting(p string) (string, bool) {
	rest := ""
	for {
		r, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(r, rest), true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", false
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// DockerPorts is the firewall's side of the ports containers publish on
// the host (P2 plan 1.5), implemented by the firewall. With none set
// (Docker.Ports nil) every port passes and nothing is opened.
type DockerPorts interface {
	// CheckPublish refuses host ports the panel holds or that are taken:
	// the panel's (both while it moves), SSH's, the apps' range and ports,
	// the stream proxies' and port forwards' ports, and ports something
	// else listens on already (a new publish).
	CheckPublish(ctx context.Context, ports []helperapi.DockerPublish) error
	// OpenPublished lets ports published on all addresses in through the
	// firewall, as managed rules of owner ("docker:<container>",
	// "docker:<project>"); ClosePublished drops owner's rules.
	OpenPublished(ctx context.Context, owner string, ports []helperapi.DockerPublish) error
	ClosePublished(ctx context.Context, owner string) error
}

// CheckPublish asks the firewall about ports a container would publish
// (see DockerPorts).
func (d *Docker) CheckPublish(ctx context.Context, ports []helperapi.DockerPublish) error {
	if d.Ports == nil || len(ports) == 0 {
		return nil
	}
	return d.Ports.CheckPublish(ctx, ports)
}

// OpenPublished opens ports for owner in the firewall (see DockerPorts).
func (d *Docker) OpenPublished(ctx context.Context, owner string, ports []helperapi.DockerPublish) error {
	if d.Ports == nil || len(ports) == 0 {
		return nil
	}
	return d.Ports.OpenPublished(ctx, owner, ports)
}

// ClosePublished drops owner's ports from the firewall (see DockerPorts).
func (d *Docker) ClosePublished(ctx context.Context, owner string) error {
	if d.Ports == nil {
		return nil
	}
	return d.Ports.ClosePublished(ctx, owner)
}
