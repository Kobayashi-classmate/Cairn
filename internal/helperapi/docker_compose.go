// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Compose projects. The panel's projects live in /srv/docker/<name>/
// (compose.yaml and .env), made by the panel; each save keeps the previous
// files as a version and is checked with "docker compose config" first,
// against the locked server's rules too. Projects the engine runs that the
// panel did not make (found by Compose's labels on their containers) are
// listed and can be started, stopped and restarted, nothing more.
const (
	ActionDockerComposeList    = "docker.compose.list"    // synchronous: the panel's projects and the engine's
	ActionDockerComposeGet     = "docker.compose.get"     // synchronous: a project, its files and versions
	ActionDockerComposeCreate  = "docker.compose.create"  // synchronous: make a project from checked files
	ActionDockerComposeSave    = "docker.compose.save"    // synchronous: check and save a project's files
	ActionDockerComposeVersion = "docker.compose.version" // synchronous: a kept version's files
	ActionDockerComposeRestore = "docker.compose.restore" // synchronous: save a kept version again (checked)
	ActionDockerComposeLogs    = "docker.compose.logs"    // synchronous: the last lines of the project's containers
	ActionDockerComposeDeploy  = "docker.compose.deploy"  // operation: up -d (pull first, recreate)
	ActionDockerComposePull    = "docker.compose.pull"    // operation: pull the project's images
	ActionDockerComposeControl = "docker.compose.control" // operation: start, stop or restart
	ActionDockerComposeDown    = "docker.compose.down"    // operation: remove containers and networks (volumes too)
	ActionDockerComposeDelete  = "docker.compose.delete"  // operation: down, then the project's files
)

// Error codes of the Compose actions.
const (
	// CodeDockerComposeMissing: the engine has no Compose v2 (no plugin,
	// no docker-compose 2.x program).
	CodeDockerComposeMissing = "docker.compose_missing"
	// CodeDockerComposeInvalid: "docker compose config" refused the files;
	// nothing was changed (params output).
	CodeDockerComposeInvalid = "docker.compose_invalid"
	// CodeDockerComposeLocked: on a locked server, a service asks for
	// something that would give root on the host (params service, what,
	// and path, option or driver as what needs).
	CodeDockerComposeLocked = "docker.compose_locked"
	// CodeDockerComposeUnknown: no such project (params name).
	CodeDockerComposeUnknown = "docker.compose_unknown"
	// CodeDockerComposeExists: a project of that name exists already, the
	// panel's or one the engine runs (params name, external).
	CodeDockerComposeExists = "docker.compose_exists"
	// CodeDockerComposeDirExists: the project's directory exists and the
	// panel did not make it (params path).
	CodeDockerComposeDirExists = "docker.compose_dir_exists"
	// CodeDockerComposeExternal: the project is not the panel's; it can
	// only be started, stopped and restarted (params name).
	CodeDockerComposeExternal = "docker.compose_external"
	// CodeDockerComposeChanged: the files changed since they were read
	// (params name).
	CodeDockerComposeChanged = "docker.compose_changed"
	// CodeDockerComposeBusy: another change of the project runs (params
	// name).
	CodeDockerComposeBusy = "docker.compose_busy"
	// CodeDockerComposeFailed: a Compose command failed (params command,
	// output).
	CodeDockerComposeFailed = "docker.compose_failed"
	// CodeDockerComposeVersionUnknown: no such kept version (params
	// version).
	CodeDockerComposeVersionUnknown = "docker.compose_version_unknown"
	// CodeDockerComposeUnsafe: a project file is a link, or not a plain
	// file (params path, reason).
	CodeDockerComposeUnsafe = "docker.compose_unsafe"
	// CodeDockerComposeFilesMissing: the project's compose.yaml is gone
	// (params path).
	CodeDockerComposeFilesMissing = "docker.compose_files_missing"
	// CodeDockerComposePort: a published port the panel cannot check (a
	// protocol other than tcp and udp, a bad number) (params port,
	// protocol).
	CodeDockerComposePort = "docker.compose_port"
	// CodeDockerComposeNotDeployed: the project was never deployed and has
	// no containers to start, stop or restart (params name).
	CodeDockerComposeNotDeployed = "docker.compose_not_deployed"
	// CodeDockerComposeDirBusy: a file system is mounted in the project's
	// directory, which is therefore not removed (params path).
	CodeDockerComposeDirBusy = "docker.compose_dir_busy"
)

