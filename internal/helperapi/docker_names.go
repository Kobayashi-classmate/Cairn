// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// Names and references of Docker objects, shared by every Docker action:
// the web process checks requests with them before calling the helper, and
// the helper checks them again. They follow the engine's and Compose's own
// rules, a little stricter where those allow what the panel never needs
// (lengths, IPv6 registry addresses).

var (
	// Containers, networks and volumes: the engine's own rule
	// ([a-zA-Z0-9][a-zA-Z0-9_.-]+), at most 128 characters.
	dockerObjectPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,127}$`)
	// An object's ID, full or shortened as the engine prints it.
	dockerIDPattern = regexp.MustCompile(`^[a-f0-9]{12,64}$`)
	// Compose project names: lower-case letters, digits, "-" and "_",
	// starting with a letter or a digit (Compose's rule), at most 63
	// characters; the project's directory is named after it.
	composeProjectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	// Image references, as the engine's reference grammar has them:
	// [registry[:port]/]path[:tag][@digest]. The registry is a host name
	// or an IPv4 address.
	imageRefPattern = regexp.MustCompile(`^` +
		`(?:((?:[a-zA-Z0-9]|[a-zA-Z0-9][a-zA-Z0-9-]*[a-zA-Z0-9])(?:\.(?:[a-zA-Z0-9]|[a-zA-Z0-9][a-zA-Z0-9-]*[a-zA-Z0-9]))*(?::[0-9]{1,5})?)/)?` +
		`([a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*)` +
		`(?::([A-Za-z0-9_][A-Za-z0-9_.-]{0,127}))?` +
		`(?:@([A-Za-z][A-Za-z0-9]*(?:[-_+.][A-Za-z][A-Za-z0-9]*)*:[0-9a-fA-F]{32,}))?$`)
	// A registry: a host name or IPv4 address, with a port perhaps.
	registryHostPattern = regexp.MustCompile(`^(?:[a-z0-9]|[a-z0-9][a-z0-9-]*[a-z0-9])(?:\.(?:[a-z0-9]|[a-z0-9][a-z0-9-]*[a-z0-9]))*$`)
)

// maxImageRef bounds an image reference (the engine's limit on the name
// is 255 characters; a tag and a digest come on top).
const maxImageRef = 512

// ValidContainerName reports whether s can name a container.
func ValidContainerName(s string) bool { return dockerObjectPattern.MatchString(s) }

// ValidNetworkName reports whether s can name a network.
func ValidNetworkName(s string) bool { return dockerObjectPattern.MatchString(s) }

// ValidVolumeName reports whether s can name a volume.
func ValidVolumeName(s string) bool { return dockerObjectPattern.MatchString(s) }

// ValidDockerID reports whether s is an object's ID, full (64 hex digits)
// or shortened (at least 12).
func ValidDockerID(s string) bool { return dockerIDPattern.MatchString(s) }

// ValidContainerRef reports whether s names a container by name or ID.
func ValidContainerRef(s string) bool { return ValidDockerID(s) || ValidContainerName(s) }

// ValidComposeProject reports whether s can name a Compose project.
func ValidComposeProject(s string) bool { return composeProjectPattern.MatchString(s) }

// ValidImageRef reports whether s is an image reference the engine takes:
// "nginx", "nginx:1.30", "library/nginx@sha256:...",
// "registry.example.com:5000/team/app:v2".
func ValidImageRef(s string) bool {
	if len(s) > maxImageRef || !imageRefPattern.MatchString(s) {
		return false
	}
	m := imageRefPattern.FindStringSubmatch(s)
	switch {
	case m[1] == "":
	case registryLike(m[1]):
		if !validRegistryPort(m[1]) {
			return false
		}
	case !pathComponentPattern.MatchString(m[1]):
		// Not a host: the first component of the path, lower case.
		return false
	}
	return len(m[1])+1+len(m[2]) <= 255
}

// pathComponentPattern is one component of an image's path.
var pathComponentPattern = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)

// registryLike reports whether the first component of an image reference
// names a registry rather than the start of the path, as the engine tells
// them apart.
func registryLike(first string) bool {
	return strings.ContainsAny(first, ".:") || first == "localhost"
}

// DockerHub is the registry of image references that name none.
const DockerHub = "docker.io"

// ImageRegistry is the registry an image reference pulls from: its first
// path component when that is a host (it has a "." or a ":", or is
// "localhost"), else Docker Hub. "" when the reference is not valid.
func ImageRegistry(ref string) string {
	if !ValidImageRef(ref) {
		return ""
	}
	first, _, found := strings.Cut(ref, "/")
	if !found || !registryLike(first) {
		return DockerHub
	}
	host := strings.ToLower(first)
	if host == "index.docker.io" || host == "registry-1.docker.io" {
		return DockerHub
	}
	return host
}

// ValidRegistry reports whether s names a registry to log in to:
// "docker.io", or a host name or IPv4 address with an optional port,
// lower case, without a scheme or a path.
func ValidRegistry(s string) bool {
	if s == DockerHub {
		return true
	}
	if len(s) > 253+6 || s != strings.ToLower(s) {
		return false
	}
	return validRegistryPort(s)
}

// validRegistryPort checks a host[:port] of a registry.
func validRegistryPort(s string) bool {
	host, port, hasPort := strings.Cut(s, ":")
	if hasPort && !ValidPortString(port) {
		return false
	}
	host = strings.ToLower(host)
	if host == "" || len(host) > 253 {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.To4() != nil
	}
	return registryHostPattern.MatchString(host)
}

// ValidPort reports whether n is a TCP or UDP port number (1-65535).
func ValidPort(n int) bool { return n >= 1 && n <= 65535 }

// ValidPortString reports whether s is a port number written plainly
// (no sign, no leading zero).
func ValidPortString(s string) bool {
	if s == "" || len(s) > 5 || s[0] == '0' || strings.Trim(s, "0123456789") != "" {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && ValidPort(n)
}

// DockerPublish is a container port published on the host: the
// address ("" or "0.0.0.0" for all IPv4 addresses, "::" for all IPv6
// ones, "127.0.0.1" or "::1" for this host only, or one of its
// addresses), the host port, the container's port and the protocol.
type DockerPublish struct {
	HostIP        string `json:"hostIp"`
	HostPort      int    `json:"hostPort"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol"`
}

// Validate checks the numbers, the protocol and the address.
func (p DockerPublish) Validate() error {
	if !ValidPort(p.HostPort) || !ValidPort(p.ContainerPort) {
		return errors.New("bad port")
	}
	if p.Protocol != "tcp" && p.Protocol != "udp" {
		return errors.New("bad protocol")
	}
	if p.HostIP != "" && net.ParseIP(p.HostIP) == nil {
		return errors.New("bad host address")
	}
	return nil
}

// Local reports whether the port is published on a loopback address
// only, out of reach of other hosts whatever the firewall says.
func (p DockerPublish) Local() bool {
	ip := net.ParseIP(p.HostIP)
	return ip != nil && ip.IsLoopback()
}
