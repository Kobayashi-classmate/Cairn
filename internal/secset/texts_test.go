// SPDX-License-Identifier: AGPL-3.0-only

package secset

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every setting has its texts in both of the web UI's locales
// (web/src/locales/<locale>/settings.json): a label and a hint under
// settings.security.items.<name>, a text for each option of a choice
// under .options.<option>, the meaning of 0 under .zero for a count
// that has one (Zero), and every group a title under
// settings.security.groups.<group>. This is the one list of what a new
// setting needs in the locales (see defs.go).
func TestEverySettingHasItsTexts(t *testing.T) {
	for _, locale := range []string{"en", "zh-CN"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "locales", locale, "settings.json"))
		if err != nil {
			t.Fatal(err)
		}
		var tree map[string]any
		if err := json.Unmarshal(data, &tree); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		text := func(key string) {
			t.Helper()
			var v any = map[string]any{"settings": tree}
			for _, part := range strings.Split(key, ".") {
				m, _ := v.(map[string]any)
				v = m[part]
			}
			if s, ok := v.(string); !ok || strings.TrimSpace(s) == "" {
				t.Errorf("%s: no text for %s", locale, key)
			}
		}
		groups := map[string]bool{}
		for _, d := range PanelDefs() {
			item := "settings.security.items." + Name(d.Key)
			text(item + ".label")
			text(item + ".hint")
			if d.Zero {
				text(item + ".zero")
			}
			for _, o := range d.Options {
				text(item + ".options." + o)
			}
			if !groups[d.Group] {
				groups[d.Group] = true
				text("settings.security.groups." + d.Group)
			}
		}
	}
}