// Limits of a project's files and logs.
const (
	// DockerComposeMax is the largest compose.yaml, DockerEnvMax the
	// largest .env.
	DockerComposeMax = 512 << 10
	DockerEnvMax     = 64 << 10
	// DockerComposeVersionsKept is how many earlier versions of a
	// project's files are kept (owner's decision, 2026-12-02).
	DockerComposeVersionsKept = 20
	// DockerComposeLogsDefault and DockerComposeLogsMax bound the lines
	// of a project's logs.
	DockerComposeLogsDefault = 200
	DockerComposeLogsMax     = 5000
)

// DockerComposeFile and DockerEnvFile are a project's files in its
// directory.
const (
	DockerComposeFile = "compose.yaml"
	DockerEnvFile     = ".env"
)

var (
	composeVersionPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
	composeHashPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// A Compose service name, as Compose allows it.
	composeServicePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

// ValidComposeVersion reports whether s names a kept version.
func ValidComposeVersion(s string) bool { return composeVersionPattern.MatchString(s) }

// ValidComposeService reports whether s can name a service of a project.
func ValidComposeService(s string) bool { return composeServicePattern.MatchString(s) }

func validComposeName(name string) error {
	if !ValidComposeProject(name) {
		return invalid("name", "compose_project")
	}
	return nil
}

// validComposeText checks a file's content: UTF-8 text without NUL, at
// most max bytes.
func validComposeText(field, s string, maxLen int) error {
	if len(s) > maxLen {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": field, "rule": "size", "maxBytes": maxLen}}
	}
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return invalid(field, "text")
	}
	return nil
}

// DockerComposeName names a project.
type DockerComposeName struct {
	Name string `json:"name"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeName) Validate() error { return validComposeName(r.Name) }

// DockerComposeGetRequest reads a project. WithEnv adds .env's content,
// which holds the project's secrets: the web process asks for it only for
// those who may change the project.
type DockerComposeGetRequest struct {
	Name    string `json:"name"`
	WithEnv bool   `json:"withEnv"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeGetRequest) Validate() error { return validComposeName(r.Name) }

// DockerComposeCreateRequest makes a project with its first files.
type DockerComposeCreateRequest struct {
	Name    string `json:"name"`
	Compose string `json:"compose"`
	Env     string `json:"env"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeCreateRequest) Validate() error {
	if err := validComposeName(r.Name); err != nil {
		return err
	}
	if strings.TrimSpace(r.Compose) == "" {
		return invalid("compose", "required")
	}
	if err := validComposeText("compose", r.Compose, DockerComposeMax); err != nil {
		return err
	}
	return validComposeText("env", r.Env, DockerEnvMax)
}

// DockerComposeSaveRequest saves a project's files. Base is the Hash of
// the files they were edited from: files changed since fail
// (CodeDockerComposeChanged).
type DockerComposeSaveRequest struct {
	Name    string `json:"name"`
	Compose string `json:"compose"`
	Env     string `json:"env"`
	Base    string `json:"base"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeSaveRequest) Validate() error {
	if err := (DockerComposeCreateRequest{Name: r.Name, Compose: r.Compose, Env: r.Env}).Validate(); err != nil {
		return err
	}
	if !composeHashPattern.MatchString(r.Base) {
		return invalid("base", "sha256")
	}
	return nil
}

