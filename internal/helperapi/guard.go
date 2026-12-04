// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// Intrusion prevention (internal/guard): a daemon of its own
// (cairn-guard.service) counts failed sign-ins to SSH and the panel and
// blocks the addresses that fail too often. The helper keeps the settings
// an administrator makes, writes the daemon's configuration from them, the
// firewall's trusted addresses and the SSH and panel ports, and passes the
// requests that act on bans to the daemon.
const (
	ActionGuardStatus      = "guard.status"       // synchronous
	ActionGuardSettings    = "guard.settings"     // synchronous: switch it on or off, the sources' settings
	ActionGuardAllowAdd    = "guard.allow.add"    // synchronous: an address or network never banned
	ActionGuardAllowDelete = "guard.allow.delete" // synchronous
	ActionGuardUnban       = "guard.unban"        // synchronous: one ban, or every ban
	ActionGuardBan         = "guard.ban"          // synchronous: ban an address by hand
	ActionGuardExempt      = "guard.exempt"       // synchronous: keep an address able to reach the panel for a while
	// ActionGuardExemptTunnels keeps the clients of the SSH tunnels to the
	// panel able to reach SSH for a while; only while the panel listens on
	// this machine only (GuardExemptTunnelsRequest).
	ActionGuardExemptTunnels = "guard.exempt_tunnels" // synchronous
	// ActionGuardProxies tells the helper the panel's trusted proxies
	// (the security setting security.trusted_proxies), which are never
	// banned: cairn-web sends them when it starts, when the setting
	// changes and whenever the status shows the helper's copy differs.
	ActionGuardProxies = "guard.proxies" // synchronous
)

// GuardOriginTunnel: an entry of the guard's own list the helper added
// when a switch of the panel to this machine only was confirmed through an
// SSH tunnel: the address that tunnel came from (GuardAllow.Origin).
// Switching the panel back to all addresses removes such entries.
const GuardOriginTunnel = "tunnel"

// CodeGuardTunnelBan: the address is where an SSH tunnel to the panel
// comes from while the panel listens on this machine only: banning it
// would cut the panel off ("address").
const CodeGuardTunnelBan = "guard.tunnel_ban"

// GuardExemptTunnelsRequest has the helper keep the client addresses of
// the SSH connections that carry a tunnel to the panel able to reach the
// SSH ports for Seconds, whatever they are banned in. The web process asks
// it on an administrator's requests while the panel listens on this
// machine only, instead of the panel exemption (GuardExemptRequest),
// which is useless then: nothing outside reaches the panel's port. It
// names no address: the helper reads the tunnels' clients itself, so the
// web process cannot exempt anyone else.
type GuardExemptTunnelsRequest struct {
	Seconds int `json:"seconds"`
}

// Validate implements the helper's request validation hook.
func (r GuardExemptTunnelsRequest) Validate() error {
	if d := time.Duration(r.Seconds) * time.Second; d < guard.MinExempt || d > guard.MaxExempt {
		return guardRange("seconds", int(guard.MinExempt/time.Second), int(guard.MaxExempt/time.Second))
	}
	return nil
}

// GuardExemptTunnels answers it: the addresses exempt now.
type GuardExemptTunnels struct {
	Addresses []string `json:"addresses"`
}

