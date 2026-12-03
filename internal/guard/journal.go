// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
)

const (
	// followFor is how long one journalctl runs before it is started
	// again where it stopped (execx bounds every command).
	followFor = 24 * time.Hour
	// lineMax bounds one line of journalctl's output; a longer one is
	// skipped.
	lineMax = 256 << 10

	restartMin = time.Second
	restartMax = time.Minute
)

// sshIdentifiers are the names sshd's processes log under (OpenSSH 9.8
// split sshd-session off, 10 sshd-auth). The identifier is the writer's
// word and only narrows what is read: Rules checks journald's own fields.
var sshIdentifiers = []string{"sshd", "sshd-session", "sshd-auth"}

// journalArgs are journalctl's arguments to follow sshd's and the panel's
// lines: after cursor, or else since a time.
func journalArgs(since time.Time, cursor string) []string {
	// --no-tail: with --follow journalctl otherwise starts with the last
	// ten lines only.
	args := []string{"--follow", "--no-tail", "--no-pager", "--quiet", "--output=json", "--output-fields=MESSAGE,_SYSTEMD_UNIT,_UID"}
	if cursor != "" {
		args = append(args, "--after-cursor="+cursor)
	} else {
		args = append(args, "--since=@"+strconv.FormatInt(since.Unix(), 10))
	}
	for _, id := range sshIdentifiers {
		args = append(args, "SYSLOG_IDENTIFIER="+id)
	}
	// "+" is journalctl's "or" between groups of matches.
	return append(args, "+", "_SYSTEMD_UNIT="+PanelUnit)
}

// journalString reads a field of journalctl's JSON: a string, or an array
// of bytes for a value that is not text.
func journalString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var nums []int
	if json.Unmarshal(raw, &nums) == nil {
		b := make([]byte, len(nums))
		for i, n := range nums {
			b[i] = byte(n & 0xff) //nolint:gosec // G115: journalctl prints bytes.
		}
		return strings.ToValidUTF8(string(b), "�")
	}
	return ""
}

// parseJournalLine reads one line of journalctl --output=json.
func parseJournalLine(line []byte) (e Entry, cursor string, ok bool) {
	var f map[string]json.RawMessage
	if json.Unmarshal(line, &f) != nil {
		return Entry{}, "", false
	}
	usec, err := strconv.ParseInt(journalString(f["__REALTIME_TIMESTAMP"]), 10, 64)
	if err != nil {
		return Entry{}, "", false
	}
	e = Entry{Unit: journalString(f["_SYSTEMD_UNIT"]), UID: journalString(f["_UID"]), Message: journalString(f["MESSAGE"]), Time: time.UnixMicro(usec)}
	return e, journalString(f["__CURSOR"]), true
}

// position is where the journal was read up to.
type position struct {
	cursor string
	last   time.Time
}

// readEntries hands the entries of r to handle until r ends, skipping
// those not newer than pos.last when there is no cursor to start after
// (they were handled before), and returns the new position.
func readEntries(r io.Reader, pos position, handle func(Entry)) position {
	skipUntil := time.Time{}
	if pos.cursor == "" {
		skipUntil = pos.last
	}
	br := bufio.NewReaderSize(r, lineMax)
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Too long to be a line the guard reads: drop the rest of it.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			if err != nil {
				return pos
			}
			continue
		}
		if e, cursor, ok := parseJournalLine(line); ok {
			if cursor != "" {
				pos.cursor = cursor
			}
			if e.Time.After(skipUntil) {
				if e.Time.After(pos.last) {
					pos.last = e.Time
				}
				handle(e)
			}
		}
		if err != nil {
			return pos
		}
	}
}

// Follow reads the journal and hands every entry to handle until ctx
// ends. since says from when to read at the start. journalctl is started
// again when it ends, after its last entry.
func Follow(ctx context.Context, log *slog.Logger, since func() time.Time, handle func(Entry)) {
	var pos position
	wait := restartMin
	for ctx.Err() == nil {
		from := since()
		if pos.last.After(from) {
			from = pos.last
		}
		pr, pw := io.Pipe()
		done := make(chan position, 1)
		go func(start position) {
			p := readEntries(pr, start, handle)
			_, _ = io.Copy(io.Discard, pr)
			done <- p
		}(pos)
		started := time.Now()
		_, err := execx.Run(ctx, execx.Cmd{Name: "journalctl", Args: journalArgs(from, pos.cursor), Stdout: pw, Timeout: followFor})
		_ = pw.Close()
		had := pos.cursor
		pos = <-done
		if ctx.Err() != nil {
			return
		}
		ran := time.Since(started)
		if ran > restartMax {
			wait = restartMin
		}
		if ran < 5*time.Second && had != "" && pos.cursor == had {
			// It may be the cursor that journalctl refuses (the journal
			// was rotated away): go on by time.
			pos.cursor = ""
		}
		log.Warn("journalctl ended, starting it again", "err", err, "wait", wait.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, restartMax)
	}
}
