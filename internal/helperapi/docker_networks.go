// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"encoding/binary"
	"net/netip"
	"regexp"
	"strings"
)

// Docker networks: listed with the containers on them, bridge networks
// created (with a subnet of the administrator's choosing perhaps),
// containers connected and disconnected, unused networks removed. The
// engine's own networks (bridge, host, none) stay.
const (
	ActionDockerNetworks          = "docker.networks"           // synchronous: the networks and their containers
	ActionDockerNetworkInspect    = "docker.network.inspect"    // synchronous: one network in detail
	ActionDockerNetworkCreate     = "docker.network.create"     // synchronous: create a bridge network
	ActionDockerNetworkRemove     = "docker.network.remove"     // synchronous: remove a network no container uses
	ActionDockerNetworkConnect    = "docker.network.connect"    // synchronous: connect a container to a network
	ActionDockerNetworkDisconnect = "docker.network.disconnect" // synchronous: disconnect a container from a network
)

// Error codes of the network actions.
const (
	// CodeDockerNetworkNotFound: no network of this name or ID (params
	// name).
	CodeDockerNetworkNotFound = "docker.network_not_found"
	// CodeDockerNetworkExists: a network of this name exists already
	// (params name).
	CodeDockerNetworkExists = "docker.network_exists"
	// CodeDockerNetworkBuiltin: the engine's own networks (bridge, host,
	// none) cannot be removed, nor host and none joined or left (params
	// name).
	CodeDockerNetworkBuiltin = "docker.network_builtin"
	// CodeDockerNetworkInUse: containers, running or stopped, are on the
	// network; disconnect or remove them first (params name, containers,
	// count).
	CodeDockerNetworkInUse = "docker.network_in_use"
	// CodeDockerSubnetOverlap: the subnet overlaps another network's
	// (params subnet, network, networkSubnet).
	CodeDockerSubnetOverlap = "docker.subnet_overlap"
	// CodeDockerSubnetHost: the subnet overlaps one of the server's own
	// addresses or routes, which the network would hide (params subnet,
	// host).
	CodeDockerSubnetHost = "docker.subnet_host"
)

// The engine's own networks.
const (
	DockerNetworkBridge = "bridge"
	DockerNetworkHost   = "host"
	DockerNetworkNone   = "none"
)

// DockerBuiltinNetwork reports whether name is one of the engine's own
// networks, which are there on every engine and cannot be removed.
func DockerBuiltinNetwork(name string) bool {
	return name == DockerNetworkBridge || name == DockerNetworkHost || name == DockerNetworkNone
}

// Labels the engine and Compose put on networks and volumes.
const (
	// DockerLabelComposeProject names the Compose project a network or a
	// volume belongs to.
	DockerLabelComposeProject = "com.docker.compose.project"
	// DockerLabelAnonymousVolume marks the volumes the engine made for a
	// container's anonymous mounts (Docker 23 and later); "docker volume
	// prune" removes only these unless asked for all.
	DockerLabelAnonymousVolume = "com.docker.volume.anonymous"
)

// Limits of labels on networks and volumes.
const (
	DockerLabelsMax     = 32
	DockerLabelKeyMax   = 128
	DockerLabelValueMax = 512
)

// dockerLabelKeyPattern is a label key: letters, digits, ".", "-", "_" and
// "/", starting and ending with a letter or a digit
// ("com.example.team", "traefik.enable").
var dockerLabelKeyPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._/-]*[A-Za-z0-9])?$`)

// dockerReservedLabelPrefixes are the namespaces Docker keeps for itself:
// a network or volume labelled with them would pass for Compose's, or
// the engine's.
var dockerReservedLabelPrefixes = []string{"com.docker.", "io.docker.", "org.dockerproject."}

// checkObjectLabels checks the labels of a network or a volume the panel
// creates: at most DockerLabelsMax, keys as dockerLabelKeyPattern has them
// and outside Docker's namespaces, values one printable line.
func checkObjectLabels(labels map[string]string) error {
	if len(labels) > DockerLabelsMax {
		return invalid("labels", "count")
	}
	for k, v := range labels {
		if len(k) > DockerLabelKeyMax || !dockerLabelKeyPattern.MatchString(k) {
			return invalid("labels", "pattern")
		}
		for _, p := range dockerReservedLabelPrefixes {
			if strings.HasPrefix(strings.ToLower(k), p) {
				return invalid("labels", "pattern")
			}
		}
		if len(v) > DockerLabelValueMax || !printableLine(v) {
			return invalid("labels", "printable")
		}
	}
	return nil
}

// Limits of a subnet the panel creates a network with: from a /8 to a /30
// (two addresses for containers besides the gateway).
const (
	DockerSubnetBitsMin = 8
	DockerSubnetBitsMax = 30
)

// dockerSpecialNets are IPv4 ranges a container network must not take:
// "this network", loopback, link-local, multicast and the reserved range
// with the broadcast address.
var dockerSpecialNets = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// ParseDockerSubnet reads the IPv4 subnet of a new network: a network
// address in CIDR form ("172.30.0.0/24", not "172.30.0.1/24"), DockerSubnetBitsMin
// to DockerSubnetBitsMax bits, outside the special ranges.
func ParseDockerSubnet(s string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() || p.Masked() != p || p.String() != s {
		return netip.Prefix{}, false
	}
	if p.Bits() < DockerSubnetBitsMin || p.Bits() > DockerSubnetBitsMax {
		return netip.Prefix{}, false
	}
	for _, special := range dockerSpecialNets {
		if special.Overlaps(p) {
			return netip.Prefix{}, false
		}
	}
	return p, true
}

// lastAddr is the last address of an IPv4 prefix (its broadcast address).
func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(a[:])|(uint32(1)<<(32-p.Bits())-1))
	return netip.AddrFrom4(a)
}

// ValidDockerGateway reports whether s can be the gateway of subnet: an
// IPv4 address inside it, neither its network address nor its broadcast
// address.
func ValidDockerGateway(subnet netip.Prefix, s string) bool {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.String() != s || !subnet.Contains(a) {
		return false
	}
	return a != subnet.Masked().Addr() && a != lastAddr(subnet)
}

// DockerNetworkCreate creates a bridge network: the engine picks the
// subnet unless one is given, and its first address is the gateway unless
// one is given. An internal network has no route out of the host. Driver
// options are not offered: they could tie the network to a bridge of the
// host's.
type DockerNetworkCreate struct {
	Name     string            `json:"name"`
	Subnet   string            `json:"subnet,omitempty"`
	Gateway  string            `json:"gateway,omitempty"`
	Internal bool              `json:"internal"`
	Labels   map[string]string `json:"labels,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerNetworkCreate) Validate() error {
	if !ValidNetworkName(r.Name) {
		return invalid("name", "pattern")
	}
	if r.Subnet == "" {
		if r.Gateway != "" {
			return invalid("gateway", "pair")
		}
	} else {
		subnet, ok := ParseDockerSubnet(r.Subnet)
		if !ok {
			return invalid("subnet", "cidr")
		}
		if r.Gateway != "" && !ValidDockerGateway(subnet, r.Gateway) {
			return invalid("gateway", "ip")
		}
	}
	return checkObjectLabels(r.Labels)
}

