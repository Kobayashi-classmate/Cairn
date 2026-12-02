// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"math"
	"path"
	"regexp"
	"strings"
	"time"
)

// Docker containers: the list, a container's details, logs, resources and
// processes, the actions on it, creating one from a typed spec (no
// privileges, devices, capabilities or host namespaces can even be asked
// for), and terminals in it (exec with a TTY, whose connection the web
// process gets as a file descriptor).
const (
	ActionDockerContainers       = "docker.containers"        // synchronous: every container
	ActionDockerContainerInspect = "docker.container.inspect" // synchronous: one container's details
	ActionDockerContainerLogs    = "docker.container.logs"    // synchronous: the last lines of its log
	ActionDockerContainerStats   = "docker.container.stats"   // synchronous: one sample of its resources
	ActionDockerContainerTop     = "docker.container.top"     // synchronous: its processes
	ActionDockerContainerAction  = "docker.container.action"  // synchronous: start, stop, restart, kill, pause, unpause
	ActionDockerContainerRename  = "docker.container.rename"  // synchronous
	ActionDockerContainerRemove  = "docker.container.remove"  // synchronous
	ActionDockerContainerCreate  = "docker.container.create"  // operation: pull the image when missing, create, start
	ActionDockerExecOpen         = "docker.exec.open"         // synchronous, answers with the terminal's connection (CallFD)
	ActionDockerExecResize       = "docker.exec.resize"       // synchronous: a terminal's new size
	ActionDockerExecClose        = "docker.exec.close"        // synchronous: end what a closed terminal runs
)

// Error codes of the container actions.
const (
	// CodeDockerContainerNotFound: no such container (params container).
	CodeDockerContainerNotFound = "docker.container_not_found"
	// CodeDockerContainerNotRunning: the container is stopped or paused;
	// it has no processes, and nothing can run in it (params container).
	CodeDockerContainerNotRunning = "docker.container_not_running"
	// CodeDockerContainerRunning: a running container is removed only
	// when forced (params container).
	CodeDockerContainerRunning = "docker.container_running"
	// CodeDockerNameTaken: another container has the name (params name).
	CodeDockerNameTaken = "docker.name_taken"
	// CodeDockerContainerStartFailed: the container was created but did
	// not start (a port taken on the host, a command not found); it was
	// removed again (params name, message).
	CodeDockerContainerStartFailed = "docker.container_start_failed"
)

// Limits of the container requests.
const (
	DockerLogTailDefault         = 200
	DockerLogTailMax             = 5000
	DockerStopTimeoutMax         = 600
	DockerCommandMax             = 64
	DockerArgMax                 = 4096
	DockerContainerEnvMax        = 128
	DockerEnvValueMax            = 32 << 10
	DockerPortsMax               = 64
	DockerMountsMax              = 32
	DockerContainerLabelsMax     = 64
	DockerContainerLabelValueMax = 4096
	DockerPathMax                = 4096
	DockerRetriesMax             = 100
	// DockerMemoryMin is the engine's own lower bound for a memory limit.
	DockerMemoryMin = 6 << 20
	DockerMemoryMax = 1 << 40
	DockerCPUsMax   = 1024
)

// DockerPort is a port of a container: the container's port and protocol,
// and where the host publishes it (IP and PublicPort, empty when it does
// not).
type DockerPort struct {
	IP          string `json:"ip,omitempty"`
	PrivatePort int    `json:"privatePort"`
	PublicPort  int    `json:"publicPort,omitempty"`
	Type        string `json:"type"`
}

// Compose labels on the containers of a Compose project.
const (
	ComposeProjectLabel = "com.docker.compose.project"
	ComposeServiceLabel = "com.docker.compose.service"
)

// Labels the panel puts on the containers it creates; a spec's own labels
// may not start with DockerLabelPrefix.
const (
	DockerLabelPrefix = "cairn."
	// DockerOpenedLabel records, as JSON, the ports the container had
	// opened in the firewall when it was created ([]DockerPublish): a
	// rename opens them again under the new name.
	DockerOpenedLabel = "cairn.firewall.opened"
)

