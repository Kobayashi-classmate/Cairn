// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Entry is one line of the journal. Unit and UID are journald's own fields
// (_SYSTEMD_UNIT, _UID), taken from the writer's control group and
// credentials; Message is whatever the writer wrote.
type Entry struct {
	Unit    string
	UID     string
	Message string
	Time    time.Time
}

// Event is what a line means to the guard.
type Event struct {
	Source string
	// Failure: a failed sign-in, which counts against the address. The
	// rules report nothing else.
	Failure bool
	Addr    netip.Addr
	// Reason says what failed (password, invalid_user, not_allowed, or
	// the panel's reason; bans made by earlier versions may say
	// max_attempts); User is the name tried, cleaned for display.
	Reason string
	User   string
	Time   time.Time
}

// PanelUnit is the unit whose lines count as the panel's.
const PanelUnit = "cairn-web.service"

// SignInFailedMessage is the message of the panel's log line of a failed
// sign-in (core.FailedSignInMessage; a test in the modules keeps the two
// and the line's form in step).
const SignInFailedMessage = "sign-in failed"

// ProbeMessage is the message of the panel's log line of a request that
// got the answer for those who did not come through its entry path
// (core.ProbeMessage; kept in step like SignInFailedMessage). The line
// holds the address and nothing else: the path may be a guess at the
// entry, or the entry itself mistyped.
const ProbeMessage = "entry probe"

// userMax bounds a name kept with a ban.
const userMax = 64

var (
	// sshUnitName matches the units sshd runs in: its service (ssh on
	// Debian and Ubuntu, sshd elsewhere) and the instances a socket with
	// Accept=yes starts.
	sshUnitName = regexp.MustCompile(`^sshd?(@[^/]+)?\.service$`)

	// sshd writes the name the client sent as it is, spaces and all, and
	// the address and the port after it, last. The name takes everything
	// up to the last " from ", so one made to look like an address cannot
	// stand in for the real one.
	sshAttempt = regexp.MustCompile(`^(Accepted|Failed) (\S+) for (invalid user )?(.*) from (\S+) port [0-9]+ ssh2(?:: .*)?$`)
	sshInvalid = regexp.MustCompile(`^Invalid user (.*) from (\S+) port [0-9]+$`)
	// A user the configuration keeps out (AllowUsers, DenyUsers, a shell
	// that is not one): sshd treats the name as invalid from here on, but
	// writes no "Invalid user" line. What follows "because" is sshd's.
	sshNotAllowed = regexp.MustCompile(`^User (.*) from (\S+) not allowed because .*$`)

	// The panel's line as slog's TextHandler writes it: the address comes
	// before anything the client chose, and a value that held a quote
	// would be quoted with the quote escaped, so the head of the line is
	// the panel's own.
	panelFailed = regexp.MustCompile(`^(?:time=\S+ )?level=WARN msg="` + regexp.QuoteMeta(SignInFailedMessage) + `" remote=(\S+) reason=([a-z_]{1,32})(?: user=(.*))?$`)
	// The probe line ends with the address: nothing follows it.
	panelProbe = regexp.MustCompile(`^(?:time=\S+ )?level=WARN msg="` + regexp.QuoteMeta(ProbeMessage) + `" remote=(\S+)$`)
)

// sshCounted are the methods whose failures count. A failed public key
// does not: a client with several keys in its agent fails with each
// before the right one, at every sign-in.
//
// Nor does sshd's "maximum authentication attempts exceeded" line, once
// per connection that used up MaxAuthTries: it is the only line a client
// that offers nothing but keys writes at sshd's default LogLevel (the
// privilege-separation monitor logs a rejected key at VERBOSE), so
// counting it would ban a legitimate user whose agent holds more wrong
// keys than MaxAuthTries. A failed password has a line of its own every
// time (INFO whatever the count); a failed keyboard-interactive answer
// from the connection's MaxAuthTries/2-th such failure on.
var sshCounted = []string{"password", "keyboard-interactive"}

