// SPDX-License-Identifier: AGPL-3.0-only

package jobs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/store"
)

func TestFollowLeavesNoWatchBehind(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	m := &Manager{DB: db, Dir: filepath.Join(dir, "jobs"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	rec, err := m.Start(ctx, Spec{Kind: "test", Permission: "x.read", ManagePermission: "x.manage"}, func(context.Context, *Job) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		_, live := m.live[rec.ID]
		m.mu.Unlock()
		if !live {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Following a finished job, or one that does not exist, answers at once
	// and keeps no entry that nothing would ever remove.
	for _, id := range []string{rec.ID, "0123456789abcdef01234567", "not-an-id"} {
		_, _, _ = m.Follow(ctx, id, 0, time.Second)
	}
	m.mu.Lock()
	n := len(m.watch)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d watch entries left", n)
	}
}

func TestCompleteRunes(t *testing.T) {
	han := "\xe4\xb8\xad" // a three-byte character
	for _, c := range []struct {
		in   string
		want int
	}{
		{"", 0},
		{"abc", 3},
		{"ab" + han, 5},
		{"ab" + han[:1], 2},
		{"ab" + han[:2], 2},
		{han[:2], 2},  // nothing before it: move on anyway
		{"ab\xff", 3}, // not UTF-8: left alone
		{"ab\x80", 3}, // a stray continuation byte
	} {
		if got := completeRunes([]byte(c.in)); got != c.want {
			t.Errorf("completeRunes(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestReadLogKeepsCharactersWhole(t *testing.T) {
	m := &Manager{Dir: t.TempDir()}
	id := "0123456789abcdef01234567"
	// A character straddles the chunk size.
	text := strings.Repeat("a", maxLogChunk-1) + "\xe4\xb8\xad" + "tail"
	if err := os.WriteFile(m.logPath(id), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	offset := int64(0)
	for range 4 {
		chunk, err := m.ReadLog(id, offset)
		if err != nil {
			t.Fatal(err)
		}
		if !utf8.ValidString(chunk.Log) {
			t.Fatalf("chunk at %d is not valid UTF-8", offset)
		}
		got.WriteString(chunk.Log)
		offset = chunk.Offset
		if offset >= chunk.LogSize {
			break
		}
	}
	if got.String() != text {
		t.Fatalf("read %d bytes back, want %d", got.Len(), len(text))
	}
}

// stepHelper starts an operation for any action and answers each op.get
// with the next answer the test sends.
type stepHelper struct{ answers chan helperapi.OpGetResponse }

func (h stepHelper) Call(_ context.Context, action string, _ helperapi.Caller, _, resp any) error {
	if action == helperapi.ActionOpGet {
		*resp.(*helperapi.OpGetResponse) = <-h.answers
		return nil
	}
	*resp.(*helperapi.OpRef) = helperapi.OpRef{ID: "0123456789abcdef01234567"}
	return nil
}

// A job whose helper operation waits for a lock (another package manager
// transaction) shows as queued, with what the operation waits for in its
// log, and as running again once the operation runs. An operation that is
// only about to run does not make it queued.
func TestJobFollowingAQueuedOperationIsQueued(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	h := stepHelper{answers: make(chan helperapi.OpGetResponse)}
	m := &Manager{DB: db, Dir: filepath.Join(dir, "jobs"), Helper: h, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	rec, err := m.Start(ctx, Spec{Kind: "test", Permission: "x.read", ManagePermission: "x.manage"}, func(_ context.Context, j *Job) error {
		return j.RunOp("test.op", nil, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	state := func() string {
		r, err := m.Get(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r.State
	}
	waitState := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for state() != want {
			if time.Now().After(deadline) {
				t.Fatalf("state %s, want %s", state(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	const wait = "Waiting for another package manager transaction to finish (the transaction running in cairn-pkg.service).\n"
	const work = "$ apt-get update\n"
	answer := func(st string, waitingFor []string, log string, offset int) helperapi.OpGetResponse {
		return helperapi.OpGetResponse{Op: helperapi.Op{State: st, WaitingFor: waitingFor, Cancelable: true},
			Log: log, Offset: int64(offset + len(log)), LogSize: int64(offset + len(log))}
	}
	// Just started, about to take its locks: the second answer is taken
	// once the first was dealt with.
	h.answers <- answer(helperapi.OpQueued, nil, "", 0)
	h.answers <- answer(helperapi.OpQueued, nil, "", 0)
	if s := state(); s != Running {
		t.Fatalf("an operation about to run made the job %s", s)
	}
	h.answers <- answer(helperapi.OpQueued, []string{"pkg"}, wait, 0)
	waitState(Queued)
	h.answers <- answer(helperapi.OpRunning, nil, work, len(wait))
	waitState(Running)
	h.answers <- answer(helperapi.OpSucceeded, nil, "", len(wait)+len(work))
	waitState(Succeeded)
	chunk, err := m.ReadLog(rec.ID, 0)
	if err != nil || chunk.Log != wait+work {
		t.Fatalf("log %q %v", chunk.Log, err)
	}
}

// A state filter is applied by the database: the few active jobs among
// many finished ones come newest first, page by page, with the others
// left out, and Visible still decides who sees what.
func TestListByState(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	m := &Manager{DB: db, Dir: filepath.Join(dir, "jobs"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	// 500 jobs; every 100th is running, every 100th from the 50th queued.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 500 {
		state, perm := Succeeded, "x.read"
		switch i % 100 {
		case 0:
			state = Running
		case 50:
			state, perm = Queued, "y.read"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs (id, kind, permission, manage_permission, state, created_at) VALUES (?, 'test', ?, 'x.manage', ?, ?)`,
			fmt.Sprintf("%024d", i), perm, state, i); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ids := func(list []Record) string {
		var out []string
		for _, r := range list {
			out = append(out, strings.TrimLeft(r.ID, "0")+":"+r.State)
		}
		return strings.Join(out, " ")
	}
	active := []string{Queued, Running}
	list, next, err := m.List(ctx, ListFilter{Limit: 3, States: active})
	if err != nil || ids(list) != "450:queued 400:running 350:queued" || next == 0 {
		t.Fatalf("first page %q, next %d, %v", ids(list), next, err)
	}
	list, next, err = m.List(ctx, ListFilter{Limit: 50, Before: next, States: active})
	if err != nil || ids(list) != "300:running 250:queued 200:running 150:queued 100:running 50:queued :running" || next != 0 {
		t.Fatalf("second page %q, next %d, %v", ids(list), next, err)
	}
	list, _, err = m.List(ctx, ListFilter{Limit: 50, States: active, Visible: func(r Record) bool { return r.Permission == "x.read" }})
	if err != nil || ids(list) != "400:running 300:running 200:running 100:running :running" {
		t.Fatalf("visible %q, %v", ids(list), err)
	}
	if list, _, err = m.List(ctx, ListFilter{Limit: 200, States: []string{Succeeded}}); err != nil || len(list) != 200 || list[0].ID != fmt.Sprintf("%024d", 499) {
		t.Fatalf("succeeded: %d %v", len(list), err)
	}
	if list, _, err = m.List(ctx, ListFilter{Limit: 200}); err != nil || len(list) != 200 {
		t.Fatalf("any state: %d %v", len(list), err)
	}
}
