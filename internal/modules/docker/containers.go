// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
)

// Containers: the list and a container's details, logs, resources and
// processes (docker.read); starting, stopping and the rest
// (docker.operate); creating one (a job, after a re-authentication),
// renaming and removing (docker.manage). Every change is audited, never
// with the values of environment variables; those who may not change
// containers see their variables' names only.

// containerActionBody starts, stops, restarts, kills, pauses or unpauses a
// container.
type containerActionBody struct {
	Action string `json:"action"`
	// Timeout is how long a stop or restart waits before killing, in
	// seconds (the container's own setting when not given).
	Timeout *int `json:"timeout,omitempty"`
}

type containerRenameBody struct {
	Name string `json:"name"`
}

func (m *Module) containerRoutes(r *api.Router) {
	job := api.Returns(202, jobResponse{})
	r.Handle("GET /api/v1/docker/containers", m.containers, api.Require(Read),
		doc("Every container, running or not: its state, image, published ports, Compose project and networks"),
		api.Returns(200, helperapi.DockerContainers{}))
	r.Handle("POST /api/v1/docker/containers", m.containerCreate, api.Require(Manage), api.StepUp(), api.Body(helperapi.DockerContainerCreate{}),
		doc("Create a container from an image (pulled first when missing): command, environment, published ports (127.0.0.1 or all addresses, "+
			"optionally opened in the firewall), volumes and host directories, network, restart policy, memory and CPU limits, labels; "+
			"no privileges, devices or host namespaces; started unless asked otherwise (starts a job)"),
		job)
	r.Handle("GET /api/v1/docker/containers/{id}", m.containerInspect, api.Require(Read),
		doc("A container's details: state and health, command, environment (names only without docker.manage), mounts, networks, ports, restart policy and limits"),
		api.Returns(200, helperapi.DockerContainerDetail{}))
	r.Handle("GET /api/v1/docker/containers/{id}/logs", m.containerLogs, api.Require(Read),
		doc("The last lines of a container's log (?tail=1-5000, default 200), each with its time and stream; ?since=<RFC 3339 time> for the lines after a time (following by polling)"),
		api.Returns(200, helperapi.DockerLogs{}))
	r.Handle("GET /api/v1/docker/containers/{id}/stats", m.containerStats, api.Require(Read),
		doc("One sample of a running container's resources: CPU, memory and its limit, network and block I/O, processes"),
		api.Returns(200, helperapi.DockerContainerStats{}))
	r.Handle("GET /api/v1/docker/containers/{id}/processes", m.containerTop, api.Require(Read),
		doc("A running container's processes, as ps shows them"), api.Returns(200, helperapi.DockerContainerTop{}))
	r.Handle("POST /api/v1/docker/containers/{id}/action", m.containerAction, api.Require(Operate), api.Body(containerActionBody{}),
		doc("Start, stop, restart, kill, pause or unpause a container; a stop or restart waits timeout seconds before killing"),
		api.Returns(200, struct{}{}))
	r.Handle("POST /api/v1/docker/containers/{id}/rename", m.containerRename, api.Require(Manage), api.Body(containerRenameBody{}),
		doc("Rename a container"), api.Returns(200, struct{}{}))
	r.Handle("DELETE /api/v1/docker/containers/{id}", m.containerRemove, api.Require(Manage),
		doc("Remove a container (?force=1 for a running one, ?volumes=1 with its anonymous volumes) and the firewall rules of its ports"),
		api.Returns(200, struct{}{}))
}

// containerRef is the container a route names.
func containerRef(r *http.Request) (string, error) {
	ref := r.PathValue("id")
	if !helperapi.ValidContainerRef(ref) {
		return "", api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "container", "rule": "pattern"})
	}
	return ref, nil
}

// hideEnv leaves the names of environment variables only: their values
// often hold passwords.
func hideEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		out = append(out, helperapi.EnvName(kv))
	}
	return out
}

