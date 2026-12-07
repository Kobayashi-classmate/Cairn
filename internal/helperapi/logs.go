// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// The system journal, read through journalctl. log.journal and log.units
// cover the units whose messages are for every reader of logs (the panel,
// the installed software, app sites and the tasks that do not run as root
// or as a login user); log.journal_all and log.units_all the whole journal.
const (
	ActionLogJournal    = "log.journal"     // synchronous
	ActionLogUnits      = "log.units"       // synchronous
	ActionLogJournalAll = "log.journal_all" // synchronous
	ActionLogUnitsAll   = "log.units_all"   // synchronous
)

// Log error codes.
const (
	CodeLogNoJournal = "log.no_journal" // no journalctl here
	// CodeLogUnitNotAllowed: log.journal does not read this unit (params:
	// unit); log.journal_all does.
	CodeLogUnitNotAllowed = "log.unit_not_allowed"
)

// JournalMax is the most entries one request returns.
const JournalMax = 1000

var (
	unitName = regexp.MustCompile(`^[A-Za-z0-9@_.:-]{1,200}\.(service|socket|timer|scope|mount|target|path)$`)
	// journalctl --since/--until: dates, times, "today", "-1h" and so on.
	journalTime = regexp.MustCompile(`^[0-9A-Za-z :+-]{1,40}$`)
	cursor      = regexp.MustCompile(`^[A-Za-z0-9=;_-]{1,500}$`)
)

// ValidUnitName reports whether s is a systemd unit name.
func ValidUnitName(s string) bool { return unitName.MatchString(s) }

// JournalGroup is a group of services of the journal page's category
// filter. A request names a group by its ID; the units it reads are the
// group's fixed names and patterns, never anything the request carries.
type JournalGroup struct {
	// ID is 1-20 lower-case letters; the UI keeps it in the address.
	ID string
	// LabelKey is the UI text that names the group, in
	// web/src/locales/<locale>/logs.json (en and zh-CN).
	LabelKey string
	// Units are unit names and patterns, for journalctl --unit and
	// path.Match. At least one is a plain name: journalctl fails when it is
	// given only patterns and none matches.
	Units []string
}

// journalGroups is the table of groups, in menu order; the UI lists them
// as the server sends them. A module adds a group by adding a row here
// (with its label in both locales). The patterns cover the names
// distributions give the same service: php8.3-fpm (Debian, Ubuntu),
// php-fpm (EL) and php83-php-fpm (Remi); mysql, mysqld and mariadb;
// postgresql@16-main (Debian) and postgresql-16 (PGDG); redis-server and
// redis; valkey-server and valkey; ssh and sshd.
var journalGroups = []JournalGroup{
	// The panel's own services (packaging/systemd) and its package manager unit.
	{ID: "panel", LabelKey: "logs.group.panel", Units: []string{"cairn-web.service", "cairn-helper.service", "cairn-helper.socket",
		"cairn-pkg.service", "cairn-firewall.service", "cairn-firewall-recover.service", "cairn-forward.service",
		"cairn-appguard.service", "cairn-dockerguard.service", "cairn-docker-forward.service", "cairn-guard.service",
		"cairn-guard-follow.service"}},
	{ID: "sites", LabelKey: "logs.group.sites", Units: []string{"nginx.service", "php*-fpm.service", "cairn-app-*.service"}},
	{ID: "databases", LabelKey: "logs.group.databases", Units: []string{"mysql.service", "mysqld.service", "mariadb.service",
		"postgresql.service", "postgresql@*.service", "postgresql-*.service",
		"redis.service", "redis-server.service", "redis@*.service", "redis-server@*.service",
		"valkey.service", "valkey-server.service", "valkey@*.service", "valkey-server@*.service"}},
	{ID: "docker", LabelKey: "logs.group.docker", Units: []string{"docker.service", "docker.socket", "containerd.service"}},
	{ID: "ssh", LabelKey: "logs.group.ssh", Units: []string{"ssh.service", "sshd.service", "ssh.socket", "sshd.socket",
		"ssh@*.service", "sshd@*.service", "sshd-keygen@*.service"}},
	// Intrusion prevention (its bans and unbans); also in the panel group,
	// which holds every unit the package installs.
	{ID: "security", LabelKey: "logs.group.security", Units: []string{"cairn-guard.service"}},
	// systemd, cron and the panel's scheduled tasks, time, network, firewall
	// and package update services. Kernel messages are not in it:
	// journalctl cannot ask for units or kernel messages in one query.
	{ID: "system", LabelKey: "logs.group.system", Units: []string{"init.scope", "systemd-*.service", "cron.service",
		"crond.service", "anacron.service", "cairn-cron-*.service", "chrony.service", "chronyd.service",
		"NetworkManager.service", "networking.service", "firewalld.service", "nftables.service", "ufw.service",
		"unattended-upgrades.service", "apt-daily.service", "apt-daily-upgrade.service", "dnf-makecache.service",
		"dnf-automatic.service", "dnf-automatic-install.service"}},
}