// DockerContainer is a row of the container list.
type DockerContainer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	ImageID string `json:"imageId"`
	Command string `json:"command"`
	// Created is a Unix time.
	Created int64 `json:"created"`
	// State is the engine's: created, running, paused, restarting,
	// removing, exited or dead; Status its words ("Up 2 hours").
	State  string `json:"state"`
	Status string `json:"status"`
	// Health is healthy, unhealthy or starting for a container with a
	// health check, "" otherwise.
	Health string            `json:"health,omitempty"`
	Ports  []DockerPort      `json:"ports"`
	Labels map[string]string `json:"labels"`
	// Project and Service name the Compose project and service the
	// container belongs to (from its labels).
	Project  string   `json:"project,omitempty"`
	Service  string   `json:"service,omitempty"`
	Networks []string `json:"networks"`
}

// DockerContainers lists every container, running or not.
type DockerContainers struct {
	Containers []DockerContainer `json:"containers"`
}

// DockerContainerRef names a container, by name or ID.
type DockerContainerRef struct {
	Container string `json:"container"`
}

// Validate implements the helper's request validation hook.
func (r DockerContainerRef) Validate() error {
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	return nil
}

// DockerHealth is a container's health check state.
type DockerHealth struct {
	Status        string `json:"status"`
	FailingStreak int    `json:"failingStreak"`
	// Output is the last check's output.
	Output string `json:"output,omitempty"`
}

// DockerContainerState is a container's state in detail.
type DockerContainerState struct {
	Status     string        `json:"status"`
	Running    bool          `json:"running"`
	Paused     bool          `json:"paused"`
	Restarting bool          `json:"restarting"`
	OOMKilled  bool          `json:"oomKilled"`
	Dead       bool          `json:"dead"`
	Pid        int           `json:"pid"`
	ExitCode   int           `json:"exitCode"`
	Error      string        `json:"error,omitempty"`
	StartedAt  string        `json:"startedAt,omitempty"`
	FinishedAt string        `json:"finishedAt,omitempty"`
	Health     *DockerHealth `json:"health,omitempty"`
}

// DockerMount is a mount of a container.
type DockerMount struct {
	// Type is volume, bind, tmpfs or npipe.
	Type        string `json:"type"`
	Name        string `json:"name,omitempty"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Mode        string `json:"mode,omitempty"`
	RW          bool   `json:"rw"`
}

// DockerContainerNetwork is a network a container is attached to.
type DockerContainerNetwork struct {
	Name        string   `json:"name"`
	IPAddress   string   `json:"ipAddress,omitempty"`
	IPv6Address string   `json:"ipv6Address,omitempty"`
	Gateway     string   `json:"gateway,omitempty"`
	MacAddress  string   `json:"macAddress,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
}

// DockerContainerDetail is what the panel shows of a container.
type DockerContainerDetail struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	ImageID string `json:"imageId"`
	Created string `json:"created"`
	// Platform is the image's OS and architecture ("linux/amd64").
	Platform     string               `json:"platform,omitempty"`
	State        DockerContainerState `json:"state"`
	RestartCount int                  `json:"restartCount"`
	// Entrypoint and Cmd as the container runs them.
	Entrypoint []string `json:"entrypoint"`
	Cmd        []string `json:"cmd"`
	// Env is KEY=VALUE. EnvHidden is set by the web process for callers
	// who may not change containers: Env then holds the names only (the
	// values often hold passwords).
	Env        []string          `json:"env"`
	EnvHidden  bool              `json:"envHidden,omitempty"`
	WorkingDir string            `json:"workingDir,omitempty"`
	User       string            `json:"user,omitempty"`
	Hostname   string            `json:"hostname,omitempty"`
	Tty        bool              `json:"tty"`
	Labels     map[string]string `json:"labels"`
	Project    string            `json:"project,omitempty"`
	Service    string            `json:"service,omitempty"`
	Mounts     []DockerMount     `json:"mounts"`
	// NetworkMode is the HostConfig's (bridge, host, none, a network's
	// name, container:<id>).
	NetworkMode string                   `json:"networkMode"`
	Networks    []DockerContainerNetwork `json:"networks"`
	// Ports are the container's ports, published or only exposed.
	Ports          []DockerPort `json:"ports"`
	RestartPolicy  string       `json:"restartPolicy"`
	RestartRetries int          `json:"restartRetries,omitempty"`
	// Memory is the memory limit in bytes and NanoCPUs the CPU limit in
	// billionths of a CPU; 0 is none.
	Memory     int64  `json:"memory"`
	NanoCPUs   int64  `json:"nanoCpus"`
	Privileged bool   `json:"privileged"`
	LogDriver  string `json:"logDriver,omitempty"`
}

