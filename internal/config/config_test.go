// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
