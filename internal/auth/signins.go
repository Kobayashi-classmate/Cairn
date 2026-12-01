// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"net/netip"
	"time"
)

// SignInMemory is how far back the sign-ins of an account are compared
// with a new one: a sign-in from a network the account did not sign in
// from within it is announced as one from a new network.
const SignInMemory = 90 * 24 * time.Hour

// SignInNetwork is the network an address counts in when sign-ins are
// compared: the /24 of an IPv4 address and the /64 of an IPv6 one (the
// block one host or one subscriber line usually gets), so that a new
// address from the same line is not a new network. An IPv4 address mapped
// into IPv6 counts as IPv4. ok is false for what is not an IP address.
func SignInNetwork(addr string) (netip.Prefix, bool) {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return netip.Prefix{}, false
	}
	ip = ip.Unmap().WithZone("")
	bits := 64
	if ip.Is4() {
		bits = 24
	}
	p, err := ip.Prefix(bits)
	return p, err == nil
}
