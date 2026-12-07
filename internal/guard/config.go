// SPDX-License-Identifier: AGPL-3.0-only

// Package guard is Cairn's intrusion prevention: it reads failed sign-ins
// from the system journal (sshd's and the panel's), counts them per client
// address, and blocks an address that fails too often for a while, in an
// nftables table of its own (inet cairn_guard) whose set elements expire
// by themselves.
//
// It runs as a daemon of its own (cairn-guard.service, "cairn-helper
// guard"), not inside the root helper: it reads text an attacker writes
// (user names) all day, and needs nothing but the journal and that one
// table, so its unit gives it nothing else. The helper writes its
// configuration and talks to it over a unix socket (control.go).
package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"slices"
	"time"
)

// Sources of failures, which are also the names of their sets.
const (
	SourceSSH   = "ssh"
	SourcePanel = "panel"
	// SourceProbe is the requests to the panel that did not come through
	// its secret entry path (guesses at it). Its bans go into the panel's
	// set (or "all"): an address banned for probing reaches the panel's
	// port no more than one banned for failed sign-ins.
	SourceProbe = "probe"
	// SourceManual marks a ban an administrator made by hand.
	SourceManual = "manual"
)

// Sources lists the sources of failures, in the order the panel shows
// them.
var Sources = []string{SourceSSH, SourcePanel, SourceProbe}

// What a ban of a source blocks: the ports of the service that was
// attacked, or every connection from the address.
const (
	ScopePorts = "ports"
	ScopeAll   = "all"
)

// SetAll is the set of the addresses blocked on every port; the sets of
// the addresses blocked on a service's ports are named after their source.
const SetAll = "all"

// Limits of a source's settings.
const (
	MinFailures = 2
	MaxFailures = 100
	MinWindow   = time.Minute
	MaxWindow   = 24 * time.Hour
	MinBan      = time.Minute
	// Permanent is the ban time that stands for "until lifted": sets need
	// a timeout, so it is ten years.
	Permanent = 10 * 365 * 24 * time.Hour

	maxPorts = 16
	maxAllow = 1024
	// maxProxies bounds the trusted proxies (secset.MaxTrustedProxies).
	maxProxies = 64
)

// The tuning (Tuning): its defaults, which are what the guard did before
// they could be set, and their limits.
const (
	// DefaultEscalated caps what repeating adds to a ban: each further ban
	// of an address doubles the time up to here (a longer base time stays
	// as it is).
	DefaultEscalated = 7 * 24 * time.Hour
	MinEscalated     = time.Hour
	MaxEscalated     = Permanent
	// DefaultForget is how long after its last ban ended an address counts
	// as a first offender again.
	DefaultForget = 7 * 24 * time.Hour
	MinForget     = time.Hour
	MaxForget     = 90 * 24 * time.Hour
	// DefaultHistoryDays is how many days ended bans are kept.
	DefaultHistoryDays = 30
	MinHistoryDays     = 1
	MaxHistoryDays     = 365
	// DefaultExempt is how long an administrator's address stays exempt
	// after their last request in the panel (MinExempt..MaxExempt). The
	// panel asks for it with each exemption; the daemon only keeps it.
	DefaultExempt = 30 * time.Minute
	// DefaultAdminProbeDays is how many days after an administrator last
	// signed in or worked in the panel from an address its requests that
	// did not come through the entry are not written as probes (the panel
	// does that, not the daemon); 0 turns it off.
	DefaultAdminProbeDays = 7
	MaxAdminProbeDays     = 90
)

