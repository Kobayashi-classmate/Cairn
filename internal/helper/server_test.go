// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

func startServer(t *testing.T, allowed func(uint32) bool, deps Deps) *helperapi.Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "helper.sock")
	l, err := Listen(sock, -1)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if deps.Log == nil {
		deps.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	RegisterCore(reg, deps)
	srv := &Server{Registry: reg, Allowed: allowed, Log: deps.Log}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return helperapi.NewClient(sock)
}

func callCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestPingAndUnknownAction(t *testing.T) {
	c := startServer(t, func(uint32) bool { return true }, Deps{})
	var pong helperapi.PingResponse
	if err := c.Call(callCtx(t), helperapi.ActionPing, helperapi.Caller{Source: "test"}, nil, &pong); err != nil {
		t.Fatal(err)
	}
	if pong.PID != os.Getpid() {
		t.Fatalf("unexpected ping response %+v", pong)
	}
	err := c.Call(callCtx(t), "system.exec_anything", helperapi.Caller{Source: "test"}, nil, nil)
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeUnknownAction {
		t.Fatalf("want unknown action, got %v", err)
	}
}

func TestStrictDecodingAndValidation(t *testing.T) {
	c := startServer(t, func(uint32) bool { return true }, Deps{})
	err := c.Call(callCtx(t), helperapi.ActionSetDefaultLocale, helperapi.Caller{Source: "test"},
		map[string]any{"locale": "en", "extra": true}, nil)
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeInvalidRequest {
		t.Fatalf("unknown field should be rejected, got %v", err)
	}
	err = c.Call(callCtx(t), helperapi.ActionSetDefaultLocale, helperapi.Caller{Source: "test"},
		helperapi.SetDefaultLocaleRequest{Locale: "xx-YY"}, nil)
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeLocaleUnsupport {
		t.Fatalf("unsupported locale should be rejected, got %v", err)
	}
}

func TestSetDefaultLocaleWritesConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := config.Save(cfgPath, config.Default(), 0o640, -1, -1); err != nil {
		t.Fatal(err)
	}
	c := startServer(t, func(uint32) bool { return true }, Deps{ConfigPath: cfgPath, ConfigGID: -1})
	if err := c.Call(callCtx(t), helperapi.ActionSetDefaultLocale, helperapi.Caller{Source: "test"},
		helperapi.SetDefaultLocaleRequest{Locale: "zh-CN"}, nil); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil || cfg.UI.DefaultLocale != "zh-CN" {
		t.Fatalf("config not updated: %+v %v", cfg.UI, err)
	}
}

// The entry's hours are written to the config file with the rest of it
// kept (the entry path above all); a value out of range is refused before
// the file is touched, without being taken as anything else.
func TestSetEntryHoursWritesConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg := config.Default()
	cfg.Security.Entry = "keep-this-entry"
	if err := config.Save(cfgPath, cfg, 0o640, -1, -1); err != nil {
		t.Fatal(err)
	}
	c := startServer(t, func(uint32) bool { return true }, Deps{ConfigPath: cfgPath, ConfigGID: -1})
	if err := c.Call(callCtx(t), helperapi.ActionSetEntryHours, helperapi.Caller{Source: "test"},
		helperapi.SetEntryHoursRequest{Hours: 36}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load(cfgPath)
	if err != nil || got.Security.EntryHours != 36 || got.Security.Entry != "keep-this-entry" {
		t.Fatalf("config: %+v %v", got.Security, err)
	}
	for _, h := range []int{0, -5, config.EntryHoursMax + 1} {
		err := c.Call(callCtx(t), helperapi.ActionSetEntryHours, helperapi.Caller{Source: "test"},
			helperapi.SetEntryHoursRequest{Hours: h}, nil)
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != "validation.invalid" || he.Params["field"] != "hours" || he.Params["rule"] != "range" {
			t.Fatalf("%d hours: %v", h, err)
		}
	}
	if got, err := config.Load(cfgPath); err != nil || got.Security.EntryHours != 36 {
		t.Fatalf("after refused values: %+v %v", got.Security, err)
	}
}

