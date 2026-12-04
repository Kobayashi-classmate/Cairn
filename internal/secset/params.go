// SPDX-License-Identifier: AGPL-3.0-only

package secset

import (
	"strconv"
	"strings"
	"time"
)

// Reload is how often the running panel reads the stored values again
// (Load), to take up what the command line changed in the database.
const Reload = 30 * time.Second

// Name is a key without "security.": how the settings page and the
// command line name a setting.
func Name(key string) string { return strings.TrimPrefix(key, keyPrefix) }

// Find returns the definition of a setting named by its key or its Name.
func (r *Registry) Find(name string) (Def, bool) {
	if d, ok := r.defs[name]; ok {
		return d, true
	}
	d, ok := r.defs[keyPrefix+name]
	return d, ok
}

// Typed is a stored form as the API and the audit log give it: an int64
// for counts and durations (seconds), a bool for switches, the string for
// choices, a []string (never nil) for lists.
func (d Def) Typed(stored string) any {
	switch d.Kind {
	case KindInt, KindDuration:
		if n, err := strconv.ParseInt(stored, 10, 64); err == nil {
			return n
		}
	case KindBool:
		return stored == On
	case KindList:
		return splitList(stored)
	}
	return stored
}

// Params are changes as the audit log and notifications carry them: the
// key, the kind of setting (so that a reader formats the values without
// definitions of its own), the old and the new value (Typed), and whether
// the new one is the default asked for as such. Values of security
// settings are no secrets.
func (r *Registry) Params(changes []Change) []map[string]any {
	out := make([]map[string]any, 0, len(changes))
	for _, c := range changes {
		d := r.defs[c.Key]
		out = append(out, map[string]any{"key": c.Key, "kind": string(d.Kind), "old": d.Typed(c.Old), "new": d.Typed(c.New), "reset": c.Reset})
	}
	return out
}
