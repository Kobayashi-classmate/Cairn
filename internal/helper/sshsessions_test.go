// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

func TestSSHSignedIn(t *testing.T) {
	for title, want := range map[string][2]string{
		"sshd: alice@pts/0":            {"alice", "pts/0"},
		"sshd-session: bob@notty":      {"bob", ""},
		"sshd: carol":                  {"carol", ""},
		"sshd: root@pts/1,pts/2":       {"root", "pts/1,pts/2"},
		"sshd: jane@example.com@pts/3": {"jane@example.com", "pts/3"},
		"sshd: jane@example.com":       {"jane@example.com", ""},
	} {
		user, tty, ok := sshSignedIn(title)
		if !ok || user != want[0] || tty != want[1] {
			t.Errorf("%q: %q %q %v, want %q %q", title, user, tty, ok, want[0], want[1])
		}
	}
	// Before the user signed in, the listener, and what is not sshd's.
	for _, title := range []string{
		"sshd: carol [priv]", "sshd: carol [preauth]", "sshd: carol [net]", "sshd: [net]", "sshd: [accepted]",
		"sshd: /usr/sbin/sshd -D [listener] 0 of 10-100 startups", "/usr/sbin/sshd -D", "sshd-session: bob [priv]",
		"", "sshd: ", "sshd-auth: carol", "bash: carol", "sshd: a\x01b", "sshd: a\tb",
	} {
		if user, tty, ok := sshSignedIn(title); ok {
			t.Errorf("%q: signed in as %q on %q", title, user, tty)
		}
	}
}

func TestParseLogindOutput(t *testing.T) {
	// "loginctl list-sessions --no-legend" of systemd 252 and of 257 (more
	// columns), with what an older one prints when there are none.
	out := "      3 1000 alice        pts/0\n     c2    0 root\n      7 1004 frank seat0 tty2 active no -\nNo sessions.\n"
	if got := parseSessionIDs(out); !slices.Equal(got, []string{"3", "c2", "7"}) {
		t.Fatalf("ids %v", got)
	}
	if got := parseSessionIDs("SESSION  UID USER  SEAT TTY\n\n1 sessions listed.\n"); len(got) != 0 {
		t.Fatalf("legend read as sessions: %v", got)
	}
	if got := logindTime("Tue 2026-12-01 09:00:00 UTC"); got != time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("time %d", got)
	}
	for _, bad := range []string{"", "Tue 2026-12-01 09:00:00 CET", "n/a", "Tue 2026-12-01 UTC"} {
		if got := logindTime(bad); got != 0 {
			t.Errorf("%q: %d", bad, got)
		}
	}
	list := parseLogindSessions("Id=3\nName=alice\nService=sshd\nRemoteHost=203.0.113.5\nTTY=\nLeader=4200\nState=active\nScope=session-3.scope\n\n" +
		"Id=../x\nService=sshd\n\nName=nobody\n")
	if len(list) != 1 || list[0].id != "3" || list[0].user != "alice" || list[0].leader != 4200 || list[0].scope != "session-3.scope" {
		t.Fatalf("sessions %+v", list)
	}
}

// fakeLoginctl answers loginctl as logind would with sessions (show-session
// blocks by ID); gone are IDs it lists but no longer knows when asked
// about them. It records what it was asked.
type fakeLoginctl struct {
	sessions  map[string]string
	gone      []string
	terminate error
	ran       []string
}

func (f *fakeLoginctl) use(t *testing.T) {
	t.Helper()
	oldCtl, oldSystemd := loginctl, systemdRunning
	t.Cleanup(func() { loginctl, systemdRunning = oldCtl, oldSystemd })
	systemdRunning = func() bool { return true }
	loginctl = func(_ context.Context, args ...string) (string, error) {
		f.ran = append(f.ran, strings.Join(args, " "))
		switch args[0] {
		case "list-sessions":
			if !slices.Equal(args, []string{"list-sessions", "--no-legend"}) {
				t.Errorf("list-sessions %v", args)
			}
			var b strings.Builder
			for _, id := range slices.Sorted(maps.Keys(f.sessions)) {
				b.WriteString("  " + id + " 1000 someone pts/0 active no -\n")
			}
			return b.String(), nil
		case "show-session":
			var blocks []string
			for _, a := range args[1:] {
				if strings.HasPrefix(a, "--property=") {
					continue
				}
				if slices.Contains(f.gone, a) {
					return "", errors.New("Failed to get session path: No session '" + a + "' known")
				}
				blocks = append(blocks, f.sessions[a])
			}
			return strings.Join(blocks, "\n\n") + "\n", nil
		case "terminate-session":
			return "", f.terminate
		}
		t.Errorf("loginctl %v", args)
		return "", errors.New("unexpected")
	}
}