// DockerLogsRequest asks for the last lines of a container's log.
type DockerLogsRequest struct {
	Container string `json:"container"`
	// Tail is how many lines at most (DockerLogTailDefault when 0).
	Tail int `json:"tail,omitempty"`
	// Since, an RFC 3339 time, asks for the lines from then on only
	// (following a log by polling).
	Since string `json:"since,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerLogsRequest) Validate() error {
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	if r.Tail < 0 || r.Tail > DockerLogTailMax {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "tail", "rule": "range", "min": 1, "max": DockerLogTailMax}}
	}
	if r.Since != "" {
		if _, err := time.Parse(time.RFC3339Nano, r.Since); err != nil {
			return invalid("since", "pattern")
		}
	}
	return nil
}

// DockerLogLine is a line of a container's log.
type DockerLogLine struct {
	// Time is when the container wrote it, as the engine stamps it
	// (RFC 3339 with nanoseconds, fixed width, UTC).
	Time string `json:"time"`
	// Stream is stdout or stderr (stdout for a container with a TTY,
	// whose two streams are one).
	Stream string `json:"stream"`
	Text   string `json:"text"`
}

// DockerLogs are a container's last log lines, oldest first.
type DockerLogs struct {
	Lines []DockerLogLine `json:"lines"`
	// Truncated is set when the log was longer than the helper reads at
	// once: the oldest lines asked for are missing.
	Truncated bool `json:"truncated"`
}

// DockerContainerStats is one sample of a container's resources.
type DockerContainerStats struct {
	Running bool `json:"running"`
	// CPUPercent is of one CPU (up to OnlineCPUs × 100), as docker stats
	// shows it.
	CPUPercent    float64 `json:"cpuPercent"`
	OnlineCPUs    int     `json:"onlineCpus"`
	MemoryUsage   int64   `json:"memoryUsage"`
	MemoryLimit   int64   `json:"memoryLimit"`
	MemoryPercent float64 `json:"memoryPercent"`
	NetRx         int64   `json:"netRx"`
	NetTx         int64   `json:"netTx"`
	BlockRead     int64   `json:"blockRead"`
	BlockWrite    int64   `json:"blockWrite"`
	PIDs          int64   `json:"pids"`
}

// DockerContainerTop lists a running container's processes as ps shows
// them.
type DockerContainerTop struct {
	Titles    []string   `json:"titles"`
	Processes [][]string `json:"processes"`
}

// Container actions (DockerContainerActionRequest.Action).
const (
	DockerStart   = "start"
	DockerStop    = "stop"
	DockerRestart = "restart"
	DockerKill    = "kill"
	DockerPause   = "pause"
	DockerUnpause = "unpause"
)

// DockerContainerActionRequest starts, stops, restarts, kills, pauses or
// unpauses a container.
type DockerContainerActionRequest struct {
	Container string `json:"container"`
	Action    string `json:"action"`
	// Timeout is how long a stop or restart waits for the container to
	// end before killing it, in seconds (the container's own setting,
	// usually 10, when not set).
	Timeout *int `json:"timeout,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerContainerActionRequest) Validate() error {
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	switch r.Action {
	case DockerStart, DockerStop, DockerRestart, DockerKill, DockerPause, DockerUnpause:
	default:
		return invalid("action", "oneof")
	}
	if r.Timeout != nil {
		if r.Action != DockerStop && r.Action != DockerRestart {
			return invalid("timeout", "unexpected")
		}
		if *r.Timeout < 0 || *r.Timeout > DockerStopTimeoutMax {
			return &Error{Code: "validation.invalid", Params: map[string]any{"field": "timeout", "rule": "range", "min": 0, "max": DockerStopTimeoutMax}}
		}
	}
	return nil
}

