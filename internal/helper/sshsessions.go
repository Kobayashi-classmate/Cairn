// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// SSH sessions: who is signed in over SSH right now, and ending one.
//
// systemd-logind knows every session that went through PAM (sshd's PAM
// service is "sshd"): its ID, the user, the remote host, the terminal,
// when it began and its leader, the connection's own sshd process (the
// privileged one, which opened the session). Connections logind does not
// know (UsePAM no, no pam_systemd, no logind) are found among the
// processes: an sshd process of root holding an established TCP
// connection its parent does not hold (the connection's own process,
// never the listener), with a child that signed the user in. That child's
// title names the user and the terminals ("sshd: user@pts/0",
// "sshd-session: user@notty", "sshd: user" while it only forwards ports).
// The processes also give the client's address and port where logind only
// has a host, and the terminal where logind has none (sshd opens the PAM
// session before any terminal).
//
// A session's ID says where it was found: "logind-<id>", or
// "proc-<pid>-<start>" with the start time of the process, so that a pid
// used again never passes for the old connection. Ending takes only an ID
// the list gives at that moment: the sessions are listed again and the ID
// looked up there.

// sshConnNames are the programs of sshd's per-connection processes
// (sshd-session from OpenSSH 9.8 on).
var sshConnNames = []string{"sshd", "sshd-session"}

// clockTicks is USER_HZ, the unit of the start times in /proc/<pid>/stat:
// 100 on every architecture Cairn is built for.
const clockTicks = 100

// sshEndWait is how long the sshd process of an ended connection has to
// exit after SIGTERM before it is killed.
const sshEndWait = 5 * time.Second

// loginctl runs loginctl, with times in UTC so that they read the same
// whatever the system's time zone. Replaceable in tests.
var loginctl = func(ctx context.Context, args ...string) (string, error) {
	res, err := execx.Run(ctx, execx.Cmd{Name: "loginctl", Args: append([]string{"--no-pager", "--no-ask-password"}, args...),
		Timeout: 30 * time.Second, MaxOutput: 1 << 20, Env: []string{"TZ=UTC"}})
	return string(res.Stdout), err
}

// sshProc is an sshd process.
type sshProc struct {
	pid, parent int
	start       uint64 // clock ticks after boot
	root        bool   // runs as root (real and effective user)
	title       string
	sockets     []uint64
}

// sshConn is an SSH connection found among the processes.
type sshConn struct {
	pid   int // the connection's own sshd process
	start uint64
	// user and tty are from the title of the child that signed the user
	// in (signedIn: there is one).
	user, tty string
	signedIn  bool
	peer      netip.AddrPort
	// procs are the connection's sshd processes: its own and its children.
	procs []sshProcRef
	// locals are the local ends of the TCP connections they hold, and
	// remotes the other ends (a forwarded connection to the panel has
	// the panel's port there).
	locals  []netip.AddrPort
	remotes []netip.AddrPort
}

// sshProcRef is a process as it was found: its pid and start time.
type sshProcRef struct {
	pid   int
	start uint64
}

// sshScan is what the processes under root tell about SSH connections.
type sshScan struct {
	procs map[int]*sshProc
	conns []sshConn
	// listeners are the sshd processes of root that listen for
	// connections.
	listeners []int
	// boot is when the system started, in Unix seconds (0: not known).
	boot int64
}

// procStartTime reads when a process started, in clock ticks after boot:
// the 22nd field of /proc/<pid>/stat.
func procStartTime(root, pid string) (uint64, bool) {
	data, err := os.ReadFile(filepath.Join(root, "/proc", pid, "stat")) //nolint:gosec // G304: a /proc file of a numbered process.
	if err != nil {
		return 0, false
	}
	s := string(data)
	shut := strings.LastIndexByte(s, ')')
	if shut < 0 {
		return 0, false
	}
	f := strings.Fields(s[shut+1:])
	if len(f) < 20 {
		return 0, false
	}
	n, err := strconv.ParseUint(f[19], 10, 64)
	return n, err == nil
}

