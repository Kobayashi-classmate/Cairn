// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Compose projects (P2 plan 1.3). The panel's projects live in
// DockerProjectsDir/<name>/ (compose.yaml and .env), a directory the panel
// makes (root's, 0750: the engine, which runs as root, reaches relative
// bind mounts there, and containers reach what is mounted into them
// whatever the directories above it allow). The panel's own record of its
// projects is composeProjectsFile in the compose state directory
// (/var/lib/cairn-helper/compose, root only), beside each project's kept
// versions (versions/<id>/) and the files of its last deployment
// (deployed/): a directory in DockerProjectsDir that is not in the record
// was not made by the panel and is never taken over.
//
// Compose itself runs as the CLI plugin ("docker compose", or Debian's
// docker-compose 2.x program where there is no plugin), through execx with
// an argument list and a minimal environment whose DOCKER_CONFIG holds the
// registry logins. Files are checked before they are saved and again
// before every deployment: "docker compose config" on a private copy
// (Compose's own errors refuse a file), then, on the copy's resolved
// configuration, the locked server's rules (CheckRootAccess, and what
// only a Compose file can ask for) and the firewall's port rules. A
// deployment runs from that same private copy, so what runs is what was
// checked even if a container changes the project's directory meanwhile.
//
// Projects the engine runs that the panel did not make are found by
// Compose's labels on their containers; they are listed, and started,
// stopped and restarted through the engine, nothing more.

const (
	composeProjectsFile = "projects.json"
	composeDirMode      = 0o750
	composeFileMode     = 0o640
	// .env holds the project's secrets.
	composeEnvMode = 0o600
	// composeConfigLimit bounds "docker compose config", composeUpLimit a
	// deployment or a pull (images are large), composeControlLimit the
	// other commands (stopping waits for each container).
	composeConfigLimit  = 2 * time.Minute
	composeUpLimit      = time.Hour
	composeControlLimit = 15 * time.Minute
	// composeLogBytes bounds what is read of one container's log.
	composeLogBytes = 2 << 20
	// composeLogContainers bounds the containers whose logs are read.
	composeLogContainers = 64
	// composeStopSeconds is the time a container gets to stop.
	composeStopSeconds = 10

	// Compose's labels on the containers of a project.
	labelComposeProject     = "com.docker.compose.project"
	labelComposeService     = "com.docker.compose.service"
	labelComposeWorkingDir  = "com.docker.compose.project.working_dir"
	labelComposeConfigFiles = "com.docker.compose.project.config_files"
	labelComposeOneoff      = "com.docker.compose.oneoff"
)

// composeMu guards the record of the panel's projects.
var composeMu sync.Mutex

// The Docker CLI's own plugin directories (besides DOCKER_CONFIG's, which
// is the helper's here), and where a Compose program of its own is.
var (
	composePluginDirs = []string{"/usr/local/lib/docker/cli-plugins", "/usr/local/libexec/docker/cli-plugins",
		"/usr/lib/docker/cli-plugins", "/usr/libexec/docker/cli-plugins"}
	composePrograms = []string{"/usr/local/bin/docker-compose", "/usr/bin/docker-compose"}
)

// Replaceable in tests, which never run Compose.
var (
	// findCompose returns the command line that runs Compose v2: "docker
	// compose" where the CLI and its plugin are installed (Docker's
	// docker-compose-plugin, Ubuntu's docker-compose-v2 and Debian's
	// docker-compose all put the plugin in /usr/libexec/docker/cli-plugins),
	// else a docker-compose 2.x program run on its own.
	findCompose = func(ctx context.Context) ([]string, error) {
		cli := false
		for _, dir := range filepath.SplitList(execx.SafePath) {
			cli = cli || isExecutableFile(filepath.Join(dir, "docker"))
		}
		for _, dir := range composePluginDirs {
			if cli && isExecutableFile(filepath.Join(dir, "docker-compose")) {
				return []string{"docker", "compose"}, nil
			}
		}
		candidates := slices.Clone(composePrograms)
		for _, dir := range composePluginDirs {
			candidates = append(candidates, filepath.Join(dir, "docker-compose"))
		}
		for _, p := range candidates {
			if !isExecutableFile(p) {
				continue
			}
			res, err := execx.Run(ctx, execx.Cmd{Name: p, Args: []string{"version", "--short"}, Timeout: 30 * time.Second})
			if err == nil && composeV2(string(res.Stdout)) {
				return []string{p}, nil
			}
		}
		return nil, dockerErr(helperapi.CodeDockerComposeMissing, nil)
	}
	// composeCommand runs Compose (argv: the program and its arguments)
	// with env added to execx's minimal environment. With log set, the
	// output goes there as it comes too.
	composeCommand = func(ctx context.Context, argv, env []string, timeout time.Duration, log io.Writer) (stdout, stderr []byte, err error) {
		res, err := execx.Run(ctx, execx.Cmd{Name: argv[0], Args: argv[1:], Env: env, Timeout: timeout, MaxOutput: 8 << 20, Output: log})
		return res.Stdout, res.Stderr, err
	}
	// mountInfo is where the mounts are listed (deleting a project).
	mountInfo = "/proc/self/mountinfo"
)