// JournalGroups returns the journal groups in menu order (copies).
func JournalGroups() []JournalGroup {
	out := make([]JournalGroup, 0, len(journalGroups))
	for _, g := range journalGroups {
		g.Units = slices.Clone(g.Units)
		out = append(out, g)
	}
	return out
}

func journalGroupUnits(id string) []string {
	for _, g := range journalGroups {
		if g.ID == id {
			return g.Units
		}
	}
	return nil
}

// ValidJournalGroup reports whether s names a journal group.
func ValidJournalGroup(s string) bool { return journalGroupUnits(s) != nil }

// JournalGroupUnits returns the unit names and patterns of a group (none
// for an unknown one).
func JournalGroupUnits(group string) []string { return slices.Clone(journalGroupUnits(group)) }

// InJournalGroup reports whether a unit belongs to a group.
func InJournalGroup(group, unit string) bool {
	for _, p := range journalGroupUnits(group) {
		if ok, _ := path.Match(p, unit); ok {
			return true
		}
	}
	return false
}

// ValidCursor reports whether s is a journal cursor a request may pass as
// After.
func ValidCursor(s string) bool { return cursor.MatchString(s) }

// JournalRequest selects journal entries: the last Limit ones matching,
// or with After the ones following that cursor. With both Group and Unit,
// the unit's entries if it belongs to the group, else none.
type JournalRequest struct {
	Unit     string `json:"unit,omitempty"`
	Group    string `json:"group,omitempty"`    // the ID of one of JournalGroups
	Priority int    `json:"priority,omitempty"` // 0-7, the most verbose shown; 0 means all
	Since    string `json:"since,omitempty"`
	Until    string `json:"until,omitempty"`
	Grep     string `json:"grep,omitempty"`
	Boot     bool   `json:"boot,omitempty"` // this boot only
	After    string `json:"after,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r JournalRequest) Validate() error {
	if r.Unit != "" && !ValidUnitName(r.Unit) {
		return invalid("unit", "unit_name")
	}
	if r.Group != "" && !ValidJournalGroup(r.Group) {
		return invalid("group", "oneof")
	}
	if r.Priority < 0 || r.Priority > 7 {
		return invalid("priority", "range")
	}
	for f, v := range map[string]string{"since": r.Since, "until": r.Until} {
		if v != "" && !journalTime.MatchString(v) {
			return invalid(f, "journal_time")
		}
	}
	if len(r.Grep) > 200 || strings.ContainsAny(r.Grep, "\x00\n") {
		return invalid("grep", "max")
	}
	if r.After != "" && !ValidCursor(r.After) {
		return invalid("after", "cursor")
	}
	if r.Limit < 0 || r.Limit > JournalMax {
		return invalid("limit", "range")
	}
	return nil
}

// JournalEntry is one journal entry.
type JournalEntry struct {
	Time       int64  `json:"time"` // microseconds
	Priority   int    `json:"priority"`
	Unit       string `json:"unit,omitempty"`
	Identifier string `json:"identifier,omitempty"`
	PID        int    `json:"pid,omitempty"`
	Message    string `json:"message"`
}

// Journal is the result of log.journal; Cursor continues after the last
// entry.
type Journal struct {
	Entries []JournalEntry `json:"entries"`
	Cursor  string         `json:"cursor,omitempty"`
}

// Units is the result of log.units.
type Units struct {
	Units []string `json:"units"`
}
