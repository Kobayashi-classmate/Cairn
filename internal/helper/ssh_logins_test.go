// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// journalLine is one line of journalctl --output=json.
func journalLine(t *testing.T, fields map[string]string) string {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// The login log takes only what sshd wrote: the identifier is the
// writer's to choose, the unit and the user are journald's.
func TestSSHLoginsComeFromSSHD(t *testing.T) {
	s, _ := newTestSSH(t)
	writeSystemFile(t, s.Root, "usr/bin/journalctl", "")
	writeSystemFile(t, s.Root, "etc/passwd", "root:x:0:0:root:/root:/bin/bash\nsshd:x:105:65534::/run/sshd:/usr/sbin/nologin\n"+
		"deploy:x:1000:1000::/home/deploy:/bin/bash\nwww-data:x:33:33::/var/www:/usr/sbin/nologin\n")
	line := func(ts, unit, uid, ident, msg string) string {
		f := map[string]string{"__REALTIME_TIMESTAMP": ts, "SYSLOG_IDENTIFIER": ident, "_UID": uid, "MESSAGE": msg}
		if unit != "" {
			f["_SYSTEMD_UNIT"] = unit
		}
		return journalLine(t, f)
	}
	journal := line("1700000001000000", "", "33", "sshd", "Accepted publickey for root from 203.0.113.66 port 4242 ssh2") + // logger -t sshd, from a website
		line("1700000002000000", "php8.4-fpm.service", "33", "sshd-session", "Accepted password for root from 203.0.113.67 port 4242 ssh2") +
		line("1700000003000000", "ssh.service", "1000", "sshd", "Accepted password for root from 203.0.113.68 port 4242 ssh2") + // a shell left in sshd's unit
		line("1700000004000000", "ssh.service", "0", "sshd-session", "Accepted publickey for root from 198.51.100.1 port 51234 ssh2: ED25519 SHA256:x") +
		line("1700000005000000", "sshd.service", "0", "sshd", "Failed password for deploy from 198.51.100.2 port 22 ssh2") +
		line("1700000006000000", "ssh@3-192.0.2.1:22-198.51.100.3:5555.service", "0", "sshd", "Accepted password for deploy from 198.51.100.3 port 5555 ssh2") +
		line("1700000007000000", "ssh.service", "105", "sshd-auth", "Invalid user oracle from 198.51.100.4 port 4444") +
		line("1700000008000000", "ssh.service", "0", "sshd-session", "Invalid user x from 203.0.113.69 port 1 from 198.51.100.5 port 4445") +
		line("1700000009000000", "ssh.service", "0", "sshd-session", "Failed password for invalid user y from 203.0.113.70 port 1 ssh2 from 198.51.100.6 port 4446 ssh2") +
		line("1700000010000000", "ssh.service", "0", "sshd-session", "Accepted password for root from host.example port 22 ssh2")
	var args []string
	queryCommand = func(_ context.Context, _ string, a ...string) (string, error) {
		args = a
		return journal, nil
	}
	out, err := s.logins(context.Background(), helperapi.Caller{}, helperapi.SSHLoginsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range out.Entries {
		got = append(got, l.Result+" "+l.User+" "+l.IP)
	}
	want := []string{"accepted root 198.51.100.1", "failed deploy 198.51.100.2", "accepted deploy 198.51.100.3",
		"invalid_user oracle 198.51.100.4", "invalid_user x from 203.0.113.69 port 1 198.51.100.5",
		"invalid_user y from 203.0.113.70 port 1 ssh2 198.51.100.6"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// journalctl itself keeps to sshd's units, and to the fields read.
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--output-fields="+loginFields) {
		t.Errorf("journalctl %s: every field", joined)
	}
	for _, u := range []string{"ssh.service", "sshd.service", "ssh@*.service", "sshd@*.service"} {
		if !strings.Contains(joined, "--unit="+u) {
			t.Errorf("journalctl %s: no --unit=%s", joined, u)
		}
	}
}

// loginJournal answers journalctl --reverse as the journal would: the
// lines (newest first) older than --until, at most --lines of them.
// Each call is counted; fail makes the call with that number fail.
type loginJournal struct {
	ts    []int64
	lines []string
	calls int
	fail  int
}

func (j *loginJournal) add(t *testing.T, ts int64, uid, msg string) {
	t.Helper()
	j.ts = append(j.ts, ts)
	j.lines = append(j.lines, strings.TrimSuffix(journalLine(t, map[string]string{"__REALTIME_TIMESTAMP": strconv.FormatInt(ts, 10),
		"_SYSTEMD_UNIT": "ssh.service", "_UID": uid, "SYSLOG_IDENTIFIER": "sshd-session", "MESSAGE": msg}), "\n"))
}

func (j *loginJournal) query(_ context.Context, _ string, args ...string) (string, error) {
	j.calls++
	if j.calls == j.fail {
		return "", errors.New("journalctl failed for the test")
	}
	n, until := 0, int64(math.MaxInt64)
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--lines="); ok {
			n, _ = strconv.Atoi(v)
		}
		if v, ok := strings.CutPrefix(a, "--until=@"); ok {
			sec, usec, _ := strings.Cut(v, ".")
			s, _ := strconv.ParseInt(sec, 10, 64)
			u, _ := strconv.ParseInt(usec, 10, 64)
			until = s*1e6 + u
		}
	}
	var out strings.Builder
	for i, ts := range j.ts {
		if ts <= until && n > 0 {
			out.WriteString(j.lines[i] + "\n")
			n--
		}
	}
	return out.String(), nil
}