// The processes of a host with SSH connections of every kind (pids
// above 4000, clear of the test's own), as /proc shows them; a btime
// of 1764000000.
const sshBoot = 1764000000

func sshSessionsRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	conn := func(local, remote string, inode uint64) fakeSocket {
		return fakeSocket{local: local, remote: remote, state: tcpEstablished, inode: inode}
	}
	writeProcNet(t, root, "tcp",
		fakeSocket{local: "0.0.0.0:22", remote: "0.0.0.0:0", state: tcpListen, inode: 1},
		fakeSocket{local: "[::]:22", remote: "[::]:0", state: tcpListen, inode: 2},
		fakeSocket{local: "0.0.0.0:2200", remote: "0.0.0.0:0", state: tcpListen, inode: 3},
		conn("10.0.0.1:22", "203.0.113.5:50000", 10),
		// alice's forward to the panel: the panel sees 127.0.0.1:41000.
		conn("127.0.0.1:41000", "127.0.0.1:8888", 11),
		conn("[2001:db8::1]:22", "[2001:db8::7]:50001", 20),
		conn("10.0.0.1:22", "198.51.100.4:40000", 30),
		fakeSocket{local: "127.0.0.1:9000", remote: "0.0.0.0:0", state: tcpListen, inode: 31},
		conn("10.0.0.1:22", "192.0.2.9:41000", 40),
		conn("10.0.0.1:2222", "192.0.2.10:42000", 50),
		conn("10.0.0.1:22", "192.0.2.11:43000", 60))
	writeProcesses(t, root,
		fakeProcess{pid: 1, name: "systemd"},
		// The listener, in sshd's unit.
		fakeProcess{pid: 4100, parent: 1, name: "sshd", sockets: []uint64{1, 2}, title: "sshd: /usr/sbin/sshd -D [listener] 0 of 10-100 startups",
			cgroup: "0::/system.slice/ssh.service\n"},
		// alice: a PAM session of logind (3), a terminal, a tunnel to the panel.
		fakeProcess{pid: 4200, parent: 4100, name: "sshd", sockets: []uint64{10}, title: "sshd: alice [priv]", start: 5000,
			cgroup: "0::/user.slice/user-1000.slice/session-3.scope\n"},
		fakeProcess{pid: 4201, parent: 4200, name: "sshd", sockets: []uint64{10, 11}, uid: 1000, title: "sshd: alice@pts/0", start: 5010},
		fakeProcess{pid: 4202, parent: 4201, name: "bash", uid: 1000},
		// bob: OpenSSH 9.8 and later, no PAM session, sftp.
		fakeProcess{pid: 4300, parent: 4100, name: "sshd-session", sockets: []uint64{20}, title: "sshd-session: bob [priv]", start: 7000},
		fakeProcess{pid: 4301, parent: 4300, name: "sshd-session", sockets: []uint64{20}, uid: 1001, title: "sshd-session: bob@notty", start: 7005},
		// root: the process serving root runs as root, holds the
		// connection too and listens for a forwarded port.
		fakeProcess{pid: 4400, parent: 4100, name: "sshd", sockets: []uint64{30}, title: "sshd: root [priv]", start: 8000},
		fakeProcess{pid: 4401, parent: 4400, name: "sshd", sockets: []uint64{30, 31}, title: "sshd: root@pts/1,pts/2", start: 8005},
		// carol has not signed in yet.
		fakeProcess{pid: 4500, parent: 4100, name: "sshd", sockets: []uint64{40}, title: "sshd: carol [priv]"},
		fakeProcess{pid: 4501, parent: 4500, name: "sshd", sockets: []uint64{40}, uid: 110, title: "sshd: carol [preauth]"},
		// A user's own program named sshd.
		fakeProcess{pid: 4600, parent: 4202, name: "sshd", sockets: []uint64{50}, uid: 1000, title: "sshd: mallory@pts/7"},
		// dave: one connection per sshd (socket activation with
		// Accept=yes), forwarding ports only.
		fakeProcess{pid: 4700, parent: 1, name: "sshd", sockets: []uint64{60}, title: "sshd: dave [priv]", start: 9000},
		fakeProcess{pid: 4701, parent: 4700, name: "sshd", sockets: []uint64{60}, uid: 1002, title: "sshd: dave", start: 9002},
		// A second SSH server, started from frank's shell: it runs in
		// frank's session (7), which the processes do not show.
		fakeProcess{pid: 4800, parent: 1, name: "sshd", sockets: []uint64{3}, title: "/usr/sbin/sshd -p 2200",
			cgroup: "0::/user.slice/user-1004.slice/session-7.scope\n"})
	if err := os.WriteFile(filepath.Join(root, "proc/stat"), []byte("cpu  1 2 3 4\nbtime "+strconv.Itoa(sshBoot)+"\nprocesses 99\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// sshLogind are logind's sessions on that host: alice's and frank's of
// sshd, one of sshd that is closing, and one of cron.
func sshLogind() *fakeLoginctl {
	return &fakeLoginctl{sessions: map[string]string{
		"3":  "Id=3\nName=alice\nService=sshd\nRemoteHost=203.0.113.5\nTTY=\nTimestamp=Tue 2026-12-01 09:00:00 UTC\nLeader=4200\nState=active\nScope=session-3.scope",
		"c2": "Id=c2\nName=root\nService=crond\nRemoteHost=\nTTY=\nTimestamp=Tue 2026-12-01 09:30:00 UTC\nLeader=4900\nState=active\nScope=session-c2.scope",
		"5":  "Id=5\nName=eve\nService=sshd\nRemoteHost=192.0.2.50\nTTY=\nTimestamp=Mon 2026-11-30 08:00:00 UTC\nLeader=0\nState=closing\nScope=session-5.scope",
		"7":  "Id=7\nName=frank\nService=sshd\nRemoteHost=gw.example.net\nTTY=pts/9\nTimestamp=Mon 2026-11-30 22:15:00 UTC\nLeader=4960\nState=active\nScope=session-7.scope",
	}}
}

func sessionIDs(list []helperapi.SSHSession) []string {
	ids := make([]string, 0, len(list))
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	return ids
}

func TestSSHSessions(t *testing.T) {
	ctx := context.Background()
	root := sshSessionsRoot(t)
	s := &SSH{Root: root}

	t.Run("logind and processes", func(t *testing.T) {
		sshLogind().use(t)
		out, err := s.sessions(ctx, helperapi.Caller{}, helperapi.SSHSessionsRequest{Client: "127.0.0.1:41000"})
		if err != nil {
			t.Fatal(err)
		}
		want := []helperapi.SSHSession{
			{ID: "proc-4300-7000", User: "bob", Address: "2001:db8::7", Port: 50001, Started: sshBoot + 70, PID: 4300},
			{ID: "proc-4400-8000", User: "root", Address: "198.51.100.4", Port: 40000, TTY: "pts/1,pts/2", Started: sshBoot + 80, PID: 4400},
			{ID: "proc-4700-9000", User: "dave", Address: "192.0.2.11", Port: 43000, Started: sshBoot + 90, PID: 4700},
			// Only logind knows frank's session: the host it has.
			{ID: "logind-7", User: "frank", Address: "gw.example.net", TTY: "pts/9",
				Started: time.Date(2026, 11, 30, 22, 15, 0, 0, time.UTC).Unix(), PID: 4960},
			// alice's: the address, port and terminal from the processes.
			{ID: "logind-3", User: "alice", Address: "203.0.113.5", Port: 50000, TTY: "pts/0",
				Started: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Unix(), PID: 4200, Tunnel: true},
		}
		if !slices.Equal(out.Sessions, want) {
			t.Fatalf("sessions\n got %+v\nwant %+v", out.Sessions, want)
		}
	})

	t.Run("a session ends between the two calls", func(t *testing.T) {
		f := sshLogind()
		f.gone = []string{"c2"}
		f.use(t)
		out, _ := s.sessions(ctx, helperapi.Caller{}, helperapi.SSHSessionsRequest{})
		if ids := sessionIDs(out.Sessions); !slices.Contains(ids, "logind-3") || !slices.Contains(ids, "logind-7") {
			t.Fatalf("sessions %v after %v", ids, f.ran)
		}
		if out.Sessions[len(out.Sessions)-1].Tunnel {
			t.Fatal("a tunnel without a client")
		}
	})

	t.Run("the leader serves the user", func(t *testing.T) {
		f := sshLogind()
		f.sessions["9"] = "Id=9\nName=bob\nService=sshd\nRemoteHost=2001:db8::7\nTTY=\nTimestamp=\nLeader=4301\nState=active\nScope=session-9.scope"
		f.use(t)
		out, _ := s.sessions(ctx, helperapi.Caller{}, helperapi.SSHSessionsRequest{})
		ids := sessionIDs(out.Sessions)
		i := slices.Index(ids, "logind-9")
		if i < 0 || slices.Contains(ids, "proc-4300-7000") {
			t.Fatalf("sessions %v", ids)
		}
		if b := out.Sessions[i]; b.Port != 50001 || b.Started != sshBoot+70 || b.PID != 4301 {
			t.Fatalf("bob %+v", b)
		}
	})

	t.Run("without logind", func(t *testing.T) {
		old := systemdRunning
		t.Cleanup(func() { systemdRunning = old })
		systemdRunning = func() bool { return false }
		out, _ := s.sessions(ctx, helperapi.Caller{}, helperapi.SSHSessionsRequest{Client: "127.0.0.1:41001"})
		want := []string{"proc-4200-5000", "proc-4300-7000", "proc-4400-8000", "proc-4700-9000"}
		if ids := sessionIDs(out.Sessions); !slices.Equal(ids, want) {
			t.Fatalf("sessions %v", ids)
		}
		if a := out.Sessions[0]; a.User != "alice" || a.TTY != "pts/0" || a.Address != "203.0.113.5" || a.Started != sshBoot+50 || a.Tunnel {
			t.Fatalf("alice %+v", a)
		}
	})

	t.Run("logind fails", func(t *testing.T) {
		oldCtl, oldSystemd := loginctl, systemdRunning
		t.Cleanup(func() { loginctl, systemdRunning = oldCtl, oldSystemd })
		systemdRunning = func() bool { return true }
		loginctl = func(context.Context, ...string) (string, error) { return "", errors.New("Failed to connect to bus") }
		out, err := s.sessions(ctx, helperapi.Caller{}, helperapi.SSHSessionsRequest{})
		if err != nil || len(out.Sessions) != 4 || out.Sessions[0].ID != "proc-4200-5000" {
			t.Fatalf("%v %+v", err, out.Sessions)
		}
	})

	t.Run("none", func(t *testing.T) {
		(&fakeLoginctl{}).use(t)
		out, err := (&SSH{Root: t.TempDir()}).sessions(ctx, helperapi.Caller{}, helperapi.SSHSessionsRequest{})
		if err != nil || out.Sessions == nil || len(out.Sessions) != 0 {
			t.Fatalf("%v %#v", err, out.Sessions)
		}
	})
}

// fakeEnd stands in for endSSHProcesses and records what it was to end.
func fakeEnd(t *testing.T, err error) *[][]sshProcRef {
	t.Helper()
	old := endSSHProcesses
	t.Cleanup(func() { endSSHProcesses = old })
	var ended [][]sshProcRef
	endSSHProcesses = func(_ string, procs []sshProcRef, _ time.Duration) error {
		ended = append(ended, procs)
		return err
	}
	return &ended
}

func TestSSHSessionEnd(t *testing.T) {
	ctx := context.Background()
	root := sshSessionsRoot(t)
	s := &SSH{Root: root}
	end := func(id string, c helperapi.Caller) (helperapi.SSHSession, error) {
		t.Helper()
		q := helperapi.SSHSessionEndRequest{ID: id}
		if err := q.Validate(); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return s.endSession(ctx, c, q)
	}
	code := func(err error) string {
		var he *helperapi.Error
		if errors.As(err, &he) {
			return he.Code
		}
		return ""
	}

	t.Run("logind", func(t *testing.T) {
		f := sshLogind()
		f.use(t)
		ended := fakeEnd(t, nil)
		got, err := end("logind-3", helperapi.Caller{Username: "admin"})
		if err != nil || got.User != "alice" || got.Address != "203.0.113.5" || got.TTY != "pts/0" {
			t.Fatalf("%v %+v", err, got)
		}
		if last := f.ran[len(f.ran)-1]; last != "terminate-session 3" {
			t.Fatalf("loginctl %v", f.ran)
		}
		if len(*ended) != 0 {
			t.Fatalf("processes ended as well: %v", *ended)
		}
		f.terminate = errors.New("exit status 1")
		if _, err := end("logind-3", helperapi.Caller{}); code(err) != helperapi.CodeOpFailed {
			t.Fatalf("failed terminate: %v", err)
		}
	})

	t.Run("processes", func(t *testing.T) {
		sshLogind().use(t)
		ended := fakeEnd(t, nil)
		got, err := end("proc-4300-7000", helperapi.Caller{})
		if err != nil || got.User != "bob" || got.Port != 50001 {
			t.Fatalf("%v %+v", err, got)
		}
		if want := [][]sshProcRef{{{4300, 7000}, {4301, 7005}}}; !slices.EqualFunc(*ended, want, slices.Equal) {
			t.Fatalf("ended %v", *ended)
		}
	})

	t.Run("only what the list gives now", func(t *testing.T) {
		f := sshLogind()
		f.use(t)
		ended := fakeEnd(t, nil)
		for _, id := range []string{
			"proc-4300-7001", // another process with that pid
			"proc-4301-7005", // the process serving bob, not the connection's own
			"proc-4100-100",  // the listener
			"proc-4500-100",  // carol has not signed in
			"proc-4600-100",  // not root's
			"proc-4200-5000", // logind's session 3
			"proc-99999-1",
			"logind-5",  // closing
			"logind-c2", // cron's
			"logind-9",
		} {
			if _, err := end(id, helperapi.Caller{}); code(err) != helperapi.CodeSSHSessionNotFound {
				t.Errorf("%s: %v", id, err)
			}
		}
		if len(*ended) != 0 || slices.ContainsFunc(f.ran, func(r string) bool { return strings.HasPrefix(r, "terminate-session") }) {
			t.Fatalf("ended %v, loginctl %v", *ended, f.ran)
		}
	})

	t.Run("gone meanwhile", func(t *testing.T) {
		sshLogind().use(t)
		fakeEnd(t, errSSHGone)
		if _, err := end("proc-4700-9000", helperapi.Caller{}); code(err) != helperapi.CodeSSHSessionNotFound {
			t.Fatalf("%v", err)
		}
		fakeEnd(t, syscall.EPERM)
		if _, err := end("proc-4700-9000", helperapi.Caller{}); code(err) != helperapi.CodeOpFailed {
			t.Fatalf("%v", err)
		}
	})

	t.Run("the panel and the SSH server", func(t *testing.T) {
		self := os.Getpid()
		if self >= 4000 && self < 5000 {
			t.Skipf("the test runs as pid %d, among the fake ones", self)
		}
		f := sshLogind()
		f.use(t)
		ended := fakeEnd(t, nil)
		// The process calling the helper runs in alice's shell.
		writeProcesses(t, root, fakeProcess{pid: 4990, parent: 4202, name: "cairn-web", uid: 999})
		if _, err := end("logind-3", helperapi.Caller{PeerPID: 4990}); code(err) != helperapi.CodeSSHSessionProtected {
			t.Fatalf("the caller's session: %v", err)
		}
		// frank's session holds a second SSH server.
		if _, err := end("logind-7", helperapi.Caller{}); code(err) != helperapi.CodeSSHSessionProtected {
			t.Fatalf("a listener's session: %v", err)
		}
		// The helper itself runs under dave's connection.
		writeProcesses(t, root, fakeProcess{pid: self, parent: 4701, name: "cairn-helper"})
		if _, err := end("proc-4700-9000", helperapi.Caller{}); code(err) != helperapi.CodeSSHSessionProtected {
			t.Fatalf("the helper's connection: %v", err)
		}
		if len(*ended) != 0 || slices.ContainsFunc(f.ran, func(r string) bool { return strings.HasPrefix(r, "terminate-session") }) {
			t.Fatalf("ended %v, loginctl %v", *ended, f.ran)
		}
		// Other sessions end as before.
		if _, err := end("proc-4400-8000", helperapi.Caller{PeerPID: 4990}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSSHSessionRequests(t *testing.T) {
	for _, ok := range []string{"logind-3", "logind-c12", "proc-4300-7000", "proc-1-0"} {
		if err := (helperapi.SSHSessionEndRequest{ID: ok}).Validate(); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "3", "logind-", "logind-../3", "logind-3 4", "proc-0-1", "proc-12", "proc-1-x", "proc--1-1",
		"pid-1-1", "logind-" + strings.Repeat("a", 33), "proc-12345678901-1"} {
		if err := (helperapi.SSHSessionEndRequest{ID: bad}).Validate(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"", "127.0.0.1:41000", "[::1]:80"} {
		if err := (helperapi.SSHSessionsRequest{Client: ok}).Validate(); err != nil {
			t.Errorf("client %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"127.0.0.1", "localhost:80", "1.2.3.4:x"} {
		if err := (helperapi.SSHSessionsRequest{Client: bad}).Validate(); err == nil {
			t.Errorf("client %q accepted", bad)
		}
	}
}

// endSSHProcesses on real processes: only the process that started when
// it was found is signalled; one that ignores SIGTERM is killed.
func TestEndSSHProcessesPinned(t *testing.T) {
	start := func(args ...string) (*exec.Cmd, uint64) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...) //nolint:forbidigo,gosec // a process of the test's own to end
		if err := cmd.Start(); err != nil {
			t.Skipf("%s: %v", args[0], err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		started, ok := procStartTime("", strconv.Itoa(cmd.Process.Pid))
		if !ok {
			t.Fatal("no start time")
		}
		return cmd, started
	}
	exited := func(cmd *exec.Cmd, sig syscall.Signal) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != sig {
				t.Fatalf("exit %v, want %v", err, sig)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("still running")
		}
	}

	cmd, started := start("sleep", "60")
	pid := cmd.Process.Pid
	if err := endSSHProcesses("", []sshProcRef{{pid, started + 1}}, time.Second); !errors.Is(err, errSSHGone) {
		if errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EPERM) {
			t.Skipf("no pidfds here: %v", err)
		}
		t.Fatalf("another start time: %v", err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("signalled although its start time differs: %v", err)
	}
	if err := endSSHProcesses("", []sshProcRef{{pid, started}}, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	exited(cmd, syscall.SIGTERM)

	cmd, started = start("sh", "-c", "trap '' TERM; exec sleep 60")
	// Wait until sleep runs, SIGTERM ignored (bit 15 of SigIgn).
	for i := 0; ; i++ {
		data, _ := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/status")
		_, mask, _ := strings.Cut(string(data), "SigIgn:\t")
		if n, err := strconv.ParseUint(strings.TrimSpace(strings.SplitN(mask, "\n", 2)[0]), 16, 64); err == nil &&
			n&(1<<14) != 0 && strings.Contains(string(data), "Name:\tsleep") {
			break
		}
		if i == 100 {
			t.Fatalf("SIGTERM not ignored: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := endSSHProcesses("", []sshProcRef{{cmd.Process.Pid, started}}, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	exited(cmd, syscall.SIGKILL)

	if err := endSSHProcesses("", []sshProcRef{{pid, started}}, time.Second); !errors.Is(err, errSSHGone) {
		t.Fatalf("a process gone: %v", err)
	}
}
