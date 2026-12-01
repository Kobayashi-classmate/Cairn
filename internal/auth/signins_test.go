// SPDX-License-Identifier: AGPL-3.0-only

package auth

import "testing"

// Sign-ins are compared by network: the /24 of an IPv4 address, the /64 of
// an IPv6 one, an IPv4 address mapped into IPv6 as IPv4.
func TestSignInNetwork(t *testing.T) {
	for addr, want := range map[string]string{
		"198.51.100.7":         "198.51.100.0/24",
		"198.51.100.250":       "198.51.100.0/24",
		"198.51.101.7":         "198.51.101.0/24",
		"::ffff:198.51.100.7":  "198.51.100.0/24",
		"2001:db8:1:2::5":      "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
		"2001:db8:1:3::5":      "2001:db8:1:3::/64",
		"fe80::1%eth0":         "fe80::/64",
		"127.0.0.1":            "127.0.0.0/24",
	} {
		got, ok := SignInNetwork(addr)
		if !ok || got.String() != want {
			t.Errorf("%s: %v %v, want %s", addr, got, ok, want)
		}
	}
	for _, addr := range []string{"", "localhost", "198.51.100", "@"} {
		if got, ok := SignInNetwork(addr); ok {
			t.Errorf("%q: %v", addr, got)
		}
	}
}