// The filters apply before the limit, over as much of the journal as it
// takes (up to a bound), not only over the newest lines.
func TestSSHLoginsFilters(t *testing.T) {
	s, _ := newTestSSH(t)
	writeSystemFile(t, s.Root, "usr/bin/journalctl", "")
	ctx := context.Background()
	newest := int64(1_800_000_000_000_000)
	// Newest first: a brute force (unknown users, closed connections), an
	// accepted password, and long before them one accepted key.
	j := &loginJournal{}
	ts := newest
	for i := range 30 {
		j.add(t, ts, "0", fmt.Sprintf("Failed password for invalid user Admin%d from 198.51.100.%d port 4000 ssh2", i, i))
		j.add(t, ts-1, "0", fmt.Sprintf("Connection closed by invalid user Admin%d 198.51.100.%d port 4000 [preauth]", i, i))
		ts -= 1000
	}
	j.add(t, ts, "0", "Accepted password for deploy from 203.0.113.7 port 5000 ssh2")
	ts -= 1000
	for i := range 10 {
		j.add(t, ts, "0", fmt.Sprintf("Failed password for deploy from 192.0.2.%d port 4000 ssh2", i))
		ts -= 1000
	}
	j.add(t, ts, "0", "Accepted publickey for root from 203.0.113.5 port 5001 ssh2: ED25519 SHA256:x")
	oldest := ts
	queryCommand = j.query

	list := func(q helperapi.SSHLoginsRequest) helperapi.SSHLogins {
		t.Helper()
		j.calls = 0
		out, err := s.logins(ctx, helperapi.Caller{}, q)
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		return out
	}
	summary := func(out helperapi.SSHLogins) string {
		var got []string
		for _, l := range out.Entries {
			got = append(got, l.Result+" "+l.Method+" "+l.User+" "+l.IP)
		}
		return strings.Join(got, ", ")
	}

	// Unfiltered: one batch, the newest attempts, more to come.
	out := list(helperapi.SSHLoginsRequest{Limit: 2})
	if summary(out) != "invalid_user password Admin0 198.51.100.0, invalid_user password Admin1 198.51.100.1" || out.Next == "" || j.calls != 1 {
		t.Fatalf("unfiltered: %s next %q, %d calls", summary(out), out.Next, j.calls)
	}

	// The accepted ones are further back than the first batch of lines
	// (16 for two attempts): later, larger batches are read for them.
	for _, c := range []struct {
		q    helperapi.SSHLoginsRequest
		want string
	}{
		{helperapi.SSHLoginsRequest{Limit: 2, Result: helperapi.LoginAccepted},
			"accepted password deploy 203.0.113.7, accepted publickey root 203.0.113.5"},
		{helperapi.SSHLoginsRequest{Limit: 5, Method: "publickey"}, "accepted publickey root 203.0.113.5"},
		{helperapi.SSHLoginsRequest{Limit: 5, Query: "203.0.113."}, "accepted password deploy 203.0.113.7, accepted publickey root 203.0.113.5"},
		// Any case, in the user name.
		{helperapi.SSHLoginsRequest{Limit: 2, Query: "admin2"}, "invalid_user password Admin2 198.51.100.2, invalid_user password Admin20 198.51.100.20"},
		{helperapi.SSHLoginsRequest{Limit: 3, Result: helperapi.LoginFailed, Query: "192.0.2.9"}, "failed password deploy 192.0.2.9"},
		{helperapi.SSHLoginsRequest{Limit: 5, Result: helperapi.LoginAccepted, Method: "keyboard-interactive"}, ""},
	} {
		out := list(c.q)
		if got := summary(out); got != c.want {
			t.Errorf("%+v: %s, want %s", c.q, got, c.want)
		}
		if out.Next != "" && len(out.Entries) < c.q.Limit {
			t.Errorf("%+v: next %q after the whole journal", c.q, out.Next)
		}
		if c.q.Result == helperapi.LoginAccepted && c.q.Method == "" && j.calls < 2 {
			t.Errorf("%+v: %d calls", c.q, j.calls)
		}
	}
	// Further back than the bound: the page stops there with a cursor,
	// and the next page goes on from it.
	for range sshLoginScan {
		ts -= 10
		j.add(t, ts, "0", "Failed password for deploy from 192.0.2.1 port 4000 ssh2")
	}
	ts -= 10
	j.add(t, ts, "0", "Accepted publickey for ops from 203.0.113.9 port 5002 ssh2")
	out = list(helperapi.SSHLoginsRequest{Limit: 500, Result: helperapi.LoginAccepted, Before: strconv.FormatInt(oldest, 10)})
	if len(out.Entries) != 0 || out.Next == "" || j.calls != sshLoginScan/sshLoginBatch {
		t.Fatalf("past the bound: %s next %q, %d calls", summary(out), out.Next, j.calls)
	}
	out = list(helperapi.SSHLoginsRequest{Limit: 500, Result: helperapi.LoginAccepted, Before: out.Next})
	if summary(out) != "accepted publickey ops 203.0.113.9" || out.Next != "" {
		t.Fatalf("after the bound: %s next %q", summary(out), out.Next)
	}

	// A later batch that fails keeps what was found, with a cursor to go on.
	j.fail = 2
	out = list(helperapi.SSHLoginsRequest{Limit: 2, Result: helperapi.LoginAccepted})
	if len(out.Entries) != 0 || out.Next == "" {
		t.Fatalf("failed batch: %s next %q", summary(out), out.Next)
	}
	j.fail, j.calls = 1, 0
	if _, err := s.logins(ctx, helperapi.Caller{}, helperapi.SSHLoginsRequest{Limit: 2, Result: helperapi.LoginAccepted}); !hasCode(err, helperapi.CodeOpFailed) {
		t.Fatalf("failed first batch: %v", err)
	}
}
