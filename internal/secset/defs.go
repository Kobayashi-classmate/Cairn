// SPDX-License-Identifier: AGPL-3.0-only

package secset

import (
	"errors"
	"net/netip"
	"strings"
)

// The panel's security settings. Adding one takes exactly this:
//
//  1. Its definition here: a key constant ("security.<name>") and an entry
//     in PanelDefs with its kind, group, default (what the behaviour was
//     before, so that an upgrade changes nothing) and the range (Min/Max)
//     or Options no value outside of which can lock the administrator
//     out; a rule in PanelRules if it must fit another setting. A new
//     group gets a Group constant.
//  2. Its texts in both of the web UI's locales (settings.json):
//     settings.security.items.<name>.label and .hint, for a choice
//     .options.<option> for each option, for a list Item (the check of
//     one entry) and MaxItems, for a new group
//     settings.security.groups.<group>. TestEverySettingHasItsTexts
//     enforces them.
//  3. Reading it where it applies, through the registry (the panel's
//     core.Settings.Security(), or a value derived from it such as
//     core.Settings.Lifetimes()): never as a constant.
//
// Nothing else: the API, the settings page, the audit log, the
// notification, cairn security list and cairn security defaults take
// every setting from the registry.

// Groups, in the order the settings page shows them.
const (
	GroupSessions = "sessions"
)

// The access group: how the panel meets whoever reaches its port.
const (
	GroupAccess = "access"
	// UnenteredResponse is how the panel answers a request that did not
	// come through its secret entry path (internal/entry: Unentered).
	// Its options are entry.Styles, the default first.
	UnenteredResponse = "security.unentered_response"
)

// Keys.
const (
	// SessionIdle is how long a session lasts without a request.
	SessionIdle = "security.session_idle"
	// SessionAbsolute is the longest a sign-in lasts, however busy.
	SessionAbsolute = "security.session_absolute"
	// StepUpWindow is how long a re-authentication (step-up) lasts.
	StepUpWindow = "security.step_up_window"
)

// Bounds chosen so that no value locks the administrator out: a session
// always lasts long enough to change the setting back.
const (
	minute = 60
	hour   = 60 * minute
	day    = 24 * hour
)

// PanelDefs are the definitions of the panel's settings. The defaults are
// what the constants were before the settings existed.
func PanelDefs() []Def {
	return []Def{
		{Key: SessionIdle, Kind: KindDuration, Group: GroupSessions, Default: "7200", Min: 5 * minute, Max: day},
		{Key: SessionAbsolute, Kind: KindDuration, Group: GroupSessions, Default: "43200", Min: hour, Max: 7 * day},
		{Key: StepUpWindow, Kind: KindDuration, Group: GroupSessions, Default: "600", Min: minute, Max: hour},
		// Not the answer from before the setting ("plain"): the owner
		// decided that upgrades hide the panel at once (P2 plan 4.9).
		{Key: UnenteredResponse, Kind: KindEnum, Group: GroupAccess, Default: "nginx", Options: []string{"nginx", "plain", "close"}},
		// Trusted proxies: none, and the header unused.
		{Key: TrustedProxies, Kind: KindList, Group: GroupProxy, Default: "", Item: ProxyNetwork, MaxItems: MaxTrustedProxies},
		{Key: ClientIPHeader, Kind: KindEnum, Group: GroupProxy, Default: ClientIPHeaders[0], Options: ClientIPHeaders},
		// TLS 1.2 and up, as cairn-web accepted before the setting.
		{Key: TLSMinVersion, Kind: KindEnum, Group: GroupAccess, Default: TLSMinVersions[0], Options: TLSMinVersions},
	}
}

// The lowest TLS version the panel accepts (cmd/cairn-web: read for every
// handshake through tlsutil.WithMinVersion). Neither option can lock the
// administrator out for good: a browser that only speaks 1.2 is cut off
// by 1.3, and cairn security defaults tls_min_version on the console
// brings it back.
const TLSMinVersion = "security.tls_min_version"

// TLSMinVersions are the options of TLSMinVersion (tlsutil.MinVersion12
// and MinVersion13), the default first.
var TLSMinVersions = []string{"1.2", "1.3"}