func isExecutableFile(p string) bool {
	st, err := os.Stat(p) //nolint:gosec // G703: fixed paths of programs (composePrograms, composePluginDirs, execx.SafePath).
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// composeV2 reports whether "docker-compose version --short" printed a
// version 2 or later ("2.26.1", "v2.40.3"); Compose v1 (1.29) reads
// files differently and has no "config --format json".
func composeV2(out string) bool {
	v := strings.TrimPrefix(strings.TrimSpace(out), "v")
	major, _, _ := strings.Cut(v, ".")
	n, err := strconv.Atoi(major)
	return err == nil && n >= 2
}

func registerDockerCompose(r *Registry, o *Ops, d *Docker) {
	Register(r, helperapi.ActionDockerComposeList, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerComposeProjects, error) {
		return d.composeList(ctx)
	})
	Register(r, helperapi.ActionDockerComposeGet, d.composeGet)
	Register(r, helperapi.ActionDockerComposeVersion, d.composeVersion)
	Register(r, helperapi.ActionDockerComposeLogs, d.composeLogs)
	// Changes of a project's files are short: they wait for nothing, and
	// are refused while another change of the project runs.
	exclusive := func(name string, fn func() (helperapi.DockerComposeSaveResult, error)) (helperapi.DockerComposeSaveResult, error) {
		release, ok := o.TryLock(composeLock(name), "docker.compose")
		if !ok {
			return helperapi.DockerComposeSaveResult{}, dockerErr(helperapi.CodeDockerComposeBusy, map[string]any{"name": name})
		}
		defer release()
		return fn()
	}
	Register(r, helperapi.ActionDockerComposeCreate, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeCreateRequest) (helperapi.DockerComposeSaveResult, error) {
		return exclusive(q.Name, func() (helperapi.DockerComposeSaveResult, error) { return d.composeCreate(ctx, q) })
	})
	Register(r, helperapi.ActionDockerComposeSave, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeSaveRequest) (helperapi.DockerComposeSaveResult, error) {
		return exclusive(q.Name, func() (helperapi.DockerComposeSaveResult, error) {
			return d.composeSave(ctx, q.Name, []byte(q.Compose), []byte(q.Env), q.Base)
		})
	})
	Register(r, helperapi.ActionDockerComposeRestore, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeRestoreRequest) (helperapi.DockerComposeSaveResult, error) {
		return exclusive(q.Name, func() (helperapi.DockerComposeSaveResult, error) { return d.composeRestore(ctx, q) })
	})
	// Deploying and pulling share the engine's lock with pulls and clean
	// ups (P2 plan 1.4); the other operations need the project's only.
	engineLocks := func(name string) []string { return []string{composeLock(name), LockDocker} }
	RegisterOp(r, o, helperapi.ActionDockerComposeDeploy, OpSpec[helperapi.DockerComposeDeployRequest]{
		Locks: func(q helperapi.DockerComposeDeployRequest) []string { return engineLocks(q.Name) }, Run: d.composeDeploy})
	RegisterOp(r, o, helperapi.ActionDockerComposePull, OpSpec[helperapi.DockerComposeName]{
		Locks: func(q helperapi.DockerComposeName) []string { return engineLocks(q.Name) }, Run: d.composePull})
	RegisterOp(r, o, helperapi.ActionDockerComposeControl, OpSpec[helperapi.DockerComposeControlRequest]{
		Locks: func(q helperapi.DockerComposeControlRequest) []string { return []string{composeLock(q.Name)} }, Run: d.composeControl})
	RegisterOp(r, o, helperapi.ActionDockerComposeDown, OpSpec[helperapi.DockerComposeDownRequest]{
		Locks: func(q helperapi.DockerComposeDownRequest) []string { return []string{composeLock(q.Name)} }, Run: d.composeDown})
	RegisterOp(r, o, helperapi.ActionDockerComposeDelete, OpSpec[helperapi.DockerComposeDeleteRequest]{
		Locks: func(q helperapi.DockerComposeDeleteRequest) []string { return []string{composeLock(q.Name)} }, Run: d.composeDelete})
}

// composeLock is the lock of a project's changes.
func composeLock(name string) string { return "compose-" + name }

// composePorts is the owner of a project's managed firewall rules.
func composePorts(name string) string { return "docker:compose:" + name }

// ---- Where things are --------------------------------------------------------

// composeStateDir keeps the record of the panel's projects, their versions
// and deployed files: /var/lib/cairn-helper/compose, beside the engine's
// state directory.
func (d *Docker) composeStateDir() string {
	return filepath.Join(filepath.Dir(d.stateDir()), "compose")
}

func (d *Docker) composeProjectState(name string) string {
	return filepath.Join(d.composeStateDir(), name)
}

// projectDir is a project's directory as Compose and the engine see it.
func projectDir(name string) string { return filepath.Join(DockerProjectsDir, name) }

// hostPath is p beneath d.Root (tests).
func (d *Docker) hostPath(p string) string { return filepath.Join(d.Root, p) }

// composeHash identifies a project's two files.
func composeHash(compose, env []byte) string {
	a, b := sha256.Sum256(compose), sha256.Sum256(env)
	sum := sha256.Sum256(append(a[:], b[:]...))
	return hex.EncodeToString(sum[:])
}

// ---- The record of the panel's projects ---------------------------------------

// composeRecord is what the panel keeps of one of its projects.
type composeRecord struct {
	Created int64 `json:"created"`
	// Services are the services as Compose read them at the last save.
	Services []string `json:"services,omitempty"`
	// DeployedAt and DeployedHash: the last deployment and its files.
	DeployedAt   int64  `json:"deployedAt,omitempty"`
	DeployedHash string `json:"deployedHash,omitempty"`
	// OpenPorts: the last deployment let its published ports in through
	// the firewall.
	OpenPorts bool `json:"openPorts,omitempty"`
}

type composeRecords struct {
	Projects map[string]composeRecord `json:"projects"`
}

func (d *Docker) readRecords() composeRecords {
	recs := composeRecords{Projects: map[string]composeRecord{}}
	data, err := os.ReadFile(filepath.Join(d.composeStateDir(), composeProjectsFile))
	if err == nil {
		if err := json.Unmarshal(data, &recs); err != nil {
			d.Log.Warn("compose projects record unreadable", "err", err)
		}
	}
	if recs.Projects == nil {
		recs.Projects = map[string]composeRecord{}
	}
	return recs
}

func (d *Docker) writeRecords(recs composeRecords) error {
	data, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	if err := privateDir(d.composeStateDir()); err != nil {
		return err
	}
	return writeFileAs(filepath.Join(d.composeStateDir(), composeProjectsFile), data, 0o600)
}

// record returns the panel's record of a project.
func (d *Docker) record(name string) (composeRecord, bool) {
	composeMu.Lock()
	defer composeMu.Unlock()
	rec, ok := d.readRecords().Projects[name]
	return rec, ok
}

// updateRecord changes (or adds) a project's record; with fn nil it is
// dropped.
func (d *Docker) updateRecord(name string, fn func(*composeRecord)) error {
	composeMu.Lock()
	defer composeMu.Unlock()
	recs := d.readRecords()
	if fn == nil {
		delete(recs.Projects, name)
	} else {
		rec := recs.Projects[name]
		fn(&rec)
		recs.Projects[name] = rec
	}
	return d.writeRecords(recs)
}

// panelProject returns the record of a panel project; another name is
// docker.compose_external when the engine runs a project of that name,
// docker.compose_unknown otherwise.
func (d *Docker) panelProject(ctx context.Context, name string) (composeRecord, error) {
	if rec, ok := d.record(name); ok {
		return rec, nil
	}
	if c, err := d.Engine(ctx); err == nil {
		if list, err := projectContainers(ctx, c, name); err == nil && len(list) > 0 {
			return composeRecord{}, dockerErr(helperapi.CodeDockerComposeExternal, map[string]any{"name": name})
		}
	}
	return composeRecord{}, dockerErr(helperapi.CodeDockerComposeUnknown, map[string]any{"name": name})
}