// DockerComposeVersionRequest reads a kept version (WithEnv as in
// DockerComposeGetRequest).
type DockerComposeVersionRequest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	WithEnv bool   `json:"withEnv"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeVersionRequest) Validate() error {
	if err := validComposeName(r.Name); err != nil {
		return err
	}
	if !ValidComposeVersion(r.Version) {
		return invalid("version", "id")
	}
	return nil
}

// DockerComposeRestoreRequest saves a kept version as the project's files
// again; Base as in DockerComposeSaveRequest.
type DockerComposeRestoreRequest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Base    string `json:"base"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeRestoreRequest) Validate() error {
	if err := (DockerComposeVersionRequest{Name: r.Name, Version: r.Version}).Validate(); err != nil {
		return err
	}
	if !composeHashPattern.MatchString(r.Base) {
		return invalid("base", "sha256")
	}
	return nil
}

// DockerComposeDeployRequest deploys a project (docker compose up -d):
// Pull pulls its images first, Recreate recreates its containers even
// where nothing changed, OpenPorts lets the ports it publishes on all
// addresses in through the panel's firewall (managed rules of the
// project).
type DockerComposeDeployRequest struct {
	Name      string `json:"name"`
	Pull      bool   `json:"pull"`
	Recreate  bool   `json:"recreate"`
	OpenPorts bool   `json:"openPorts"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeDeployRequest) Validate() error { return validComposeName(r.Name) }

// Project control actions (DockerComposeControlRequest.Action):
// ServiceStart, ServiceStop and ServiceRestart.

// DockerComposeControlRequest starts, stops or restarts a project's
// containers.
type DockerComposeControlRequest struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeControlRequest) Validate() error {
	if err := validComposeName(r.Name); err != nil {
		return err
	}
	switch r.Action {
	case ServiceStart, ServiceStop, ServiceRestart:
		return nil
	}
	return invalid("action", "oneof")
}

// DockerComposeDownRequest removes a project's containers and networks,
// and its volumes with Volumes.
type DockerComposeDownRequest struct {
	Name    string `json:"name"`
	Volumes bool   `json:"volumes"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeDownRequest) Validate() error { return validComposeName(r.Name) }

// DockerComposeDeleteRequest deletes a panel project: down first (its
// volumes too with Volumes), then its directory, unless KeepFiles leaves
// the directory where it is; its kept versions go in any case.
type DockerComposeDeleteRequest struct {
	Name      string `json:"name"`
	Volumes   bool   `json:"volumes"`
	KeepFiles bool   `json:"keepFiles"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeDeleteRequest) Validate() error { return validComposeName(r.Name) }

// DockerComposeLogsRequest asks for the last Tail lines of a project's
// containers (all its services, or Service), with their times; Since
// (RFC 3339, the time of the last line seen) gives only the lines after
// it, for following.
type DockerComposeLogsRequest struct {
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	Tail    int    `json:"tail,omitempty"`
	Since   string `json:"since,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r DockerComposeLogsRequest) Validate() error {
	if err := validComposeName(r.Name); err != nil {
		return err
	}
	if r.Service != "" && !ValidComposeService(r.Service) {
		return invalid("service", "id")
	}
	if r.Tail < 0 || r.Tail > DockerComposeLogsMax {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "tail", "rule": "range", "min": 1, "max": DockerComposeLogsMax}}
	}
	if r.Since != "" {
		if _, err := time.Parse(time.RFC3339Nano, r.Since); err != nil {
			return invalid("since", "pattern")
		}
	}
	return nil
}

// Project states (DockerComposeProject.State).
const (
	ComposeStateRunning = "running" // every container runs
	ComposeStatePartial = "partial" // some run
	ComposeStateStopped = "stopped" // none runs
	ComposeStateNone    = "none"    // no containers
)

// DockerComposeContainer is a container of a project's service.
type DockerComposeContainer struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Image string `json:"image"`
	// State is the engine's ("running", "exited", "paused", ...), Status
	// its words ("Up 3 hours").
	State   string          `json:"state"`
	Status  string          `json:"status"`
	Created int64           `json:"created"`
	Ports   []DockerPublish `json:"ports"`
}

