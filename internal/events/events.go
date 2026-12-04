// SPDX-License-Identifier: AGPL-3.0-only

// Package events is the in-process event bus. Modules publish what happened
// (a lockout, an account change, ...); the notification center and, later,
// triggers subscribe. Events carry structured parameters, never secrets.
package events

import (
	"sync"
	"time"
)

// Level orders events by urgency.
type Level string

// Levels, lowest first.
const (
	Info     Level = "info"
	Warning  Level = "warning"
	Critical Level = "critical"
)

// Rank returns a comparable number for l; unknown levels rank lowest.
func (l Level) Rank() int {
	switch l {
	case Warning:
		return 1
	case Critical:
		return 2
	}
	return 0
}

// ValidLevel reports whether s is a known level.
func ValidLevel(s string) bool {
	switch Level(s) {
	case Info, Warning, Critical:
		return true
	}
	return false
}

// Event types published in P0. Notification rules match on prefixes such as
// "security." or "users.".
const (
	SecurityLockout = "security.lockout"
	// SecurityLogin: a panel sign-in from a browser the account signed in
	// from before, and from a network it signed in from recently;
	// SecurityLoginNewDevice: from a browser it did not (or whose record
	// expired); SecurityLoginNewNetwork: from a known browser, but from a
	// network (the /24 of an IPv4 address, the /64 of an IPv6 one) the
	// account did not sign in from in the last 90 days. Both are published
	// at warning level so that channels with the default minimum level
	// receive them.
	SecurityLogin           = "security.login"
	SecurityLoginNewDevice  = "security.login_new_device"
	SecurityLoginNewNetwork = "security.login_new_network"
	SecurityTOTPDisabled    = "security.totp_disabled"
	// SecurityEntryChanged: an administrator set, changed or removed the
	// panel's entry address (never the address itself).
	SecurityEntryChanged = "security.entry_changed"
	// SecurityBasicAuthChanged: an administrator turned the panel's Basic
	// Auth on or off, or gave it new credentials (never the user name).
	SecurityBasicAuthChanged = "security.basic_auth_changed"
	// SecuritySettingsChanged: an administrator changed security settings
	// in the panel (session timeouts, re-authentication); the event names
	// each setting with its old and new value.
	SecuritySettingsChanged = "security.settings_changed"
	// SecurityBan: intrusion prevention banned an address that failed to
	// sign in too often (info level); one event of a check may sum up the
	// bans beyond the first ones ("more"). SecurityBanRepeat: at most one
	// a check, a warning that addresses were banned for the third time or
	// more. SecurityGuardDown: intrusion prevention is on, but its service
	// is not running or its nftables table is not loaded; SecurityGuardUp:
	// it works again after that was reported. SecurityGuardReset: its
	// records of bans started anew (they were lost).
	SecurityBan        = "security.ban"
	SecurityBanRepeat  = "security.ban_repeat"
	SecurityGuardDown  = "security.guard_down"
	SecurityGuardUp    = "security.guard_up"
	SecurityGuardReset = "security.guard_reset"

	UsersChange       = "users.change"
	SystemTest        = "system.test"
	CloudAnnouncement = "cloud.announcement"
	// CertRenewFailed: an automatic renewal failed; CertExpiring: a
	// certificate in use expires within a week.
	CertRenewFailed = "cert.renew_failed"
	CertExpiring    = "cert.expiring"
	// AppUnhealthy: an app failed its health checks and was restarted.
	AppUnhealthy = "app.unhealthy"
	// CronFailed: a scheduled task's run failed; BackupFailed: a backup
	// plan's run failed.
	CronFailed   = "cron.failed"
	BackupFailed = "backup.failed"
	// JobFailed: a background job failed (published by the jobs package).
	JobFailed = "system.job_failed"
	// SSHLogin: someone logged in over SSH; FirewallRolledBack: a firewall
	// change was undone because nobody confirmed it in time;
	// FirewallRollbackFailed: undoing one failed, so its rules are still
	// in force.
	SSHLogin               = "ssh.login"
	FirewallRolledBack     = "firewall.rolled_back"
	FirewallRollbackFailed = "firewall.rollback_failed"
	// FirewallSSHClosed, FirewallSSHLimited, FirewallSSHOpened: a change of
	// who may reach SSH through the firewall was confirmed (no other host,
	// only some sources, every host again).
	FirewallSSHClosed  = "firewall.ssh_closed"
	FirewallSSHLimited = "firewall.ssh_limited"
	FirewallSSHOpened  = "firewall.ssh_opened"
	// FirewallPanelClosed, FirewallPanelLimited, FirewallPanelOpened: the
	// same for who may reach the panel's port.
	FirewallPanelClosed  = "firewall.panel_closed"
	FirewallPanelLimited = "firewall.panel_limited"
	FirewallPanelOpened  = "firewall.panel_opened"
	// SystemPanelPort: the panel moved to another port and the move was
	// confirmed from the new address; SystemPanelPortRolledBack: a move
	// was not confirmed in time and the panel went back to its old port.
	SystemPanelPort           = "system.panel_port"
	SystemPanelPortRolledBack = "system.panel_port_rolled_back"
	// SystemPanelListen: where the panel listens was switched (all its
	// addresses, or this machine only) and the switch was confirmed;
	// SystemPanelListenRolledBack: a switch was not confirmed in time and
	// went back.
	SystemPanelListen           = "system.panel_listen"
	SystemPanelListenRolledBack = "system.panel_listen_rolled_back"
)

