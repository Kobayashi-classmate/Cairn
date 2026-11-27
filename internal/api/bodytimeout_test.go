// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A client that sends the headers of a JSON request and then not the body
// loses the connection after bodyReadTimeout, signed in or not; an upload
// may take its time.
func TestBodyReadTimeout(t *testing.T) {
	old := bodyReadTimeout
	t.Cleanup(func() { bodyReadTimeout = old })
	bodyReadTimeout = 300 * time.Millisecond

	rt := NewRouter(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	type req struct {
		Name string `json:"name"`
	}
	rt.Handle("POST /api/v1/x", func(w http.ResponseWriter, r *http.Request) error {
		var v req
		if err := DecodeJSON(r, &v); err != nil {
			return err
		}
		return WriteJSON(w, http.StatusOK, v)
	}, Public(), Body(req{}))
	rt.Handle("PUT /api/v1/upload", func(w http.ResponseWriter, r *http.Request) error {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			return err
		}
		return WriteJSON(w, http.StatusOK, map[string]int64{"n": n})
	}, Public(), RawBody("application/octet-stream"))
	srv := httptest.NewServer(rt)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	send := func(t *testing.T, head string, parts []string, gap time.Duration) (string, time.Duration) {
		t.Helper()
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		start := time.Now()
		_ = c.SetDeadline(start.Add(5 * time.Second))
		if _, err := io.WriteString(c, head); err != nil {
			t.Fatal(err)
		}
		for _, p := range parts {
			time.Sleep(gap)
			if _, err := io.WriteString(c, p); err != nil {
				break
			}
		}
		line, _ := bufio.NewReader(c).ReadString('\n')
		return line, time.Since(start)
	}

	// A body that never comes: the request ends at the limit, not at the
	// client's five-second deadline.
	head := "POST /api/v1/x HTTP/1.1\r\nHost: x\r\nX-Cairn-Request: 1\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{"
	line, took := send(t, head, nil, 0)
	if took > 3*time.Second || strings.Contains(line, " 200 ") {
		t.Fatalf("a body that never came: %q after %v", line, took)
	}
	// A body that does come is read as before.
	body := `{"name":"cairn"}`
	head = fmt.Sprintf("POST /api/v1/x HTTP/1.1\r\nHost: x\r\nX-Cairn-Request: 1\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	if line, _ := send(t, head, nil, 0); !strings.Contains(line, " 200 ") {
		t.Fatalf("a JSON request: %q", line)
	}
	// An upload sent slowly, past the JSON limit, still goes through.
	head = "PUT /api/v1/upload HTTP/1.1\r\nHost: x\r\nX-Cairn-Request: 1\r\nContent-Type: application/octet-stream\r\nContent-Length: 4\r\n\r\n"
	if line, took := send(t, head, []string{"a", "b", "c", "d"}, 200*time.Millisecond); !strings.Contains(line, " 200 ") || took < 600*time.Millisecond {
		t.Fatalf("a slow upload: %q after %v", line, took)
	}
}