// DockerNetworkRef names a network: its name or ID.
type DockerNetworkRef struct {
	Network string `json:"network"`
}

// Validate implements the helper's request validation hook.
func (r DockerNetworkRef) Validate() error {
	if !ValidNetworkName(r.Network) {
		return invalid("network", "pattern")
	}
	return nil
}

// dockerAliasPattern is a container's alias on a network: a DNS name of
// one or more labels.
var dockerAliasPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9_-]{0,61}[A-Za-z0-9])?)*$`)

// DockerAliasMax bounds a container's alias.
const DockerAliasMax = 253

// DockerNetworkConnect connects a container (name or ID) to a network,
// with an extra name the other containers on it reach it by (an alias;
// not on the default bridge, which has no names).
type DockerNetworkConnect struct {
	Network   string `json:"network"`
	Container string `json:"container"`
	Alias     string `json:"alias,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerNetworkConnect) Validate() error {
	if !ValidNetworkName(r.Network) {
		return invalid("network", "pattern")
	}
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	if r.Alias != "" {
		if len(r.Alias) > DockerAliasMax || !dockerAliasPattern.MatchString(r.Alias) {
			return invalid("alias", "pattern")
		}
		if r.Network == DockerNetworkBridge {
			return invalid("alias", "unexpected")
		}
	}
	return nil
}

// DockerNetworkDisconnect disconnects a container (name or ID) from a
// network.
type DockerNetworkDisconnect struct {
	Network   string `json:"network"`
	Container string `json:"container"`
}

// Validate implements the helper's request validation hook.
func (r DockerNetworkDisconnect) Validate() error {
	if !ValidNetworkName(r.Network) {
		return invalid("network", "pattern")
	}
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	return nil
}

// DockerIPAM is one address range of a network: its subnet and gateway.
type DockerIPAM struct {
	Subnet  string `json:"subnet"`
	Gateway string `json:"gateway,omitempty"`
}

// DockerNetworkMember is a container on a network: running ones have
// their addresses, stopped ones keep their place without.
type DockerNetworkMember struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	IPv4  string `json:"ipv4,omitempty"`
	IPv6  string `json:"ipv6,omitempty"`
	// Aliases are the other names it has on this network.
	Aliases []string `json:"aliases"`
}

// DockerNetwork is a network as the list shows it.
type DockerNetwork struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Driver  string       `json:"driver"`
	Scope   string       `json:"scope"`
	Created string       `json:"created,omitempty"`
	IPAM    []DockerIPAM `json:"ipam"`
	// Internal networks have no route out of the host.
	Internal bool `json:"internal"`
	IPv6     bool `json:"ipv6"`
	// Builtin is one of the engine's own networks (bridge, host, none).
	Builtin bool `json:"builtin"`
	// Project is the Compose project the network belongs to.
	Project    string                `json:"project,omitempty"`
	Labels     map[string]string     `json:"labels"`
	Containers []DockerNetworkMember `json:"containers"`
}

// DockerNetworks lists the networks.
type DockerNetworks struct {
	Networks []DockerNetwork `json:"networks"`
}

// DockerNetworkDetail is one network in detail.
type DockerNetworkDetail struct {
	DockerNetwork
	Attachable bool              `json:"attachable"`
	IPAMDriver string            `json:"ipamDriver,omitempty"`
	Options    map[string]string `json:"options"`
}

// DockerSubnetsOverlap reports whether two subnets in CIDR form overlap
// (false when either does not parse).
func DockerSubnetsOverlap(a, b string) bool {
	pa, err1 := netip.ParsePrefix(a)
	pb, err2 := netip.ParsePrefix(b)
	return err1 == nil && err2 == nil && pa.Masked().Overlaps(pb.Masked())
}