// DockerContainerRenameRequest renames a container.
type DockerContainerRenameRequest struct {
	Container string `json:"container"`
	Name      string `json:"name"`
}

// Validate implements the helper's request validation hook.
func (r DockerContainerRenameRequest) Validate() error {
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	if !ValidContainerName(r.Name) {
		return invalid("name", "pattern")
	}
	return nil
}

// DockerContainerRemoveRequest removes a container: a running one only
// when forced; Volumes removes its anonymous volumes with it (named
// volumes stay).
type DockerContainerRemoveRequest struct {
	Container string `json:"container"`
	Force     bool   `json:"force,omitempty"`
	Volumes   bool   `json:"volumes,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerContainerRemoveRequest) Validate() error {
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	return nil
}

// DockerPortSpec is a port a new container publishes.
type DockerPortSpec struct {
	DockerPublish
	// Open lets the port in through the panel's firewall (a managed rule
	// of the container's); only for a port published on all addresses,
	// or on one that is not a loopback address.
	Open bool `json:"open,omitempty"`
}

// Mount types of a new container.
const (
	DockerMountVolume = "volume"
	DockerMountBind   = "bind"
)

// DockerMountSpec is a mount of a new container: a named volume (made
// when missing), or a host directory.
type DockerMountSpec struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// Restart policies of a new container.
const (
	DockerRestartNo            = "no"
	DockerRestartAlways        = "always"
	DockerRestartUnlessStopped = "unless-stopped"
	DockerRestartOnFailure     = "on-failure"
)

// DockerContainerCreate is a new container. There is no way to ask for
// privileges, devices, capabilities, another security profile or the
// host's namespaces (but its network, which a locked server refuses).
type DockerContainerCreate struct {
	Image string `json:"image"`
	// Name is the engine's choice when empty.
	Name string `json:"name,omitempty"`
	// Command replaces the image's command (CMD), as an argument list.
	Command []string `json:"command,omitempty"`
	// Env is KEY=VALUE.
	Env    []string          `json:"env,omitempty"`
	Ports  []DockerPortSpec  `json:"ports,omitempty"`
	Mounts []DockerMountSpec `json:"mounts,omitempty"`
	// Network is an existing network ("" for the default bridge).
	Network        string `json:"network,omitempty"`
	Restart        string `json:"restart,omitempty"`
	RestartRetries int    `json:"restartRetries,omitempty"`
	// Memory is the memory limit in bytes, 0 for none.
	Memory int64 `json:"memory,omitempty"`
	// CPUs is the CPU limit (1.5 is one and a half CPUs), 0 for none.
	CPUs   float64           `json:"cpus,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	// Start starts the container once it is created.
	Start bool `json:"start"`
}

