// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeEngine serves handler on a unix socket in a temporary directory, as
// the engine does on /run/docker.sock.
func fakeEngine(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return New(sock)
}

func TestPingVersionInfo(t *testing.T) {
	var paths []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/_ping":
			_, _ = io.WriteString(w, "OK")
		case "/version":
			// Fields the client does not know are ignored.
			_, _ = io.WriteString(w, `{"Version":"29.1.3","ApiVersion":"1.52","MinAPIVersion":"1.44","Os":"linux","Arch":"amd64",
				"Components":[{"Name":"Engine"}],"GitCommit":"x","BuildTime":"2026-01-01"}`)
		case "/info":
			_, _ = io.WriteString(w, `{"ID":"abc","Containers":5,"ContainersRunning":2,"ContainersPaused":1,"ContainersStopped":2,"Images":7,
				"Driver":"overlay2","DockerRootDir":"/var/lib/docker","CgroupDriver":"systemd","CgroupVersion":"2","LoggingDriver":"json-file",
				"LiveRestoreEnabled":true,"RegistryConfig":{"Mirrors":["https://mirror.example.com/"],"IndexConfigs":{}},
				"Warnings":["WARNING: bridge-nf-call-iptables is disabled"],"Plugins":{"Volume":["local"]}}`)
		default:
			http.NotFound(w, r)
		}
	})
	c := fakeEngine(t, mux)
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := c.Version(ctx)
	if err != nil || v.Version != "29.1.3" || v.APIVersion != "1.52" || !v.Supported() {
		t.Fatalf("version: %+v %v", v, err)
	}
	info, err := c.Info(ctx)
	if err != nil || info.ContainersRunning != 2 || info.Images != 7 || info.Driver != "overlay2" || info.CgroupVersion != "2" ||
		!info.LiveRestoreEnabled || len(info.Mirrors()) != 1 || len(info.Warnings) != 1 {
		t.Fatalf("info: %+v %v", info, err)
	}
	// Paths go without a version prefix: the engine answers in its own.
	if strings.Join(paths, ",") != "GET /_ping,GET /version,GET /info" {
		t.Fatalf("paths: %v", paths)
	}
	if (Info{}).Mirrors() != nil {
		t.Fatal("no registry configuration, no mirrors")
	}
}

func TestAPIVersions(t *testing.T) {
	for _, tc := range []struct {
		have string
		want bool
	}{
		{"1.44", true}, {"1.45", true}, {"1.52", true}, {"2.0", true},
		{"1.43", false}, {"1.41", false}, {"0.99", false}, {"", false}, {"1", false}, {"1.x", false}, {"-1.50", false},
	} {
		if got := APIAtLeast(tc.have, MinAPIVersion); got != tc.want {
			t.Errorf("%q: %v", tc.have, got)
		}
	}
	if (Version{APIVersion: "1.43"}).Supported() {
		t.Error("Docker 24 is not supported")
	}
}

// Errors carry the engine's status and message; 404 and 409 can be told
// apart. A socket nobody listens on is ErrUnreachable.
func TestErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/{id}/json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No such container: web"}`)
	})
	mux.HandleFunc("DELETE /networks/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"message":"error while removing network: network web has active endpoints"}`)
	})
	mux.HandleFunc("POST /auth", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "plain text failure\n")
	})
	c := fakeEngine(t, mux)
	ctx := context.Background()

	err := c.GetJSON(ctx, "/containers/web/json", nil, &struct{}{})
	var de *Error
	if !errors.As(err, &de) || de.Status != 404 || de.Message != "No such container: web" || !IsNotFound(err) || IsConflict(err) {
		t.Fatalf("404: %v", err)
	}
	if err := c.Delete(ctx, "/networks/web", nil); !IsConflict(err) || !strings.Contains(err.Error(), "active endpoints") {
		t.Fatalf("409: %v", err)
	}
	if _, err := c.Auth(ctx, AuthConfig{Username: "u", Password: "p"}); StatusOf(err) != 500 || !strings.Contains(err.Error(), "plain text failure") {
		t.Fatalf("500: %v", err)
	}
	if StatusOf(errors.New("x")) != 0 {
		t.Fatal("not an engine error")
	}

	gone := New(filepath.Join(t.TempDir(), "docker.sock"))
	if err := gone.Ping(ctx); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("no engine: %v", err)
	}
	if _, err := gone.Hijack(ctx, http.MethodPost, "/exec/x/start", nil, nil); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("no engine to hijack: %v", err)
	}
	// Paths are the client's own; one leaving the API is refused before
	// anything is sent.
	if err := c.GetJSON(ctx, "containers/json", nil, nil); err == nil {
		t.Fatal("relative path accepted")
	}
	if err := c.GetJSON(ctx, "/containers/../../etc", nil, nil); err == nil {
		t.Fatal("dot-dot path accepted")
	}
}