// procTitle reads a process's command line as far as its first NUL: sshd
// writes its title over its arguments ("sshd: user@pts/0") and pads the
// rest with NULs.
func procTitle(root, pid string) string {
	data, err := os.ReadFile(filepath.Join(root, "/proc", pid, "cmdline")) //nolint:gosec // G304: a /proc file of a numbered process.
	if err != nil {
		return ""
	}
	if i := bytes.IndexByte(data, 0); i >= 0 {
		data = data[:i]
	}
	return strings.TrimSpace(string(data))
}

// bootTime reads when the system started, in Unix seconds (btime in
// /proc/stat; 0: not known).
func bootTime(root string) int64 {
	data, err := os.ReadFile(filepath.Join(root, "/proc/stat")) //nolint:gosec // G304: a fixed /proc file.
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

var (
	sshTitlePrefixes = []string{"sshd: ", "sshd-session: "}
	// sshTTYList is the end of a title after the last "@": the
	// connection's terminals, or notty.
	sshTTYList = regexp.MustCompile(`^(notty|[a-z]+/?[0-9]+(,[a-z]+/?[0-9]+)*)$`)
)

// sshSignedIn reads the title of the sshd process that serves a signed-in
// user: "sshd: user@pts/0" (every terminal of the connection:
// "pts/0,pts/1"), "sshd: user@notty" without one, "sshd: user" while no
// session is open (port forwarding only). The titles of the others hold a
// bracket: "user [priv]", "user [preauth]", "[net]", "[listener] ...".
func sshSignedIn(title string) (user, tty string, ok bool) {
	rest := ""
	for _, p := range sshTitlePrefixes {
		if r, found := strings.CutPrefix(title, p); found {
			rest = r
			break
		}
	}
	if rest == "" || len(rest) > 256 || strings.ContainsAny(rest, "[] \t") || !utf8.ValidString(rest) ||
		strings.ContainsFunc(rest, unicode.IsControl) {
		return "", "", false
	}
	user = rest
	// A user name may hold an "@" itself (a domain account).
	if i := strings.LastIndexByte(rest, '@'); i > 0 && sshTTYList.MatchString(rest[i+1:]) {
		user, tty = rest[:i], rest[i+1:]
	}
	if tty == "notty" {
		tty = ""
	}
	return user, tty, true
}

// scanSSH reads the sshd processes and the SSH connections under root
// (prefix; "" for /).
func scanSSH(root string) sshScan {
	scan := sshScan{procs: map[int]*sshProc{}, boot: bootTime(root)}
	for _, pid := range procPIDs(root) {
		comm, parent := procStat(root, pid)
		if !slices.Contains(sshConnNames, comm) {
			continue
		}
		start, ok := procStartTime(root, pid)
		n, err := strconv.Atoi(pid)
		if !ok || err != nil {
			continue
		}
		pp, _ := strconv.Atoi(parent)
		scan.procs[n] = &sshProc{pid: n, parent: pp, start: start, root: procRunsAsRoot(root, pid),
			title: procTitle(root, pid), sockets: procSocketInodes(root, pid)}
	}
	established := map[uint64]netip.AddrPort{}
	locals := map[uint64]netip.AddrPort{}
	listening := map[uint64]bool{}
	for _, s := range procSockets(root, false) {
		switch {
		case s.inode == 0:
		case s.state == tcpListen:
			listening[s.inode] = true
		case s.state == tcpEstablished:
			established[s.inode] = s.remote
			locals[s.inode] = s.local
		}
	}
	pids := slices.Sorted(maps.Keys(scan.procs))
	for _, pid := range pids {
		p := scan.procs[pid]
		if !p.root {
			continue
		}
		i := slices.IndexFunc(p.sockets, func(i uint64) bool { _, ok := established[i]; return ok })
		// A process its parent passed the connection on to: the one
		// serving the user (which runs as root too when root signed in).
		inherited := false
		if parent := scan.procs[p.parent]; i >= 0 && parent != nil {
			inherited = slices.Contains(parent.sockets, p.sockets[i])
		}
		// A listener is never a connection, not even for the moment it
		// holds one it accepted; a process serving root that listens for
		// a forwarded port is not a listener.
		if slices.ContainsFunc(p.sockets, func(i uint64) bool { return listening[i] }) {
			if !inherited {
				scan.listeners = append(scan.listeners, pid)
			}
			continue
		}
		if i < 0 || inherited {
			continue
		}
		inode := p.sockets[i]
		c := sshConn{pid: pid, start: p.start, peer: established[inode], procs: []sshProcRef{{pid, p.start}}}
		held := slices.Clone(p.sockets)
		for _, cpid := range pids {
			child := scan.procs[cpid]
			if child.parent != pid {
				continue
			}
			c.procs = append(c.procs, sshProcRef{cpid, child.start})
			held = append(held, child.sockets...)
			if user, tty, ok := sshSignedIn(child.title); ok && !c.signedIn {
				c.user, c.tty, c.signedIn = user, tty, true
			}
		}
		for _, inode := range held {
			if l, ok := locals[inode]; ok {
				c.locals = append(c.locals, l)
				c.remotes = append(c.remotes, established[inode])
			}
		}
		scan.conns = append(scan.conns, c)
	}
	return scan
}

// started is when a process began, in Unix seconds (0: not known).
func (scan sshScan) started(start uint64) int64 {
	if scan.boot == 0 {
		return 0
	}
	return scan.boot + int64(start/clockTicks) //nolint:gosec // G115: clock ticks after boot are far below the limit.
}

// logindSession is a session of systemd-logind.
type logindSession struct {
	id, user, service, host, tty, state, scope string
	leader                                     int
	started                                    int64 // Unix seconds (0: not known)
}

// logindProps are the session properties read.
var logindProps = []string{"Id", "Name", "Service", "RemoteHost", "TTY", "Timestamp", "Leader", "State", "Scope"}

// logindID is a session ID of logind: the audit session's number, or "c"
// and a number for sessions without one.
var logindID = regexp.MustCompile(`^[a-z0-9]{1,32}$`)

// parseSessionIDs reads the session IDs of "loginctl list-sessions
// --no-legend": the first word of each line, the user's number after it.
func parseSessionIDs(out string) []string {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !logindID.MatchString(f[0]) || slices.Contains(ids, f[0]) {
			continue
		}
		if _, err := strconv.ParseUint(f[1], 10, 32); err == nil {
			ids = append(ids, f[0])
		}
	}
	return ids
}

