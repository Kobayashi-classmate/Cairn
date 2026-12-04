// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// The client's address. A request reaches the panel either directly, and
// then the client is the peer of the connection, or through a reverse
// proxy or CDN the administrator listed as trusted (the security settings
// trusted_proxies and client_ip_header), and then the proxy says in a
// header who its client was. Nothing else ever makes the panel read such a
// header: a client that talks to the panel directly writes whatever it
// likes into it.
//
// Every address-based protection asks ClientIP: sign-in throttling, the
// source addresses of API tokens, sign-in notices, the audit log, the log
// line intrusion prevention reads. Checks about the connection itself (who
// the firewall sees, what came from this machine) ask PeerIP.

// Proxy headers: the values of the client_ip_header setting, header names
// in lower case. X-Forwarded-For is a list every proxy appends the address
// it saw to; the others carry one address.
const (
	HeaderXForwardedFor  = "x-forwarded-for"
	HeaderXRealIP        = "x-real-ip"
	HeaderCFConnectingIP = "cf-connecting-ip"
	HeaderTrueClientIP   = "true-client-ip"
)

// ProxyHeaders are the headers a trusted proxy may name the client in.
var ProxyHeaders = []string{HeaderXForwardedFor, HeaderXRealIP, HeaderCFConnectingIP, HeaderTrueClientIP}

// forwardingHeaders are the headers by which a request says it came
// through a proxy (Forwarded), in canonical form; besides them, any
// header starting with one of forwardingPrefixes.
var forwardingHeaders = map[string]bool{
	"Forwarded": true, "Via": true, "X-Real-Ip": true, "True-Client-Ip": true, "X-Client-Ip": true,
	"X-Cluster-Client-Ip": true, "Fastly-Client-Ip": true, "X-Original-Forwarded-For": true,
	"X-Envoy-External-Address": true,
}

// forwardingPrefixes start headers that only proxies send: X-Forwarded-For,
// -Host, -Proto, -Port, -Server and the like, and Cloudflare's CF-*.
var forwardingPrefixes = []string{"X-Forwarded-", "Cf-"}

// maxForwardedEntries bounds the X-Forwarded-For entries looked at, from
// the right: no chain of trusted proxies is longer, and a client must not
// make the panel walk a header of a megabyte.
const maxForwardedEntries = 32

// Proxies is a trusted-proxy configuration; it does not change once made.
// A nil *Proxies trusts no one.
type Proxies struct {
	nets   []netip.Prefix
	header string
}

// NewProxies parses the trusted networks (addresses or CIDR networks, as
// the security setting stores them) and the header. No networks give nil:
// the peer is the client whatever the header says.
func NewProxies(networks []string, header string) (*Proxies, error) {
	if !slices.Contains(ProxyHeaders, header) {
		return nil, errors.New("api: unknown client address header " + header)
	}
	p := &Proxies{header: header}
	for _, s := range networks {
		if strings.Contains(s, "%") {
			return nil, errors.New("api: a zone in a proxy's address: " + s)
		}
		n, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil {
				return nil, errors.New("api: not an address or a network: " + s)
			}
			n = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		p.nets = append(p.nets, n.Masked())
	}
	if len(p.nets) == 0 {
		return nil, nil
	}
	return p, nil
}

// trusts reports whether a (canonical: unmapped, no zone) is a trusted
// proxy.
func (p *Proxies) trusts(a netip.Addr) bool {
	if p == nil {
		return false
	}
	for _, n := range p.nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

// Client is where a request comes from.
type Client struct {
	// Address is the client's address: the one every address-based
	// protection uses (ClientIP).
	Address string `json:"address"`
	// Peer is the address of the connection: the client, or the trusted
	// proxy that forwarded the request (PeerIP).
	Peer string `json:"peer"`
	// ViaProxy: the peer is a trusted proxy and Address came from its
	// header.
	ViaProxy bool `json:"viaProxy"`
	// Forwarded: the request carries forwarding headers (X-Forwarded-For
	// and the like) that were not used, because the peer is not a trusted
	// proxy. Behind a proxy that is not on the list, every client looks
	// like the proxy.
	Forwarded bool `json:"forwarded"`
}

// canonical is an address as the panel records it: an IPv4 address mapped
// into IPv6 as IPv4, without a zone.
func canonical(a netip.Addr) netip.Addr { return a.Unmap().WithZone("") }

// peerOf reads the request's peer. ok is false for a RemoteAddr that is
// not an IP address and port (a test, a unix socket), returned as it is.
func peerOf(r *http.Request) (netip.Addr, string, bool) {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		a := canonical(ap.Addr())
		return a, a.String(), true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, r.RemoteAddr, false
	}
	if a, err := netip.ParseAddr(host); err == nil {
		a = canonical(a)
		return a, a.String(), true
	}
	return netip.Addr{}, host, false
}

// forwarded reports whether r carries a forwarding header.
func forwarded(r *http.Request) bool {
	for name := range r.Header {
		name = http.CanonicalHeaderKey(name)
		if forwardingHeaders[name] {
			return true
		}
		for _, p := range forwardingPrefixes {
			if strings.HasPrefix(name, p) {
				return true
			}
		}
	}
	return false
}

