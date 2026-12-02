// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Docker: the engine itself (this file), its containers and images,
// Compose projects, networks and volumes (docker_*.go). cairn-web never
// talks to the engine: a request to it is one of these typed actions,
// checked here and again by the helper, which alone holds the socket.
// Installing and removing the engine is the software catalog's (pkg.*).
const (
	ActionDockerStatus   = "docker.status"   // synchronous: the engine, its settings, what it runs
	ActionDockerSettings = "docker.settings" // operation: change daemon.json and restart the engine
	ActionDockerService  = "docker.service"  // operation: start, stop or restart the engine
	// Registry logins: the engine checks the credentials, the helper keeps
	// them; the web process only ever sees servers and user names.
	ActionDockerRegistries = "docker.registries" // synchronous: the saved logins
	ActionDockerLogin      = "docker.login"      // synchronous: check and save a login
	ActionDockerLogout     = "docker.logout"     // synchronous: forget a login
)

// Error codes of the Docker actions.
const (
	// CodeDockerNotInstalled: no engine here, neither installed from the
	// catalog nor answering on its socket.
	CodeDockerNotInstalled = "docker.not_installed"
	// CodeDockerUnreachable: the engine does not answer (stopped).
	CodeDockerUnreachable = "docker.unreachable"
	// CodeDockerUnsupported: the engine is older than Docker 25 (API
	// 1.44) (params version, apiVersion, minApiVersion).
	CodeDockerUnsupported = "docker.unsupported"
	// CodeDockerEngine: the engine refused a request (params status,
	// message).
	CodeDockerEngine = "docker.engine_error"
	// CodeDockerNoSystemd: the engine's service cannot be managed without
	// systemd.
	CodeDockerNoSystemd = "docker.no_systemd"
	// CodeDockerNoService: there is no docker.service unit (an engine
	// installed as a snap, or another way); the panel cannot start or
	// stop it.
	CodeDockerNoService = "docker.no_service"
	// CodeDockerServiceFailed: systemd could not start, stop or restart
	// the engine (params unit, output).
	CodeDockerServiceFailed = "docker.service_failed"
	// CodeDockerNoDockerd: there is no dockerd to check daemon.json with,
	// so the settings cannot be changed.
	CodeDockerNoDockerd = "docker.no_dockerd"
	// CodeDockerDaemonJSON: daemon.json is not a JSON object; the panel
	// does not change a file it cannot read (params path, detail).
	CodeDockerDaemonJSON = "docker.daemon_json_invalid"
	// CodeDockerLogDriver: log rotation was asked for while the engine
	// logs with a driver that does not rotate files (params driver).
	CodeDockerLogDriver = "docker.log_driver"
	// CodeDockerSettingsInvalid: dockerd --validate refused the new
	// daemon.json; nothing was changed (params output).
	CodeDockerSettingsInvalid = "docker.settings_invalid"
	// CodeDockerRestartFailed: the engine did not start with the new
	// daemon.json; the previous file was put back and the engine started
	// with it (params output).
	CodeDockerRestartFailed = "docker.restart_failed"
	// CodeDockerRestoreFailed: as CodeDockerRestartFailed, and putting the
	// previous file back failed too (params path, output).
	CodeDockerRestoreFailed = "docker.restore_failed"
	// CodeDockerNotRunning: as CodeDockerRestartFailed, but the engine did
	// not start again with the previous file either (params output).
	CodeDockerNotRunning = "docker.restore_not_running"
	// CodeDockerLoginFailed: the registry refused the credentials, or
	// could not be reached (params server, status, message).
	CodeDockerLoginFailed = "docker.login_failed"
	// CodeDockerRegistryUnknown: no login is saved for the registry
	// (params server).
	CodeDockerRegistryUnknown = "docker.registry_unknown"
	// CodeDockerLocked: the server is locked ([security] root_access =
	// "never") and what was asked for would give root on the host
	// (params what).
	CodeDockerLocked = "docker.locked"
)

// Engine service actions (DockerServiceRequest.Action): ServiceStart,
// ServiceStop and ServiceRestart.

// DockerServiceRequest starts, stops or restarts the engine.
type DockerServiceRequest struct {
	Action string `json:"action"`
}

// Validate implements the helper's request validation hook.
func (r DockerServiceRequest) Validate() error {
	switch r.Action {
	case ServiceStart, ServiceStop, ServiceRestart:
		return nil
	}
	return invalid("action", "oneof")
}