var (
	// An environment variable's name, as shells and Compose take them
	// (a little wider: "." and "-" occur in Java's).
	dockerEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,254}$`)
	// A label's key: reverse DNS notation and the like.
	dockerLabelKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)
)

// ValidDockerPath reports whether p is an absolute, clean path (no ".."
// and no "." components, no doubled or trailing "/"), without NUL, as a
// mount's source on the host or target in the container.
func ValidDockerPath(p string) bool {
	return p != "" && len(p) <= DockerPathMax && strings.HasPrefix(p, "/") && path.Clean(p) == p && !strings.ContainsRune(p, 0)
}

// EnvName returns the name of a KEY=VALUE entry.
func EnvName(kv string) string {
	name, _, _ := strings.Cut(kv, "=")
	return name
}

// Validate implements the helper's request validation hook.
func (r DockerContainerCreate) Validate() error {
	if !ValidImageRef(r.Image) {
		return invalid("image", "pattern")
	}
	if r.Name != "" && !ValidContainerName(r.Name) {
		return invalid("name", "pattern")
	}
	if len(r.Command) > DockerCommandMax {
		return invalid("command", "count")
	}
	for _, a := range r.Command {
		if len(a) > DockerArgMax || strings.ContainsRune(a, 0) {
			return invalid("command", "pattern")
		}
	}
	if err := validEnv(r.Env); err != nil {
		return err
	}
	if err := validPortSpecs(r.Ports); err != nil {
		return err
	}
	if err := validMountSpecs(r.Mounts); err != nil {
		return err
	}
	if r.Network != "" && !ValidNetworkName(r.Network) {
		return invalid("network", "pattern")
	}
	switch r.Restart {
	case "", DockerRestartNo, DockerRestartAlways, DockerRestartUnlessStopped:
		if r.RestartRetries != 0 {
			return invalid("restartRetries", "unexpected")
		}
	case DockerRestartOnFailure:
		if r.RestartRetries < 0 || r.RestartRetries > DockerRetriesMax {
			return &Error{Code: "validation.invalid", Params: map[string]any{"field": "restartRetries", "rule": "range", "min": 0, "max": DockerRetriesMax}}
		}
	default:
		return invalid("restart", "oneof")
	}
	if r.Memory != 0 && (r.Memory < DockerMemoryMin || r.Memory > DockerMemoryMax) {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "memory", "rule": "range", "min": DockerMemoryMin >> 20, "max": DockerMemoryMax >> 20}}
	}
	if math.IsNaN(r.CPUs) || r.CPUs != 0 && (r.CPUs < 0.01 || r.CPUs > DockerCPUsMax) {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "cpus", "rule": "range", "min": 0.01, "max": DockerCPUsMax}}
	}
	if len(r.Labels) > DockerContainerLabelsMax {
		return invalid("labels", "count")
	}
	for k, v := range r.Labels {
		if !dockerLabelKey.MatchString(k) || len(v) > DockerContainerLabelValueMax || strings.ContainsRune(v, 0) {
			return invalid("labels", "pattern")
		}
		if strings.HasPrefix(k, DockerLabelPrefix) {
			return invalid("labels", "unexpected")
		}
	}
	return nil
}

func validEnv(env []string) error {
	if len(env) > DockerContainerEnvMax {
		return invalid("env", "count")
	}
	seen := map[string]bool{}
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !dockerEnvName.MatchString(name) || len(value) > DockerEnvValueMax || strings.ContainsRune(value, 0) {
			// The entry is not repeated: its value may be a secret.
			return &Error{Code: "validation.invalid", Params: map[string]any{"field": "env", "rule": "pattern", "name": safeEnvName(name)}}
		}
		if seen[name] {
			return &Error{Code: "validation.invalid", Params: map[string]any{"field": "env", "rule": "unique", "name": name}}
		}
		seen[name] = true
	}
	return nil
}

// safeEnvName is a variable's name for an error, "" when it is not one.
func safeEnvName(name string) string {
	if dockerEnvName.MatchString(name) {
		return name
	}
	return ""
}

func validPortSpecs(ports []DockerPortSpec) error {
	if len(ports) > DockerPortsMax {
		return invalid("ports", "count")
	}
	type key struct {
		ip    string
		port  int
		proto string
	}
	seen := map[key]bool{}
	for _, p := range ports {
		if err := p.Validate(); err != nil {
			return invalid("ports", "pattern")
		}
		if p.Open && p.Local() {
			return invalid("ports", "unexpected")
		}
		k := key{p.HostIP, p.HostPort, p.Protocol}
		if seen[k] {
			return invalid("ports", "unique")
		}
		seen[k] = true
	}
	return nil
}

func validMountSpecs(mounts []DockerMountSpec) error {
	if len(mounts) > DockerMountsMax {
		return invalid("mounts", "count")
	}
	targets := map[string]bool{}
	for _, m := range mounts {
		switch m.Type {
		case DockerMountVolume:
			if !ValidVolumeName(m.Source) {
				return invalid("mounts", "pattern")
			}
		case DockerMountBind:
			if !ValidDockerPath(m.Source) {
				return invalid("mounts", "path")
			}
		default:
			return invalid("mounts", "oneof")
		}
		if !ValidDockerPath(m.Target) || m.Target == "/" {
			return invalid("mounts", "path")
		}
		if targets[m.Target] {
			return invalid("mounts", "unique")
		}
		targets[m.Target] = true
	}
	return nil
}

// DockerContainerCreated is the result of a docker.container.create
// operation.
type DockerContainerCreated struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Started bool   `json:"started"`
	// Pulled is set when the image was pulled first.
	Pulled bool `json:"pulled"`
	// Opened are the ports let in through the firewall.
	Opened []DockerPublish `json:"opened,omitempty"`
}

// Container terminals.

var (
	// A user in a container: a name or a numeric ID, with a group perhaps
	// (user:group), as the engine takes it.
	dockerUserPattern = regexp.MustCompile(`^(?:[a-z_][a-z0-9_.-]{0,31}|[0-9]{1,10})(?::(?:[a-z_][a-z0-9_.-]{0,31}|[0-9]{1,10}))?$`)
	// A shell's path in a container.
	dockerShellPattern = regexp.MustCompile(`^/[A-Za-z0-9._+/-]{1,254}$`)
)

// DockerShellDefault is the shell of a container terminal unless another
// is asked for: every image with a shell has it.
const DockerShellDefault = "/bin/sh"

// ValidDockerShell reports whether s can be the shell of a container
// terminal: an absolute, clean path of plain characters.
func ValidDockerShell(s string) bool {
	return dockerShellPattern.MatchString(s) && path.Clean(s) == s
}

// ValidDockerUser reports whether s names a user in a container: a name
// or an ID, with a group perhaps ("www-data", "1000:1000").
func ValidDockerUser(s string) bool { return dockerUserPattern.MatchString(s) }

// DockerExecOpenRequest opens a terminal in a running container.
type DockerExecOpenRequest struct {
	Container string `json:"container"`
	// Shell is what runs (DockerShellDefault when empty).
	Shell string `json:"shell,omitempty"`
	// User is who it runs as, the container's own user when empty.
	User string `json:"user,omitempty"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// Validate implements the helper's request validation hook.
