// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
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
	NetworkMode, PidMode, IpcMode, UsernsMode string
	// CapAdd are capabilities added to the default set.
	CapAdd []string
	// Devices are host devices made available ("/dev/sda").
	Devices []string
	// Mounts are the host paths of bind mounts, and of volumes whose
	// driver binds a host directory (local with o=bind).
	Mounts []string
	// SecurityOpt are the container's security options
	// ("seccomp=unconfined", "label=disable").
	SecurityOpt []string
}

// CheckRootAccess refuses, on a locked server ([security] root_access =
// "never"), what would give root on the host (owner's decision,
// 2026-12-02): privileged containers, the host's network, PID, IPC or user
// namespace, added capabilities, devices, host directories outside
// DockerProjectsDir (the engine's socket anywhere), and security options
// that turn confinement off. Everything passes on other servers: access to
// Docker is access to root there, and docker.manage is for administrators
// only.
//
// Callers check every container they create and every Compose project
// they start (after "docker compose config", which resolves variables and
// defaults). A mount path is judged as written and as its links resolve
// now; a container that can write under DockerProjectsDir could put a link
// there later, so the caller also refuses a mount source that is a link
// or goes through one (walk it the way openConfDir does) before handing
// it to the engine.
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
	case len(a.CapAdd) > 0:
		return refuse("capabilities")
	case len(a.Devices) > 0:
		return refuse("devices")
	}
	for _, opt := range a.SecurityOpt {
		if unconfined(opt) {
			return refuse("security_opt", "option", opt)
		}
	}
	for _, m := range a.Mounts {
		if !mountAllowed(m) {
			return refuse("mount", "path", m)
		}
	}
	return nil
}

func isHostMode(mode string) bool { return mode == "host" }

// unconfined reports a security option that turns a confinement off:
// seccomp, AppArmor or SELinux labels, or the masking of /proc and /sys.
func unconfined(opt string) bool {
	k, v, ok := strings.Cut(opt, "=")
	if !ok {
		k, v, ok = strings.Cut(opt, ":")
	}
	if !ok {
		return false
	}
	switch k {
	case "seccomp", "apparmor", "systempaths":
		return v == "unconfined"
	case "label":
		return v == "disable" || v == "type:spc_t" || strings.HasPrefix(v, "type:unconfined")
	}
	return false
}

// mountAllowed reports whether a host path may be mounted on a locked
// server: inside DockerProjectsDir, as written and with its links resolved,
// and never the engine's socket.
func mountAllowed(p string) bool {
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
	if real, err := filepath.EvalSymlinks(clean); err == nil && !inside(real) {
		return false
	}
	return true
}
