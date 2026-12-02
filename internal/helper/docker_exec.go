// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Container terminals: a shell in a running container, run by the engine
// (exec) with a TTY. The helper starts it and hands the connection the
// engine took over (hijacked after the 101 answer, nothing past the head
// read) to the web process as a file descriptor, the way term.open hands
// over a pseudo-terminal's master side; the web process joins it to the
// browser. Resizing goes through docker.exec.resize, and docker.exec.close
// ends a shell that outlives its closed terminal (the engine leaves an
// exec's process running when its connection goes).

// killExecProcess signals an exec's process (a host PID). Tests replace it.
var killExecProcess = unix.Kill

// execGrace is how long a hung-up shell has to end before it is killed.
var execGrace = 2 * time.Second

func registerDockerExec(r *Registry, d *Docker) {
	RegisterFD(r, helperapi.ActionDockerExecOpen, d.execOpen)
	Register(r, helperapi.ActionDockerExecResize, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerExecResizeRequest) (helperapi.Empty, error) {
		return helperapi.Empty{}, d.execResize(ctx, q)
	})
	Register(r, helperapi.ActionDockerExecClose, d.execClose)
}

func (d *Docker) execOpen(ctx context.Context, c helperapi.Caller, req helperapi.DockerExecOpenRequest) (helperapi.DockerExecSession, *os.File, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerExecSession{}, nil, err
	}
	info, err := engineContainerInspect(ctx, cl, req.Container)
	if err != nil {
		return helperapi.DockerExecSession{}, nil, err
	}
	if !info.State.Running || info.State.Paused || info.State.Restarting {
		return helperapi.DockerExecSession{}, nil, dockerErr(helperapi.CodeDockerContainerNotRunning, map[string]any{"container": info.name()})
	}
	shell := req.Shell
	if shell == "" {
		shell = helperapi.DockerShellDefault
	}
	size := []int{req.Rows, req.Cols}
	create := map[string]any{
		"AttachStdin": true, "AttachStdout": true, "AttachStderr": true, "Tty": true,
		"Cmd": []string{shell}, "User": req.User, "ConsoleSize": size,
		// As the web terminal's shells: an xterm with true colour.
		"Env": []string{"TERM=xterm-256color", "COLORTERM=truecolor"},
	}
	var exec struct {
		ID string `json:"Id"`
	}
	if err := cl.PostJSON(ctx, "/containers/"+url.PathEscape(info.ID)+"/exec", nil, create, &exec); err != nil {
		if docker.IsConflict(err) {
			return helperapi.DockerExecSession{}, nil, dockerErr(helperapi.CodeDockerContainerNotRunning, map[string]any{"container": info.name()})
		}
		return helperapi.DockerExecSession{}, nil, containerEngineErr(err, req.Container)
	}
	start, cancel := context.WithTimeout(ctx, containerCallLimit)
	defer cancel()
	h, err := cl.Hijack(start, http.MethodPost, "/exec/"+exec.ID+"/start", nil, map[string]any{"Detach": false, "Tty": true, "ConsoleSize": size})
	if err != nil {
		return helperapi.DockerExecSession{}, nil, containerEngineErr(err, req.Container)
	}
	// The descriptor goes to the web process; this side's copies close
	// once it is sent (see RegisterFD).
	f, err := h.Conn.File()
	_ = h.Conn.Close()
	if err != nil {
		return helperapi.DockerExecSession{}, nil, err
	}
	d.Log.Info("container terminal opened", "container", info.name(), "shell", shell, "user", req.User, "exec", dockerShortID(exec.ID),
		"by", c.Username, "remote", c.Remote)
	return helperapi.DockerExecSession{ExecID: exec.ID, Container: info.ID, Name: info.name(), Shell: shell, User: req.User}, f, nil
}

func (d *Docker) execResize(ctx context.Context, req helperapi.DockerExecResizeRequest) error {
	cl, err := d.Engine(ctx)
	if err != nil {
		return err
	}
	q := url.Values{"h": {strconv.Itoa(req.Rows)}, "w": {strconv.Itoa(req.Cols)}}
	if err := cl.PostJSON(ctx, "/exec/"+req.ExecID+"/resize", q, nil, nil); err != nil && !docker.IsNotFound(err) {
		return engineErr(err)
	}
	return nil
}

// The engine's exec details, the fields the panel reads.
type execInspectEntry struct {
	Running bool `json:"Running"`
	// Pid is the process's ID on the host.
	Pid int `json:"Pid"`
}

func inspectExec(ctx context.Context, cl *docker.Client, id string) (execInspectEntry, bool, error) {
	var e execInspectEntry
	err := cl.GetJSON(ctx, "/exec/"+id+"/json", nil, &e)
	if docker.IsNotFound(err) {
		return e, false, nil
	}
	return e, err == nil, err
}

// execClose ends the shell of a closed container terminal when it still
// runs: a hang-up first, then, if it ignores it, a kill. One that ended
// already, or whose container went, is no error.
func (d *Docker) execClose(ctx context.Context, c helperapi.Caller, req helperapi.DockerExecCloseRequest) (helperapi.Empty, error) {
	cl, err := d.Engine(ctx)
	if err != nil {
		return helperapi.Empty{}, err
	}
	e, found, err := inspectExec(ctx, cl, req.ExecID)
	if err != nil {
		return helperapi.Empty{}, engineErr(err)
	}
	if !found || !e.Running || e.Pid <= 1 {
		return helperapi.Empty{}, nil
	}
	_ = killExecProcess(e.Pid, unix.SIGHUP)
	deadline := time.Now().Add(execGrace)
	for time.Now().Before(deadline) {
		pause(100 * time.Millisecond)
		now, found, err := inspectExec(ctx, cl, req.ExecID)
		if err != nil || !found || !now.Running {
			d.Log.Info("container terminal ended", "exec", dockerShortID(req.ExecID), "by", c.Username, "remote", c.Remote)
			return helperapi.Empty{}, nil
		}
	}
	// The PID is the engine's answer of a moment ago, for a process that
	// still ran then.
	if now, found, err := inspectExec(ctx, cl, req.ExecID); err == nil && found && now.Running && now.Pid == e.Pid {
		_ = killExecProcess(e.Pid, unix.SIGKILL)
	}
	d.Log.Info("container terminal killed", "exec", dockerShortID(req.ExecID), "by", c.Username, "remote", c.Remote)
	return helperapi.Empty{}, nil
}