// ---- Files ------------------------------------------------------------------

// composeFileErr reports a project file that cannot be read or written.
func composeFileErr(err error) error {
	if ue, ok := asConfUnsafe(err); ok {
		return dockerErr(helperapi.CodeDockerComposeUnsafe, map[string]any{"path": ue.Path, "reason": ue.Reason})
	}
	return err
}

// readProjectFile reads one of a project's files; a missing one is nil
// with fs.ErrNotExist. Neither the file nor the project's directory may be
// a link (configuration files are read that way, conffile.go): a container
// that mounts the directory could have put one there.
func (d *Docker) readProjectFile(name, file string, maxLen int) ([]byte, error) {
	p := filepath.Join(projectDir(name), file)
	data, _, err := readConfFile(d.Root, p, int64(maxLen))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fs.ErrNotExist
	case errors.Is(err, errConfTooLarge):
		return nil, dockerErr(helperapi.CodeDockerComposeUnsafe, map[string]any{"path": p, "reason": "too_large"})
	case err != nil:
		return nil, composeFileErr(err)
	}
	if !utf8.Valid(data) || bytes.ContainsRune(data, 0) {
		return nil, dockerErr(helperapi.CodeDockerComposeUnsafe, map[string]any{"path": p, "reason": "not_text"})
	}
	return data, nil
}