// Basic Auth's user name and hash are written to the config file with the
// rest of it kept, and both removed again to turn it off; a bad user name,
// a hash that is no argon2id hash or one value without the other is
// refused before the file is touched, without repeating either.
func TestSetBasicAuthWritesConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg := config.Default()
	cfg.Security.Entry, cfg.Security.EntryHours = "keep-this-entry", 5
	if err := config.Save(cfgPath, cfg, 0o640, -1, -1); err != nil {
		t.Fatal(err)
	}
	c := startServer(t, func(uint32) bool { return true }, Deps{ConfigPath: cfgPath, ConfigGID: -1})
	const hash = "$argon2id$v=19$m=65536,t=3,p=1$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"
	if err := c.Call(callCtx(t), helperapi.ActionSetBasicAuth, helperapi.Caller{Source: "test"},
		helperapi.SetBasicAuthRequest{User: "gate-keeper", Hash: hash}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load(cfgPath)
	if err != nil || got.Security.BasicAuthUser != "gate-keeper" || got.Security.BasicAuthHash != hash ||
		got.Security.Entry != "keep-this-entry" || got.Security.EntryHours != 5 {
		t.Fatalf("config: %+v %v", got.Security, err)
	}
	for _, req := range []helperapi.SetBasicAuthRequest{
		{User: "secret:user", Hash: hash},
		{User: "", Hash: hash},
		{User: "gate-keeper", Hash: ""},
		{User: "gate-keeper", Hash: "secret-plain-password"},
		{User: "line\nbreak", Hash: hash},
	} {
		err := c.Call(callCtx(t), helperapi.ActionSetBasicAuth, helperapi.Caller{Source: "test"}, req, nil)
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != "validation.invalid" || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%+v: %v", req, err)
		}
	}
	if got, err := config.Load(cfgPath); err != nil || got.Security.BasicAuthUser != "gate-keeper" {
		t.Fatalf("after refused values: %+v %v", got.Security, err)
	}
	if err := c.Call(callCtx(t), helperapi.ActionSetBasicAuth, helperapi.Caller{Source: "test"}, helperapi.SetBasicAuthRequest{}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := config.Load(cfgPath); err != nil || got.Security.BasicAuthOn() || got.Security.Entry != "keep-this-entry" {
		t.Fatalf("off: %+v %v", got.Security, err)
	}
}

func TestDisallowedPeerIsDropped(t *testing.T) {
	c := startServer(t, func(uint32) bool { return false }, Deps{})
	err := c.Call(callCtx(t), helperapi.ActionPing, helperapi.Caller{Source: "test"}, nil, nil)
	if he, ok := helperapi.AsError(err); !ok || he.Code != helperapi.CodeUnavailable {
		t.Fatalf("disallowed peer should not get an answer, got %v", err)
	}
}

func TestPeerRootComesFromCredentials(t *testing.T) {
	// A caller header cannot claim it.
	forged := base64.RawURLEncoding.EncodeToString([]byte(`{"src":"cli","PeerRoot":true,"peerRoot":true}`))
	if c, err := helperapi.DecodeCaller(forged); err != nil || c.PeerRoot {
		t.Fatalf("forged: %+v %v", c, err)
	}
	if c, _ := helperapi.DecodeCaller(helperapi.Caller{PeerRoot: true}.Encode()); c.PeerRoot {
		t.Fatal("PeerRoot travels in the header")
	}
	// The server sets it from the peer's uid.
	sock := filepath.Join(t.TempDir(), "helper.sock")
	l, err := Listen(sock, -1)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	Register(reg, "test.peer", func(_ context.Context, c helperapi.Caller, _ helperapi.Empty) (map[string]bool, error) {
		return map[string]bool{"root": c.PeerRoot}, nil
	})
	srv := &Server{Registry: reg, Allowed: func(uint32) bool { return true }, Log: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	var got map[string]bool
	if err := helperapi.NewClient(sock).Call(callCtx(t), "test.peer", helperapi.Caller{Source: "web"}, nil, &got); err != nil {
		t.Fatal(err)
	}
	if got["root"] != (os.Getuid() == 0) {
		t.Fatalf("peer root %v for uid %d", got["root"], os.Getuid())
	}
}
