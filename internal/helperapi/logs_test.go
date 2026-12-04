// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func journalGroupIDs() []string {
	var ids []string
	for _, g := range JournalGroups() {
		ids = append(ids, g.ID)
	}
	return ids
}

// Each unit belongs to the group its kind of service is in, whatever the
// distribution calls it, and to no other group.
func TestJournalGroupsSortUnits(t *testing.T) {
	want := map[string][]string{
		"panel": {"cairn-web.service", "cairn-helper.service", "cairn-helper.socket", "cairn-pkg.service",
			"cairn-firewall.service", "cairn-dockerguard.service"},
		"sites": {"nginx.service", "php8.3-fpm.service", "php8.4-fpm.service", "php-fpm.service",
			"php83-php-fpm.service", "cairn-app-shop.service"},
		"databases": {"mysql.service", "mysqld.service", "mariadb.service", "postgresql.service",
			"postgresql@16-main.service", "postgresql-17.service", "redis-server.service", "redis.service",
			"valkey-server.service", "valkey.service"},
		"docker": {"docker.service", "docker.socket", "containerd.service"},
		"ssh": {"ssh.service", "sshd.service", "ssh.socket",
			"sshd@0-10.0.0.1:22-10.0.0.2:51234.service", "sshd-keygen@rsa.service"},
		"system": {"init.scope", "systemd-journald.service", "systemd-logind.service", "systemd-timesyncd.service",
			"cron.service", "crond.service", "cairn-cron-t1000000000000aa.service", "chronyd.service",
			"NetworkManager.service", "firewalld.service", "unattended-upgrades.service", "dnf-makecache.service"},
	}
	ids := journalGroupIDs()
	if !slices.Equal(ids, []string{"panel", "sites", "databases", "docker", "ssh", "security", "system"}) {
		t.Fatalf("groups %v, want them in menu order with a case for each", ids)
	}
	for group, units := range want {
		for _, unit := range units {
			for _, other := range ids {
				if got := InJournalGroup(other, unit); got != (other == group) {
					t.Errorf("%s in %s: %v, want it in %s only", unit, other, got, group)
				}
			}
		}
	}
	// Intrusion prevention's unit is in the security group and, as every
	// packaged unit, in the panel group; in no other.
	for _, group := range ids {
		if got := InJournalGroup(group, "cairn-guard.service"); got != (group == "security" || group == "panel") {
			t.Errorf("cairn-guard.service in %s: %v", group, got)
		}
	}
	// Units of no group, and names a pattern must not reach.
	for _, unit := range []string{"user@0.service", "session-3.scope", "cairn-term-0123456789abcdef.service",
		"apache2.service", "php8.3-cli.service", "nginx-debug.service", "sshguard.service", "mysql-router.service"} {
		for _, group := range ids {
			if InJournalGroup(group, unit) {
				t.Errorf("%s is in %s", unit, group)
			}
		}
	}
	if InJournalGroup("nope", "nginx.service") || ValidJournalGroup("") || ValidJournalGroup("Sites") || len(JournalGroupUnits("nope")) != 0 {
		t.Fatal("an unknown group must hold nothing")
	}
}

// The rows of the group table, also rows a module adds later: a unique
// lower-case ID (the UI's address keeps it), a label in both locales, and
// units journalctl takes. journalctl fails when it is given only --unit
// patterns and none matches (a server without Docker): every group has a
// plain name. Every entry is a unit name once its wildcards are filled
// in, and a valid pattern.
func TestJournalGroupTableRows(t *testing.T) {
	labels := map[string]map[string]any{}
	for _, locale := range []string{"en", "zh-CN"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "locales", locale, "logs.json"))
		if err != nil {
			t.Fatal(err)
		}
		var tree map[string]any
		if err := json.Unmarshal(data, &tree); err != nil {
			t.Fatal(err)
		}
		labels[locale] = tree
	}
	seen := map[string]bool{}
	for _, g := range JournalGroups() {
		if g.ID == "" || seen[g.ID] || len(g.ID) > 20 || strings.Trim(g.ID, "abcdefghijklmnopqrstuvwxyz") != "" {
			t.Errorf("group id %q: want a unique id of 1-20 lower-case letters", g.ID)
		}
		seen[g.ID] = true
		for locale, tree := range labels {
			var v any = map[string]any{"logs": tree}
			for _, part := range strings.Split(g.LabelKey, ".") {
				m, _ := v.(map[string]any)
				v = m[part]
			}
			if s, ok := v.(string); !ok || s == "" {
				t.Errorf("%s: no %s text for %q", g.ID, locale, g.LabelKey)
			}
		}
		if !slices.ContainsFunc(g.Units, func(u string) bool { return !strings.ContainsAny(u, "*?[") }) {
			t.Errorf("%s has no plain unit name: %v", g.ID, g.Units)
		}
		for _, u := range g.Units {
			if _, err := path.Match(u, ""); err != nil {
				t.Errorf("%s: %q is not a valid pattern: %v", g.ID, u, err)
			}
			if strings.ContainsAny(u, "?[") || !ValidUnitName(strings.ReplaceAll(u, "*", "x")) {
				t.Errorf("%s: %q is not a unit name or a simple pattern", g.ID, u)
			}
		}
	}
	// Copies: callers cannot change the table.
	JournalGroupUnits("sites")[0] = "x.service"
	JournalGroups()[1].Units[0] = "x.service"
	if !InJournalGroup("sites", "nginx.service") {
		t.Fatal("the group table was changed through a returned list")
	}
}

// Every unit the package installs is in the panel group.
func TestJournalGroupPanelHasPackagedUnits(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "packaging", "systemd", "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("packaged units: %v %v", files, err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if info, err := os.Stat(f); err != nil || info.IsDir() || !ValidUnitName(name) {
			continue
		}
		if !InJournalGroup("panel", name) {
			t.Errorf("%s is not in the panel group", name)
		}
	}
}

func TestJournalRequestGroup(t *testing.T) {
	for _, group := range journalGroupIDs() {
		if err := (JournalRequest{Group: group, Unit: "nginx.service"}).Validate(); err != nil {
			t.Errorf("%s: %v", group, err)
		}
	}
	for _, group := range []string{"web", "sites ", "*", "ssh.service", "SSH"} {
		err := (JournalRequest{Group: group}).Validate()
		if he, ok := AsError(err); !ok || he.Code != "validation.invalid" || he.Params["field"] != "group" {
			t.Errorf("%q: %v", group, err)
		}
	}
}
