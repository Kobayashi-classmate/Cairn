// SPDX-License-Identifier: AGPL-3.0-only

package terminal

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
	"github.com/Kobayashi-classmate/Cairn/internal/store"
)

// A terminal ends with the browser session that opened it (at the next
// sweep at the latest), so a shell's unit may run past the longest that
// session can live, by a margin longer than a sweep: the limit ends only
// shells that outlived their terminal, never one in use. Its upper bound
// is the longest lifetime the setting takes, plus the margin.
func TestTerminalUnitsOutliveTheirSession(t *testing.T) {
	d, ok := secset.Panel().Def(secset.SessionAbsolute)
	if !ok {
		t.Fatal("no absolute session timeout")
	}
	if helperapi.TermRuntimeMargin <= reapInterval+detachedTTL {
		t.Fatalf("margin %v, a sweep and a detached terminal %v", helperapi.TermRuntimeMargin, reapInterval+detachedTTL)
	}
	if want := time.Duration(d.Max)*time.Second + helperapi.TermRuntimeMargin; helperapi.TermRuntimeMax != want {
		t.Fatalf("the most a unit may run is %v, want %v", helperapi.TermRuntimeMax, want)
	}
	h, m, sec := time.Hour, time.Minute, time.Second
	for left, want := range map[time.Duration]time.Duration{
		// Right after a sign-in with the default lifetime, and within
		// the hour after it: 13 hours, as systemctl shows it.
		12 * h:           13 * h,
		12*h - sec:       13 * h,
		11*h + 1*m:       13 * h,
		11 * h:           12 * h,
		11*h - sec:       12 * h,
		10 * m:           2 * h,
		0:                h,
		-h:               h,
		7 * 24 * h:       7*24*h + h,
		7*24*h + sec:     7*24*h + h,
		8 * 24 * h:       7*24*h + h,
		2*h + 30*m + sec: 4 * h,
	} {
		got := helperapi.TermRuntime(left)
		if got != want {
			t.Errorf("left %v: %v, want %v", left, got, want)
		}
		// Never shorter than the session can live plus the margin (but
		// at the upper bound), and at most an hour longer.
		if got < min(max(left, 0)+helperapi.TermRuntimeMargin, helperapi.TermRuntimeMax) || got > max(left, 0)+helperapi.TermRuntimeMargin+h {
			t.Errorf("left %v: %v is out of bounds", left, got)
		}
	}
}

// The hub works the limit out from the lifetimes in force and the end
// the opening session was given at sign-in.
func TestUnitRuntime(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	u, err := auth.CreateUser(ctx, db, "admin", "a long enough password", "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	lt := auth.Lifetimes{Idle: 2 * time.Hour, Absolute: 12 * time.Hour, StepUp: 10 * time.Minute}
	h := &Hub{DB: db, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Lifetimes: func() auth.Lifetimes { return lt }}
	token, _, err := auth.CreateSession(ctx, db, lt, u.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	id := auth.SessionID(token)
	if got := h.UnitRuntime(ctx, id); got != 13*time.Hour {
		t.Fatalf("defaults: %v", got)
	}
	// Lowered after sign-in: the session's own end bounds it, whatever
	// the setting becomes.
	lt.Absolute = time.Hour
	if got := h.UnitRuntime(ctx, id); got != 13*time.Hour {
		t.Fatalf("lowered: %v", got)
	}
	// Raised after sign-in: the session still ends where it was given.
	lt.Absolute = 7 * 24 * time.Hour
	if got := h.UnitRuntime(ctx, id); got != 13*time.Hour {
		t.Fatalf("raised: %v", got)
	}
	// A session signed in under a shorter setting, and one unknown (the
	// lifetime in force bounds it).
	lt.Absolute = time.Hour
	short, _, _ := auth.CreateSession(ctx, db, lt, u.ID, "", "")
	if got := h.UnitRuntime(ctx, auth.SessionID(short)); got != 2*time.Hour {
		t.Fatalf("a short session: %v", got)
	}
	if got := h.UnitRuntime(ctx, "nope"); got != 2*time.Hour {
		t.Fatalf("an unknown session: %v", got)
	}
}

// A terminal whose account became blocked by the two-step verification
// requirement (past its grace period) ends at the next sweep, though its
// browser session lives on; others stay.
func TestSweepEndsBlockedAccounts(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	lt := auth.Lifetimes{Idle: 2 * time.Hour, Absolute: 12 * time.Hour, StepUp: 10 * time.Minute}
	blocked := map[int64]bool{}
	h := &Hub{DB: db, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Lifetimes: func() auth.Lifetimes { return lt }, MaxPerUser: 4,
		Blocked: func(_ context.Context, id int64) bool { return blocked[id] }}
	open := func(name string) int64 {
		t.Helper()
		u, err := auth.CreateUser(ctx, db, name, "a long enough password", "", "admin")
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := auth.CreateSession(ctx, db, lt, u.ID, "", "")
		if err != nil {
			t.Fatal(err)
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
		if _, err := h.Open(u.ID, auth.SessionID(token), func() (Terminal, error) { return Terminal{File: r}, nil }); err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	a, b := open("alice"), open("bob")
	h.Sweep(ctx)
	if len(h.List(a)) != 1 || len(h.List(b)) != 1 {
		t.Fatal("a sweep ended live terminals")
	}
	blocked[a] = true
	h.Sweep(ctx)
	if len(h.List(a)) != 0 || len(h.List(b)) != 1 {
		t.Fatalf("after the sweep: alice %d, bob %d terminals", len(h.List(a)), len(h.List(b)))
	}
}
