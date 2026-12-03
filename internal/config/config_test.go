// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// The entry's default lifetime is a sign-in's default lifetime.
func TestDefaultEntryHoursFollowTheSessionDefault(t *testing.T) {
	r := secset.Panel()
	if got := r.Duration(secset.SessionAbsolute); got != DefaultEntryHours*time.Hour {
		t.Fatalf("sessions last %v by default, the entry %dh", got, DefaultEntryHours)
	}
}

func TestEntryRules(t *testing.T) {
	for value, rule := range map[string]string{
		"abcdef":                 "",
		"Panel_Entry-2026":       "",
		strings.Repeat("a", 64):  "",
		"abcde":                  EntryRuleFormat,
		strings.Repeat("a", 65):  EntryRuleFormat,
		"has space":              EntryRuleFormat,
		"slash/inside":           EntryRuleFormat,
		"dot.inside":             EntryRuleFormat,
		"percent%41":             EntryRuleFormat,
		"umlaut-über":            EntryRuleFormat,
		"settings":               EntryRuleReserved,
		"Settings":               EntryRuleReserved,
		"WELCOME":                EntryRuleReserved,
		"databases":              EntryRuleReserved,
		"assets":                 EntryRuleReserved,
		"firewall":               EntryRuleReserved,
		"settingsx":              "",
		"port-moved":             EntryRuleReserved,
		"api":                    EntryRuleFormat, // too short before it is reserved
		"newline\nentry":         EntryRuleFormat,
		"tab\tentry":             EntryRuleFormat,
		"null\x00entry":          EntryRuleFormat,
		"emoji-\U0001F600-entry": EntryRuleFormat,
	} {
		err := CheckNewEntry(value)
		var ee *EntryError
		switch {
		case rule == "" && err != nil:
			t.Errorf("%q refused: %v", value, err)
		case rule != "" && (!errors.As(err, &ee) || ee.Rule != rule):
			t.Errorf("%q: %v, want rule %s", value, err, rule)
		}
		if err != nil && strings.Contains(err.Error(), value) {
			t.Errorf("the error repeats the value: %v", err)
		}
	}
	// The file itself is checked for the format only: an entry that a
	// later version reserves for a page of its own must not keep the
	// panel from starting.
	if !ValidEntryFormat("") || !ValidEntryFormat("settings") || ValidEntryFormat("bad entry") {
		t.Error("ValidEntryFormat")
	}
}

func TestRandomEntry(t *testing.T) {
	seen := map[string]bool{}
	counts := map[rune]int{}
	for range 2000 {
		e, err := RandomEntry()
		if err != nil {
			t.Fatal(err)
		}
		if len(e) != 12 || CheckNewEntry(e) != nil {
			t.Fatalf("bad entry %q", e)
		}
		for _, c := range e {
			if !strings.ContainsRune(entryAlphabet, c) {
				t.Fatalf("%q has %q", e, c)
			}
			counts[c]++
		}
		if seen[e] {
			t.Fatalf("%q twice", e)
		}
		seen[e] = true
	}
	// No look-alikes, and every character of the alphabet shows up.
	for _, c := range "01ilo" {
		if strings.ContainsRune(entryAlphabet, c) {
			t.Errorf("look-alike %q in the alphabet", c)
		}
	}
	if len(counts) != len(entryAlphabet) {
		t.Errorf("%d of %d characters used", len(counts), len(entryAlphabet))
	}
}

func TestLoadEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// As the package's first install writes it.
	write("[server]\nlisten = \"0.0.0.0:28443\"\n\n[security]\n# comment\nentry = \"mp5nwpv8atey\"\n")
	c, err := Load(path)
	if err != nil || c.Security.Entry != "mp5nwpv8atey" || c.Security.RootAccess != "panel" {
		t.Fatalf("load: %+v %v", c.Security, err)
	}
	// An upgraded installation has none.
	write("[server]\nlisten = \"0.0.0.0:28443\"\n")
	if c, err := Load(path); err != nil || c.Security.Entry != "" {
		t.Fatalf("no entry: %+v %v", c.Security, err)
	}
	// A bad value is refused without being repeated.
	write("[security]\nentry = \"two words\"\n")
	if _, err := Load(path); err == nil || strings.Contains(err.Error(), "two words") {
		t.Fatalf("bad entry: %v", err)
	}
	// Saved and loaded again (the helper rewrites the file).
	c = Default()
	c.Security.Entry = "Saved_entry-1"
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || c.Security.Entry != "Saved_entry-1" {
		t.Fatalf("after save: %+v %v", c.Security, err)
	}
}

func TestUpdateChannels(t *testing.T) {
	for _, s := range []string{ChannelAuto, ChannelStable, ChannelBeta} {
		if !ValidChannel(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", "nightly", "Beta", "auto "} {
		if ValidChannel(s) {
			t.Errorf("%q accepted", s)
		}
	}

	// What auto stands for: beta on a pre-release, stable otherwise.
	for version, want := range map[string]string{
		"0.1.0-rc.2":   ChannelBeta,
		"v0.1.0-rc.1":  ChannelBeta,
		"0.2.0-beta.1": ChannelBeta,
		"0.1.0":        ChannelStable,
		"v1.2.3":       ChannelStable,
		// A hyphen in the build metadata makes no pre-release.
		"1.2.3+build-1": ChannelStable,
		// Development builds: without a version from the Makefile
		// (buildinfo's default), and with one from git describe.
		"0.0.0-dev":                   ChannelBeta,
		"0.0.0-dev.g19d645d":          ChannelBeta,
		"0.1.0-rc.2-3-g19d645d-dirty": ChannelBeta,
		"0.1.0-3-g19d645d":            ChannelBeta,
		// No release version at all.
		"8772440-dirty": ChannelStable,
		"dev":           ChannelStable,
		"":              ChannelStable,
	} {
		if got := AutoChannel(version); got != want {
			t.Errorf("AutoChannel(%q) = %s, want %s", version, got, want)
		}
	}

	// A channel chosen by hand stays as it is, whatever the version.
	for _, tc := range []struct{ channel, version, want string }{
		{ChannelAuto, "0.1.0-rc.2", ChannelBeta},
		{ChannelAuto, "0.1.0", ChannelStable},
		{ChannelAuto, "0.0.0-dev", ChannelBeta},
		{ChannelStable, "0.1.0-rc.2", ChannelStable},
		{ChannelStable, "0.1.0", ChannelStable},
		{ChannelBeta, "0.1.0", ChannelBeta},
		{ChannelBeta, "0.1.0-rc.2", ChannelBeta},
	} {
		if got := (Cloud{Channel: tc.channel}).EffectiveChannel(tc.version); got != tc.want {
			t.Errorf("%s on %s: %s, want %s", tc.channel, tc.version, got, tc.want)
		}
	}

	// Validation of the whole configuration.
	for _, s := range []string{ChannelAuto, ChannelStable, ChannelBeta} {
		c := Default()
		c.Cloud.Channel = s
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "nightly"} {
		c := Default()
		c.Cloud.Channel = s
		if err := c.Validate(); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestLoadSaveChannel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func() string {
		t.Helper()
		c, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return c.Cloud.Channel
	}
	if Default().Cloud.Channel != ChannelAuto {
		t.Fatalf("default channel %q", Default().Cloud.Channel)
	}
	// A first install writes no [cloud] section: auto.
	write("[server]\nlisten = \"0.0.0.0:28443\"\n\n[security]\nentry = \"mp5nwpv8atey\"\n")
	if got := load(); got != ChannelAuto {
		t.Fatalf("first install: %q", got)
	}
	// A channel in the file, as earlier versions saved it or someone
	// wrote it, is kept as it is.
	for _, s := range []string{ChannelStable, ChannelBeta, ChannelAuto} {
		write("[cloud]\nenabled = true\nchannel = \"" + s + "\"\n")
		if got := load(); got != s {
			t.Fatalf("channel %s: %q", s, got)
		}
	}
	for _, s := range []string{"nightly", ""} {
		write("[cloud]\nchannel = \"" + s + "\"\n")
		if _, err := Load(path); err == nil {
			t.Fatalf("channel %q accepted", s)
		}
	}

	// Saved, auto leaves no channel in the file (a version from before
	// auto then reads its default, stable, instead of refusing to start);
	// the others are written.
	c := Default()
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(path)
	if strings.Contains(string(body), "channel") {
		t.Fatalf("auto written to the file:\n%s", body)
	}
	if got := load(); got != ChannelAuto {
		t.Fatalf("auto after save: %q", got)
	}
	if c.Cloud.Channel != ChannelAuto {
		t.Fatal("Save changed the caller's configuration")
	}
	for _, s := range []string{ChannelStable, ChannelBeta} {
		c.Cloud.Channel = s
		if err := Save(path, c, 0o600, -1, -1); err != nil {
			t.Fatal(err)
		}
		body, _ := os.ReadFile(path)
		if !strings.Contains(string(body), "channel = '"+s+"'") {
			t.Fatalf("%s not written:\n%s", s, body)
		}
		if got := load(); got != s {
			t.Fatalf("%s after save: %q", s, got)
		}
	}
}

// How long the entry lets a browser in: 12 hours unless set, 1 to 720, and
// kept when the helper saves the file for another change.
func TestLoadEntryHours(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if Default().Security.EntryHours != DefaultEntryHours || DefaultEntryHours != 12 {
		t.Fatalf("default: %d", Default().Security.EntryHours)
	}
	// Unset (an upgraded installation, or a first install of 0.1.0-rc.2).
	write("[security]\nentry = \"mp5nwpv8atey\"\n")
	if c, err := Load(path); err != nil || c.Security.EntryHours != DefaultEntryHours {
		t.Fatalf("unset: %+v %v", c.Security, err)
	}
	// As the package's first install writes it.
	write("[security]\nentry = \"mp5nwpv8atey\"\n# comment\nentry_hours = 12\n")
	if c, err := Load(path); err != nil || c.Security.EntryHours != 12 {
		t.Fatalf("first install: %+v %v", c.Security, err)
	}
	for _, h := range []int{EntryHoursMin, 24, EntryHoursMax} {
		write(fmt.Sprintf("[security]\nentry_hours = %d\n", h))
		if c, err := Load(path); err != nil || c.Security.EntryHours != h {
			t.Fatalf("%d hours: %+v %v", h, c.Security, err)
		}
		if !ValidEntryHours(h) {
			t.Fatalf("%d hours not valid", h)
		}
	}
	for _, body := range []string{"entry_hours = 0", "entry_hours = -3", "entry_hours = 721", "entry_hours = \"12\"", "entry_hours = 1.5"} {
		write("[security]\n" + body + "\n")
		if _, err := Load(path); err == nil {
			t.Fatalf("%s: loaded", body)
		}
	}
	for _, h := range []int{0, -1, EntryHoursMax + 1} {
		if ValidEntryHours(h) {
			t.Fatalf("%d hours valid", h)
		}
	}
	// Saved and loaded again, the entry with it.
	c := Default()
	c.Security.Entry, c.Security.EntryHours = "Saved_entry-1", 48
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || c.Security.EntryHours != 48 || c.Security.Entry != "Saved_entry-1" {
		t.Fatalf("after save: %+v %v", c.Security, err)
	}
	c.Security.EntryHours = 0
	if err := Save(path, c, 0o600, -1, -1); err == nil {
		t.Fatal("saved 0 hours")
	}
}

// testHash has the form of a password hash of internal/auth.
const testHash = "$argon2id$v=19$m=65536,t=3,p=1$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"

func TestBasicAuthRules(t *testing.T) {
	for value, rule := range map[string]string{
		"admin":                                 "",
		"Ops Team":                              "",
		"Équipe ops":                            "",
		"a@b.example":                           "",
		strings.Repeat("a", BasicAuthUserMax):   "",
		strings.Repeat("é", BasicAuthUserMax):   "",
		"":                                      "required",
		strings.Repeat("a", BasicAuthUserMax+1): "max_length",
		"user:name":                             "pattern",
		"two\nlines":                            "pattern",
		"tab\there":                             "pattern",
		"nul\x00":                               "pattern",
		"del\x7f":                               "pattern",
		"bad\xffutf8":                           "pattern",
	} {
		if got := BasicAuthUserRule(value); got != rule {
			t.Errorf("%q: rule %q, want %q", value, got, rule)
		}
	}
	for hash, ok := range map[string]bool{
		testHash:                            true,
		"":                                  false,
		"$argon2i$v=19$m=65536,t=3,p=1$a$b": false,
		"plain-password":                    false,
		testHash + " ":                      false,
		testHash + "\n":                     false,
		"$argon2id$" + strings.Repeat("a", maxBasicAuthHash): false,
	} {
		if ValidBasicAuthHash(hash) != ok {
			t.Errorf("hash %q: valid %v", hash, !ok)
		}
	}
	for _, tc := range []struct {
		user, hash string
		ok         bool
	}{
		{"", "", true},
		{"admin", testHash, true},
		{"admin", "", false},
		{"", testHash, false},
		{"a:b", testHash, false},
	} {
		if ValidBasicAuth(tc.user, tc.hash) != tc.ok {
			t.Errorf("%q %q: valid %v", tc.user, tc.hash, !tc.ok)
		}
	}
}

// Basic Auth is off unless both keys are set; set, both are saved and
// loaded again with the rest of the file; off, neither is written (the
// file looks as before the feature). A bad value is refused without being
// repeated.
func TestLoadSaveBasicAuth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if Default().Security.BasicAuthOn() {
		t.Fatal("on by default")
	}
	write("[security]\nentry = \"mp5nwpv8atey\"\n")
	if c, err := Load(path); err != nil || c.Security.BasicAuthOn() {
		t.Fatalf("unset: %+v %v", c.Security, err)
	}
	write("[security]\nbasic_auth_user = \"gate-keeper\"\nbasic_auth_hash = '" + testHash + "'\n")
	c, err := Load(path)
	if err != nil || !c.Security.BasicAuthOn() || c.Security.BasicAuthUser != "gate-keeper" || c.Security.BasicAuthHash != testHash {
		t.Fatalf("set: %+v %v", c.Security, err)
	}
	for _, body := range []string{
		"basic_auth_user = \"gate-keeper\"",
		"basic_auth_hash = '" + testHash + "'",
		"basic_auth_user = \"secret:user\"\nbasic_auth_hash = '" + testHash + "'",
		"basic_auth_user = \"gate-keeper\"\nbasic_auth_hash = \"secret-plain-text\"",
	} {
		write("[security]\n" + body + "\n")
		_, err := Load(path)
		if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "gate-keeper") || strings.Contains(err.Error(), "argon2id$v") {
			t.Fatalf("%s: %v", body, err)
		}
	}

	c = Default()
	c.Security.Entry, c.Security.EntryHours = "Saved_entry-1", 6
	c.Security.BasicAuthUser, c.Security.BasicAuthHash = "gate-keeper", testHash
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got.Security != c.Security {
		t.Fatalf("after save: %+v %v", got.Security, err)
	}
	c.Security.BasicAuthUser, c.Security.BasicAuthHash = "", ""
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(path)
	if strings.Contains(string(body), "basic_auth") {
		t.Fatalf("off written to the file:\n%s", body)
	}
	if got, err := Load(path); err != nil || got.Security.BasicAuthOn() || got.Security.Entry != "Saved_entry-1" {
		t.Fatalf("off after save: %+v %v", got.Security, err)
	}
	c.Security.BasicAuthUser = "half-set"
	if err := Save(path, c, 0o600, -1, -1); err == nil {
		t.Fatal("saved a user name without a hash")
	}
}
