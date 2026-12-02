// SPDX-License-Identifier: AGPL-3.0-only

// Package docker is a minimal client of the Docker Engine API, for the root
// helper: HTTP/1.1 over the engine's unix socket, paths without a version
// prefix (the engine answers in its own API version), and JSON decoding of
// only the fields the panel uses, so that engines from Docker 25 to the
// newest answer alike. It is not the Docker SDK, whose dependencies are
// far larger than what the panel needs.
//
// Ping, Version, Info and Auth are the engine calls of the engine page.
// Containers, images, networks and volumes build on the generic calls:
// GetJSON, PostJSON and Delete for requests with JSON answers, Stream for
// answers read as they come (pulls, logs, events) and Hijack for the
// connections exec and attach take over.
package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultSocket is where the engine listens (docker.socket).
const DefaultSocket = "/run/docker.sock"

// DefaultTimeout bounds a request with a JSON answer when the caller's
// context has no deadline of its own.
const DefaultTimeout = 30 * time.Second

// maxJSON bounds a JSON answer (an image list of a busy host is large,
// not that large).
const maxJSON = 32 << 20

// maxErrorBody bounds what is read of an error answer.
const maxErrorBody = 64 << 10

// ErrUnreachable is a request that never reached the engine: no socket,
// nothing listening on it, or no answer in time.
var ErrUnreachable = errors.New("docker: the engine does not answer")

// Error is a request the engine answered with an error status: its HTTP
// status and its own message.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("docker: %d %s: %s", e.Status, http.StatusText(e.Status), e.Message)
}

// StatusOf is the HTTP status of an engine error, 0 for any other error.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// IsNotFound reports an engine answer 404: no such container, image,
// network or volume.
func IsNotFound(err error) bool { return StatusOf(err) == http.StatusNotFound }

// IsConflict reports an engine answer 409: the name is taken, the object
// is in use, or it is in the wrong state for the request.
func IsConflict(err error) bool { return StatusOf(err) == http.StatusConflict }

// Client talks to one engine. Its zero value is not usable: use New.
type Client struct {
	socket  string
	hc      *http.Client
	timeout time.Duration
}

// New returns a client for the engine listening on socket ("" for
// DefaultSocket).
func New(socket string) *Client {
	if socket == "" {
		socket = DefaultSocket
	}
	c := &Client{socket: socket, timeout: DefaultTimeout}
	c.hc = &http.Client{Transport: &http.Transport{
		DialContext:        c.dial,
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
		DisableCompression: true,
	}}
	return c
}

// Socket is the path of the engine's socket.
func (c *Client) Socket() string { return c.socket }

func (c *Client) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", c.socket)
}

// requestURL builds the address of an engine path ("/containers/json")
// with its query. The host is ignored by the unix dialer.
func requestURL(path string, query url.Values) (string, error) {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
		return "", fmt.Errorf("docker: bad path %q", path)
	}
	u := "http://docker" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u, nil
}

// jsonBody encodes in as a request body; nil sends none.
func jsonBody(in any) (io.Reader, error) {
	if in == nil {
		return nil, nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(b), nil
}

// Do sends a request and returns the engine's answer when its status is a
// success (2xx); any other status comes back as *Error, with the answer
// read and closed. The caller closes the body of a success. The request
// lives as long as ctx: this is the call for answers read as they come.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body io.Reader, header http.Header) (*http.Response, error) {
	u, err := requestURL(path, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if res.StatusCode/100 != 2 {
		defer func() { _ = res.Body.Close() }()
		return nil, readError(res)
	}
	return res, nil
}

// readError turns an error answer into *Error: the engine's JSON message
// ({"message": "..."}), else the start of the body as it is.
func readError(res *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
	var m struct {
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &m) == nil && m.Message != "" {
		msg = m.Message
	}
	return &Error{Status: res.StatusCode, Message: msg}
}

// withTimeout bounds a request with a JSON answer by the client's timeout,
// unless the caller set a deadline.
func (c *Client) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, c.timeout)
}