// PanelRules are the conditions between the panel's settings.
func PanelRules() []Rule {
	return []Rule{
		// A session cannot be let idle for longer than it lasts at all.
		func(v Values) error {
			if v.Duration(SessionIdle) > v.Duration(SessionAbsolute) {
				return &Error{Key: SessionIdle, Rule: RuleConflict, Other: SessionAbsolute}
			}
			return nil
		},
	}
}

// Panel builds the panel's registry.
func Panel() *Registry { return Must(PanelDefs(), PanelRules()...) }

// Trusted proxies (api.ClientIP): who may tell the panel the client's
// address in a request header. With no proxy listed, no header is read.
const (
	GroupProxy = "proxy"
	// TrustedProxies are the addresses and networks of the reverse
	// proxies or CDNs in front of the panel.
	TrustedProxies = "security.trusted_proxies"
	// ClientIPHeader is the header such a proxy puts the client's address
	// in (ClientIPHeaders).
	ClientIPHeader = "security.client_ip_header"
	// MaxTrustedProxies bounds TrustedProxies.
	MaxTrustedProxies = 64
)

// ClientIPHeaders are the options of ClientIPHeader, header names in
// lower case: X-Forwarded-For (a list every proxy appends to), the others
// a single address. The first is the default.
var ClientIPHeaders = []string{"x-forwarded-for", "x-real-ip", "cf-connecting-ip", "true-client-ip"}

// The narrowest networks still too wide to trust: a proxy network of
// /7 or wider (IPv4) or /15 or wider (IPv6) holds a large part of the
// Internet, and trusting it trusts what any client there writes into the
// header. 0.0.0.0/0 and ::/0 are the extreme of it.
const (
	minProxyBits4 = 8
	minProxyBits6 = 16
)

// ProxyNetwork checks an entry of TrustedProxies, an address or a network
// in CIDR form (IPv4 or IPv6, no zone), and writes it the way the firewall
// writes sources: an address of an IPv4 network mapped into IPv6 as IPv4,
// the network masked (10.1.2.3/8 is 10.0.0.0/8), a single address without
// a prefix length. Networks wider than /8 (IPv4) or /16 (IPv6), and those
// that hold a whole 6to4, Teredo or NAT64 network, are refused with
// ErrTooWide.
func ProxyNetwork(s string) (string, error) {
	// A zone names an interface of the host that wrote it: nothing a
	// proxy's address is compared with.
	if strings.Contains(s, "%") {
		return "", errNotNetwork
	}
	var p netip.Prefix
	if a, err := netip.ParseAddr(s); err == nil {
		p = netip.PrefixFrom(a, a.BitLen())
	} else if p, err = netip.ParsePrefix(s); err != nil {
		return "", errNotNetwork
	}
	if p.Addr().Is4In6() {
		if p.Bits() < 96 {
			return "", ErrTooWide
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	p = p.Masked()
	if (p.Addr().Is4() && p.Bits() < minProxyBits4) || (p.Addr().Is6() && p.Bits() < minProxyBits6 && !uniqueLocal(p)) {
		return "", ErrTooWide
	}
	for _, t := range translated {
		if p.Bits() <= t.Bits() && p.Contains(t.Addr()) {
			return "", ErrTooWide
		}
	}
	if p.IsSingleIP() {
		return p.Addr().String(), nil
	}
	return p.String(), nil
}

var errNotNetwork = errors.New("secset: not an address or a network")

// uniqueLocal reports whether p lies within the IPv6 unique local
// addresses (fc00::/7), private like 10.0.0.0/8: they may be listed whole.
func uniqueLocal(p netip.Prefix) bool {
	ula := netip.MustParsePrefix("fc00::/7")
	return p.Bits() >= ula.Bits() && ula.Contains(p.Addr())
}

// translated are IPv6 networks that carry IPv4 hosts or tunnels anyone can
// send from: 6to4, Teredo, the NAT64 prefixes. A proxy entry that holds
// one of them whole trusts a large part of the Internet, however narrow
// its prefix looks; a single host inside one stays possible.
var translated = []netip.Prefix{
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
}