// logindTime reads a time as loginctl prints it in UTC ("Tue 2026-12-01
// 09:00:00 UTC"); 0 when it does not read.
func logindTime(v string) int64 {
	if !strings.HasSuffix(v, " UTC") {
		return 0
	}
	t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", v)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// parseLogindSessions reads "loginctl show-session" of several sessions:
// a block of Key=value lines each, an empty line between blocks.
func parseLogindSessions(out string) []logindSession {
	var list []logindSession
	for _, block := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n\n") {
		var s logindSession
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				s.id = v
			case "Name":
				s.user = v
			case "Service":
				s.service = v
			case "RemoteHost":
				s.host = v
			case "TTY":
				s.tty = v
			case "State":
				s.state = v
			case "Scope":
				s.scope = v
			case "Leader":
				s.leader, _ = strconv.Atoi(v)
			case "Timestamp":
				s.started = logindTime(v)
			}
		}
		if logindID.MatchString(s.id) {
			list = append(list, s)
		}
	}
	return list
}

// logindSSH lists logind's sessions of sshd that are not closing (their
// connection is gone, only processes left behind are still there). Without
// logind, or when it does not answer, there are none: the processes are
// looked at alone.
func logindSSH(ctx context.Context) []logindSession {
	if !systemdRunning() {
		return nil
	}
	out, err := loginctl(ctx, "list-sessions", "--no-legend")
	if err != nil {
		return nil
	}
	ids := parseSessionIDs(out)
	if len(ids) == 0 {
		return nil
	}
	args := []string{"show-session"}
	for _, p := range logindProps {
		args = append(args, "--property="+p)
	}
	text, err := loginctl(ctx, append(args, ids...)...)
	if err != nil {
		// A session ended since it was listed, and loginctl stops at
		// the first it does not know: ask for each on its own.
		var b strings.Builder
		for _, id := range ids {
			if t, err := loginctl(ctx, append(slices.Clone(args), id)...); err == nil {
				b.WriteString(t + "\n\n")
			}
		}
		text = b.String()
	}
	var list []logindSession
	for _, s := range parseLogindSessions(text) {
		if s.service == "sshd" && s.state != "closing" {
			list = append(list, s)
		}
	}
	return list
}