// Rules turns journal entries into events.
type Rules struct {
	// SSHUIDs are the users sshd logs as: root, and the unprivileged user
	// of its pre-authentication process.
	SSHUIDs []string
}

// Match reads one entry; ok is false for a line that means nothing to
// the guard.
func (r Rules) Match(e Entry) (Event, bool) {
	var (
		ev Event
		ok bool
	)
	switch {
	case e.Unit == PanelUnit:
		ev, ok = matchPanel(e.Message)
	case sshUnitName.MatchString(e.Unit) && slices.Contains(r.SSHUIDs, e.UID):
		// The user is checked too: where no PAM session moves a signed-in
		// user's processes out of sshd's unit, they would log from it.
		ev, ok = matchSSH(e.Message)
	}
	if !ok {
		return Event{}, false
	}
	ev.Time = e.Time
	return ev, true
}

func matchSSH(msg string) (Event, bool) {
	msg = strings.TrimSuffix(msg, " [preauth]")
	ev := Event{Source: SourceSSH}
	var addr string
	if m := sshAttempt.FindStringSubmatch(msg); m != nil {
		method := strings.TrimSuffix(m[2], "/pam")
		switch {
		case m[1] == "Accepted":
			// Nothing to count, and nothing to clear: see Engine.Handle.
			return Event{}, false
		case m[3] != "":
			// The connection's "Invalid user" or "not allowed" line
			// already counted.
			return Event{}, false
		case slices.Contains(sshCounted, method):
			ev.Failure, ev.Reason = true, "password"
		default:
			return Event{}, false
		}
		ev.User, addr = m[4], m[5]
	} else if m := sshInvalid.FindStringSubmatch(msg); m != nil {
		ev.Failure, ev.Reason, ev.User, addr = true, "invalid_user", m[1], m[2]
	} else if m := sshNotAllowed.FindStringSubmatch(msg); m != nil {
		ev.Failure, ev.Reason, ev.User, addr = true, "not_allowed", m[1], m[2]
	} else {
		return Event{}, false
	}
	return withAddr(ev, addr)
}

func matchPanel(msg string) (Event, bool) {
	if m := panelProbe.FindStringSubmatch(msg); m != nil {
		return withAddr(Event{Source: SourceProbe, Failure: true, Reason: "probe"}, m[1])
	}
	m := panelFailed.FindStringSubmatch(msg)
	if m == nil {
		return Event{}, false
	}
	user := m[3]
	if strings.HasPrefix(user, `"`) {
		if u, err := strconv.Unquote(user); err == nil {
			user = u
		}
	}
	return withAddr(Event{Source: SourcePanel, Failure: true, Reason: m[2], User: user}, m[1])
}

// withAddr completes an event with its address, which must be one: sshd
// and the panel write the client's address, never a name.
func withAddr(ev Event, addr string) (Event, bool) {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return Event{}, false
	}
	ev.Addr = a.WithZone("").Unmap()
	ev.User = cleanUser(ev.User)
	return ev, true
}

// cleanUser makes a name safe to store and show: cut short, with
// everything that does not print replaced.
func cleanUser(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == userMax {
			b.WriteString("...")
			break
		}
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// KeyOf is what an address is counted and banned as: itself for IPv4, its
// /64 for IPv6, the block one host usually gets (as the panel's own
// sign-in throttle counts).
func KeyOf(a netip.Addr) netip.Prefix {
	a = a.WithZone("").Unmap()
	if a.Is4() {
		return netip.PrefixFrom(a, 32)
	}
	return netip.PrefixFrom(a, 64).Masked()
}

// Bannable reports whether an address can be banned at all: not the
// host's own loopback traffic, nothing that is not a host's address, and
// no IPv6 link-local address: banned by /64 that would be fe80::/64,
// every neighbour on the link and the router with them.
func Bannable(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() {
		return false
	}
	return a.Is4() || !a.IsLinkLocalUnicast()
}