// Limits of the engine settings.
const (
	DockerMirrorsMax  = 10
	DockerMirrorMax   = 255
	DockerLogFilesMax = 100
	// DockerLogSizeDefault and DockerLogFilesDefault are the log rotation
	// the panel writes for an engine it installs: up to 3 files of 10 MB
	// a container.
	DockerLogSizeDefault  = "10m"
	DockerLogFilesDefault = 3
)

// dockerLogSizePattern is a json-file max-size: a number and a unit (k, m
// or g), as the engine reads it.
var dockerLogSizePattern = regexp.MustCompile(`^[1-9][0-9]{0,4}[kmg]$`)

// DockerSettings are the engine settings the panel manages in
// /etc/docker/daemon.json; every other key of the file is kept as it is.
type DockerSettings struct {
	// RegistryMirrors are Docker Hub mirrors (https), tried in order. The
	// panel has none built in: administrators add their own.
	RegistryMirrors []string `json:"registryMirrors"`
	// LogMaxSize and LogMaxFiles rotate the logs of containers that log
	// to files (json-file, local): files of at most LogMaxSize ("10m"),
	// LogMaxFiles kept. Empty and 0 leave logs unrotated.
	LogMaxSize  string `json:"logMaxSize"`
	LogMaxFiles int    `json:"logMaxFiles"`
	// LiveRestore keeps containers running while the engine restarts.
	LiveRestore bool `json:"liveRestore"`
}

// Validate implements the helper's request validation hook.
func (r DockerSettings) Validate() error {
	if len(r.RegistryMirrors) > DockerMirrorsMax {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "registryMirrors", "rule": "count"}}
	}
	for i, m := range r.RegistryMirrors {
		if !ValidRegistryMirror(m) {
			return invalid("registryMirrors", "https_url")
		}
		if slices.Contains(r.RegistryMirrors[:i], m) {
			return invalid("registryMirrors", "unique")
		}
	}
	switch {
	case r.LogMaxSize == "" && r.LogMaxFiles == 0:
	case r.LogMaxSize == "" || r.LogMaxFiles == 0:
		return invalid("logMaxSize", "pair")
	case !dockerLogSizePattern.MatchString(r.LogMaxSize):
		return invalid("logMaxSize", "pattern")
	case r.LogMaxFiles < 1 || r.LogMaxFiles > DockerLogFilesMax:
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "logMaxFiles", "rule": "range", "min": 1, "max": DockerLogFilesMax}}
	}
	return nil
}

// ValidRegistryMirror reports whether s can be a registry mirror: an
// https URL with a host, without credentials, a query or a fragment.
func ValidRegistryMirror(s string) bool {
	if s == "" || len(s) > DockerMirrorMax || strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.ForceQuery {
		return false
	}
	return u.Host != "" && validRegistryPort(u.Host)
}

// DockerDaemonJSON is the state of /etc/docker/daemon.json.
type DockerDaemonJSON struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	// Managed is true once the panel wrote the file: when it installed the
	// engine, or when an administrator saved the settings. The panel does
	// not touch the file of an engine installed another way before that.
	Managed bool `json:"managed"`
	// Invalid is set when the file is not a JSON object (the settings
	// cannot be read from it, nor changed).
	Invalid bool `json:"invalid,omitempty"`
}

// DockerContainerCounts counts the engine's containers by state.
type DockerContainerCounts struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	Paused  int `json:"paused"`
	Stopped int `json:"stopped"`
}

// Where the engine comes from (DockerStatus.Origin), besides a catalog
// origin ("system", or a repository such as "docker").
const (
	// DockerOriginExternal is an engine the panel did not install: from
	// get.docker.com, a snap, or packages added by hand.
	DockerOriginExternal = "external"
)

// Engine service states (DockerStatus.Service).
const (
	DockerServiceRunning = "running"
	DockerServiceStopped = "stopped"
	DockerServiceFailed  = "failed"
	// DockerServiceNone: no docker.service unit, or no systemd.
	DockerServiceNone = "none"
)

