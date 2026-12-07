// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

var testRules = Rules{SSHUIDs: []string{"0", "105"}}

func sshEntry(msg string) Entry {
	return Entry{Unit: "ssh.service", UID: "0", Message: msg, Time: time.Unix(1000, 0)}
}

func panelEntry(msg string) Entry {
	return Entry{Unit: PanelUnit, UID: "998", Message: msg, Time: time.Unix(1000, 0)}
}

func TestMatchSSH(t *testing.T) {
	tests := []struct {
		msg     string
		ok      bool
		failure bool
		addr    string
		reason  string
		user    string
	}{
		{"Failed password for root from 203.0.113.7 port 51234 ssh2", true, true, "203.0.113.7", "password", "root"},
		{"Failed keyboard-interactive/pam for deploy from 2001:db8::5 port 40000 ssh2", true, true, "2001:db8::5", "password", "deploy"},
		{"Invalid user admin from 203.0.113.7 port 51234", true, true, "203.0.113.7", "invalid_user", "admin"},
		// The connection's "Invalid user" line already counted.
		{"Failed password for invalid user admin from 203.0.113.7 port 51234 ssh2", false, false, "", "", ""},
		// Not counted: a client offering only keys writes nothing else at
		// sshd's default level, and each failed password has its own line.
		{"error: maximum authentication attempts exceeded for root from 203.0.113.7 port 51234 ssh2 [preauth]", false, false, "", "", ""},
		{"error: maximum authentication attempts exceeded for invalid user x from 203.0.113.7 port 51234 ssh2 [preauth]", false, false, "", "", ""},
		// What sshd wrote for an acceptable key in the VMs.
		{"Postponed publickey for guardkey from 198.18.1.14 port 57313 ssh2 [preauth]", false, false, "", "", ""},
		// A client with several keys fails with each before the right one.
		{"Failed publickey for root from 203.0.113.7 port 51234 ssh2: ED25519 SHA256:abc", false, false, "", "", ""},
		{"Failed none for root from 203.0.113.7 port 51234 ssh2", false, false, "", "", ""},
		// A sign-in that worked is no event: it clears nothing.
		{"Accepted publickey for root from 203.0.113.7 port 51234 ssh2: ED25519 SHA256:abc", false, false, "", "", ""},
		{"Failed password for deploy from ::ffff:203.0.113.7 port 51234 ssh2", true, true, "203.0.113.7", "password", "deploy"},
		// Kept out by AllowUsers and the like: no "Invalid user" line.
		{"User git from 203.0.113.7 not allowed because not listed in AllowUsers", true, true, "203.0.113.7", "not_allowed", "git"},
		{"User x from 198.51.100.1 not allowed because y from 203.0.113.7 not allowed because shell /bin/false does not exist", true, true, "203.0.113.7", "not_allowed", "x from 198.51.100.1 not allowed because y"},
		// With UseDNS sshd writes a name here: not counted.
		{"User git from host.example.org not allowed because not listed in AllowUsers", false, false, "", "", ""},
		// A name made to look like the end of the line: the last
		// " from " is sshd's.
		{"Invalid user x from 198.51.100.1 port 1 from 203.0.113.7 port 51234", true, true, "203.0.113.7", "invalid_user", "x from 198.51.100.1 port 1"},
		{"Failed password for a from 198.51.100.1 port 22 ssh2 from 203.0.113.7 port 51234 ssh2", true, true, "203.0.113.7", "password", "a from 198.51.100.1 port 22 ssh2"},
		// Not an address where the address stands.
		{"Invalid user admin from example.org port 51234", false, false, "", "", ""},
		{"Connection closed by authenticating user root 203.0.113.7 port 51234 [preauth]", false, false, "", "", ""},
		{"Disconnected from invalid user admin 203.0.113.7 port 51234 [preauth]", false, false, "", "", ""},
		{"pam_unix(sshd:auth): authentication failure; logname= uid=0 euid=0 tty=ssh ruser= rhost=203.0.113.7  user=root", false, false, "", "", ""},
		{"", false, false, "", "", ""},
	}
	for _, tc := range tests {
		ev, ok := testRules.Match(sshEntry(tc.msg))
		if ok != tc.ok {
			t.Errorf("%q: matched %v, want %v", tc.msg, ok, tc.ok)
			continue
		}
		if !ok {
			continue
		}
		if ev.Source != SourceSSH || ev.Failure != tc.failure || ev.Addr != netip.MustParseAddr(tc.addr) || ev.Reason != tc.reason || ev.User != tc.user {
			t.Errorf("%q: got %+v", tc.msg, ev)
		}
		if !ev.Time.Equal(time.Unix(1000, 0)) {
			t.Errorf("%q: time %v", tc.msg, ev.Time)
		}
	}
}

// Only journald's own fields say a line is sshd's: the unit and the user.
func TestMatchSSHOrigin(t *testing.T) {
	const msg = "Failed password for root from 203.0.113.7 port 51234 ssh2"
	for _, tc := range []struct {
		unit, uid string
		ok        bool
	}{
		{"ssh.service", "0", true},
		{"sshd.service", "0", true},
		{"sshd.service", "105", true},
		{"ssh@12-10.0.0.1:22-203.0.113.7:51234.service", "0", true},
		{"sshd@3.service", "0", true},
		// A user's process left in sshd's unit.
		{"ssh.service", "1000", false},
		// Other units, whatever name they log under.
		{"user@1000.service", "0", false},
		{"php8.4-fpm.service", "33", false},
		{"sshd.service.evil.service", "0", false},
		{"ssh.socket", "0", false},
		{"", "0", false},
	} {
		if _, ok := testRules.Match(Entry{Unit: tc.unit, UID: tc.uid, Message: msg}); ok != tc.ok {
			t.Errorf("unit %q uid %q: matched %v, want %v", tc.unit, tc.uid, ok, tc.ok)
		}
	}
}