func (r DockerExecOpenRequest) Validate() error {
	if !ValidContainerRef(r.Container) {
		return invalid("container", "pattern")
	}
	if r.Shell != "" && !ValidDockerShell(r.Shell) {
		return invalid("shell", "path")
	}
	if r.User != "" && !ValidDockerUser(r.User) {
		return invalid("user", "pattern")
	}
	return validTermSize(r.Cols, r.Rows)
}

// validTermSize checks a terminal's size as the web terminal does.
func validTermSize(cols, rows int) error {
	if cols < 10 || cols > 1000 || rows < 2 || rows > 500 {
		return invalid("size", "range")
	}
	return nil
}

// DockerExecSession is an open container terminal.
type DockerExecSession struct {
	// ExecID is the engine's exec instance: resized and ended by it.
	ExecID string `json:"execId"`
	// Container is the container's ID, Name its name.
	Container string `json:"container"`
	Name      string `json:"name"`
	Shell     string `json:"shell"`
	// User is who the shell runs as ("" for the container's user).
	User string `json:"user,omitempty"`
}

// DockerExecResizeRequest sets a container terminal's size.
type DockerExecResizeRequest struct {
	ExecID string `json:"execId"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

// Validate implements the helper's request validation hook.
func (r DockerExecResizeRequest) Validate() error {
	if !dockerExecIDPattern.MatchString(r.ExecID) {
		return invalid("execId", "id")
	}
	return validTermSize(r.Cols, r.Rows)
}

// DockerExecCloseRequest ends what a closed container terminal still runs
// (a shell that ignores the hang-up).
type DockerExecCloseRequest struct {
	ExecID string `json:"execId"`
}

// Validate implements the helper's request validation hook.
func (r DockerExecCloseRequest) Validate() error {
	if !dockerExecIDPattern.MatchString(r.ExecID) {
		return invalid("execId", "id")
	}
	return nil
}

// An exec instance's ID: 64 hex digits.
var dockerExecIDPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