// Guard error codes.
const (
	// CodeGuardNotRunning: the daemon does not answer (it is off, or not
	// started yet).
	CodeGuardNotRunning = "guard.not_running"
	// CodeGuardDisabled: intrusion prevention is switched off.
	CodeGuardDisabled = "guard.disabled"
	// CodeGuardAddress: not an address that can be banned (loopback, a
	// multicast address and the like).
	CodeGuardAddress = "guard.address"
	// CodeGuardAllowed: the address is on a list of those never banned
	// (the firewall's trusted addresses or the guard's own list).
	CodeGuardAllowed = "guard.allowed"
	// CodeGuardDuration: the time is out of range.
	CodeGuardDuration = "guard.duration"
	// CodeGuardNotBanned: there is no such ban (any more).
	CodeGuardNotBanned = "guard.not_banned"
	// CodeGuardSelfBan: the address is the caller's own.
	CodeGuardSelfBan = "guard.self_ban"
	// CodeGuardAllowExists and CodeGuardAllowNotFound: the entry of the
	// guard's list is there already, or not there.
	CodeGuardAllowExists   = "guard.allow_exists"
	CodeGuardAllowNotFound = "guard.allow_not_found"
	// CodeGuardAllowFull: the list holds GuardMaxAllow entries, or with
	// the firewall's trusted addresses more than the daemon takes.
	CodeGuardAllowFull = "guard.allow_full"
	// CodeGuardFailed: the configuration could not be applied, or the
	// daemon failed ("detail").
	CodeGuardFailed = "guard.failed"
)

// Limits.
const (
	// GuardMaxAllow is how many entries the guard's own list holds.
	GuardMaxAllow = 256
	// GuardMaxHistory is the most ended bans a status returns.
	GuardMaxHistory = 10000
	// GuardNoteMax is the length of an entry's note, in characters.
	GuardNoteMax = 64
)

// Where an entry of the guard's own list came from (GuardAllow.Origin).
const (
	GuardOriginInstall = "install" // the SSH client the installer ran from
	GuardOriginPanel   = "panel"   // added in the panel
	GuardOriginCLI     = "cli"     // added on the command line, as root
)

// Where an address never banned comes from (GuardAllowed.From).
const (
	GuardFromGuard    = "guard"    // the guard's own list
	GuardFromFirewall = "firewall" // a trusted address of the firewall
	GuardFromProxy    = "proxy"    // a trusted proxy of the panel (Settings › Security)
)

// GuardAllow is an entry of the guard's own list of addresses and
// networks that are never banned.
type GuardAllow struct {
	Address string `json:"address"`
	Note    string `json:"note,omitempty"`
	Origin  string `json:"origin"`
	// Added is when it was added (Unix seconds).
	Added int64 `json:"added"`
}

// GuardAllowed is an address or network the daemon never bans, and where
// it comes from.
type GuardAllowed struct {
	Address string `json:"address"`
	From    string `json:"from"`
	Note    string `json:"note,omitempty"`
}

// GuardSettings are the settings an administrator makes: the switch, the
// settings of the sources (failures, window, ban time, scope) and the
// tuning. A status always has Probe and Tuning; a change without them (a
// client from before they existed) keeps what is stored.
type GuardSettings struct {
	Enabled bool          `json:"enabled"`
	SSH     guard.Source  `json:"ssh"`
	Panel   guard.Source  `json:"panel"`
	Probe   *guard.Source `json:"probe,omitempty"`
	Tuning  *guard.Tuning `json:"tuning,omitempty"`
}

// Validate implements the helper's request validation hook.
func (s GuardSettings) Validate() error {
	if err := validGuardSource("ssh", s.SSH); err != nil {
		return err
	}
	if err := validGuardSource("panel", s.Panel); err != nil {
		return err
	}
	if s.Probe != nil {
		if err := validGuardSource("probe", *s.Probe); err != nil {
			return err
		}
	}
	if s.Tuning != nil {
		// Every field given: zero is no value here.
		var te *guard.TuningError
		if err := s.Tuning.Check(true); errors.As(err, &te) {
			return guardRange("tuning."+te.Field, te.Min, te.Max)
		} else if err != nil {
			return invalid("tuning", "range")
		}
	}
	return nil
}

func guardRange(field string, lo, hi int) error {
	return &Error{Code: "validation.invalid", Params: map[string]any{"field": field, "rule": "range", "min": lo, "max": hi}}
}