// Requests time out on their own when the caller set no deadline, and
// follow the caller's context otherwise.
func TestTimeouts(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	c := fakeEngine(t, mux)
	c.timeout = 100 * time.Millisecond
	start := time.Now()
	if _, err := c.Info(context.Background()); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("own timeout: %v after %s", err, time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if err := c.Ping(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller's context: %v", err)
	}
}

// The generic calls carry queries, JSON bodies and headers, and decode
// only the fields asked for.
func TestGenericCalls(t *testing.T) {
	var got struct {
		method, uri, ctype, auth, body string
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.method, got.uri, got.ctype, got.auth, got.body = r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get(AuthHeader), string(b)
		switch {
		case r.URL.Path == "/containers/create":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"0123abcd","Warnings":[]}`)
		case r.URL.Path == "/images/create":
			_, _ = io.WriteString(w, "{\"status\":\"Pulling from library/alpine\"}\n{\"status\":\"Done\"}\n")
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, `[{"Id":"1","Names":["/web"],"State":"running","Extra":{"x":1}}]`)
		}
	})
	c := fakeEngine(t, mux)
	ctx := context.Background()

	var list []struct {
		ID    string   `json:"Id"`
		Names []string `json:"Names"`
	}
	if err := c.GetJSON(ctx, "/containers/json", url.Values{"all": {"1"}}, &list); err != nil || len(list) != 1 || list[0].Names[0] != "/web" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if got.uri != "/containers/json?all=1" {
		t.Fatalf("uri: %s", got.uri)
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.PostJSON(ctx, "/containers/create", url.Values{"name": {"web"}}, map[string]any{"Image": "alpine"}, &created); err != nil || created.ID != "0123abcd" {
		t.Fatalf("create: %+v %v", created, err)
	}
	if got.method != "POST" || got.uri != "/containers/create?name=web" || got.ctype != "application/json" || got.body != `{"Image":"alpine"}` {
		t.Fatalf("create request: %+v", got)
	}
	if err := c.PostJSON(ctx, "/containers/web/start", nil, nil, nil); err != nil || got.body != "" || got.ctype != "" {
		t.Fatalf("start: %v %+v", err, got)
	}
	if err := c.Delete(ctx, "/containers/web", url.Values{"force": {"1"}}); err != nil || got.uri != "/containers/web?force=1" {
		t.Fatalf("delete: %v %+v", err, got)
	}

	auth := EncodeAuth(AuthConfig{Username: "u", Password: "p:w", ServerAddress: "registry.example.com"})
	body, err := c.Stream(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {"alpine"}, "tag": {"3"}}, nil, http.Header{AuthHeader: {auth}})
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	sc := bufio.NewScanner(body)
	var msgs []string
	for sc.Scan() {
		msgs = append(msgs, sc.Text())
	}
	if len(msgs) != 2 || got.auth != auth {
		t.Fatalf("stream: %v %+v", msgs, got)
	}
	// The header is base64url JSON, as the engine reads it.
	raw, err := base64.URLEncoding.DecodeString(auth)
	var back AuthConfig
	if err != nil || json.Unmarshal(raw, &back) != nil || back.Password != "p:w" || back.ServerAddress != "registry.example.com" {
		t.Fatalf("auth header %q: %v", raw, err)
	}
}

// Hijack hands over the connection once the engine switched protocols,
// with what it already sent; any other answer is an engine error.
func TestHijack(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /exec/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "missing" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such exec instance: missing"}`)
			return
		}
		if r.Header.Get("Upgrade") != "tcp" || r.Header.Get("Connection") != "Upgrade" {
			http.Error(w, "no upgrade", http.StatusBadRequest)
			return
		}
		var body struct{ Tty bool }
		_ = json.NewDecoder(r.Body).Decode(&body)
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\nhello ")
		_ = buf.Flush()
		// Echo what the client types, then end.
		line, _ := buf.ReadString('\n')
		_, _ = conn.Write([]byte("tty=" + map[bool]string{true: "yes", false: "no"}[body.Tty] + " " + line))
	})
	c := fakeEngine(t, mux)
	ctx := context.Background()

	h, err := c.Hijack(ctx, http.MethodPost, "/exec/abc/start", nil, map[string]any{"Detach": false, "Tty": true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Conn.Close() }()
	if _, err := h.Conn.Write([]byte("ls\n")); err != nil {
		t.Fatal(err)
	}
	// The engine sent "hello " right behind the head, in the same write:
	// it is still in the socket, not in a buffer of the client's.
	rest, _ := io.ReadAll(h.Conn)
	if got := string(rest); got != "hello tty=yes ls\n" {
		t.Fatalf("stream: %q", got)
	}

	// The connection is a unix socket whose descriptor can be passed on,
	// with all of the stream behind the head.
	h, err = c.Hijack(ctx, http.MethodPost, "/exec/abc/start", nil, map[string]any{"Tty": false})
	if err != nil {
		t.Fatal(err)
	}
	f, err := h.Conn.File()
	_ = h.Conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("pwd\n")); err != nil {
		t.Fatal(err)
	}
	rest, _ = io.ReadAll(f)
	_ = f.Close()
	if string(rest) != "hello tty=no pwd\n" {
		t.Fatalf("stream through the descriptor: %q", rest)
	}

	if _, err := c.Hijack(ctx, http.MethodPost, "/exec/missing/start", nil, nil); !IsNotFound(err) {
		t.Fatalf("missing exec: %v", err)
	}
	_ = os.Remove(c.Socket())
	if _, err := c.Hijack(ctx, http.MethodPost, "/exec/abc/start", nil, nil); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("socket gone: %v", err)
	}
}
