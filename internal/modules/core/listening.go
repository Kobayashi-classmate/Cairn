// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
)

// Listening is what this process really listens on: the facts the
// status of the listen scope and the security check-up report, never the
// configuration's or the helper's word (a switch whose restart of
// cairn-web failed leaves the old listeners in place).
type Listening struct {
	// Addresses are the listeners' addresses.
	Addresses []string `json:"addresses"`
	// LocalOnly: every listener is on a loopback address.
	LocalOnly bool `json:"localOnly"`
	// Loopback: 127.0.0.1 is served (by a loopback or a wildcard
	// listener): a tunnel to it works now.
	Loopback bool `json:"loopback"`
}

// ListeningOf describes listener addresses.
func ListeningOf(addrs []net.Addr) Listening {
	out := Listening{Addresses: []string{}, LocalOnly: len(addrs) > 0}
	for _, a := range addrs {
		out.Addresses = append(out.Addresses, a.String())
		ap, err := netip.ParseAddrPort(a.String())
		if err != nil {
			out.LocalOnly = false
			continue
		}
		ip := ap.Addr().Unmap()
		switch {
		case ip.IsLoopback():
			if ip.Is4() {
				out.Loopback = true
			}
		case ip.IsUnspecified():
			out.LocalOnly, out.Loopback = false, true
		default:
			out.LocalOnly = false
		}
	}
	return out
}

// SetListening records what this process listens on, once its listeners
// are open (cmd/cairn-web).
func (m *Module) SetListening(addrs []net.Addr) {
	l := ListeningOf(addrs)
	m.listening.Store(&l)
}

// Listening is what this process listens on (nil: not known yet).
func (m *Module) Listening() *Listening { return m.listening.Load() }

// tunnelScope reports whether the panel was started reached through SSH
// tunnels (scope local, or a switch to it waiting): cmd/cairn-web sets it
// from the configuration it started with; a switch restarts cairn-web.
var tunnelScope atomic.Bool

// SetTunnelScope records whether the panel is reached through SSH
// tunnels (see addressKeys).
func SetTunnelScope(on bool) { tunnelScope.Store(on) }

// addressKeys are the address throttle keys of a credential check: the
// client's address. While the panel is reached through SSH tunnels every
// administrator comes from 127.0.0.1, and so may any process on this
// machine: a failure counted there would let any local user keep every
// administrator from signing in. Then a request whose connection comes
// from a loopback address without forwarding headers has no address key:
// the user and session keys stand, and the failed sign-in's log line is
// written all the same. Anywhere else, and for a request a proxy on this
// machine forwarded, the address counts as always.
func addressKeys(r *http.Request) []string {
	if tunnelScope.Load() && !api.Forwarded(r) {
		if a, err := netip.ParseAddr(api.PeerIP(r)); err == nil && a.Unmap().IsLoopback() {
			return nil
		}
	}
	return []string{auth.IPKey(api.ClientIP(r))}
}

// TunnelScope reports whether the panel is reached through SSH tunnels
// (SetTunnelScope).
func TunnelScope() bool { return tunnelScope.Load() }
