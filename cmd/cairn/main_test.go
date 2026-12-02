// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/i18n"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// reset-panel-cert makes a new self-signed certificate only when --name is
// given, even empty (the host name).
func TestNameFlag(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		name  string
		renew bool
	}{
		{nil, "", false},
		{[]string{"--lang", "en"}, "", false},
		{[]string{"--name", "panel.example.com"}, "panel.example.com", true},
		{[]string{"--name=My server"}, "My server", true},
		{[]string{"--name="}, "", true},
		{[]string{"-name", ""}, "", true},
	} {
		f := flag.NewFlagSet("cairn reset-panel-cert", flag.ContinueOnError)
		f.String("lang", "", "")
		var name string
		var renew bool
		nameFlag(f, &name, &renew)
		if err := f.Parse(tc.args); err != nil {
			t.Fatalf("%q: %v", tc.args, err)
		}
		if name != tc.name || renew != tc.renew {
			t.Errorf("%q: name %q renew %v, want %q %v", tc.args, name, renew, tc.name, tc.renew)
		}
	}
}

// A refused name is explained in the console's language.
func TestNameErrorIsTranslated(t *testing.T) {
	catalog, err := i18n.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	_, long := tlsutil.CleanName(strings.Repeat("a", tlsutil.MaxNameLength+1))
	_, control := tlsutil.CleanName("two\nlines")
	for _, locale := range []string{"en", "zh-CN"} {
		c := &cli{catalog: catalog, locale: locale}
		if got := c.nameError(long).Error(); !strings.Contains(got, "64") || strings.HasPrefix(got, "cli.") {
			t.Errorf("%s, too long: %q", locale, got)
		}
		if got := c.nameError(control).Error(); strings.HasPrefix(got, "cli.") || got == c.nameError(long).Error() {
			t.Errorf("%s, not printable: %q", locale, got)
		}
	}
}

func TestColonHex(t *testing.T) {
	if got := colonHex([]byte{0xab, 0x01, 0xff}); got != "AB:01:FF" {
		t.Fatalf("colonHex: %q", got)
	}
}