// Tuning is the guard's settings beyond the sources'. A field left zero
// (a configuration written before they existed) has its default.
type Tuning struct {
	// MaxEscalatedSeconds caps the doubling of repeated bans.
	MaxEscalatedSeconds int `json:"max_escalated_seconds,omitempty"`
	// ForgetSeconds: an address whose last ban ended this long ago is a
	// first offender again.
	ForgetSeconds int `json:"forget_seconds,omitempty"`
	// HistoryDays is how long ended bans are kept.
	HistoryDays int `json:"history_days,omitempty"`
	// ExemptSeconds is how long an administrator's address stays exempt
	// after their last request.
	ExemptSeconds int `json:"exempt_seconds,omitempty"`
	// AdminProbeDays: for this many days after an administrator signed in
	// or worked in the panel from an address, the panel writes no probe
	// lines for it (browsers without Sec-Fetch-Site). Nil is the default;
	// 0 turns it off, which is why it is a pointer.
	AdminProbeDays *int `json:"admin_probe_days,omitempty"`
}

// DefaultTuning is the tuning of a new install: what the guard did before
// it could be set.
func DefaultTuning() Tuning {
	days := DefaultAdminProbeDays
	return Tuning{MaxEscalatedSeconds: int(DefaultEscalated / time.Second), ForgetSeconds: int(DefaultForget / time.Second),
		HistoryDays: DefaultHistoryDays, ExemptSeconds: int(DefaultExempt / time.Second), AdminProbeDays: &days}
}

// Equal reports whether two tunings are the same, AdminProbeDays by value.
func (t Tuning) Equal(o Tuning) bool {
	a, b := t, o
	a.AdminProbeDays, b.AdminProbeDays = nil, nil
	return a == b && t.AdminDays() == o.AdminDays()
}

// AdminDays is AdminProbeDays, the default when it is not set.
func (t Tuning) AdminDays() int {
	if t.AdminProbeDays == nil {
		return DefaultAdminProbeDays
	}
	return *t.AdminProbeDays
}

// Filled returns the tuning with every field left zero set to its default.
func (t Tuning) Filled() Tuning {
	d := DefaultTuning()
	if t.MaxEscalatedSeconds == 0 {
		t.MaxEscalatedSeconds = d.MaxEscalatedSeconds
	}
	if t.ForgetSeconds == 0 {
		t.ForgetSeconds = d.ForgetSeconds
	}
	if t.HistoryDays == 0 {
		t.HistoryDays = d.HistoryDays
	}
	if t.ExemptSeconds == 0 {
		t.ExemptSeconds = d.ExemptSeconds
	}
	days := t.AdminDays()
	t.AdminProbeDays = &days
	return t
}

// The tuning as durations (of a valid one; zero fields are the defaults).
func (t Tuning) Escalated() time.Duration {
	return time.Duration(t.Filled().MaxEscalatedSeconds) * time.Second
}
func (t Tuning) Forget() time.Duration { return time.Duration(t.Filled().ForgetSeconds) * time.Second }
func (t Tuning) History() time.Duration {
	return time.Duration(t.Filled().HistoryDays) * 24 * time.Hour
}
func (t Tuning) Exempt() time.Duration { return time.Duration(t.Filled().ExemptSeconds) * time.Second }

// TuningError names the field of a tuning out of its range, with the
// range (seconds, or days for HistoryDays).
type TuningError struct {
	Field    string
	Min, Max int
}

func (e *TuningError) Error() string {
	return fmt.Sprintf("guard: tuning: %s out of range %d..%d", e.Field, e.Min, e.Max)
}

// Check checks the tuning's fields against their ranges; zero is the
// default and passes unless explicit says every field must be set.
func (t Tuning) Check(explicit bool) error {
	sec := func(d time.Duration) int { return int(d / time.Second) }
	for _, f := range []struct {
		name     string
		v        int
		min, max int
	}{
		{"max_escalated_seconds", t.MaxEscalatedSeconds, sec(MinEscalated), sec(MaxEscalated)},
		{"forget_seconds", t.ForgetSeconds, sec(MinForget), sec(MaxForget)},
		{"history_days", t.HistoryDays, MinHistoryDays, MaxHistoryDays},
		{"exempt_seconds", t.ExemptSeconds, sec(MinExempt), sec(MaxExempt)},
	} {
		if f.v == 0 && !explicit {
			continue
		}
		if f.v < f.min || f.v > f.max {
			return &TuningError{Field: f.name, Min: f.min, Max: f.max}
		}
	}
	if t.AdminProbeDays == nil && explicit || t.AdminProbeDays != nil && (*t.AdminProbeDays < 0 || *t.AdminProbeDays > MaxAdminProbeDays) {
		return &TuningError{Field: "admin_probe_days", Min: 0, Max: MaxAdminProbeDays}
	}
	return nil
}

