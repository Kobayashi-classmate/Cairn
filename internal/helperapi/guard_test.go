// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
)

func TestGuardRequestsValidate(t *testing.T) {
	permanent := int(guard.Permanent / time.Second)
	src := guard.DefaultSource()
	with := func(f func(*GuardSettings)) GuardSettings {
		s := GuardSettings{Enabled: true, SSH: src, Panel: src}
		f(&s)
		return s
	}
	for _, c := range []struct {
		req  interface{ Validate() error }
		want string
	}{
		{with(func(*GuardSettings) {}), ""},
		{with(func(s *GuardSettings) { s.SSH.MaxFailures = guard.MinFailures }), ""},
		{with(func(s *GuardSettings) { s.SSH.MaxFailures = guard.MinFailures - 1 }), "ssh.max_failures:range"},
		{with(func(s *GuardSettings) { s.Panel.MaxFailures = guard.MaxFailures + 1 }), "panel.max_failures:range"},
		{with(func(s *GuardSettings) { s.SSH.WindowSeconds = 59 }), "ssh.window_seconds:range"},
		{with(func(s *GuardSettings) { s.SSH.WindowSeconds = 86401 }), "ssh.window_seconds:range"},
		{with(func(s *GuardSettings) { s.Panel.BanSeconds = 59 }), "panel.ban_seconds:range"},
		{with(func(s *GuardSettings) { s.Panel.BanSeconds = permanent }), ""},
		{with(func(s *GuardSettings) { s.Panel.BanSeconds = permanent + 1 }), "panel.ban_seconds:range"},
		{with(func(s *GuardSettings) { s.SSH.Scope = guard.ScopeAll }), ""},
		{with(func(s *GuardSettings) { s.SSH.Scope = "" }), "ssh.scope:oneof"},
		// A disabled source is held to the same limits.
		{with(func(s *GuardSettings) { s.SSH = guard.Source{} }), "ssh.max_failures:range"},

		{GuardStatusRequest{}, ""},
		{GuardStatusRequest{History: GuardMaxHistory}, ""},
		{GuardStatusRequest{History: GuardMaxHistory + 1}, "history:range"},
		{GuardStatusRequest{History: -1}, "history:range"},

		{GuardAllowRequest{Address: "198.51.100.7"}, ""},
		{GuardAllowRequest{Address: "198.51.100.0/24", Note: "office"}, ""},
		{GuardAllowRequest{Address: "2001:db8::/32", Note: "\u529e\u516c\u5ba4"}, ""},
		{GuardAllowRequest{Address: "example.com"}, "address:cidr"},
		{GuardAllowRequest{Address: " 198.51.100.7"}, "address:cidr"},
		{GuardAllowRequest{Address: "fe80::1%eth0"}, "address:cidr"},
		{GuardAllowRequest{Address: "198.51.100.7", Note: strings.Repeat("x", GuardNoteMax)}, ""},
		{GuardAllowRequest{Address: "198.51.100.7", Note: strings.Repeat("x", GuardNoteMax+1)}, "note:printable"},
		{GuardAllowRequest{Address: "198.51.100.7", Note: "a\nb"}, "note:printable"},
		{GuardAllowRequest{Address: "198.51.100.7", Note: "a\u202eb"}, "note:printable"},
		{GuardAllowRequest{Address: "198.51.100.7", Note: "a\xffb"}, "note:printable"},
		{GuardAllowDeleteRequest{Address: "198.51.100.0/24"}, ""},
		{GuardAllowDeleteRequest{Address: "nope"}, "address:cidr"},

		{GuardUnbanRequest{All: true}, ""},
		{GuardUnbanRequest{All: true, Set: GuardSetSSH}, ""},
		{GuardUnbanRequest{All: true, Address: "192.0.2.1"}, "address:unexpected"},
		{GuardUnbanRequest{Address: "192.0.2.1"}, ""},
		{GuardUnbanRequest{Address: "192.0.2.1/32", Set: GuardSetAll}, ""},
		{GuardUnbanRequest{Address: "2001:db8:1:2::/64", Set: GuardSetPanel}, ""},
		{GuardUnbanRequest{Address: "2001:db8:1:2::/48"}, "address:cidr"},
		{GuardUnbanRequest{Address: "192.0.2.0/24"}, "address:cidr"},
		{GuardUnbanRequest{Address: "127.0.0.1"}, "address:cidr"},
		{GuardUnbanRequest{}, "address:cidr"},
		{GuardUnbanRequest{Address: "192.0.2.1", Set: "exempt"}, "set:oneof"},

		{GuardBanRequest{Address: "192.0.2.1", Seconds: 3600}, ""},
		{GuardBanRequest{Address: "2001:db8::1", Seconds: permanent}, ""},
		{GuardBanRequest{Address: "192.0.2.1", Seconds: 59}, "seconds:range"},
		{GuardBanRequest{Address: "192.0.2.1", Seconds: permanent + 1}, "seconds:range"},
		{GuardBanRequest{Address: "192.0.2.0/24", Seconds: 3600}, "address:ip"},
		{GuardBanRequest{Address: "127.0.0.1", Seconds: 3600}, "address:ip"},
		{GuardBanRequest{Address: "::", Seconds: 3600}, "address:ip"},
		{GuardBanRequest{Address: "224.0.0.1", Seconds: 3600}, "address:ip"},
		{GuardBanRequest{Address: "fe80::1%eth0", Seconds: 3600}, "address:ip"},

		{GuardExemptRequest{Address: "192.0.2.1", Seconds: 1800}, ""},
		{GuardExemptRequest{Address: "127.0.0.1", Seconds: 1800}, ""},
		{GuardExemptRequest{Address: "192.0.2.1", Seconds: 119}, "seconds:range"},
		// Twice the renewal interval at least (review L3).
		{GuardExemptRequest{Address: "192.0.2.1", Seconds: 120}, ""},
		{GuardExemptRequest{Address: "192.0.2.1", Seconds: 86401}, "seconds:range"},
		{GuardExemptRequest{Address: "host", Seconds: 1800}, "address:ip"},
	} {
		if got := ruleOf(c.req.Validate()); got != c.want {
			t.Errorf("%+v: %q, want %q", c.req, got, c.want)
		}
	}
}

func TestGuardBanKey(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.1":          "192.0.2.1/32",
		"::ffff:192.0.2.1":   "192.0.2.1/32",
		"2001:db8:1:2::77":   "2001:db8:1:2::/64",
		"2001:db8:1:2::/64":  "2001:db8:1:2::/64",
		"2001:db8:1:2::1/64": "",
		"192.0.2.1/32":       "192.0.2.1/32",
		"192.0.2.1/31":       "",
		"::1":                "",
	} {
		p, ok := GuardBanKey(in)
		got := ""
		if ok {
			got = p.String()
		}
		if got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// The panel's trusted proxies are checked with the setting's own rules.
func TestGuardProxiesRequest(t *testing.T) {
	ok := GuardProxiesRequest{Proxies: []string{"10.1.2.3/8", "::ffff:192.0.2.10", "2001:db8::/32", "10.0.0.0/8"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := ok.Canonical(); strings.Join(got, " ") != "10.0.0.0/8 192.0.2.10 2001:db8::/32" {
		t.Fatalf("canonical %v", got)
	}
	if err := (GuardProxiesRequest{}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []GuardProxiesRequest{
		{Proxies: []string{"0.0.0.0/0"}},
		{Proxies: []string{"::/0"}},
		{Proxies: []string{"2002::/16"}},
		{Proxies: []string{"x"}},
		{Proxies: make([]string, 65)},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%v accepted", bad.Proxies)
		}
	}
}