// readProject reads a panel project's files: compose.yaml (missing: nil
// and missing true) and .env (missing: empty).
func (d *Docker) readProject(name string) (compose, env []byte, missing bool, err error) {
	compose, err = d.readProjectFile(name, helperapi.DockerComposeFile, helperapi.DockerComposeMax)
	if errors.Is(err, fs.ErrNotExist) {
		compose, missing, err = nil, true, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	env, err = d.readProjectFile(name, helperapi.DockerEnvFile, helperapi.DockerEnvMax)
	if errors.Is(err, fs.ErrNotExist) {
		env, err = []byte{}, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	return compose, env, missing, nil
}

// writeProject writes a project's files, each replaced atomically.
func (d *Docker) writeProject(name string, compose, env []byte) error {
	dir := projectDir(name)
	if err := writeConfFile(d.Root, filepath.Join(dir, helperapi.DockerComposeFile), compose,
		confWrite{Create: true, Mode: composeFileMode}); err != nil {
		return composeFileErr(err)
	}
	return composeFileErr(writeConfFile(d.Root, filepath.Join(dir, helperapi.DockerEnvFile), env,
		confWrite{Create: true, Mode: composeEnvMode}))
}

// makeProjectDir makes a project's directory in DockerProjectsDir (made
// too when missing). It reports whether it made it; an existing directory
// is mine when the project is the panel's, else
// docker.compose_dir_exists.
func (d *Docker) makeProjectDir(name string, mine bool) (bool, error) {
	parent, err := openConfDir(d.Root, DockerProjectsDir, true)
	if err != nil {
		return false, composeFileErr(err)
	}
	defer func() { _ = parent.Close() }()
	pfd := int(parent.Fd())
	made := true
	if err := unix.Mkdirat(pfd, name, composeDirMode); err != nil {
		if !errors.Is(err, unix.EEXIST) {
			return false, &fs.PathError{Op: "mkdir", Path: projectDir(name), Err: err}
		}
		if !mine {
			return false, dockerErr(helperapi.CodeDockerComposeDirExists, map[string]any{"path": projectDir(name)})
		}
		made = false
	}
	fd, err := openDirAt(pfd, name)
	if err != nil {
		return false, composeFileErr(confEntryErr(pfd, name, projectDir(name), err, true))
	}
	defer func() { _ = unix.Close(fd) }()
	if made {
		// The umask may have taken bits away.
		if err := unix.Fchmod(fd, composeDirMode); err != nil {
			return true, err
		}
	}
	return made, nil
}

// removeEmptyProjectDir takes back a directory makeProjectDir made, when
// nothing was put in it.
func (d *Docker) removeEmptyProjectDir(name string) {
	parent, err := openConfDir(d.Root, DockerProjectsDir, false)
	if err != nil {
		return
	}
	defer func() { _ = parent.Close() }()
	_ = unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
}

// ---- Versions ----------------------------------------------------------------

func (d *Docker) versionsDir(name string) string {
	return filepath.Join(d.composeProjectState(name), "versions")
}

func (d *Docker) composeVersions(name string) []helperapi.DockerComposeVersion {
	dir := d.versionsDir(name)
	entries, err := os.ReadDir(dir)
	out := []helperapi.DockerComposeVersion{}
	if err != nil {
		return out
	}
	for _, e := range entries {
		n, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || !e.IsDir() || !helperapi.ValidComposeVersion(e.Name()) {
			continue
		}
		v := helperapi.DockerComposeVersion{ID: e.Name(), SavedAt: time.Unix(0, n).Unix()}
		if st, err := os.Stat(filepath.Join(dir, e.Name(), helperapi.DockerComposeFile)); err == nil {
			v.ComposeSize = st.Size()
		}
		if st, err := os.Stat(filepath.Join(dir, e.Name(), helperapi.DockerEnvFile)); err == nil {
			v.EnvSize = st.Size()
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return versionNumber(out[i].ID) > versionNumber(out[j].ID) })
	return out
}

func versionNumber(id string) int64 {
	n, _ := strconv.ParseInt(id, 10, 64)
	return n
}

// keepVersion keeps a project's files as a version and drops the oldest
// beyond helperapi.DockerComposeVersionsKept.
func (d *Docker) keepVersion(name string, compose, env []byte) error {
	dir := d.versionsDir(name)
	if err := privateDir(dir); err != nil {
		return err
	}
	n := time.Now().UnixNano()
	// Two saves within the clock's resolution keep both, in their order.
	if versions := d.composeVersions(name); len(versions) > 0 && versionNumber(versions[0].ID) >= n {
		n = versionNumber(versions[0].ID) + 1
	}
	vdir := filepath.Join(dir, strconv.FormatInt(n, 10))
	if err := privateDir(vdir); err != nil {
		return err
	}
	if err := writeFileAs(filepath.Join(vdir, helperapi.DockerComposeFile), compose, 0o600); err != nil {
		return err
	}
	if err := writeFileAs(filepath.Join(vdir, helperapi.DockerEnvFile), env, 0o600); err != nil {
		return err
	}
	versions := d.composeVersions(name)
	for _, v := range versions[min(len(versions), helperapi.DockerComposeVersionsKept):] {
		_ = os.RemoveAll(filepath.Join(dir, v.ID))
	}
	return nil
}

func (d *Docker) readVersion(name, id string) (helperapi.DockerComposeVersionFiles, error) {
	vdir := filepath.Join(d.versionsDir(name), id)
	compose, err := os.ReadFile(filepath.Join(vdir, helperapi.DockerComposeFile)) //nolint:gosec // G304: the version is digits only (helperapi).
	if errors.Is(err, fs.ErrNotExist) {
		return helperapi.DockerComposeVersionFiles{}, dockerErr(helperapi.CodeDockerComposeVersionUnknown, map[string]any{"version": id})
	}
	if err != nil {
		return helperapi.DockerComposeVersionFiles{}, err
	}
	env, err := os.ReadFile(filepath.Join(vdir, helperapi.DockerEnvFile)) //nolint:gosec // G304: as above.
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return helperapi.DockerComposeVersionFiles{}, err
	}
	return helperapi.DockerComposeVersionFiles{
		DockerComposeVersion: helperapi.DockerComposeVersion{ID: id, SavedAt: time.Unix(0, versionNumber(id)).Unix(),
			ComposeSize: int64(len(compose)), EnvSize: int64(len(env))},
		Compose: string(compose), Env: string(env)}, nil
}

// ---- Running Compose ---------------------------------------------------------

// composeEnv is Compose's environment: the helper's registry logins (a
// private directory, where Compose and its builder may keep their own
// state too), and the engine's socket when it is not the default one.
func (d *Docker) composeEnv() []string {
	if err := privateDir(d.ConfigDir()); err != nil {
		d.Log.Warn("docker config directory not made", "err", err)
	}
	env := []string{"DOCKER_CONFIG=" + d.ConfigDir()}
	if d.Socket != "" {
		env = append(env, "DOCKER_HOST=unix://"+d.Socket)
	}
	return env
}

// composeFiles are the files a Compose command reads: a private copy of a
// project's files (staged for a check, or deployed), or none to work from
// the containers' labels alone.
type composeFiles struct {
	Dir string // the copy's directory; "" for none
}

// composeArgs builds a Compose command line for a project: prog, then the
// project's name and directory, its files, and the command.
func composeArgs(prog []string, name string, files composeFiles, cmd ...string) []string {
	argv := slices.Clone(prog)
	argv = append(argv, "--ansi", "never", "-p", name)
	if files.Dir != "" {
		argv = append(argv, "--project-directory", projectDir(name),
			"-f", filepath.Join(files.Dir, helperapi.DockerComposeFile),
			"--env-file", filepath.Join(files.Dir, helperapi.DockerEnvFile))
	}
	return append(argv, cmd...)
}

// runCompose runs a Compose command of an operation, its output into log.
func (d *Docker) runCompose(ctx context.Context, prog []string, name string, files composeFiles, log io.Writer, timeout time.Duration, cmd ...string) error {
	_, _ = fmt.Fprintf(log, "$ %s -p %s %s\n", strings.Join(prog, " "), name, strings.Join(cmd, " "))
	argv := composeArgs(prog, name, files, cmd...)
	_, stderr, err := composeCommand(ctx, argv, d.composeEnv(), timeout, log)
	if err != nil {
		out := strings.TrimSpace(string(stderr))
		if out == "" {
			out = err.Error()
		}
		return dockerErr(helperapi.CodeDockerComposeFailed, map[string]any{"command": cmd[0], "output": tailString(out, 1200)})
	}
	return nil
}

// stage writes a project's files into a new private directory of its
// state, for a check and the deployment that follows.
func (d *Docker) stage(name string, compose, env []byte) (string, error) {
	base := d.composeProjectState(name)
	if err := privateDir(base); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "stage-")
	if err != nil {
		return "", err
	}
	if err := writeFileAs(filepath.Join(dir, helperapi.DockerComposeFile), compose, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := writeFileAs(filepath.Join(dir, helperapi.DockerEnvFile), env, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// composeCheck checks a project's files staged in dir: the locked server's
// rules on the file as written (what Compose would read from elsewhere
// while it loads it), "docker compose config" (its errors refuse the
// files), then the locked server's rules on every service of the resolved
// configuration and the firewall's rules on the ports it publishes. It
// returns the configuration and the ports.
func (d *Docker) composeCheck(ctx context.Context, prog []string, name, dir string, compose []byte, c *docker.Client) (composeConfig, []helperapi.DockerPublish, error) {
	if d.Locked() {
		if err := d.composeSourceCheck(projectDir(name), compose); err != nil {
			return composeConfig{}, nil, err
		}
	}
	argv := composeArgs(prog, name, composeFiles{Dir: dir}, "config", "--format", "json")
	out, stderr, err := composeCommand(ctx, argv, d.composeEnv(), composeConfigLimit, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = err.Error()
		}
		// Compose names the private copy; the reader knows the project's
		// files by their own names.
		msg = strings.ReplaceAll(msg, filepath.Join(dir, helperapi.DockerComposeFile), filepath.Join(projectDir(name), helperapi.DockerComposeFile))
		msg = strings.ReplaceAll(msg, filepath.Join(dir, helperapi.DockerEnvFile), filepath.Join(projectDir(name), helperapi.DockerEnvFile))
		return composeConfig{}, nil, dockerErr(helperapi.CodeDockerComposeInvalid, map[string]any{"output": tailString(msg, 1200)})
	}
	var cfg composeConfig
	if err := json.Unmarshal(out, &cfg); err != nil {
		return composeConfig{}, nil, dockerErr(helperapi.CodeDockerComposeInvalid, map[string]any{"output": "docker compose config: " + err.Error()})
	}
	ports, err := d.judgeCompose(ctx, name, &cfg, c)
	if err != nil {
		return composeConfig{}, nil, err
	}
	return cfg, ports, nil
}

// checkFiles stages and checks a project's files (composeCheck), without
// an engine for the ports already published: a save or a new project.
func (d *Docker) checkFiles(ctx context.Context, name string, compose, env []byte) (composeConfig, error) {
	prog, err := findCompose(ctx)
	if err != nil {
		return composeConfig{}, err
	}
	dir, err := d.stage(name, compose, env)
	if err != nil {
		return composeConfig{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// The engine, when it answers, knows the volumes the project would
	// use; a deployment checks them again in any case.
	c, _ := d.Engine(ctx)
	cfg, ports, err := d.composeCheck(ctx, prog, name, dir, compose, c)
	if err != nil {
		return composeConfig{}, err
	}
	var published []helperapi.DockerPublish
	if c != nil {
		published = d.publishedBy(ctx, c, name)
	}
	if err := d.CheckPublish(ctx, newPorts(ports, published)); err != nil {
		return composeConfig{}, err
	}
	return cfg, nil
}

// ---- Create, save, restore ----------------------------------------------------

func (d *Docker) composeCreate(ctx context.Context, q helperapi.DockerComposeCreateRequest) (helperapi.DockerComposeSaveResult, error) {
	if _, ok := d.record(q.Name); ok {
		return helperapi.DockerComposeSaveResult{}, dockerErr(helperapi.CodeDockerComposeExists, map[string]any{"name": q.Name, "external": false})
	}
	if c, err := d.Engine(ctx); err == nil {
		if list, err := projectContainers(ctx, c, q.Name); err == nil && len(list) > 0 {
			return helperapi.DockerComposeSaveResult{}, dockerErr(helperapi.CodeDockerComposeExists, map[string]any{"name": q.Name, "external": true})
		}
	}
	if _, err := findCompose(ctx); err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	compose, env := []byte(q.Compose), []byte(q.Env)
	if _, err := d.makeProjectDir(q.Name, false); err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	cfg, err := d.checkFiles(ctx, q.Name, compose, env)
	if err == nil {
		err = d.writeProject(q.Name, compose, env)
	}
	if err == nil {
		err = d.updateRecord(q.Name, func(rec *composeRecord) {
			*rec = composeRecord{Created: time.Now().Unix(), Services: cfg.serviceNames()}
		})
	}
	if err != nil {
		_ = os.RemoveAll(d.composeProjectState(q.Name))
		_ = removeConfFile(d.Root, filepath.Join(projectDir(q.Name), helperapi.DockerComposeFile))
		_ = removeConfFile(d.Root, filepath.Join(projectDir(q.Name), helperapi.DockerEnvFile))
		d.removeEmptyProjectDir(q.Name)
		return helperapi.DockerComposeSaveResult{}, err
	}
	d.Log.Info("compose project created", "name", q.Name)
	return helperapi.DockerComposeSaveResult{Hash: composeHash(compose, env), Changed: true, Services: cfg.serviceNames()}, nil
}

// composeSave checks and saves a project's files, keeping the previous
// ones as a version.
func (d *Docker) composeSave(ctx context.Context, name string, compose, env []byte, base string) (helperapi.DockerComposeSaveResult, error) {
	if _, err := d.panelProject(ctx, name); err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	if _, err := d.makeProjectDir(name, true); err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	cur, curEnv, missing, err := d.readProject(name)
	if err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	if composeHash(cur, curEnv) != base {
		return helperapi.DockerComposeSaveResult{}, dockerErr(helperapi.CodeDockerComposeChanged, map[string]any{"name": name})
	}
	if !missing && bytes.Equal(cur, compose) && bytes.Equal(curEnv, env) {
		rec, _ := d.record(name)
		return helperapi.DockerComposeSaveResult{Hash: base, Services: nonNil(rec.Services)}, nil
	}
	cfg, err := d.checkFiles(ctx, name, compose, env)
	if err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	if !missing {
		if err := d.keepVersion(name, cur, curEnv); err != nil {
			return helperapi.DockerComposeSaveResult{}, err
		}
	}
	if err := d.writeProject(name, compose, env); err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	services := cfg.serviceNames()
	if err := d.updateRecord(name, func(rec *composeRecord) { rec.Services = services }); err != nil {
		d.Log.Warn("compose project record not updated", "name", name, "err", err)
	}
	d.Log.Info("compose project saved", "name", name)
	return helperapi.DockerComposeSaveResult{Hash: composeHash(compose, env), Changed: true, Services: services}, nil
}

func (d *Docker) composeRestore(ctx context.Context, q helperapi.DockerComposeRestoreRequest) (helperapi.DockerComposeSaveResult, error) {
	if _, err := d.panelProject(ctx, q.Name); err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	v, err := d.readVersion(q.Name, q.Version)
	if err != nil {
		return helperapi.DockerComposeSaveResult{}, err
	}
	return d.composeSave(ctx, q.Name, []byte(v.Compose), []byte(v.Env), q.Base)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ---- Reading ------------------------------------------------------------------

func (d *Docker) composeGet(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeGetRequest) (helperapi.DockerComposeFiles, error) {
	out := helperapi.DockerComposeFiles{Versions: []helperapi.DockerComposeVersion{}}
	rec, panel := d.record(q.Name)
	var containers []composeContainer
	c, err := d.Engine(ctx)
	if err == nil {
		containers, err = projectContainers(ctx, c, q.Name)
		err = engineErrOf(err)
	}
	if !panel {
		if err != nil {
			return out, err
		}
		if len(containers) == 0 {
			return out, dockerErr(helperapi.CodeDockerComposeUnknown, map[string]any{"name": q.Name})
		}
		out.Project = externalProject(q.Name, containers)
		return out, nil
	}
	compose, env, missing, err := d.readProject(q.Name)
	if err != nil {
		return out, err
	}
	out.Project = d.panelView(q.Name, rec, containers, compose, env, missing)
	out.Compose, out.EnvSize, out.Hash = string(compose), int64(len(env)), composeHash(compose, env)
	if q.WithEnv {
		out.Env = string(env)
	}
	out.Versions = d.composeVersions(q.Name)
	return out, nil
}

func (d *Docker) composeVersion(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeVersionRequest) (helperapi.DockerComposeVersionFiles, error) {
	if _, err := d.panelProject(ctx, q.Name); err != nil {
		return helperapi.DockerComposeVersionFiles{}, err
	}
	v, err := d.readVersion(q.Name, q.Version)
	if err != nil {
		return v, err
	}
	if !q.WithEnv {
		v.Env = ""
	}
	return v, nil
}

func (d *Docker) composeList(ctx context.Context) (helperapi.DockerComposeProjects, error) {
	out := helperapi.DockerComposeProjects{Projects: []helperapi.DockerComposeProject{}, Locked: d.Locked()}
	byProject := map[string][]composeContainer{}
	c, err := d.Engine(ctx)
	var list []composeContainer
	if err == nil {
		list, err = listComposeContainers(ctx, c, "")
		err = engineErrOf(err)
	}
	if err != nil {
		// The panel's projects are listed without their containers.
		out.Engine = helperapi.CodeDockerUnreachable
		if he, ok := helperapi.AsError(err); ok {
			out.Engine = he.Code
		}
	}
	for _, ct := range list {
		p := ct.Labels[labelComposeProject]
		byProject[p] = append(byProject[p], ct)
	}
	composeMu.Lock()
	recs := d.readRecords()
	composeMu.Unlock()
	for name, rec := range recs.Projects {
		compose, env, missing, err := d.readProject(name)
		if err != nil {
			missing = true
		}
		out.Projects = append(out.Projects, d.panelView(name, rec, byProject[name], compose, env, missing))
		delete(byProject, name)
	}
	for name, list := range byProject {
		if name != "" {
			out.Projects = append(out.Projects, externalProject(name, list))
		}
	}
	sort.Slice(out.Projects, func(i, j int) bool {
		if out.Projects[i].Panel != out.Projects[j].Panel {
			return out.Projects[i].Panel
		}
		return out.Projects[i].Name < out.Projects[j].Name
	})
	return out, nil
}

// panelView is a panel project as the list and the drawer show it.
func (d *Docker) panelView(name string, rec composeRecord, containers []composeContainer, compose, env []byte, missing bool) helperapi.DockerComposeProject {
	p := projectView(name, rec.Services, containers)
	p.Panel, p.Dir, p.Created, p.DeployedAt, p.OpenPorts, p.Missing = true, projectDir(name), rec.Created, rec.DeployedAt, rec.OpenPorts, missing
	p.Changed = rec.DeployedHash != "" && !missing && composeHash(compose, env) != rec.DeployedHash
	return p
}

// externalProject is a project the panel did not make, from its
// containers' labels.
func externalProject(name string, containers []composeContainer) helperapi.DockerComposeProject {
	p := projectView(name, nil, containers)
	for _, ct := range containers {
		if p.Dir == "" {
			p.Dir = ct.Labels[labelComposeWorkingDir]
		}
		if len(p.ConfigFiles) == 0 && ct.Labels[labelComposeConfigFiles] != "" {
			p.ConfigFiles = strings.Split(ct.Labels[labelComposeConfigFiles], ",")
		}
	}
	return p
}

// projectView groups a project's containers by service: the services
// named first, in their order, then those only the containers name.
func projectView(name string, services []string, containers []composeContainer) helperapi.DockerComposeProject {
	p := helperapi.DockerComposeProject{Name: name, Services: []helperapi.DockerComposeService{}}
	index := map[string]int{}
	add := func(s string) int {
		if i, ok := index[s]; ok {
			return i
		}
		index[s] = len(p.Services)
		p.Services = append(p.Services, helperapi.DockerComposeService{Name: s, Containers: []helperapi.DockerComposeContainer{}})
		return index[s]
	}
	for _, s := range services {
		add(s)
	}
	sort.SliceStable(containers, func(i, j int) bool { return containers[i].name() < containers[j].name() })
	var extra []string
	for _, ct := range containers {
		s := ct.Labels[labelComposeService]
		if _, ok := index[s]; !ok && !slices.Contains(extra, s) {
			extra = append(extra, s)
		}
	}
	sort.Strings(extra)
	for _, s := range extra {
		add(s)
	}
	for _, ct := range containers {
		i := add(ct.Labels[labelComposeService])
		p.Services[i].Containers = append(p.Services[i].Containers, ct.view())
		p.Total++
		if ct.State == "running" {
			p.Running++
		}
	}
	switch {
	case p.Total == 0:
		p.State = helperapi.ComposeStateNone
	case p.Running == p.Total:
		p.State = helperapi.ComposeStateRunning
	case p.Running == 0:
		p.State = helperapi.ComposeStateStopped
	default:
		p.State = helperapi.ComposeStatePartial
	}
	return p
}

// ---- The engine's side ----------------------------------------------------------

// composeContainer is a container as the engine lists it, with what the
// project views need.
type composeContainer struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Created int64             `json:"Created"`
	Labels  map[string]string `json:"Labels"`
	Ports   []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
}

func (c composeContainer) name() string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	if len(c.ID) > 12 {
		return c.ID[:12]
	}
	return c.ID
}

func (c composeContainer) published() []helperapi.DockerPublish {
	out := []helperapi.DockerPublish{}
	for _, p := range c.Ports {
		if p.PublicPort == 0 {
			continue
		}
		out = append(out, helperapi.DockerPublish{HostIP: p.IP, HostPort: p.PublicPort, ContainerPort: p.PrivatePort, Protocol: p.Type})
	}
	return out
}

func (c composeContainer) view() helperapi.DockerComposeContainer {
	return helperapi.DockerComposeContainer{ID: c.ID, Name: c.name(), Image: c.Image, State: c.State, Status: c.Status,
		Created: c.Created, Ports: c.published()}
}

// listComposeContainers lists the containers of Compose projects (of
// project only, when set), one-off containers ("compose run") left out.
func listComposeContainers(ctx context.Context, c *docker.Client, project string) ([]composeContainer, error) {
	label := labelComposeProject
	if project != "" {
		label += "=" + project
	}
	filters, _ := json.Marshal(map[string][]string{"label": {label}})
	var list []composeContainer
	if err := c.GetJSON(ctx, "/containers/json", url.Values{"all": {"1"}, "filters": {string(filters)}}, &list); err != nil {
		return nil, err
	}
	out := list[:0]
	for _, ct := range list {
		if !strings.EqualFold(ct.Labels[labelComposeOneoff], "true") {
			out = append(out, ct)
		}
	}
	return out, nil
}

func projectContainers(ctx context.Context, c *docker.Client, name string) ([]composeContainer, error) {
	return listComposeContainers(ctx, c, name)
}

// publishedBy lists the ports a project's containers publish now: a
// redeployment publishes them again, which is no new publish.
func (d *Docker) publishedBy(ctx context.Context, c *docker.Client, name string) []helperapi.DockerPublish {
	list, err := projectContainers(ctx, c, name)
	if err != nil {
		return nil
	}
	var out []helperapi.DockerPublish
	for _, ct := range list {
		out = append(out, ct.published()...)
	}
	return out
}

// newPorts are the ports of ports that the project does not publish yet
// (same port and protocol).
func newPorts(ports, published []helperapi.DockerPublish) []helperapi.DockerPublish {
	var out []helperapi.DockerPublish
	for _, p := range ports {
		taken := slices.ContainsFunc(published, func(q helperapi.DockerPublish) bool {
			return q.HostPort == p.HostPort && q.Protocol == p.Protocol
		})
		if !taken {
			out = append(out, p)
		}
	}
	return out
}

// engineErrOf is engineErr, nil for nil.
func engineErrOf(err error) error {
	if err == nil {
		return nil
	}
	return engineErr(err)
}

// ---- Operations ------------------------------------------------------------------

// deployedFiles is the private copy of a project's last deployment, when
// there is one.
func (d *Docker) deployedFiles(name string) (composeFiles, bool) {
	dir := filepath.Join(d.composeProjectState(name), "deployed")
	if _, err := os.Stat(filepath.Join(dir, helperapi.DockerComposeFile)); err != nil {
		return composeFiles{}, false
	}
	return composeFiles{Dir: dir}, true
}

// promote makes a checked copy the deployed one.
func (d *Docker) promote(name, staged string) (composeFiles, error) {
	dir := filepath.Join(d.composeProjectState(name), "deployed")
	if err := os.RemoveAll(dir); err != nil {
		return composeFiles{}, err
	}
	if err := os.Rename(staged, dir); err != nil {
		return composeFiles{}, err
	}
	return composeFiles{Dir: dir}, nil
}

// prepare checks a panel project's files as they are for an operation
// that uses them (a deployment, a pull): the engine must answer, Compose
// be there, the files pass the checks. It returns Compose's command line,
// the staged copy (the caller removes or promotes it) and the ports.
func (d *Docker) prepare(ctx context.Context, name string, log io.Writer) ([]string, string, []helperapi.DockerPublish, *docker.Client, error) {
	if _, err := d.panelProject(ctx, name); err != nil {
		return nil, "", nil, nil, err
	}
	c, err := d.Engine(ctx)
	if err != nil {
		return nil, "", nil, nil, err
	}
	prog, err := findCompose(ctx)
	if err != nil {
		return nil, "", nil, nil, err
	}
	compose, env, missing, err := d.readProject(name)
	if err != nil {
		return nil, "", nil, nil, err
	}
	if missing {
		return nil, "", nil, nil, dockerErr(helperapi.CodeDockerComposeFilesMissing,
			map[string]any{"path": filepath.Join(projectDir(name), helperapi.DockerComposeFile)})
	}
	// Containers of that name from another directory are another
	// project's: deploying would take them over.
	list, err := projectContainers(ctx, c, name)
	if err != nil {
		return nil, "", nil, nil, engineErrOf(err)
	}
	for _, ct := range list {
		if wd := ct.Labels[labelComposeWorkingDir]; wd != "" && filepath.Clean(wd) != projectDir(name) {
			return nil, "", nil, nil, dockerErr(helperapi.CodeDockerComposeExists, map[string]any{"name": name, "external": true})
		}
	}
	dir, err := d.stage(name, compose, env)
	if err != nil {
		return nil, "", nil, nil, err
	}
	_, _ = fmt.Fprintf(log, "Checking %s with docker compose config.\n", filepath.Join(projectDir(name), helperapi.DockerComposeFile))
	_, ports, err := d.composeCheck(ctx, prog, name, dir, compose, c)
	if err == nil {
		var published []helperapi.DockerPublish
		for _, ct := range list {
			published = append(published, ct.published()...)
		}
		err = d.CheckPublish(ctx, newPorts(ports, published))
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", nil, nil, err
	}
	return prog, dir, ports, c, nil
}

func (d *Docker) composeDeploy(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeDeployRequest, log io.Writer) (any, error) {
	prog, staged, ports, _, err := d.prepare(ctx, q.Name, log)
	if err != nil {
		return nil, err
	}
	compose, _ := os.ReadFile(filepath.Join(staged, helperapi.DockerComposeFile)) //nolint:gosec // G304: the helper's own private copy.
	env, _ := os.ReadFile(filepath.Join(staged, helperapi.DockerEnvFile))         //nolint:gosec // G304: as above.
	// A pull that fails leaves the last deployment as it was.
	if q.Pull {
		if err := d.runCompose(ctx, prog, q.Name, composeFiles{Dir: staged}, log, composeUpLimit, "pull"); err != nil {
			_ = os.RemoveAll(staged)
			return nil, err
		}
	}
	files, err := d.promote(q.Name, staged)
	if err != nil {
		_ = os.RemoveAll(staged)
		return nil, err
	}
	up := []string{"up", "-d", "--remove-orphans"}
	if q.Recreate {
		up = append(up, "--force-recreate")
	}
	upErr := d.runCompose(ctx, prog, q.Name, files, log, composeUpLimit, up...)
	// What was started is the deployment now, whole or in part.
	if err := d.updateRecord(q.Name, func(rec *composeRecord) {
		rec.DeployedAt, rec.DeployedHash, rec.OpenPorts = time.Now().Unix(), composeHash(compose, env), q.OpenPorts
	}); err != nil {
		d.Log.Warn("compose project record not updated", "name", q.Name, "err", err)
	}
	if upErr != nil {
		return nil, upErr
	}
	if err := d.applyPorts(ctx, q.Name, q.OpenPorts, ports, log); err != nil {
		return nil, err
	}
	d.Log.Info("compose project deployed", "name", q.Name, "pull", q.Pull, "recreate", q.Recreate)
	return nil, nil
}

// applyPorts lets the ports the project publishes on all addresses in
// through the firewall (managed rules of the project), or drops its rules.
func (d *Docker) applyPorts(ctx context.Context, name string, open bool, ports []helperapi.DockerPublish, log io.Writer) error {
	if err := d.ClosePublished(ctx, composePorts(name)); err != nil {
		return err
	}
	if !open {
		return nil
	}
	var outside []helperapi.DockerPublish
	for _, p := range ports {
		if !p.Local() {
			outside = append(outside, p)
		}
	}
	if len(outside) == 0 {
		return nil
	}
	_, _ = fmt.Fprintf(log, "Letting %d published port(s) in through the firewall.\n", len(outside))
	return d.OpenPublished(ctx, composePorts(name), outside)
}

func (d *Docker) composePull(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeName, log io.Writer) (any, error) {
	prog, staged, _, _, err := d.prepare(ctx, q.Name, log)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(staged) }()
	return nil, d.runCompose(ctx, prog, q.Name, composeFiles{Dir: staged}, log, composeUpLimit, "pull")
}

// controlFiles are the files a start, stop, restart or down of a panel
// project works from: its last deployment's, else none (Compose then
// works from the containers' labels).
func (d *Docker) controlFiles(name string) composeFiles {
	files, _ := d.deployedFiles(name)
	return files
}

func (d *Docker) composeControl(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeControlRequest, log io.Writer) (any, error) {
	c, err := d.Engine(ctx)
	if err != nil {
		return nil, err
	}
	list, err := projectContainers(ctx, c, q.Name)
	if err != nil {
		return nil, engineErrOf(err)
	}
	if _, panel := d.record(q.Name); !panel {
		if len(list) == 0 {
			return nil, dockerErr(helperapi.CodeDockerComposeUnknown, map[string]any{"name": q.Name})
		}
		return nil, d.controlContainers(ctx, c, q.Action, list, log)
	}
	if len(list) == 0 {
		return nil, dockerErr(helperapi.CodeDockerComposeNotDeployed, map[string]any{"name": q.Name})
	}
	prog, err := findCompose(ctx)
	if err != nil {
		return nil, err
	}
	err = d.runCompose(ctx, prog, q.Name, d.controlFiles(q.Name), log, composeControlLimit, q.Action)
	if err == nil {
		d.Log.Info("compose project "+q.Action, "name", q.Name)
	}
	return nil, err
}

// controlContainers starts, stops or restarts the containers of a project
// the panel did not make, through the engine: in the order they were
// made, stopping in the reverse order.
func (d *Docker) controlContainers(ctx context.Context, c *docker.Client, action string, list []composeContainer, log io.Writer) error {
	sort.SliceStable(list, func(i, j int) bool { return list[i].Created < list[j].Created })
	if action == helperapi.ServiceStop {
		slices.Reverse(list)
	}
	query := url.Values{}
	if action != helperapi.ServiceStart {
		query.Set("t", strconv.Itoa(composeStopSeconds))
	}
	verb := map[string]string{helperapi.ServiceStart: "Starting", helperapi.ServiceStop: "Stopping", helperapi.ServiceRestart: "Restarting"}[action]
	var failed []string
	for _, ct := range list {
		_, _ = fmt.Fprintf(log, "%s %s.\n", verb, ct.name())
		ask, cancel := context.WithTimeout(ctx, time.Duration(composeStopSeconds)*time.Second+time.Minute)
		err := c.PostJSON(ask, "/containers/"+ct.ID+"/"+action, query, nil, nil)
		cancel()
		// 304: started or stopped already.
		if err != nil && docker.StatusOf(err) != 304 {
			_, _ = fmt.Fprintf(log, "  %s\n", err)
			failed = append(failed, ct.name())
		}
	}
	if len(failed) > 0 {
		return dockerErr(helperapi.CodeDockerComposeFailed, map[string]any{"command": action, "output": strings.Join(failed, ", ")})
	}
	return nil
}

// down removes a panel project's containers and networks (and volumes):
// from its deployed files, or the containers' labels.
func (d *Docker) down(ctx context.Context, name string, volumes bool, log io.Writer) error {
	c, err := d.Engine(ctx)
	if err != nil {
		return err
	}
	list, err := projectContainers(ctx, c, name)
	if err != nil {
		return engineErrOf(err)
	}
	files, deployed := d.deployedFiles(name)
	if len(list) == 0 && !deployed {
		_, _ = fmt.Fprintf(log, "%s has no containers.\n", name)
		return d.ClosePublished(ctx, composePorts(name))
	}
	prog, err := findCompose(ctx)
	if err != nil {
		return err
	}
	cmd := []string{"down", "--remove-orphans"}
	if volumes {
		cmd = append(cmd, "--volumes")
	}
	if err := d.runCompose(ctx, prog, name, files, log, composeControlLimit, cmd...); err != nil {
		return err
	}
	return d.ClosePublished(ctx, composePorts(name))
}

func (d *Docker) composeDown(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeDownRequest, log io.Writer) (any, error) {
	if _, err := d.panelProject(ctx, q.Name); err != nil {
		return nil, err
	}
	if err := d.down(ctx, q.Name, q.Volumes, log); err != nil {
		return nil, err
	}
	d.Log.Info("compose project down", "name", q.Name, "volumes", q.Volumes)
	return nil, nil
}

// composeDelete deletes a panel project: down, then its directory (unless
// it is to be kept), its versions and deployed files, and its record.
func (d *Docker) composeDelete(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeDeleteRequest, log io.Writer) (any, error) {
	if _, err := d.panelProject(ctx, q.Name); err != nil {
		return nil, err
	}
	if err := d.down(ctx, q.Name, q.Volumes, log); err != nil {
		var he *helperapi.Error
		// Without an engine there is nothing to take down.
		if !errors.As(err, &he) || he.Code != helperapi.CodeDockerNotInstalled {
			return nil, err
		}
	}
	dir := projectDir(q.Name)
	if !q.KeepFiles {
		if busy := mountsUnder(d.hostPath(dir)); len(busy) > 0 {
			return nil, dockerErr(helperapi.CodeDockerComposeDirBusy, map[string]any{"path": busy[0]})
		}
		_, _ = fmt.Fprintf(log, "Removing %s.\n", dir)
		if err := d.removeProjectDir(q.Name); err != nil {
			return nil, err
		}
	} else {
		_, _ = fmt.Fprintf(log, "%s stays where it is.\n", dir)
	}
	if err := os.RemoveAll(d.composeProjectState(q.Name)); err != nil {
		return nil, err
	}
	if err := d.updateRecord(q.Name, nil); err != nil {
		return nil, err
	}
	d.Log.Info("compose project deleted", "name", q.Name, "volumes", q.Volumes, "keepFiles", q.KeepFiles)
	return nil, nil
}

// removeProjectDir removes a project's directory and everything in it,
// never following a link out of it: os.Root keeps the removal beneath
// DockerProjectsDir.
func (d *Docker) removeProjectDir(name string) error {
	root, err := os.OpenRoot(d.hostPath(DockerProjectsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.RemoveAll(name)
}

// mountsUnder lists the mount points at or beneath dir: removing the
// directory would remove what another file system holds.
func mountsUnder(dir string) []string {
	data, err := os.ReadFile(mountInfo)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		p := unescapeMount(fields[4])
		if p == dir || strings.HasPrefix(p, dir+"/") {
			out = append(out, p)
		}
	}
	return out
}

// unescapeMount undoes mountinfo's octal escapes ("\040" for a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