func (m *Module) containers(w http.ResponseWriter, r *http.Request) error {
	var list helperapi.DockerContainers
	if err := m.call(r, helperapi.ActionDockerContainers, nil, &list, 30*time.Second); err != nil {
		return err
	}
	if list.Containers == nil {
		list.Containers = []helperapi.DockerContainer{}
	}
	return api.WriteJSON(w, http.StatusOK, list)
}

func (m *Module) containerInspect(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	var d helperapi.DockerContainerDetail
	if err := m.call(r, helperapi.ActionDockerContainerInspect, helperapi.DockerContainerRef{Container: ref}, &d, 30*time.Second); err != nil {
		return err
	}
	if d.Env == nil {
		d.Env = []string{}
	}
	if !canManage(r) {
		d.Env, d.EnvHidden = hideEnv(d.Env), true
	}
	return api.WriteJSON(w, http.StatusOK, d)
}

func (m *Module) containerLogs(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	q := helperapi.DockerLogsRequest{Container: ref, Since: r.URL.Query().Get("since")}
	if tail := r.URL.Query().Get("tail"); tail != "" {
		n, err := strconv.Atoi(tail)
		if err != nil {
			return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "tail", "rule": "integer"})
		}
		q.Tail = n
	}
	if err := validation(q); err != nil {
		return err
	}
	var logs helperapi.DockerLogs
	if err := m.call(r, helperapi.ActionDockerContainerLogs, q, &logs, time.Minute); err != nil {
		return err
	}
	if logs.Lines == nil {
		logs.Lines = []helperapi.DockerLogLine{}
	}
	return api.WriteJSON(w, http.StatusOK, logs)
}

func (m *Module) containerStats(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	var s helperapi.DockerContainerStats
	if err := m.call(r, helperapi.ActionDockerContainerStats, helperapi.DockerContainerRef{Container: ref}, &s, time.Minute); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, s)
}

func (m *Module) containerTop(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	var top helperapi.DockerContainerTop
	if err := m.call(r, helperapi.ActionDockerContainerTop, helperapi.DockerContainerRef{Container: ref}, &top, 30*time.Second); err != nil {
		return err
	}
	if top.Titles == nil {
		top.Titles = []string{}
	}
	if top.Processes == nil {
		top.Processes = [][]string{}
	}
	return api.WriteJSON(w, http.StatusOK, top)
}

