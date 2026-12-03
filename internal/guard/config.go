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
	"time"
)

// Sources of failures, which are also the names of their sets.
const (
	SourceSSH   = "ssh"
	SourcePanel = "panel"
	// SourceManual marks a ban an administrator made by hand.
	SourceManual = "manual"
)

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
)

const (
	// maxEscalated caps what repeating adds to a ban: each further ban of
	// an address doubles the time up to here (a longer base time stays as
	// it is).
	maxEscalated = 7 * 24 * time.Hour
	// forgetAfter is how long after its last ban ended an address counts
	// as a first offender again.
	forgetAfter = 7 * 24 * time.Hour
)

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
}

// DefaultSource is a source's settings on a new install: five failures in
// ten minutes, an hour, the service's ports only.
func DefaultSource() Source {
	return Source{Enabled: true, MaxFailures: 5, WindowSeconds: 600, BanSeconds: 3600, Scope: ScopePorts}
}

// Default is the configuration of a new install, without ports.
func Default() Config {
	return Config{Enabled: true, Sources: map[string]Source{SourceSSH: DefaultSource(), SourcePanel: DefaultSource()}}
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
		if name != SourceSSH && name != SourcePanel {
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
	if len(c.Allow) > maxAllow {
		return ErrAllowFull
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
	if name == SourcePanel {
		ports = c.PanelPorts
	}
	return s, s.Scope == ScopeAll || len(ports) > 0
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

// banDuration is how long the offence-th ban of an address lasts.
func banDuration(base time.Duration, offence int) time.Duration {
	if base >= maxEscalated {
		return base
	}
	d := base
	for i := 1; i < offence && d < maxEscalated; i++ {
		d *= 2
	}
	return min(d, maxEscalated)
}