// DockerStatus is the engine as it is: installed or not, from where,
// whether it runs and answers, and what it reports.
type DockerStatus struct {
	// Installed is true when the packages of a catalog line are there
	// (whoever installed them); Line and Packages say which.
	Installed bool               `json:"installed"`
	Software  string             `json:"software,omitempty"`
	Line      string             `json:"line,omitempty"`
	Packages  []InstalledPackage `json:"packages,omitempty"`
	// Origin is the catalog origin the panel installed the line from
	// ("system", "docker"), DockerOriginExternal for an engine the panel
	// did not install, "" when there is no engine.
	Origin string `json:"origin"`
	// Service is docker.service's state (DockerService*), Socket
	// docker.socket's systemd state ("active", "inactive", "" without
	// one).
	Service string `json:"service"`
	Socket  string `json:"socket,omitempty"`
	// Reachable is true when the engine answered. A stopped service is
	// not asked: the socket would start it.
	Reachable bool `json:"reachable"`
	// Error says why a running engine did not answer (Code*).
	Error string `json:"error,omitempty"`
	// Version and APIVersion are the engine's; Supported is false below
	// MinAPIVersion, which the panel needs.
	Version       string `json:"version,omitempty"`
	APIVersion    string `json:"apiVersion,omitempty"`
	MinAPIVersion string `json:"minApiVersion"`
	Supported     bool   `json:"supported"`
	// What the engine reports (empty when it did not answer).
	StorageDriver string                `json:"storageDriver,omitempty"`
	RootDir       string                `json:"rootDir,omitempty"`
	CgroupDriver  string                `json:"cgroupDriver,omitempty"`
	CgroupVersion string                `json:"cgroupVersion,omitempty"`
	LogDriver     string                `json:"logDriver,omitempty"`
	OS            string                `json:"os,omitempty"`
	Containers    DockerContainerCounts `json:"containers"`
	Images        int                   `json:"images"`
	Warnings      []string              `json:"warnings"`
	// Settings are the managed settings as they are in effect: the mirrors
	// and live restore the engine reports when it answers, the log
	// rotation of daemon.json (the engine does not report it).
	Settings   DockerSettings   `json:"settings"`
	DaemonJSON DockerDaemonJSON `json:"daemonJson"`
	// Systemd is true when the engine's service can be started and
	// stopped from the panel.
	Systemd bool `json:"systemd"`
	// Locked mirrors [security] root_access = "never": the panel refuses
	// containers and Compose projects that would give root on the host.
	Locked bool `json:"locked"`
}

// DockerSettingsResult is the result of a docker.settings operation.
type DockerSettingsResult struct {
	// Changed is false when daemon.json already had the settings.
	Changed bool `json:"changed"`
	// Restarted is true when the engine was restarted to apply them; a
	// stopped engine reads them when it starts.
	Restarted bool `json:"restarted"`
}

// Registry logins.

// DockerHubServer is the key Docker's own tools keep Docker Hub's login
// under, in config.json.
const DockerHubServer = "https://index.docker.io/v1/"

// Limits of a login.
const (
	DockerUsernameMax = 255
	// DockerPasswordMax allows registry tokens, which are long (a cloud
	// registry's tokens run to a few kilobytes).
	DockerPasswordMax = 8 << 10
)

// DockerLoginRequest logs in to a registry: Server is "docker.io" or a
// registry's host[:port].
type DockerLoginRequest struct {
	Server   string `json:"server"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// Validate implements the helper's request validation hook. The password
// is a secret: errors never repeat it.
func (r DockerLoginRequest) Validate() error {
	if !ValidRegistry(r.Server) {
		return invalid("server", "host_port")
	}
	if r.Username == "" || len(r.Username) > DockerUsernameMax || strings.Contains(r.Username, ":") || !printableLine(r.Username) {
		return invalid("username", "printable")
	}
	if r.Password == "" || len(r.Password) > DockerPasswordMax || !printableLine(r.Password) {
		return invalid("password", "printable")
	}
	return nil
}

// printableLine reports whether s is one line of printable text, without
// control characters.
func printableLine(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == unicode.ReplacementChar }) < 0
}

// DockerLogoutRequest forgets a registry's login.
type DockerLogoutRequest struct {
	Server string `json:"server"`
}

// Validate implements the helper's request validation hook.
func (r DockerLogoutRequest) Validate() error {
	if !ValidRegistry(r.Server) {
		return invalid("server", "host_port")
	}
	return nil
}

// DockerRegistry is a saved login: never its password.
type DockerRegistry struct {
	// Server is as the login named it ("docker.io" for Docker Hub).
	Server   string `json:"server"`
	Username string `json:"username"`
}

// DockerRegistries lists the saved logins.
type DockerRegistries struct {
	Registries []DockerRegistry `json:"registries"`
}
