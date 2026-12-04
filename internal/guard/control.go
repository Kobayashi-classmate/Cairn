// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// The control socket: how the root helper (and the command line, as root)
// asks the daemon. One JSON request and one JSON answer per connection.
// Only root may connect: the socket's mode says so and the peer's
// credentials are checked.

// Operations of a Request.
const (
	OpStatus = "status"
	OpUnban  = "unban"
	OpBan    = "ban"
	OpExempt = "exempt"
	// OpExemptSSH keeps an address able to reach the SSH ports for a
	// while (Engine.ExemptSSH): the client of an SSH tunnel to a panel
	// that listens on this machine only.
	OpExemptSSH = "exempt_ssh"
	// OpReload reads the configuration file again.
	OpReload = "reload"
)

// Error codes of a Response.
const (
	CodeBadRequest = "bad_request"
	CodeDisabled   = "disabled"
	CodeAddress    = "address"
	CodeAllowed    = "allowed"
	CodeDuration   = "duration"
	CodeNotBanned  = "not_banned"
	CodeInternal   = "internal"
)

const (
	controlTimeout = 30 * time.Second
	requestMax     = 64 << 10
	// historyDefault is how many ended bans a status holds when the
	// request does not say.
	historyDefault = 200
)

// Request is one question to the daemon.
type Request struct {
	Op string `json:"op"`
	// Unban: the set ("" for any) and the address ("" for every ban).
	// Ban, Exempt: the address and for how long.
	Set     string `json:"set,omitempty"`
	Address string `json:"address,omitempty"`
	Seconds int    `json:"seconds,omitempty"`
	// Status: how many ended bans to include.
	History int `json:"history,omitempty"`
}

// Response is the daemon's answer.
type Response struct {
	// Code is empty when the request was done; Detail then says nothing.
	Code   string  `json:"code,omitempty"`
	Detail string  `json:"detail,omitempty"`
	Status *Status `json:"status,omitempty"`
	// Bans are the bans an unban lifted, or the one a ban made.
	Bans []Ban `json:"bans,omitempty"`
}

// Error is a Response that refused, as an error.
type Error struct{ Code, Detail string }

func (e *Error) Error() string { return "guard: " + e.Code + ": " + e.Detail }

func refusal(err error) Response {
	code := CodeInternal
	switch {
	case errors.Is(err, ErrDisabled):
		code = CodeDisabled
	case errors.Is(err, ErrAddress):
		code = CodeAddress
	case errors.Is(err, ErrAllowed):
		code = CodeAllowed
	case errors.Is(err, ErrDuration):
		code = CodeDuration
	case errors.Is(err, ErrNotBanned):
		code = CodeNotBanned
	case errors.Is(err, ErrUnknownSet):
		code = CodeBadRequest
	}
	return Response{Code: code, Detail: err.Error()}
}

// Server answers requests on the control socket.
type Server struct {
	Engine *Engine
	// Reload reads the configuration again.
	Reload func(context.Context) error
	Log    *slog.Logger

	ln *net.UnixListener
}

// Listen makes the socket at path, replacing a stale one.
func (s *Server) Listen(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The socket is made with the mode it keeps: nobody can connect in
	// between.
	old := unix.Umask(0o177)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	unix.Umask(old)
	if err != nil {
		return err
	}
	s.ln = ln
	return nil
}

// Serve answers until Close.
func (s *Server) Serve(ctx context.Context) {
	for {
		c, err := s.ln.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.Log.Warn("control socket", "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go s.serve(ctx, c)
	}
}

// Close stops Serve.
func (s *Server) Close() error { return s.ln.Close() }

func peerUID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var (
		cred    *unix.Ucred
		credErr error
	)
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, credErr
	}
	return cred.Uid, nil
}

func (s *Server) serve(ctx context.Context, c *net.UnixConn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(controlTimeout))
	if uid, err := peerUID(c); err != nil || uid != 0 {
		s.Log.Warn("control socket: peer refused", "uid", uid, "err", err)
		return
	}
	var req Request
	resp := Response{Code: CodeBadRequest, Detail: "unreadable request"}
	if err := json.NewDecoder(io.LimitReader(c, requestMax)).Decode(&req); err == nil {
		ctx, cancel := context.WithTimeout(ctx, controlTimeout)
		resp = s.handle(ctx, req)
		cancel()
	}
	_ = json.NewEncoder(c).Encode(resp)
}

func (s *Server) handle(ctx context.Context, req Request) Response {
	// Bounded before it is multiplied into a duration, which could wrap;
	// zero is out of every range the engine accepts.
	var seconds time.Duration
	if req.Seconds > 0 && req.Seconds <= int(Permanent/time.Second) {
		seconds = time.Duration(req.Seconds) * time.Second
	}
	switch req.Op {
	case OpStatus:
		n := req.History
		if n <= 0 || n > historyMax {
			n = historyDefault
		}
		st := s.Engine.Status(ctx, n)
		return Response{Status: &st}
	case OpUnban:
		gone, err := s.Engine.Unban(ctx, req.Set, req.Address)
		if err != nil {
			return refusal(err)
		}
		return Response{Bans: gone}
	case OpBan:
		b, err := s.Engine.BanManual(ctx, req.Address, seconds)
		if err != nil {
			return refusal(err)
		}
		return Response{Bans: []Ban{b}}
	case OpExempt:
		if err := s.Engine.Exempt(ctx, req.Address, seconds); err != nil {
			return refusal(err)
		}
		return Response{}
	case OpExemptSSH:
		if err := s.Engine.ExemptSSH(ctx, req.Address, seconds); err != nil {
			return refusal(err)
		}
		return Response{}
	case OpReload:
		if err := s.Reload(ctx); err != nil {
			return refusal(err)
		}
		return Response{}
	}
	return Response{Code: CodeBadRequest, Detail: "unknown operation"}
}

// Call asks the daemon at the socket. An *Error is the daemon's refusal;
// any other error means it was not reached or did not answer.
func Call(ctx context.Context, socket string, req Request) (Response, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return Response{}, err
	}
	defer c.Close()
	deadline := time.Now().Add(controlTimeout)
	if t, ok := ctx.Deadline(); ok && t.Before(deadline) {
		deadline = t
	}
	_ = c.SetDeadline(deadline)
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return Response{}, err
	}
	var resp Response
	if err := json.NewDecoder(io.LimitReader(c, 64<<20)).Decode(&resp); err != nil {
		return Response{}, err
	}
	if resp.Code != "" {
		return resp, &Error{Code: resp.Code, Detail: resp.Detail}
	}
	return resp, nil
}
