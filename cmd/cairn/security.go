// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// splitSecurityArgs takes the action (list when none is given) and, for
// defaults, the settings named before the flags off the command line; the
// rest are the flags (and whatever follows them, more names).
func splitSecurityArgs(args []string) (action string, names, rest []string) {
	action = "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		names, args = append(names, args[0]), args[1:]
	}
	return action, names, args
}

// securityList prints every security setting with its value, default and
// range, as stored in the database.
func (c *cli) securityList() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	reg := secset.Panel()
	ignored, err := reg.Load(ctx, c.db)
	if err != nil {
		return err
	}
	for _, line := range c.renderSecurity(reg, ignored) {
		fmt.Println(line)
	}
	return nil
}

func (c *cli) renderSecurity(reg *secset.Registry, ignored []string) []string {
	lines := []string{c.t("cli.security.list", nil)}
	for _, it := range reg.Items() {
		data := map[string]any{
			"Name": secset.Name(it.Key), "Value": c.securityValue(it.Def, it.Value), "Default": c.securityValue(it.Def, it.Default),
			"Changed": it.Changed,
		}
		switch it.Kind {
		case secset.KindInt, secset.KindDuration:
			data["Range"] = c.t("cli.security.range", map[string]any{
				"Min": c.securityValue(it.Def, strconv.FormatInt(it.Min, 10)), "Max": c.securityValue(it.Def, strconv.FormatInt(it.Max, 10))})
		case secset.KindEnum:
			data["Range"] = c.t("cli.security.options", map[string]any{"Options": strings.Join(it.Options, ", ")})
		case secset.KindList:
			data["Range"] = c.t("cli.security.max_items", map[string]any{"Max": it.MaxItems})
		}
		lines = append(lines, c.t("cli.security.item", data))
	}
	if len(ignored) > 0 {
		names := make([]string, len(ignored))
		for i, k := range ignored {
			names[i] = secset.Name(k)
		}
		lines = append(lines, c.t("cli.security.ignored", map[string]any{"Names": strings.Join(names, ", ")}))
	}
	return append(lines, c.t("cli.security.defaults_hint", nil))
}

// securityValue writes a stored value for the console: durations in days,
// hours, minutes and seconds (1h30m), switches as on or off, lists with
// their entries separated by commas.
func (c *cli) securityValue(d secset.Def, stored string) string {
	switch d.Kind {
	case secset.KindDuration:
		n, err := strconv.ParseInt(stored, 10, 64)
		if err != nil {
			return stored
		}
		return formatSeconds(n)
	case secset.KindBool:
		if stored == secset.On {
			return c.t("cli.security.on", nil)
		}
		return c.t("cli.security.off", nil)
	case secset.KindList:
		if stored == "" {
			return c.t("cli.security.none", nil)
		}
		return strings.Join(d.Typed(stored).([]string), ", ")
	}
	return stored
}

// formatSeconds writes a duration as 7d, 2h, 1h30m, 90s: its largest
// units, without the ones that are zero.
func formatSeconds(n int64) string {
	if n <= 0 {
		return strconv.FormatInt(n, 10) + "s"
	}
	var b strings.Builder
	for _, u := range []struct {
		secs int64
		unit string
	}{{86400, "d"}, {3600, "h"}, {60, "m"}, {1, "s"}} {
		if n >= u.secs {
			fmt.Fprintf(&b, "%d%s", n/u.secs, u.unit)
			n %= u.secs
		}
	}
	return b.String()
}

// securityDefaults puts the named security settings, or all of them, back
// to their defaults directly in the database: the way back when a value
// set in the panel keeps the administrator out. The running panel reads
// the settings again within secset.Reload.
func (c *cli) securityDefaults(names []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	reg := secset.Panel()
	keys := make([]string, 0, len(names))
	for _, n := range names {
		d, ok := reg.Find(n)
		if !ok {
			return errors.New(c.t("cli.security.unknown", map[string]any{"Name": n, "Names": securityNames(reg)}))
		}
		keys = append(keys, d.Key)
	}
	changes, err := reg.Reset(ctx, c.db, keys...)
	var se *secset.Error
	if errors.As(err, &se) && se.Rule == secset.RuleConflict {
		return errors.New(c.t("cli.security.conflict", map[string]any{"Name": secset.Name(se.Key), "Other": secset.Name(se.Other)}))
	}
	if err != nil {
		return err
	}
	if len(changes) == 0 {
		fmt.Println(c.t("cli.security.nothing", nil))
		return nil
	}
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "settings.security", Params: map[string]any{"changes": reg.Params(changes)},
		Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	fmt.Println(c.t("cli.security.reset", map[string]any{"Count": len(changes)}))
	for _, ch := range changes {
		d, _ := reg.Def(ch.Key)
		fmt.Println(c.t("cli.security.change", map[string]any{
			"Name": secset.Name(ch.Key), "Old": c.securityValue(d, ch.Old), "New": c.securityValue(d, ch.New)}))
	}
	fmt.Println(c.t("cli.security.reload", map[string]any{"Seconds": int(secset.Reload / time.Second)}))
	return nil
}

// securityNames lists the settings' names for an error.
func securityNames(reg *secset.Registry) string {
	var names []string
	for _, it := range reg.Items() {
		names = append(names, secset.Name(it.Key))
	}
	return strings.Join(names, ", ")
}