// call sends a request with a JSON body (nil: none) and decodes the JSON
// answer into out (nil: the answer is dropped). Only the fields out has
// are read; others are ignored.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, in, out any) error {
	ctx, cancel := c.withTimeout(ctx)
	defer cancel()
	body, err := jsonBody(in)
	if err != nil {
		return err
	}
	res, err := c.Do(ctx, method, path, query, body, nil)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if out == nil || res.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxJSON))
		return nil
	}
	dec := json.NewDecoder(io.LimitReader(res.Body, maxJSON))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("docker: %s %s: decode answer: %w", method, path, err)
	}
	return nil
}

// GetJSON asks for path and decodes the JSON answer into out.
func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, out any) error {
	return c.call(ctx, http.MethodGet, path, query, nil, out)
}

// PostJSON sends in as JSON (nil: no body) and decodes the JSON answer into
// out (nil: dropped).
func (c *Client) PostJSON(ctx context.Context, path string, query url.Values, in, out any) error {
	return c.call(ctx, http.MethodPost, path, query, in, out)
}

// Delete removes what path names; the answer is dropped.
func (c *Client) Delete(ctx context.Context, path string, query url.Values) error {
	return c.call(ctx, http.MethodDelete, path, query, nil, nil)
}

// DeleteJSON removes what path names and decodes the JSON answer into out
// (an image removal lists what it untagged and deleted).
func (c *Client) DeleteJSON(ctx context.Context, path string, query url.Values, out any) error {
	return c.call(ctx, http.MethodDelete, path, query, nil, out)
}

// Stream sends a request with a JSON body (nil: none) and returns the body
// of the answer as it comes: a pull's progress messages, a container's
// logs, the events. It is read until the engine ends it or ctx ends; the
// caller closes it. header adds request headers (X-Registry-Auth).
func (c *Client) Stream(ctx context.Context, method, path string, query url.Values, in any, header http.Header) (io.ReadCloser, error) {
	body, err := jsonBody(in)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(ctx, method, path, query, body, header)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

// Hijacked is a connection the engine took over for raw streams both ways
// (exec, attach). Nothing past the answer's head was read from it: the
// stream starts with the next byte read from Conn. The caller closes
// Conn.
type Hijacked struct {
	Conn *net.UnixConn
}

// byteReader reads one byte at a time, so that the bufio.Reader that
// http.ReadResponse needs never takes more off the connection than the
// answer's head: what follows stays in the socket for whoever gets it (a
// descriptor handed to another process takes nothing buffered here
// along). A head is a few hundred bytes.
type byteReader struct{ r io.Reader }

func (b byteReader) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return b.r.Read(p)
}

// Hijack sends a request asking the engine to take the connection over
// ("Upgrade: tcp", as the Docker CLI does) and returns the connection once
// it answers 101 Switching Protocols, or 200 OK from an engine that
// streams without switching. Any other answer is *Error. ctx bounds the
// request until the answer only; the connection then lives until closed.
// Exec (container terminals) builds on this: it hands Conn on as a file
// descriptor, so the answer's head is read without reading past it.
func (c *Client) Hijack(ctx context.Context, method, path string, query url.Values, in any) (*Hijacked, error) {
	u, err := requestURL(path, query)
	if err != nil {
		return nil, err
	}
	body, err := jsonBody(in)
	if err != nil {
		return nil, err
	}
	// The connection outlives ctx: the deadline set below bounds only the
	// request and its answer.
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	conn, err := c.dial(ctx, "unix", c.socket)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("docker: %s is not a unix socket", c.socket)
	}
	ok = false
	defer func() {
		if !ok {
			_ = uc.Close()
		}
	}()
	if dl, has := ctx.Deadline(); has {
		_ = uc.SetDeadline(dl)
	} else {
		_ = uc.SetDeadline(time.Now().Add(c.timeout))
	}
	stop := context.AfterFunc(ctx, func() { _ = uc.SetDeadline(time.Now()) })
	defer stop()
	if err := req.Write(uc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	br := bufio.NewReaderSize(byteReader{uc}, 16)
	res, err := http.ReadResponse(br, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols && res.StatusCode != http.StatusOK {
		defer func() { _ = res.Body.Close() }()
		return nil, readError(res)
	}
	if !stop() && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	_ = uc.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		// Cannot happen with byteReader; a stream cut short would be worse
		// than none.
		return nil, fmt.Errorf("docker: %s %s: read past the answer's head", method, path)
	}
	ok = true
	return &Hijacked{Conn: uc}, nil
}