func TestMatchPanel(t *testing.T) {
	tests := []struct {
		msg    string
		ok     bool
		addr   string
		reason string
		user   string
	}{
		{`time=2026-12-03T10:00:00.000+08:00 level=WARN msg="sign-in failed" remote=203.0.113.7 reason=credentials user=admin`, true, "203.0.113.7", "credentials", "admin"},
		{`level=WARN msg="sign-in failed" remote=2001:db8::5 reason=code user=admin`, true, "2001:db8::5", "code", "admin"},
		{`time=x level=WARN msg="sign-in failed" remote=203.0.113.7 reason=locked user="a b"`, true, "203.0.113.7", "locked", "a b"},
		{`time=x level=WARN msg="sign-in failed" remote=203.0.113.7 reason=basic user=""`, true, "203.0.113.7", "basic", ""},
		{`time=x level=WARN msg="sign-in failed" remote=203.0.113.7 reason=basic`, true, "203.0.113.7", "basic", ""},
		// A name that repeats the line: only the head is read.
		{`time=x level=WARN msg="sign-in failed" remote=203.0.113.7 reason=credentials user="x remote=198.51.100.1 reason=credentials"`, true, "203.0.113.7", "credentials", "x remote=198.51.100.1 reason=credentials"},
		// The same text inside another line's quoted value has its quotes
		// escaped, and is not at the head.
		{`time=x level=INFO msg=request path="/x level=WARN msg=\"sign-in failed\" remote=198.51.100.1 reason=credentials"`, false, "", "", ""},
		{`time=x level=WARN msg="something else" note="level=WARN msg=\"sign-in failed\" remote=198.51.100.1 reason=credentials"`, false, "", "", ""},
		{`time=x level=INFO msg="sign-in failed" remote=203.0.113.7 reason=credentials user=admin`, false, "", "", ""},
		{`time=x level=WARN msg="sign-in failed" remote=localhost reason=credentials user=admin`, false, "", "", ""},
		{`time=x level=WARN msg="sign-in failed" remote="203.0.113.7 x" reason=credentials user=admin`, false, "", "", ""},
	}
	for _, tc := range tests {
		ev, ok := testRules.Match(panelEntry(tc.msg))
		if ok != tc.ok {
			t.Errorf("%q: matched %v, want %v", tc.msg, ok, tc.ok)
			continue
		}
		if !ok {
			continue
		}
		if ev.Source != SourcePanel || !ev.Failure || ev.Addr != netip.MustParseAddr(tc.addr) || ev.Reason != tc.reason || ev.User != tc.user {
			t.Errorf("%q: got %+v", tc.msg, ev)
		}
	}
	// The panel's line from any other unit means nothing.
	if _, ok := testRules.Match(Entry{Unit: "evil.service", UID: "0", Message: tests[0].msg}); ok {
		t.Error("the panel's line matched from another unit")
	}
	// Nor does sshd's line from the panel's unit.
	if _, ok := testRules.Match(panelEntry("Failed password for root from 203.0.113.7 port 51234 ssh2")); ok {
		t.Error("sshd's line matched from the panel's unit")
	}
}

func TestCleanUser(t *testing.T) {
	if got := cleanUser("a\x1b[31m\nb\x00"); got != "a?[31m?b?" {
		t.Errorf("control characters: %q", got)
	}
	long := cleanUser(strings.Repeat("é", 200))
	if long != strings.Repeat("é", userMax)+"..." {
		t.Errorf("long name: %d runes", len([]rune(long)))
	}
	if got := cleanUser("ok \xff"); got != "ok ?" {
		t.Errorf("invalid UTF-8: %q", got)
	}
}

func TestKeyOf(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":         "203.0.113.7/32",
		"::ffff:203.0.113.7":  "203.0.113.7/32",
		"2001:db8:1:2:3:4::5": "2001:db8:1:2::/64",
		"fe80::1%eth0":        "fe80::/64",
	} {
		if got := KeyOf(netip.MustParseAddr(in)).String(); got != want {
			t.Errorf("KeyOf(%s) = %s, want %s", in, got, want)
		}
	}
	for _, a := range []string{"127.0.0.1", "::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "fe80::1", "febf::1", "::ffff:127.0.0.1"} {
		if Bannable(netip.MustParseAddr(a)) {
			t.Errorf("%s is bannable", a)
		}
	}
	for _, a := range []string{"10.0.0.1", "169.254.1.1", "fc00::1", "fec0::1"} {
		if !Bannable(netip.MustParseAddr(a)) {
			t.Errorf("%s is not bannable", a)
		}
	}
}

func FuzzMatch(f *testing.F) {
	f.Add("Failed password for root from 203.0.113.7 port 51234 ssh2")
	f.Add("Invalid user x from 203.0.113.7 port 1")
	f.Add(`level=WARN msg="sign-in failed" remote=203.0.113.7 reason=credentials user="a b"`)
	f.Add(`level=WARN msg="entry probe" remote=203.0.113.7`)
	f.Add(`level=WARN msg="sign-in failed" remote=203.0.113.7 reason=token user=""`)
	f.Fuzz(func(t *testing.T, msg string) {
		for _, e := range []Entry{sshEntry(msg), panelEntry(msg)} {
			ev, ok := testRules.Match(e)
			if !ok {
				continue
			}
			if !ev.Addr.IsValid() || ev.Addr.Zone() != "" || ev.Addr.Is4In6() {
				t.Fatalf("%q: address %v", msg, ev.Addr)
			}
			if len([]rune(ev.User)) > userMax+3 {
				t.Fatalf("%q: user of %d runes", msg, len([]rune(ev.User)))
			}
		}
	})
}