// ErrAllowFull refuses a configuration with more addresses never banned
// than the daemon takes.
var ErrAllowFull = errors.New("guard: too many allowed addresses")

// Source is the settings of one source.
type Source struct {
	Enabled bool `json:"enabled"`
	// MaxFailures failures within WindowSeconds ban the address for
	// BanSeconds (doubled for each repeat).
	MaxFailures   int    `json:"max_failures"`
	WindowSeconds int    `json:"window_seconds"`
	BanSeconds    int    `json:"ban_seconds"`
	Scope         string `json:"scope"`
}

// Window and Ban are the settings as durations.
func (s Source) Window() time.Duration { return time.Duration(s.WindowSeconds) * time.Second }
func (s Source) Ban() time.Duration    { return time.Duration(s.BanSeconds) * time.Second }

// Config is the daemon's configuration, written by the helper.
type Config struct {
	Enabled bool              `json:"enabled"`
	Sources map[string]Source `json:"sources"`
	// Allow lists addresses and networks that are never banned: the
	// firewall's trusted addresses and the guard's own list, merged by the
	// helper.
	Allow []string `json:"allow"`
	// SSHPorts and PanelPorts are the ports a ban of that service closes.
	SSHPorts   []int `json:"ssh_ports"`
	PanelPorts []int `json:"panel_ports"`
	// Proxies are the panel's trusted proxies: never blocked from the
	// panel's ports, and their panel and probe failures never count; on
	// SSH and every other port they are banned as anyone (the helper
	// keeps them apart from Allow).
	Proxies []string `json:"proxies,omitempty"`
	// Tuning holds the settings beyond the sources'; a configuration
	// written before it existed has none, which is the defaults.
	Tuning Tuning `json:"tuning"`
	// EnabledSince is when the guard was last switched on (Unix seconds;
	// 0: not recorded). Switching it off lifts every ban, but the unit
	// is stopped for that and the daemon may never hear of it: when this
	// time is another than the one its bans on record belong to, they
	// are from before, and end.
	EnabledSince int64 `json:"enabled_since,omitempty"`
}

// DefaultSource is a source's settings on a new install: five failures in
// ten minutes, an hour, the service's ports only.
func DefaultSource() Source {
	return Source{Enabled: true, MaxFailures: 5, WindowSeconds: 600, BanSeconds: 3600, Scope: ScopePorts}
}

// DefaultProbeSource is the probe source's settings on a new install:
// twenty requests that did not come through the entry in ten minutes, an
// hour, the panel's ports only. A browser whose entry access ran out makes
// one such request each time a page is opened (the page stops asking once
// it sees the answer), never a burst.
func DefaultProbeSource() Source {
	return Source{Enabled: true, MaxFailures: 20, WindowSeconds: 600, BanSeconds: 3600, Scope: ScopePorts}
}

// DefaultSourceOf is the default settings of a source.
func DefaultSourceOf(name string) Source {
	if name == SourceProbe {
		return DefaultProbeSource()
	}
	return DefaultSource()
}

// Default is the configuration of a new install, without ports.
func Default() Config {
	return Config{Enabled: true, Sources: map[string]Source{SourceSSH: DefaultSource(), SourcePanel: DefaultSource(), SourceProbe: DefaultProbeSource()},
		Tuning: DefaultTuning()}
}