func (m *Module) containerAction(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	var body containerActionBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerContainerActionRequest{Container: ref, Action: body.Action, Timeout: body.Timeout}
	if err := validation(q); err != nil {
		return err
	}
	// A stop waits for the container to end: its own timeout, up to ten
	// minutes when asked.
	limit := time.Minute
	if q.Action == helperapi.DockerStop || q.Action == helperapi.DockerRestart {
		limit = 3 * time.Minute
		if q.Timeout != nil {
			limit = time.Duration(*q.Timeout)*time.Second + 90*time.Second
		}
	}
	params := map[string]any{"container": ref}
	if q.Timeout != nil {
		params["timeout"] = *q.Timeout
	}
	err = m.audited(r, "docker.container."+q.Action, params, func() error {
		return m.call(r, helperapi.ActionDockerContainerAction, q, nil, limit)
	})
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

func (m *Module) containerRename(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	var body containerRenameBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerContainerRenameRequest{Container: ref, Name: body.Name}
	if err := validation(q); err != nil {
		return err
	}
	err = m.audited(r, "docker.container.rename", map[string]any{"container": ref, "name": q.Name}, func() error {
		return m.call(r, helperapi.ActionDockerContainerRename, q, nil, 30*time.Second)
	})
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

// queryFlag reads a yes/no query parameter ("1" or "true").
func queryFlag(r *http.Request, name string) bool {
	v := r.URL.Query().Get(name)
	return v == "1" || v == "true"
}

func (m *Module) containerRemove(w http.ResponseWriter, r *http.Request) error {
	ref, err := containerRef(r)
	if err != nil {
		return err
	}
	q := helperapi.DockerContainerRemoveRequest{Container: ref, Force: queryFlag(r, "force"), Volumes: queryFlag(r, "volumes")}
	params := map[string]any{"container": ref, "force": q.Force, "volumes": q.Volumes}
	err = m.audited(r, "docker.container.remove", params, func() error {
		return m.call(r, helperapi.ActionDockerContainerRemove, q, nil, 3*time.Minute)
	})
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

// Masked stands for a value maskCommand leaves out.
const masked = audit.Redacted

// mysqlClients are the MySQL and MariaDB clients, whose "-p" takes the
// password attached ("-psecret"; "-p" alone asks for it), as does their
// "--password" ("--password=secret").
var mysqlClients = []string{"mysql", "mariadb", "mysqldump", "mariadb-dump", "mysqladmin", "mariadb-admin",
	"mysqlimport", "mariadb-import", "mysqlcheck", "mariadb-check", "mysqlshow", "mariadb-show"}

// negations are the first words of a flag that says something is not done
// ("--no-password", "--skip-password"): such a flag takes no value.
var negations = []string{"no", "without", "skip", "disable"}

// maskCommand is a container's command as the audit log and the job keep
// it, with the secrets in it left out the way the environment's values
// are. Names are read by the audit log's rule (audit.SecretName,
// audit.EndsInSecret, audit.MaskURL):
//
//   - A flag that ends in a secret ("--password", "--db-password",
//     "--api-key", "-token", "--requirepass" and "--masterauth" of Redis)
//     has its value masked: after "=" ("--api-key=[redacted]") or the next
//     argument, unless that is a flag itself (starts with "-") or there is
//     none. A flag that ends in something else ("--password-file",
//     "--password-stdin", "--key-file", "--bypass") or says no
//     ("--no-password") keeps the argument after it.
//   - A KEY=value argument whose KEY (letters, digits, "_", "-", ".") is a
//     secret name has its value masked ("MYSQL_PWD=[redacted]",
//     "API_KEY=[redacted]").
//   - The password of a URL in any argument is masked
//     ("DATABASE_URL=postgres://u:[redacted]@h/db").
//   - From an argument naming a MySQL or MariaDB client (mysqlClients) on,
//     "-p<password>" is masked as "-p[redacted]", and "--password" without
//     "=" takes no value (it asks for one); from "redis-cli" on, "-a" takes
//     the password as the next argument. "-p" means other things to other
//     programs (mysqld, the server, has no such option), so it is masked
//     for these clients only.
//
// Anything else stays as given: a secret passed as a plain positional
// argument, or inside one ("sh -c 'mysql -psecret'"), cannot be
// recognised, beyond the password of a URL.
func maskCommand(args []string) []string {
	out := make([]string, 0, len(args))
	client := ""
	maskNext := false
	for _, a := range args {
		if maskNext {
			maskNext = false
			if !strings.HasPrefix(a, "-") {
				out = append(out, masked)
				continue
			}
		}
		if len(a) > 1 && strings.HasPrefix(a, "-") {
			a, maskNext = maskFlag(a, client)
		} else {
			switch base := path.Base(a); {
			case slices.Contains(mysqlClients, base):
				client = "mysql"
			case base == "redis-cli":
				client = "redis-cli"
			}
			if key, _, ok := strings.Cut(a, "="); ok && envKey(key) && audit.SecretName(key) {
				a = key + "=" + masked
			}
		}
		a, _ = audit.MaskURL(a)
		out = append(out, a)
	}
	return out
}

// maskFlag masks the value of the flag a when it is attached, and reports
// whether the next argument is its value and is to be masked; client is
// the known client the command runs ("mysql", "redis-cli" or "").
func maskFlag(a, client string) (string, bool) {
	name, _, hasValue := strings.Cut(a, "=")
	bare := strings.TrimLeft(name, "-")
	first, _, _ := strings.Cut(strings.ToLower(bare), "-")
	switch {
	case client == "mysql" && !strings.HasPrefix(a, "--") && strings.HasPrefix(a, "-p") && len(a) > len("-p"):
		return "-p" + masked, false
	case client == "redis-cli" && a == "-a":
		return a, true
	case slices.Contains(negations, first) || !audit.EndsInSecret(bare):
		return a, false
	case hasValue:
		return name + "=" + masked, false
	case client == "mysql" && strings.HasPrefix(a, "--") && optionalPassword(bare):
		return a, false
	}
	return a, true
}

// optionalPassword reports whether the MySQL client option name is its
// "--password" (or "--password1" to "--password3"), which takes a value
// only after "=", written out or shortened as the clients allow ("--pass").
func optionalPassword(name string) bool {
	n := strings.TrimRightFunc(strings.ToLower(name), func(r rune) bool { return '1' <= r && r <= '3' })
	return len(n) >= len("pass") && strings.HasPrefix("password", n)
}

// envKey reports whether k can be the name of a KEY=value argument: not
// empty, of letters, digits, "_", "-" and ".", which a URL or a path is
// not.
func envKey(k string) bool {
	allowed := func(r rune) bool {
		return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '_' || r == '-' || r == '.'
	}
	return k != "" && strings.IndexFunc(k, func(r rune) bool { return !allowed(r) }) < 0
}

// createParams describes a new container for its job and the audit log:
// everything but the values of its environment variables.
func createParams(q helperapi.DockerContainerCreate) map[string]any {
	params := map[string]any{"image": q.Image, "start": q.Start}
	if q.Name != "" {
		params["name"] = q.Name
	}
	if len(q.Command) > 0 {
		params["command"] = maskCommand(q.Command)
	}
	if len(q.Env) > 0 {
		params["env"] = hideEnv(q.Env)
	}
	if len(q.Ports) > 0 {
		var ports, opened []string
		for _, p := range q.Ports {
			// As the docker command's -p takes them.
			text := fmt.Sprintf("%d:%d/%s", p.HostPort, p.ContainerPort, p.Protocol)
			switch {
			case strings.Contains(p.HostIP, ":"):
				text = "[" + p.HostIP + "]:" + text
			case p.HostIP != "":
				text = p.HostIP + ":" + text
			}
			ports = append(ports, text)
			if p.Open {
				opened = append(opened, text)
			}
		}
		params["ports"] = ports
		if len(opened) > 0 {
			params["open"] = opened
		}
	}
	if len(q.Mounts) > 0 {
		var mounts []string
		for _, mt := range q.Mounts {
			text := mt.Type + " " + mt.Source + ":" + mt.Target
			if mt.ReadOnly {
				text += ":ro"
			}
			mounts = append(mounts, text)
		}
		params["mounts"] = mounts
	}
	if q.Network != "" {
		params["network"] = q.Network
	}
	if q.Restart != "" {
		params["restart"] = q.Restart
	}
	if q.Memory > 0 {
		params["memory"] = q.Memory
	}
	if q.CPUs > 0 {
		params["cpus"] = q.CPUs
	}
	if len(q.Labels) > 0 {
		params["labels"] = slices.Sorted(maps.Keys(q.Labels))
	}
	return params
}

func (m *Module) containerCreate(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerContainerCreate
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	return m.start(w, r, "docker.container.create", createParams(q), helperapi.ActionDockerContainerCreate, q)
}

// Summarize implements module.Summarizer: how many containers run, of all
// there are, when the engine answers.
func (m *Module) Summarize(r *http.Request, can func(authz.Permission) bool) (module.Summary, error) {
	if !can(Read) {
		return module.Summary{}, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var st helperapi.DockerStatus
	if err := m.Helper.Call(ctx, helperapi.ActionDockerStatus, callerOf(r), nil, &st); err != nil {
		return module.Summary{}, err
	}
	if !st.Reachable || !st.Supported {
		return module.Summary{}, nil
	}
	return module.Summary{Counts: []module.Count{{Code: "docker.containers", Route: "docker",
		Params: map[string]any{"running": st.Containers.Running, "count": st.Containers.Total}}}}, nil
}