// sshSession is a session as listed, with what ending it takes.
type sshSession struct {
	helperapi.SSHSession
	// logind is logind's session ID ("": found among the processes), scope
	// its unit.
	logind, scope string
	// procs are the connection's sshd processes, its own first (only the
	// leader when logind knows a session the processes do not show).
	procs []sshProcRef
}

// listSessions lists the SSH sessions. client is where the panel's client
// connects from (invalid: not known).
func (s *SSH) listSessions(ctx context.Context, scan sshScan, client netip.AddrPort) []sshSession {
	// logind's leader is the connection's own process, the one that opens
	// the PAM session; any of its sshd processes finds the connection.
	conns := map[int]int{}
	for i, c := range scan.conns {
		for _, p := range c.procs {
			conns[p.pid] = i
		}
	}
	listed := make([]bool, len(scan.conns))
	fill := func(se *sshSession, c sshConn) {
		se.procs = c.procs
		if c.peer.IsValid() {
			se.Address, se.Port = c.peer.Addr().String(), int(c.peer.Port())
		}
		if c.signedIn {
			se.TTY = c.tty
			if se.User == "" {
				se.User = c.user
			}
		}
		se.Tunnel = client.IsValid() && slices.Contains(c.locals, client)
	}
	var out []sshSession
	for _, l := range logindSSH(ctx) {
		se := sshSession{SSHSession: helperapi.SSHSession{ID: "logind-" + l.id, User: l.user, Address: l.host, TTY: l.tty,
			Started: l.started, PID: l.leader}, logind: l.id, scope: l.scope}
		if p := scan.procs[l.leader]; p != nil {
			se.procs = []sshProcRef{{p.pid, p.start}}
			if se.Started == 0 {
				se.Started = scan.started(p.start)
			}
		}
		if i, ok := conns[l.leader]; ok && !listed[i] {
			fill(&se, scan.conns[i])
			listed[i] = true
		}
		out = append(out, se)
	}
	for i, c := range scan.conns {
		if listed[i] || !c.signedIn {
			continue
		}
		se := sshSession{SSHSession: helperapi.SSHSession{ID: fmt.Sprintf("proc-%d-%d", c.pid, c.start), User: c.user,
			PID: c.pid, Started: scan.started(c.start)}}
		fill(&se, c)
		out = append(out, se)
	}
	slices.SortFunc(out, func(a, b sshSession) int {
		return cmp.Or(cmp.Compare(a.Started, b.Started), strings.Compare(a.ID, b.ID))
	})
	return out
}

func (s *SSH) sessions(ctx context.Context, _ helperapi.Caller, q helperapi.SSHSessionsRequest) (helperapi.SSHSessions, error) {
	var client netip.AddrPort
	if ap, err := netip.ParseAddrPort(q.Client); err == nil {
		client = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	}
	list := s.listSessions(ctx, scanSSH(s.Root), client)
	out := helperapi.SSHSessions{Sessions: make([]helperapi.SSHSession, 0, len(list))}
	for _, se := range list {
		out.Sessions = append(out.Sessions, se.SSHSession)
	}
	return out, nil
}

// descendsFrom reports whether the process pid is one of pids or runs
// under one of them.
func descendsFrom(root string, pid int, pids []int) bool {
	at := strconv.Itoa(pid)
	for range 64 {
		n, err := strconv.Atoi(at)
		if err != nil || n <= 0 {
			return false
		}
		if slices.Contains(pids, n) {
			return true
		}
		_, at = procStat(root, at)
	}
	return false
}

// inScope reports whether the process pid runs in the unit scope (logind's
// "session-3.scope"), by its control groups.
func inScope(root string, pid int, scope string) bool {
	data, err := os.ReadFile(filepath.Join(root, "/proc", strconv.Itoa(pid), "cgroup")) //nolint:gosec // G304: a /proc file of a numbered process.
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if parts := strings.SplitN(line, ":", 3); len(parts) == 3 && slices.Contains(strings.Split(parts[2], "/"), scope) {
			return true
		}
	}
	return false
}

