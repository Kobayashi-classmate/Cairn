// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import "strings"

// Containers' published ports and the firewall (P2 plan 1.5). Docker
// publishes a port by translating its connections to the container's
// address before the host's input rules see them, so no firewall backend
// stops them. While the firewall is on and Docker is on the host, Cairn's
// table inet cairn_docker lets a new connection from another host through
// to a published port only when the firewall's rules let that port in (the
// same sources, trusted and blocked addresses); with the firewall off,
// Docker's default holds and every published port is open.
//
// Ports are opened for a container or a Compose project with managed rules
// of the owner "docker:container:<container>" or "docker:compose:<project>"
// (DockerOwner), by the container and Compose actions (without
// confirmation, as stream proxies and databases do) and from the firewall
// page (with it, like every other change there).
const (
	ActionFirewallDockerPorts = "firewall.docker.ports" // synchronous: the containers' published ports and what the firewall does with them
	ActionFirewallDockerOpen  = "firewall.docker.open"  // synchronous: let every host reach a published port (confirm within 60 s)
	ActionFirewallDockerClose = "firewall.docker.close" // synchronous: take the panel's rule for a published port away (confirm within 60 s)
	ActionFirewallDockerSync  = "firewall.docker.sync"  // synchronous: the guard brought up to date, the rules of containers that are gone removed
)

// Owners of rules opened for Docker: OwnerDockerPrefix marks them all,
// OwnerDockerContainerPrefix a container's ("docker:container:<name>") and
// OwnerDockerComposePrefix a Compose project's ("docker:compose:<name>"):
// a container and a project may have the same name.
const (
	OwnerDockerPrefix          = "docker:"
	OwnerDockerContainerPrefix = "docker:container:"
	OwnerDockerComposePrefix   = "docker:compose:"
)

// DockerOwner is the owner of the rules that open a container's ports: its
// Compose project's when it belongs to one, its own otherwise.
func DockerOwner(container, project string) string {
	if project != "" {
		return OwnerDockerComposePrefix + project
	}
	return OwnerDockerContainerPrefix + container
}

// ParseDockerOwner reads the owner of a container's or a project's rules:
// the name, and whether it is a project's. ok is false for anything else.
func ParseDockerOwner(s string) (name string, project, ok bool) {
	if name, found := strings.CutPrefix(s, OwnerDockerContainerPrefix); found && ValidContainerName(name) {
		return name, false, true
	}
	if name, found := strings.CutPrefix(s, OwnerDockerComposePrefix); found && ValidComposeProject(name) {
		return name, true, true
	}
	return "", false, false
}

// ValidDockerOwner reports whether s is the owner of a container's or a
// project's rules.
func ValidDockerOwner(s string) bool {
	_, _, ok := ParseDockerOwner(s)
	return ok
}

// What the firewall does with a published port (FirewallDockerPort.Exposure).
const (
	// DockerExposureLocal: published on a loopback address only, out of
	// reach of other hosts whatever the firewall says.
	DockerExposureLocal = "local"
	// DockerExposureOff: the firewall is off; Docker's default holds and
	// every host reaches the port.
	DockerExposureOff = "off"
	// DockerExposureUnguarded: the firewall is on, but its guard of the
	// published ports is not in force (see FirewallDockerGuard.Reason):
	// every host reaches the port.
	DockerExposureUnguarded = "unguarded"
	// DockerExposureOpen: a rule lets every host in.
	DockerExposureOpen = "open"
	// DockerExposureLimited: rules let some sources in.
	DockerExposureLimited = "limited"
	// DockerExposureClosed: only trusted addresses get in.
	DockerExposureClosed = "closed"
)

// Why the guard is not in force (FirewallDockerGuard.Reason).
const (
	DockerGuardNoNft  = "nft_missing" // nft is not installed
	DockerGuardFailed = "failed"      // loading the table failed (see the helper's log)
)

