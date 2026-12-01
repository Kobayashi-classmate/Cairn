// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/buildinfo"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	entrygate "github.com/Kobayashi-classmate/Cairn/internal/entry"
)

// With a secret entry path, cairn-web answers its metadata only after the
// entry: the health check after an update goes there first, and never
// names the path in what it reports.
func TestPanelProbePassesTheEntryGate(t *testing.T) {
	version := buildinfo.Version
	gate := entrygate.New([]byte("0123456789abcdef0123456789abcdef"), "probeentry42", nil)
	web := httptest.NewTLSServer(gate.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/meta" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"version": version})
	})))
	t.Cleanup(web.Close)

	sock := filepath.Join(t.TempDir(), "helper.sock")
	l, err := Listen(sock, -1)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	RegisterCore(reg, Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	srv := &Server{Registry: reg, Allowed: func(uint32) bool { return true }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	cfg := config.Default()
	cfg.Server.Listen = web.Listener.Addr().String()
	cfg.Paths.HelperSocket = sock

	// Without the entry the gate hides the metadata.
	p := newPanelProbe(cfg)
	if err := p.check(callCtx(t), version); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("probe without the entry: %v", err)
	}
	cfg.Security.Entry = "probeentry42"
	p = newPanelProbe(cfg)
	if err := p.check(callCtx(t), version); err != nil {
		t.Fatalf("probe through the entry: %v", err)
	}
	// Twice: every check takes a cookie of its own.
	if err := p.check(callCtx(t), version); err != nil {
		t.Fatalf("second probe: %v", err)
	}
	// An entry the panel no longer has: the reason, without the path.
	cfg.Security.Entry = "oldentry1234"
	p = newPanelProbe(cfg)
	err = p.check(callCtx(t), version)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") || strings.Contains(err.Error(), "oldentry1234") {
		t.Fatalf("probe with a stale entry: %v", err)
	}
	web.Close()
	err = p.check(callCtx(t), version)
	if err == nil || strings.Contains(err.Error(), "oldentry1234") {
		t.Fatalf("panel down: %v", err)
	}
}

func TestEntryURL(t *testing.T) {
	for _, c := range []struct{ listen, entry, want string }{
		{"0.0.0.0:28443", "abcdefghjkmn", "https://127.0.0.1:28443/abcdefghjkmn"},
		{"[::]:28443", "abcdefghjkmn", "https://[::1]:28443/abcdefghjkmn"},
		{"0.0.0.0:28443", "", ""},
		{"no port", "abcdefghjkmn", ""},
	} {
		if got := entryURL(c.listen, c.entry); got != c.want {
			t.Errorf("%s %q: %q, want %q", c.listen, c.entry, got, c.want)
		}
	}
}