// Types lists every event type; each has a notification text.
var Types = []string{SecurityLockout, SecurityLogin, SecurityLoginNewDevice, SecurityLoginNewNetwork, SecurityTOTPDisabled, SecurityEntryChanged, SecurityBasicAuthChanged, SecuritySettingsChanged, SecurityBan, SecurityBanRepeat, SecurityGuardDown, SecurityGuardUp, SecurityGuardReset, UsersChange, SystemTest, CloudAnnouncement,
	CertRenewFailed, CertExpiring, AppUnhealthy, CronFailed, BackupFailed, JobFailed, SSHLogin, FirewallRolledBack,
	FirewallRollbackFailed, FirewallSSHClosed, FirewallSSHLimited, FirewallSSHOpened, FirewallPanelClosed, FirewallPanelLimited,
	FirewallPanelOpened, SystemPanelPort, SystemPanelPortRolledBack, SystemPanelListen, SystemPanelListenRolledBack}

// Categories are the prefixes a notification channel can subscribe to.
var Categories = []string{"security.", "users.", "system.", "cloud.", "cert.", "app.", "cron.", "backup.", "ssh.", "firewall."}

// Event is something that happened.
type Event struct {
	Type   string
	Level  Level
	Params map[string]any
	// DedupeKey suppresses repeats of the same occurrence for a while
	// (for example one lockout message per user and address).
	DedupeKey string
	TS        int64
}

// Bus delivers events to subscribers. The zero value is ready to use and a
// nil *Bus drops events, which keeps tests and optional wiring simple.
type Bus struct {
	mu   sync.RWMutex
	subs []func(Event)
}

// Subscribe registers fn for every published event. fn must be quick; slow
// work belongs in the subscriber's own queue.
func (b *Bus) Subscribe(fn func(Event)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.subs = append(b.subs, fn)
	b.mu.Unlock()
}

// Publish stamps e and hands it to every subscriber.
func (b *Bus) Publish(e Event) {
	if b == nil {
		return
	}
	if e.TS == 0 {
		e.TS = time.Now().Unix()
	}
	if e.Level == "" {
		e.Level = Info
	}
	b.mu.RLock()
	subs := make([]func(Event), len(b.subs))
	copy(subs, b.subs)
	b.mu.RUnlock()
	for _, fn := range subs {
		fn(e)
	}
}
