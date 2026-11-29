// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// fakeJournal makes root look like it has journalctl and answers journalctl
// with filtered for a request carrying filters and tail for the unfiltered
// one-line query. It records every argument list.
func fakeJournal(t *testing.T, filtered, tail string) (string, *[][]string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr/bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/journalctl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	old := queryCommand
	t.Cleanup(func() { queryCommand = old })
	queryCommand = func(_ context.Context, name string, args ...string) (string, error) {
		if name != "journalctl" {
			t.Fatalf("unexpected command %s", name)
		}
		calls = append(calls, args)
		if slices.Equal(args, []string{"--no-pager", "--output=json", "--lines=1"}) {
			return tail, nil
		}
		return filtered, nil
	}
	return root, &calls
}

const tailEntry = `{"__CURSOR":"s=abc;i=42;b=def;m=1;t=2;x=3","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"newest","PRIORITY":"6"}`

func TestReadJournalEmptyReturnsTailCursor(t *testing.T) {
	root, calls := fakeJournal(t, "", tailEntry+"\n")
	out, err := readJournal(context.Background(), root, helperapi.JournalRequest{Unit: "nginx.service", Grep: "nothing"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Entries) != 0 {
		t.Fatalf("entries = %v, want none", out.Entries)
	}
	if out.Cursor != "s=abc;i=42;b=def;m=1;t=2;x=3" {
		t.Fatalf("cursor = %q, want the journal's tail", out.Cursor)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls = %v, want the query and the tail lookup", *calls)
	}
}

func TestReadJournalKeepsCursors(t *testing.T) {
	entry := `{"__CURSOR":"s=abc;i=7","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"hello","PRIORITY":"3"}`
	root, calls := fakeJournal(t, entry+"\n", tailEntry)
	out, err := readJournal(context.Background(), root, helperapi.JournalRequest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Entries) != 1 || out.Cursor != "s=abc;i=7" {
		t.Fatalf("out = %+v, want the entry's own cursor", out)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls = %v, want no tail lookup", *calls)
	}
	// Long messages come in full: without --all journalctl gives null.
	if !slices.Contains((*calls)[0], "--all") {
		t.Fatalf("query %v lacks --all", (*calls)[0])
	}

	// Following with nothing new keeps the cursor it was given.
	root, calls = fakeJournal(t, "", tailEntry)
	out, err = readJournal(context.Background(), root, helperapi.JournalRequest{After: "s=abc;i=7"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Cursor != "s=abc;i=7" || len(*calls) != 1 {
		t.Fatalf("cursor = %q after %v, want the request's", out.Cursor, *calls)
	}
	if !slices.ContainsFunc((*calls)[0], func(a string) bool { return strings.HasPrefix(a, "--after-cursor=") }) {
		t.Fatalf("args = %v, want --after-cursor", (*calls)[0])
	}
}

func TestReadJournalEmptyJournal(t *testing.T) {
	// No entries at all, or a cursor the API would refuse: no cursor.
	for _, tail := range []string{"", `{"__CURSOR":"bad cursor!"}`} {
		root, _ := fakeJournal(t, "", tail)
		out, err := readJournal(context.Background(), root, helperapi.JournalRequest{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out.Cursor != "" {
			t.Fatalf("tail %q: cursor = %q, want none", tail, out.Cursor)
		}
	}
}

// A reader with no unit to read gets nothing, never the whole journal.
func TestReadJournalNoUnitsReadsNothing(t *testing.T) {
	root, calls := fakeJournal(t, tailEntry+"\n", tailEntry)
	out, err := readJournal(context.Background(), root, helperapi.JournalRequest{After: "s=abc;i=7"}, []string{})
	if err != nil || len(out.Entries) != 0 || out.Cursor != "s=abc;i=7" || len(*calls) != 0 {
		t.Fatalf("out = %+v %v after %v", out, err, *calls)
	}
}

// journalctl --grep exits with 1, saying nothing, when nothing matches: an
// empty answer (that keeps a follow going), not a failure. Any other
// failure still is one.
func TestReadJournalGrepWithoutMatch(t *testing.T) {
	root, _ := fakeJournal(t, "", tailEntry)
	inner := queryCommand
	result := func(err error) {
		queryCommand = func(ctx context.Context, name string, args ...string) (string, error) {
			out, _ := inner(ctx, name, args...)
			if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--grep=") }) {
				return out, err
			}
			return out, nil
		}
	}
	nothing := &execx.ExitError{Name: "journalctl", ExitCode: 1}
	result(nothing)
	out, err := readJournal(context.Background(), root, helperapi.JournalRequest{Grep: "nothing"}, nil)
	if err != nil || len(out.Entries) != 0 || out.Cursor != "s=abc;i=42;b=def;m=1;t=2;x=3" {
		t.Fatalf("no match: %+v, %v", out, err)
	}
	// Following: the cursor it was given stays.
	out, err = readJournal(context.Background(), root, helperapi.JournalRequest{Grep: "nothing", After: "s=abc;i=7"}, nil)
	if err != nil || out.Cursor != "s=abc;i=7" {
		t.Fatalf("following, no match: %+v, %v", out, err)
	}
	for _, failure := range []error{
		&execx.ExitError{Name: "journalctl", ExitCode: 1, Stderr: "Failed to add filter"},
		&execx.ExitError{Name: "journalctl", ExitCode: 2},
	} {
		result(failure)
		if _, err := readJournal(context.Background(), root, helperapi.JournalRequest{Grep: "x"}, nil); errCode(err) != helperapi.CodeOpFailed {
			t.Fatalf("%v: %v, want op.failed", failure, err)
		}
	}
	// Without --grep an exit status of 1 is a failure too.
	queryCommand = func(context.Context, string, ...string) (string, error) { return "", nothing }
	if _, err := readJournal(context.Background(), root, helperapi.JournalRequest{}, nil); errCode(err) != helperapi.CodeOpFailed {
		t.Fatalf("without grep: %v", err)
	}
}

// journalctl shows nothing for --lines with --after-cursor and --grep: a
// follow with a search goes without --lines and keeps the first entries
// up to the limit, its cursor at the last one kept. Other requests keep
// --lines.
func TestReadJournalFollowWithSearch(t *testing.T) {
	entries := ""
	for i := 1; i <= 3; i++ {
		entries += fmt.Sprintf(`{"__CURSOR":"s=abc;i=%d","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"m%d","PRIORITY":"6"}`, i, i) + "\n"
	}
	root, calls := fakeJournal(t, entries, tailEntry)
	out, err := readJournal(context.Background(), root, helperapi.JournalRequest{Grep: "m", After: "s=abc;i=0", Limit: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Entries) != 2 || out.Entries[1].Message != "m2" || out.Cursor != "s=abc;i=2" {
		t.Fatalf("out = %+v, want the first two and the second's cursor", out)
	}
	hasLines := func(args []string) bool {
		return slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--lines=") })
	}
	if hasLines((*calls)[0]) {
		t.Fatalf("a follow with a search has --lines: %v", (*calls)[0])
	}
	for _, req := range []helperapi.JournalRequest{{Grep: "m", Limit: 2}, {After: "s=abc;i=0", Limit: 2}} {
		*calls = nil
		out, err := readJournal(context.Background(), root, req, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !hasLines((*calls)[0]) || len(out.Entries) != 3 {
			t.Fatalf("%+v: args %v, %d entries (journalctl's own limit applies)", req, (*calls)[0], len(out.Entries))
		}
	}
}

// journalctl refuses --since with --after-cursor: a follow (the logs page
// keeps its time range) passes the cursor alone; the first read keeps the
// range.
func TestReadJournalFollowDropsSince(t *testing.T) {
	root, calls := fakeJournal(t, "", tailEntry)
	has := func(args []string, prefix string) bool {
		return slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, prefix) })
	}
	if _, err := readJournal(context.Background(), root, helperapi.JournalRequest{Since: "-1h", Grep: "x"}, nil); err != nil {
		t.Fatal(err)
	}
	if !has((*calls)[0], "--since=-1h") {
		t.Fatalf("the first read lost its range: %v", (*calls)[0])
	}
	*calls = nil
	if _, err := readJournal(context.Background(), root, helperapi.JournalRequest{Since: "-1h", Grep: "x", After: "s=abc;i=7"}, nil); err != nil {
		t.Fatal(err)
	}
	if has((*calls)[0], "--since=") || !has((*calls)[0], "--after-cursor=s=abc;i=7") {
		t.Fatalf("a follow: %v", (*calls)[0])
	}
}