// Error codes. The port checks of a container or a project that would
// publish a port the panel or something else on the host holds; the port
// ("port") and protocol ("protocol") are named, with what holds it.
const (
	CodeDockerPortPanel    = "docker.port_panel"     // the panel's port
	CodeDockerPortSSH      = "docker.port_ssh"       // an SSH port
	CodeDockerPortAppRange = "docker.port_app_range" // the range apps get their ports from ("min", "max")
	CodeDockerPortApp      = "docker.port_app"       // an app site's port ("site")
	CodeDockerPortStream   = "docker.port_stream"    // a stream proxy's ("stream")
	CodeDockerPortForward  = "docker.port_forward"   // a port forward's
	CodeDockerPortInUse    = "docker.port_in_use"    // another program listens there ("process")
	// CodeFirewallDockerNotPublished: the container ("container") does not
	// publish the port on an address other hosts reach.
	CodeFirewallDockerNotPublished = "firewall.docker_not_published"
)

// FirewallDockerGuard reports the guard of the published ports.
type FirewallDockerGuard struct {
	// Docker reports that Docker is on this host (its daemon is installed,
	// or its bridge is there).
	Docker bool `json:"docker"`
	// Active reports that the guard's table is loaded.
	Active bool `json:"active"`
	// Reason says why the guard is not in force while it should be.
	Reason string `json:"reason,omitempty"`
	// Stale reports that the guard is not what the firewall's state
	// renders (Docker came or went, the firewall went off outside the
	// panel): ActionFirewallDockerSync brings it up to date.
	Stale bool `json:"stale,omitempty"`
	// Owned is how many rules on record belong to containers or projects:
	// ActionFirewallDockerSync removes those of containers that are gone.
	Owned int `json:"owned,omitempty"`
}

// FirewallDockerPort is a port a running container publishes.
type FirewallDockerPort struct {
	Container string `json:"container"`
	// Project is the container's Compose project, if any.
	Project       string `json:"project,omitempty"`
	HostIP        string `json:"hostIp"`
	HostPort      int    `json:"hostPort"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol"`
	// Exposure is what the firewall does with it (DockerExposure*).
	Exposure string `json:"exposure"`
	// Owner is who the panel's rules for the port belong to (DockerOwner):
	// "docker:container:<name>" or "docker:compose:<project>".
	Owner string `json:"owner"`
	// Managed reports that a rule of Owner lets every host in: closing the
	// port takes it away.
	Managed bool `json:"managed,omitempty"`
	// Rule is the rule that lets every host in, or the first that lets
	// some sources in.
	Rule string `json:"rule,omitempty"`
}

// The engine's state for FirewallDockerPorts.Engine.
const (
	DockerEngineAbsent      = "absent"      // Docker is not on this host
	DockerEngineStopped     = "stopped"     // its service does not run (it is not asked)
	DockerEngineUnreachable = "unreachable" // it does not answer
	DockerEngineRunning     = "running"
)

// FirewallDockerPorts is the answer to ActionFirewallDockerPorts.
type FirewallDockerPorts struct {
	// Firewall reports that the firewall is on.
	Firewall bool                 `json:"firewall"`
	Guard    FirewallDockerGuard  `json:"guard"`
	Engine   string               `json:"engine"`
	Ports    []FirewallDockerPort `json:"ports"`
}

// FirewallDockerPortRequest opens or closes a port a container publishes.
type FirewallDockerPortRequest struct {
	Container string `json:"container"`
	Port      int    `json:"port"`
	Protocol  string `json:"protocol"`
}

// Validate implements the helper's request validation hook.
func (q FirewallDockerPortRequest) Validate() error {
	if !ValidContainerName(q.Container) {
		return invalid("container", "pattern")
	}
	if !ValidPort(q.Port) {
		return invalid("port", "port")
	}
	if q.Protocol != ProtoTCP && q.Protocol != ProtoUDP {
		return invalid("protocol", "oneof")
	}
	return nil
}

// FirewallDockerSync is the answer to ActionFirewallDockerSync.
type FirewallDockerSync struct {
	// Guard reports that the guard was brought up to date.
	Guard bool `json:"guard,omitempty"`
	// Removed are the owners whose rules went with their containers.
	Removed []string `json:"removed,omitempty"`
}