// protected reports whether ending the session would also stop the panel
// (this helper, or the process that called it) or an SSH server's
// listener: ones started from the session's shell run in it.
func (se sshSession) protected(root string, scan sshScan, peer int) bool {
	keep := append([]int{os.Getpid()}, scan.listeners...)
	if peer > 0 {
		keep = append(keep, peer)
	}
	pids := make([]int, 0, len(se.procs)+1)
	pids = append(pids, se.PID)
	for _, p := range se.procs {
		pids = append(pids, p.pid)
	}
	for _, pid := range keep {
		if descendsFrom(root, pid, pids) || se.scope != "" && inScope(root, pid, se.scope) {
			return true
		}
	}
	return false
}

// errSSHGone: the process to end is gone, or another one has its pid.
var errSSHGone = errors.New("the SSH connection's process is gone")

// endSSHProcesses ends an SSH connection by its sshd processes, its own
// first: SIGTERM to that one, which sshd passes on to the process serving
// the user before it closes the PAM session and exits; SIGKILL to all of
// them if it has not exited after wait. Each is held by a pidfd once its
// start time checked out, so a pid used again since it was found is never
// signalled. Replaceable in tests.
var endSSHProcesses = func(root string, procs []sshProcRef, wait time.Duration) error {
	fds := make([]int, 0, len(procs))
	defer func() {
		for _, fd := range fds {
			if fd >= 0 {
				_ = unix.Close(fd)
			}
		}
	}()
	for i, p := range procs {
		fd, err := unix.PidfdOpen(p.pid, 0)
		if err == nil {
			if start, ok := procStartTime(root, strconv.Itoa(p.pid)); !ok || start != p.start {
				_ = unix.Close(fd)
				fd, err = -1, errSSHGone
			}
		}
		if err != nil {
			if i == 0 {
				if errors.Is(err, unix.ESRCH) {
					return errSSHGone
				}
				return err
			}
			// A child gone already needs nothing.
			fd = -1
		}
		fds = append(fds, fd)
	}
	if err := unix.PidfdSendSignal(fds[0], unix.SIGTERM, nil, 0); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return errSSHGone
		}
		return err
	}
	// A pidfd turns readable when its process exits.
	poll := []unix.PollFd{{Fd: int32(fds[0]), Events: unix.POLLIN}} //nolint:gosec // G115: a file descriptor.
	for deadline := time.Now().Add(wait); ; {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		n, err := unix.Poll(poll, int(left.Milliseconds())+1)
		if n > 0 {
			return nil
		}
		if err != nil && !errors.Is(err, unix.EINTR) {
			break
		}
	}
	for _, fd := range fds {
		if fd >= 0 {
			if err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
				return err
			}
		}
	}
	return nil
}

// endSession ends a session the list gives now: logind ends its scope,
// every process of the session with it; a connection found among the
// processes ends with its sshd processes.
func (s *SSH) endSession(ctx context.Context, c helperapi.Caller, q helperapi.SSHSessionEndRequest) (helperapi.SSHSession, error) {
	scan := scanSSH(s.Root)
	list := s.listSessions(ctx, scan, netip.AddrPort{})
	i := slices.IndexFunc(list, func(se sshSession) bool { return se.ID == q.ID })
	if i < 0 {
		return helperapi.SSHSession{}, sshErr(helperapi.CodeSSHSessionNotFound, nil)
	}
	se := list[i]
	if se.protected(s.Root, scan, c.PeerPID) {
		return helperapi.SSHSession{}, sshErr(helperapi.CodeSSHSessionProtected, nil)
	}
	switch {
	case se.logind != "":
		if _, err := loginctl(ctx, "terminate-session", se.logind); err != nil {
			return helperapi.SSHSession{}, sshErr(helperapi.CodeOpFailed, map[string]any{"detail": errDetail(err)})
		}
	case len(se.procs) > 0:
		if err := endSSHProcesses(s.Root, se.procs, sshEndWait); errors.Is(err, errSSHGone) {
			return helperapi.SSHSession{}, sshErr(helperapi.CodeSSHSessionNotFound, nil)
		} else if err != nil {
			return helperapi.SSHSession{}, sshErr(helperapi.CodeOpFailed, map[string]any{"detail": err.Error()})
		}
	default:
		return helperapi.SSHSession{}, sshErr(helperapi.CodeSSHSessionNotFound, nil)
	}
	if s.Log != nil {
		s.Log.Info("ended an SSH session", "session", se.ID, "user", se.User, "address", se.Address, "tty", se.TTY, "by", c.Username)
	}
	return se.SSHSession, nil
}