// ParseAllow reads an address or a network in CIDR form.
func ParseAllow(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		if p.Addr().Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("guard: %q has a zone", s)
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("guard: %q is not an address or a network", s)
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// Validate checks every setting; the daemon refuses a configuration that
// fails it and keeps the one it has.
func (c Config) Validate() error {
	for name, s := range c.Sources {
		if !slices.Contains(Sources, name) {
			return fmt.Errorf("guard: unknown source %q", name)
		}
		if s.MaxFailures < MinFailures || s.MaxFailures > MaxFailures {
			return fmt.Errorf("guard: %s: max_failures out of range", name)
		}
		// The numbers are checked before they are multiplied into
		// durations, which could wrap.
		if s.WindowSeconds < 0 || s.WindowSeconds > int(MaxWindow/time.Second) || s.BanSeconds < 0 || s.BanSeconds > int(Permanent/time.Second) {
			return fmt.Errorf("guard: %s: time out of range", name)
		}
		if w := s.Window(); w < MinWindow || w > MaxWindow {
			return fmt.Errorf("guard: %s: window_seconds out of range", name)
		}
		if b := s.Ban(); b < MinBan || b > Permanent {
			return fmt.Errorf("guard: %s: ban_seconds out of range", name)
		}
		if s.Scope != ScopePorts && s.Scope != ScopeAll {
			return fmt.Errorf("guard: %s: unknown scope %q", name, s.Scope)
		}
	}
	if err := c.Tuning.Check(false); err != nil {
		return err
	}
	if len(c.Allow) > maxAllow {
		return ErrAllowFull
	}
	if len(c.Proxies) > maxProxies {
		return ErrAllowFull
	}
	for _, a := range c.Proxies {
		if _, err := ParseAllow(a); err != nil {
			return err
		}
	}
	for _, a := range c.Allow {
		if _, err := ParseAllow(a); err != nil {
			return err
		}
	}
	for _, ports := range [][]int{c.SSHPorts, c.PanelPorts} {
		if len(ports) > maxPorts {
			return errors.New("guard: too many ports")
		}
		for _, p := range ports {
			if p < 1 || p > 65535 {
				return fmt.Errorf("guard: port %d out of range", p)
			}
		}
	}
	return nil
}

// source is the settings of a source that is on. One that blocks its
// service's ports is off while the ports are not known: its bans would
// block nothing.
func (c Config) source(name string) (Source, bool) {
	s, ok := c.Sources[name]
	if !ok || !c.Enabled || !s.Enabled {
		return s, false
	}
	ports := c.SSHPorts
	if name == SourcePanel || name == SourceProbe {
		ports = c.PanelPorts
	}
	return s, s.Scope == ScopeAll || len(ports) > 0
}

// proxies lists the trusted proxies of a valid configuration.
func (c Config) proxies() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(c.Proxies))
	for _, a := range c.Proxies {
		if p, err := ParseAllow(a); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// allowed lists the networks of a valid configuration that are never
// banned.
func (c Config) allowed() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(c.Allow))
	for _, a := range c.Allow {
		if p, err := ParseAllow(a); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// maxWindow is the longest window of the enabled sources.
func (c Config) maxWindow() time.Duration {
	var w time.Duration
	for name := range c.Sources {
		if s, ok := c.source(name); ok && s.Window() > w {
			w = s.Window()
		}
	}
	return w
}

// LoadConfig reads the configuration. Without the file the guard is off:
// an install that was upgraded has none until an administrator turns the
// guard on.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the daemon's own configuration file.
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, fmt.Errorf("guard: %s: %w", path, err)
	}
	return c, c.Validate()
}

// banDuration is how long the offence-th ban of an address lasts: base,
// doubled for each earlier one up to limit (a base of limit or more stays
// as it is).
func banDuration(base time.Duration, offence int, limit time.Duration) time.Duration {
	if base >= limit {
		return base
	}
	d := base
	for i := 1; i < offence && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// setOf is the set a ban of source goes into under its settings: "all"
// for a source that blocks every port, else the service's: a probe's ban
// is a ban of the panel's ports.
func setOf(source string, s Source) string {
	switch {
	case s.Scope == ScopeAll:
		return SetAll
	case source == SourceProbe:
		return SourcePanel
	}
	return source
}