// Forwarded reports whether the request carries a header by which a proxy
// says it forwarded it (Forwarded, Via, X-Forwarded-*, X-Real-IP, CF-*,
// True-Client-IP, X-Client-IP and others; see forwardingHeaders), trusted
// or not. A request with one did not
// come from a program on this machine that asks the panel directly.
func Forwarded(r *http.Request) bool { return forwarded(r) }

// parseEntry reads one address a proxy wrote: an IP address, or one with a
// port (1.2.3.4:5678, [2001:db8::1]:5678), which some proxies write.
func parseEntry(s string) (netip.Addr, bool) {
	if a, err := netip.ParseAddr(s); err == nil {
		return canonical(a), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return canonical(ap.Addr()), true
	}
	return netip.Addr{}, false
}

// fromForwardedFor walks X-Forwarded-For (all its lines, in order, as one
// comma-separated list) from the right, where the trusted proxies append:
// entries that are trusted proxies are skipped, and the first one that is
// not is the client. An entry that is not an address ends the walk: what
// stands left of it is the client's own text, so the result is the last
// trusted proxy passed (or nothing, when there was none). When every entry
// looked at is a trusted proxy, the leftmost of them is the result. At
// most maxForwardedEntries entries are looked at.
func (p *Proxies) fromForwardedFor(lines []string) (netip.Addr, bool) {
	var last netip.Addr
	found := false
	seen := 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		for {
			if seen == maxForwardedEntries {
				return last, found
			}
			seen++
			entry := line
			cut := strings.LastIndexByte(line, ',')
			if cut >= 0 {
				entry, line = line[cut+1:], line[:cut]
			}
			a, ok := parseEntry(strings.TrimSpace(entry))
			if !ok {
				return last, found
			}
			if !p.trusts(a) {
				return a, true
			}
			last, found = a, true
			if cut < 0 {
				break
			}
		}
	}
	return last, found
}

// resolve finds the request's client under p.
func (p *Proxies) resolve(r *http.Request) Client {
	peer, text, ok := peerOf(r)
	c := Client{Address: text, Peer: text}
	if !ok || !p.trusts(peer) {
		c.Forwarded = forwarded(r)
		return c
	}
	var (
		a     netip.Addr
		found bool
	)
	values := r.Header.Values(p.header)
	if p.header == HeaderXForwardedFor {
		a, found = p.fromForwardedFor(values)
	} else if len(values) > 0 {
		a, found = parseEntry(strings.TrimSpace(values[len(values)-1]))
	}
	if found {
		c.Address, c.ViaProxy = a.String(), true
	}
	return c
}

// ClientResolver finds the client of every request under the current
// trusted-proxy configuration, which may change while requests run (Set).
// The zero value trusts no one.
type ClientResolver struct {
	proxies atomic.Pointer[Proxies]
	// untrusted is when a signed-in request last carried forwarding
	// headers the panel did not use (Unix seconds; 0: not since the
	// start): a proxy in front that is not on the list (NoteForwarded).
	untrusted atomic.Int64
}

// NoteForwarded records that r, a request that passed authentication,
// came through a proxy the panel does not trust: it carries forwarding
// headers (Client.Forwarded) that were not used. Only the time is kept,
// never a header's value. Requests nobody signed in to are left out: any
// client can send such headers.
func (c *ClientResolver) NoteForwarded(r *http.Request) {
	if ClientOf(r).Forwarded {
		c.untrusted.Store(time.Now().Unix())
	}
}

// ForwardedSeen returns when NoteForwarded last found such a request (the
// zero time when it has not since the panel started).
func (c *ClientResolver) ForwardedSeen() time.Time {
	if t := c.untrusted.Load(); t > 0 {
		return time.Unix(t, 0)
	}
	return time.Time{}
}

// Set puts a configuration in force for the requests that arrive from now
// on; nil trusts no one.
func (c *ClientResolver) Set(p *Proxies) { c.proxies.Store(p) }

// Resolve finds the request's client under the configuration in force now.
func (c *ClientResolver) Resolve(r *http.Request) Client {
	return c.proxies.Load().resolve(r)
}

type clientKey struct{}

// Handler finds the client of every request once, before next sees it:
// ClientIP and everything else in the request asks the result, so one
// request has one client address however the configuration changes
// meanwhile. It goes in front of everything that asks, the entry gate
// included.
func (c *ClientResolver) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client := c.Resolve(r)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, client)))
	})
}

// ClientOf returns where the request comes from, as ClientResolver.Handler
// found it; outside such a handler, the peer (no proxy is trusted).
func ClientOf(r *http.Request) Client {
	if c, ok := r.Context().Value(clientKey{}).(Client); ok {
		return c
	}
	return (*Proxies)(nil).resolve(r)
}

// ClientIP returns the client's address: the peer of the connection, or,
// when the peer is a trusted proxy, the client that proxy names (see
// ClientResolver). It is canonical: an IPv4 address mapped into IPv6 as
// IPv4, without a zone.
func ClientIP(r *http.Request) string { return ClientOf(r).Address }

// PeerIP returns the address of the connection, whatever a proxy says:
// for what is about the connection rather than the person, such as the
// address the firewall sees.
func PeerIP(r *http.Request) string {
	_, text, _ := peerOf(r)
	return text
}
