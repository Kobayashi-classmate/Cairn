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
//     out; for a count or a duration the direction that is stricter
//     (Stricter), so that the page warns of a value weaker than the
//     default; a rule in PanelRules if it must fit another setting. A new
//     group gets a Group constant.
//  2. Its texts in both of the web UI's locales (settings.json):
//     settings.security.items.<name>.label and .hint, for a choice
//     .options.<option> for each option, for a count whose 0 means
//     something of its own (Zero) .zero, for a list Item (the check of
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
	defs := []Def{
		{Key: SessionIdle, Kind: KindDuration, Group: GroupSessions, Default: "7200", Min: 5 * minute, Max: day, Stricter: StricterLower},
		{Key: SessionAbsolute, Kind: KindDuration, Group: GroupSessions, Default: "43200", Min: hour, Max: 7 * day, Stricter: StricterLower},
		{Key: StepUpWindow, Kind: KindDuration, Group: GroupSessions, Default: "600", Min: minute, Max: hour, Stricter: StricterLower},
		// The step-up switch, in the kv row it had before the registry.
		{Key: StepUp, Kind: KindBool, Group: GroupSessions, Default: On},
		// Not the answer from before the setting ("plain"): the owner
		// decided that upgrades hide the panel at once (P2 plan 4.9).
		{Key: UnenteredResponse, Kind: KindEnum, Group: GroupAccess, Default: "nginx", Options: []string{"nginx", "plain", "close"}},
		// Trusted proxies: none, and the header unused.
		{Key: TrustedProxies, Kind: KindList, Group: GroupProxy, Default: "", Item: ProxyNetwork, MaxItems: MaxTrustedProxies},
		{Key: ClientIPHeader, Kind: KindEnum, Group: GroupProxy, Default: ClientIPHeaders[0], Options: ClientIPHeaders},
		// TLS 1.2 and up, as cairn-web accepted before the setting.
		{Key: TLSMinVersion, Kind: KindEnum, Group: GroupAccess, Default: TLSMinVersions[0], Options: TLSMinVersions},
	}
	defs = append(defs, policyDefs()...)
	return defs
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
		policyRules,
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

// Policies (S4): sign-in limits, account rules, API tokens, and the
// step-up switch. Every default is the behaviour from before the setting.

// StepUp switches re-authentication for sensitive operations (step-up)
// on or off. Its kv row is the one the switch had before the registry
// ("on"/"off"); a row with any other value is ignored, which means the
// default, on, as it did before.
const StepUp = "security.step_up"

// Sign-in limits (auth.Throttle): after SignInFreeFailures failures in a
// row, a key (an address, a user name, a session's step-up) waits
// SignInLockBase, doubling per further failure, up to its maximum.
const (
	GroupSignIn          = "signin"
	SignInFreeFailures   = "security.signin_free_failures"
	SignInLockBase       = "security.signin_lock_base"
	SignInLockMaxAddress = "security.signin_lock_max_address"
	SignInLockMaxUser    = "security.signin_lock_max_user"
)

// Accounts: two-step sign-in required (auth.SecondFactorPolicy), and the
// shortest password.
const (
	GroupAccounts = "accounts"
	// Require2FA is who must use two-step sign-in: Require2FAOff,
	// Require2FAAdmins or Require2FAAll.
	Require2FA = "security.require_2fa"
	// Require2FAGraceDays is how long an account the requirement covers
	// may go on without a second factor.
	Require2FAGraceDays = "security.require_2fa_grace_days"
	// PasswordMinLength is the shortest new password, in characters.
	PasswordMinLength = "security.password_min_length"
)

// Options of Require2FA.
const (
	Require2FAOff    = "off"
	Require2FAAdmins = "admins"
	Require2FAAll    = "all"
)

// PasswordFloor is the shortest password there ever is (auth.MinPasswordLen,
// which a test keeps equal): the lower bound of PasswordMinLength.
const PasswordFloor = 12

// API tokens (auth.TokenPolicy); 0 means no limit, or off.
const (
	GroupTokens = "tokens"
	// TokenMaxDays is the longest lifetime a new token may get.
	TokenMaxDays = "security.token_max_days"
	// TokenDefaultDays is the lifetime the page offers for a new token
	// (30 days, what it offered before; 0: never expires).
	TokenDefaultDays = "security.token_default_days"
	// TokenIdleDays: a token unused for this many days stops working.
	TokenIdleDays = "security.token_idle_days"
	// maxTokenDays is auth.MaxTokenLifeDays.
	maxTokenDays = 3650
)

func policyDefs() []Def {
	return []Def{
		// The weakest value each allows is still a real limit: at most 10
		// free failures, then waits of at least 30 seconds growing to at
		// least 15 minutes per address and 5 minutes per user name.
		{Key: SignInFreeFailures, Kind: KindInt, Group: GroupSignIn, Default: "5", Min: 3, Max: 10, Stricter: StricterLower},
		{Key: SignInLockBase, Kind: KindDuration, Group: GroupSignIn, Default: "60", Min: 30, Max: 10 * minute, Stricter: StricterHigher},
		{Key: SignInLockMaxAddress, Kind: KindDuration, Group: GroupSignIn, Default: "3600", Min: 15 * minute, Max: day, Stricter: StricterHigher},
		{Key: SignInLockMaxUser, Kind: KindDuration, Group: GroupSignIn, Default: "900", Min: 5 * minute, Max: day, Stricter: StricterHigher},
		{Key: Require2FA, Kind: KindEnum, Group: GroupAccounts, Default: Require2FAOff, Options: []string{Require2FAOff, Require2FAAdmins, Require2FAAll}},
		{Key: Require2FAGraceDays, Kind: KindInt, Group: GroupAccounts, Default: "7", Min: 0, Max: 30, Stricter: StricterLower},
		{Key: PasswordMinLength, Kind: KindInt, Group: GroupAccounts, Default: "12", Min: PasswordFloor, Max: 64, Stricter: StricterHigher},
		{Key: TokenMaxDays, Kind: KindInt, Group: GroupTokens, Default: "0", Min: 0, Max: maxTokenDays, Zero: true, Stricter: StricterLower},
		{Key: TokenDefaultDays, Kind: KindInt, Group: GroupTokens, Default: "30", Min: 0, Max: maxTokenDays, Zero: true, Stricter: StricterLower},
		{Key: TokenIdleDays, Kind: KindInt, Group: GroupTokens, Default: "0", Min: 0, Max: maxTokenDays, Zero: true, Stricter: StricterLower},
	}
}

// policyRules: a lock starts no longer than it may last at most, and with
// a longest token lifetime the offered one is a lifetime within it.
func policyRules(v Values) error {
	base := v.Duration(SignInLockBase)
	if base > v.Duration(SignInLockMaxAddress) {
		return &Error{Key: SignInLockBase, Rule: RuleConflict, Other: SignInLockMaxAddress}
	}
	if base > v.Duration(SignInLockMaxUser) {
		return &Error{Key: SignInLockBase, Rule: RuleConflict, Other: SignInLockMaxUser}
	}
	if most := v.Int(TokenMaxDays); most > 0 {
		if d := v.Int(TokenDefaultDays); d == 0 || d > most {
			return &Error{Key: TokenDefaultDays, Rule: RuleConflict, Other: TokenMaxDays}
		}
	}
	return nil
}