// DockerComposeService is a service with its containers.
type DockerComposeService struct {
	Name       string                   `json:"name"`
	Containers []DockerComposeContainer `json:"containers"`
}

// DockerComposeProject is a project as the list and the drawer show it.
type DockerComposeProject struct {
	Name string `json:"name"`
	// Panel is true for the panel's projects; the others were found on
	// the engine's containers.
	Panel bool `json:"panel"`
	// Dir is the project's directory: the panel's, or the working
	// directory Compose labelled the containers with.
	Dir string `json:"dir,omitempty"`
	// ConfigFiles are the files Compose labelled the containers with
	// (projects the panel did not make).
	ConfigFiles []string `json:"configFiles,omitempty"`
	// Services, in the order of the project's files, then any others the
	// containers name.
	Services []DockerComposeService `json:"services"`
	Running  int                    `json:"running"`
	Total    int                    `json:"total"`
	State    string                 `json:"state"`
	// The panel's projects: when they were made and last deployed, and
	// whether the files changed since.
	Created    int64 `json:"created,omitempty"`
	DeployedAt int64 `json:"deployedAt,omitempty"`
	Changed    bool  `json:"changed,omitempty"`
	// Missing is set when a panel project's compose.yaml is gone.
	Missing bool `json:"missing,omitempty"`
	// OpenPorts is the last deployment's choice of letting the published
	// ports in through the firewall.
	OpenPorts bool `json:"openPorts,omitempty"`
}

// DockerComposeProjects lists the projects. Engine is the error code that
// kept the engine's side out (the engine stopped, say): the panel's
// projects are listed without their containers then.
type DockerComposeProjects struct {
	Projects []DockerComposeProject `json:"projects"`
	Engine   string                 `json:"engine,omitempty"`
	// Locked mirrors [security] root_access = "never".
	Locked bool `json:"locked"`
}

// DockerComposeVersion is a kept version of a project's files.
type DockerComposeVersion struct {
	ID          string `json:"id"`
	SavedAt     int64  `json:"savedAt"` // unix seconds
	ComposeSize int64  `json:"composeSize"`
	EnvSize     int64  `json:"envSize"`
}

// DockerComposeFiles is a panel project with its files.
type DockerComposeFiles struct {
	Project DockerComposeProject `json:"project"`
	Compose string               `json:"compose"`
	// Env is .env's content, only when asked for (WithEnv); EnvSize its
	// size in any case.
	Env     string `json:"env,omitempty"`
	EnvSize int64  `json:"envSize"`
	// Hash identifies the files as read (Base of a save).
	Hash     string                 `json:"hash"`
	Versions []DockerComposeVersion `json:"versions"`
}

// DockerComposeVersionFiles is a kept version's content.
type DockerComposeVersionFiles struct {
	DockerComposeVersion
	Compose string `json:"compose"`
	Env     string `json:"env,omitempty"`
}

// DockerComposeSaveResult is the result of a create, save or restore.
type DockerComposeSaveResult struct {
	Hash string `json:"hash"`
	// Changed is false when the files were the same already.
	Changed bool `json:"changed"`
	// Services are the project's services as Compose read them.
	Services []string `json:"services"`
}

// DockerComposeLogLine is a line of a container's log.
type DockerComposeLogLine struct {
	Service   string `json:"service"`
	Container string `json:"container"`
	// Time is the engine's (RFC 3339 with nanoseconds).
	Time string `json:"time"`
	// Stream is "stdout" or "stderr" ("" for a container with a TTY).
	Stream string `json:"stream,omitempty"`
	Text   string `json:"text"`
}

// DockerComposeLogs are the last lines of a project's containers, oldest
// first; Truncated is set when a container's log was cut short.
type DockerComposeLogs struct {
	Lines     []DockerComposeLogLine `json:"lines"`
	Truncated bool                   `json:"truncated,omitempty"`
}