// validGuardSource checks a source's settings against the limits the
// daemon holds them to (guard.Config.Validate).
func validGuardSource(name string, s guard.Source) error {
	if s.MaxFailures < guard.MinFailures || s.MaxFailures > guard.MaxFailures {
		return guardRange(name+".max_failures", guard.MinFailures, guard.MaxFailures)
	}
	if w := s.Window(); w < guard.MinWindow || w > guard.MaxWindow {
		return guardRange(name+".window_seconds", int(guard.MinWindow/time.Second), int(guard.MaxWindow/time.Second))
	}
	if b := s.Ban(); b < guard.MinBan || b > guard.Permanent {
		return guardRange(name+".ban_seconds", int(guard.MinBan/time.Second), int(guard.Permanent/time.Second))
	}
	if s.Scope != guard.ScopePorts && s.Scope != guard.ScopeAll {
		return invalid(name+".scope", "oneof")
	}
	return guard.Config{Sources: map[string]guard.Source{name: s}}.Validate()
}

// GuardStatus describes intrusion prevention.
type GuardStatus struct {
	GuardSettings
	// Configured reports that the settings were ever saved: an install
	// upgraded from a version without intrusion prevention has none, and
	// stays off until an administrator switches it on.
	Configured bool `json:"configured"`
	// Own is the guard's own list; Allow every address never banned, the
	// firewall's trusted addresses included.
	Own   []GuardAllow   `json:"own"`
	Allow []GuardAllowed `json:"allow"`
	// Proxies is the panel's trusted proxies as the helper last heard of
	// them (ActionGuardProxies); Allow has them too, from "proxy".
	Proxies []string `json:"proxies"`
	// SSHPorts and PanelPorts are the ports a ban of that service closes.
	SSHPorts   []int `json:"sshPorts"`
	PanelPorts []int `json:"panelPorts"`
	// Systemd reports whether the system runs systemd; Active whether
	// cairn-guard.service is active.
	Systemd bool `json:"systemd"`
	Active  bool `json:"active"`
	// Running reports that the daemon answered; Daemon is its state then:
	// the bans, the ended ones, the exempt addresses and whether its
	// nftables table is loaded.
	Running bool          `json:"running"`
	Daemon  *guard.Status `json:"daemon,omitempty"`
}

// GuardStatusRequest asks for the status with up to History ended bans
// (0: the daemon's default).
type GuardStatusRequest struct {
	History int `json:"history,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r GuardStatusRequest) Validate() error {
	if r.History < 0 || r.History > GuardMaxHistory {
		return guardRange("history", 0, GuardMaxHistory)
	}
	return nil
}

// GuardAllowRequest adds an address or network (CIDR) to the guard's own
// list, with a short note.
type GuardAllowRequest struct {
	Address string `json:"address"`
	Note    string `json:"note,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r GuardAllowRequest) Validate() error {
	if _, err := guard.ParseAllow(r.Address); err != nil || strings.TrimSpace(r.Address) != r.Address {
		return invalid("address", "cidr")
	}
	if !ValidGuardNote(r.Note) {
		return invalid("note", "printable")
	}
	return nil
}

// ValidGuardNote reports whether s can be a note of the guard's list: at
// most GuardNoteMax characters of one printable line, without the quotes
// and backslashes no note in the panel has.
func ValidGuardNote(s string) bool {
	return utf8.ValidString(s) && validNote(s) && utf8.RuneCountInString(s) <= GuardNoteMax &&
		strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) && r != ' ' }) < 0
}

// GuardAllowDeleteRequest removes the entry of the guard's own list for
// an address or network.
type GuardAllowDeleteRequest struct {
	Address string `json:"address"`
}

// Validate implements the helper's request validation hook.
func (r GuardAllowDeleteRequest) Validate() error {
	if _, err := guard.ParseAllow(r.Address); err != nil {
		return invalid("address", "cidr")
	}
	return nil
}

// Sets a ban is in (GuardUnbanRequest.Set): every port, or a service's.
const (
	GuardSetAll   = guard.SetAll
	GuardSetSSH   = guard.SourceSSH
	GuardSetPanel = guard.SourcePanel
)

// GuardUnbanRequest lifts the ban of Address in Set ("" for every set),
// or with All every ban there is.
type GuardUnbanRequest struct {
	Set     string `json:"set,omitempty"`
	Address string `json:"address,omitempty"`
	All     bool   `json:"all,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r GuardUnbanRequest) Validate() error {
	switch r.Set {
	case "", GuardSetAll, GuardSetSSH, GuardSetPanel:
	default:
		return invalid("set", "oneof")
	}
	if r.All {
		if r.Address != "" {
			return invalid("address", "unexpected")
		}
		return nil
	}
	if _, ok := GuardBanKey(r.Address); !ok {
		return invalid("address", "cidr")
	}
	return nil
}

// GuardBanKey reads an address, or a ban's key (an IPv4 address or an
// IPv6 /64, as bans show it), as the key the guard bans it under.
func GuardBanKey(s string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(s); err == nil {
		a := p.Addr()
		if a.Zone() != "" || a.Is4In6() || !guard.Bannable(a) || guard.KeyOf(a) != p {
			return netip.Prefix{}, false
		}
		return p, true
	}
	a, ok := guardAddr(s)
	if !ok {
		return netip.Prefix{}, false
	}
	return guard.KeyOf(a), true
}

// guardAddr reads a single address that can be banned.
func guardAddr(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, false
	}
	a = a.Unmap()
	return a, guard.Bannable(a)
}

// GuardBanRequest bans Address on every port for Seconds (up to
// guard.Permanent, which the panel shows as permanent).
type GuardBanRequest struct {
	Address string `json:"address"`
	Seconds int    `json:"seconds"`
}

// Validate implements the helper's request validation hook.
func (r GuardBanRequest) Validate() error {
	if _, ok := guardAddr(r.Address); !ok {
		return invalid("address", "ip")
	}
	if d := time.Duration(r.Seconds) * time.Second; d < guard.MinBan || d > guard.Permanent {
		return guardRange("seconds", int(guard.MinBan/time.Second), int(guard.Permanent/time.Second))
	}
	return nil
}

// GuardExemptRequest keeps Address able to reach the panel's ports for
// Seconds, whatever it is banned in, and its failed panel sign-ins from
// counting: an administrator at work in the panel. It is no way past the
// SSH bans or a ban's other ports.
type GuardExemptRequest struct {
	Address string `json:"address"`
	Seconds int    `json:"seconds"`
}

// Validate implements the helper's request validation hook.
func (r GuardExemptRequest) Validate() error {
	if a, err := netip.ParseAddr(r.Address); err != nil || a.Zone() != "" {
		return invalid("address", "ip")
	}
	if d := time.Duration(r.Seconds) * time.Second; d < guard.MinExempt || d > guard.MaxExempt {
		return guardRange("seconds", int(guard.MinExempt/time.Second), int(guard.MaxExempt/time.Second))
	}
	return nil
}

// GuardProxiesRequest is the panel's trusted proxies (addresses or
// networks), as the security setting holds them; empty when there are
// none.
type GuardProxiesRequest struct {
	Proxies []string `json:"proxies"`
}

// Validate implements the helper's request validation hook: the rules of
// the setting itself (secset.ProxyNetwork), so that nothing reaches the
// guard's list of addresses never banned that the setting would refuse,
// a network that holds a large part of the Internet above all.
func (r GuardProxiesRequest) Validate() error {
	if len(r.Proxies) > secset.MaxTrustedProxies {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "proxies", "rule": "max_items", "max": secset.MaxTrustedProxies}}
	}
	for _, p := range r.Proxies {
		if _, err := secset.ProxyNetwork(p); err != nil {
			return invalid("proxies", "cidr")
		}
	}
	return nil
}

// Canonical returns the proxies of a valid request written the way the
// setting writes them, without repeats, in their order.
func (r GuardProxiesRequest) Canonical() []string {
	out := []string{}
	for _, p := range r.Proxies {
		if c, err := secset.ProxyNetwork(p); err == nil && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// GuardBans is the answer to an unban (the bans lifted) or a ban (the one
// made).
type GuardBans struct {
	Bans []guard.Ban `json:"bans"`
}
