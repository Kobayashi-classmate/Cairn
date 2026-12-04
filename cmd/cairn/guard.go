// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// guardPermanent is how far ahead a ban's end is shown as permanent: bans
// made permanent in the panel end guard.Permanent (ten years) after they
// start.
const guardPermanent = 5 * 365 * 24 * time.Hour

// guardCommand is what cairn guard was asked to do: show the status, lift
// the bans of an address or every ban, or switch intrusion prevention off.
type guardCommand struct {
	action  string // status, unban or off
	address string // unban: the address or ban key
	all     bool   // unban: every ban
}

// splitGuardArgs takes the action (status when none is given) and, for
// unban, an address given before the flags off the command line; the rest
// are the flags (and whatever follows them).
func splitGuardArgs(args []string) (action, address string, rest []string) {
	action = "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	if action == "unban" && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		address, args = args[0], args[1:]
	}
	return action, address, args
}

// checkGuardCommand checks a command against the arguments left after the
// flags: unban takes one address (before or after the flags) or --all, the
// other actions nothing.
func checkGuardCommand(cmd guardCommand, extra []string) (guardCommand, bool) {
	switch cmd.action {
	case "status", "off":
		return cmd, cmd.address == "" && !cmd.all && len(extra) == 0
	case "unban":
		if cmd.address == "" && len(extra) == 1 {
			cmd.address, extra = extra[0], nil
		}
		return cmd, len(extra) == 0 && (cmd.address == "") == cmd.all
	}
	return cmd, false
}

// guard runs cairn guard: root's way back in from the server's console
// when intrusion prevention banned the administrator's own address.
func (c *cli) guard(cmd guardCommand) error {
	switch cmd.action {
	case "unban":
		return c.guardUnban(cmd)
	case "off":
		return c.guardOff()
	}
	st, err := c.guardStatus()
	if err != nil {
		return err
	}
	for _, line := range c.renderGuardStatus(st, time.Now(), time.Local) {
		fmt.Println(line)
	}
	return nil
}

func (c *cli) guardStatus() (helperapi.GuardStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var st helperapi.GuardStatus
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	// One ended ban is the least a status can ask for: they are not shown.
	if err := h.Call(ctx, helperapi.ActionGuardStatus, helperapi.Caller{Source: "cli"}, helperapi.GuardStatusRequest{History: 1}, &st); err != nil {
		return st, c.guardError(err, "")
	}
	return st, nil
}

// renderGuardStatus tells whether intrusion prevention is on, whether its
// service answers, and the bans, with their ends in loc: one line each.
func (c *cli) renderGuardStatus(st helperapi.GuardStatus, now time.Time, loc *time.Location) []string {
	if !st.Configured || !st.Enabled {
		return []string{c.t("cli.guard.off_status", nil)}
	}
	if !st.Running || st.Daemon == nil {
		return []string{c.t("cli.guard.not_running_status", nil)}
	}
	lines := []string{c.t("cli.guard.on", nil)}
	bans := slices.Clone(st.Daemon.Bans)
	if len(bans) == 0 {
		lines = append(lines, c.t("cli.guard.no_bans", nil))
		return append(lines, c.guardSettings(st)...)
	}
	slices.SortStableFunc(bans, func(a, b guard.Ban) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), strings.Compare(a.Key, b.Key), strings.Compare(a.Set, b.Set))
	})
	lines = append(lines, c.t("cli.guard.bans", map[string]any{"Count": len(bans)}))
	for _, b := range bans {
		lines = append(lines, c.t("cli.guard.ban", map[string]any{
			"Address": guardAddress(b.Key),
			"Where":   c.guardWhere(b.Set, st),
			"Source":  c.guardSource(b.Source),
			"Until":   c.guardUntil(b.End, now, loc),
			"Offence": b.Offence,
		}))
	}
	lines = append(lines, c.t("cli.guard.unban_hint", nil))
	return append(lines, c.guardSettings(st)...)
}

// guardSettings tells the settings: each source's rule and the tuning.
func (c *cli) guardSettings(st helperapi.GuardStatus) []string {
	probe, tuning := guard.DefaultProbeSource(), guard.DefaultTuning()
	if st.Probe != nil {
		probe = *st.Probe
	}
	if st.Tuning != nil {
		tuning = st.Tuning.Filled()
	}
	lines := []string{c.t("cli.guard.settings", nil)}
	for _, src := range []struct {
		name string
		s    guard.Source
	}{{guard.SourceSSH, st.SSH}, {guard.SourcePanel, st.Panel}, {guard.SourceProbe, probe}} {
		lines = append(lines, c.t("cli.guard.rule", map[string]any{
			"Source": c.guardSource(src.name), "On": src.s.Enabled, "Failures": src.s.MaxFailures,
			"Window": c.guardDuration(src.s.WindowSeconds), "Ban": c.guardDuration(src.s.BanSeconds), "All": src.s.Scope == guard.ScopeAll,
		}))
	}
	return append(lines, c.t("cli.guard.tuning", map[string]any{
		"Escalated": c.guardDuration(tuning.MaxEscalatedSeconds), "Forget": c.guardDuration(tuning.ForgetSeconds),
		"History": tuning.HistoryDays, "Exempt": c.guardDuration(tuning.ExemptSeconds),
	}))
}

// guardDuration writes a time of the settings shortly: 7d, 1h30m, 10m,
// 45s; permanent for the ban time that stands for it.
func (c *cli) guardDuration(seconds int) string {
	d := time.Duration(seconds) * time.Second
	if d >= guardPermanent {
		return c.t("cli.guard.permanent", nil)
	}
	var b strings.Builder
	for _, u := range []struct {
		unit time.Duration
		sign string
	}{{24 * time.Hour, "d"}, {time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}} {
		if n := d / u.unit; n > 0 {
			b.WriteString(strconv.FormatInt(int64(n), 10) + u.sign)
			d -= n * u.unit
		}
	}
	if b.Len() == 0 {
		return "0s"
	}
	return b.String()
}

// guardAddress shows a ban's key: an IPv4 address without its /32, an
// IPv6 /64 as it is (cairn guard unban takes both).
func guardAddress(key string) string {
	return strings.TrimSuffix(key, "/32")
}

func joinPorts(ports []int) string {
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = strconv.Itoa(p)
	}
	return strings.Join(s, ", ")
}

// guardWhere tells where a ban blocks the address.
func (c *cli) guardWhere(set string, st helperapi.GuardStatus) string {
	switch set {
	case helperapi.GuardSetSSH:
		return c.t("cli.guard.set.ssh", map[string]any{"Ports": joinPorts(st.SSHPorts)})
	case helperapi.GuardSetPanel:
		return c.t("cli.guard.set.panel", map[string]any{"Ports": joinPorts(st.PanelPorts)})
	case helperapi.GuardSetAll:
		return c.t("cli.guard.set.all", nil)
	}
	return set
}

// guardSource tells what made a ban.
func (c *cli) guardSource(source string) string {
	switch source {
	case guard.SourceSSH, guard.SourcePanel, guard.SourceProbe, guard.SourceManual:
		return c.t("cli.guard.source."+source, nil)
	}
	return source
}

// guardUntil tells when a ban ends: permanent for one that ends
// guardPermanent or more from now, else the local time.
func (c *cli) guardUntil(end int64, now time.Time, loc *time.Location) string {
	t := time.Unix(end, 0)
	if t.Sub(now) >= guardPermanent {
		return c.t("cli.guard.permanent", nil)
	}
	return c.t("cli.guard.until", map[string]any{"Time": t.In(loc).Format("2006-01-02 15:04")})
}

// guardUnban lifts every ban of an address (in every set), or every ban,
// and lists the addresses set free.
func (c *cli) guardUnban(cmd guardCommand) error {
	req := helperapi.GuardUnbanRequest{All: cmd.all}
	if !cmd.all {
		if _, ok := helperapi.GuardBanKey(cmd.address); !ok {
			return errors.New(c.t("cli.guard.bad_address", map[string]any{"Address": cmd.address}))
		}
		req.Address = cmd.address
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	var res helperapi.GuardBans
	if err := h.Call(ctx, helperapi.ActionGuardUnban, helperapi.Caller{Source: "cli"}, req, &res); err != nil {
		return c.guardError(err, cmd.address)
	}
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "guard.unban", Result: "ok", Source: "cli",
		Params: map[string]any{"address": req.Address, "all": req.All, "count": len(res.Bans)}}); err != nil {
		return err
	}
	fmt.Println(c.guardUnbanned(res.Bans))
	return nil
}

// guardUnbanned says which bans were lifted.
func (c *cli) guardUnbanned(bans []guard.Ban) string {
	if len(bans) == 0 {
		return c.t("cli.guard.unban_none", nil)
	}
	var addrs []string
	for _, b := range bans {
		if a := guardAddress(b.Key); !slices.Contains(addrs, a) {
			addrs = append(addrs, a)
		}
	}
	return c.t("cli.guard.unbanned", map[string]any{"Count": len(bans), "Addresses": strings.Join(addrs, ", ")})
}

// guardOffRequest is the settings with intrusion prevention switched off
// and the sources' settings and the tuning kept (the status has them all),
// so that switching it on again in the panel brings back what was set.
func guardOffRequest(st helperapi.GuardStatus) helperapi.GuardSettings {
	s := st.GuardSettings
	s.Enabled = false
	return s
}

// guardOff switches intrusion prevention off through the helper, as the
// panel's switch does: its service stops and its table goes, with every
// ban in it.
func (c *cli) guardOff() error {
	st, err := c.guardStatus()
	if err != nil {
		return err
	}
	if !st.Configured || !st.Enabled {
		fmt.Println(c.t("cli.guard.already_off", nil))
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	if err := h.Call(ctx, helperapi.ActionGuardSettings, helperapi.Caller{Source: "cli"}, guardOffRequest(st), nil); err != nil {
		return c.guardError(err, "")
	}
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "guard.settings", Params: map[string]any{"enabled": false}, Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	fmt.Println(c.t("cli.guard.off", nil))
	return nil
}

// guardError words the helper's guard errors for the console; others are
// left as they are.
func (c *cli) guardError(err error, address string) error {
	var he *helperapi.Error
	if !errors.As(err, &he) {
		return err
	}
	switch he.Code {
	case helperapi.CodeGuardNotRunning, helperapi.CodeGuardDisabled, helperapi.CodeGuardNotBanned, helperapi.CodeGuardAddress:
		return errors.New(c.t("cli.guard.error."+strings.TrimPrefix(he.Code, "guard."), map[string]any{"Address": address}))
	case helperapi.CodeGuardFailed:
		detail, _ := he.Params["detail"].(string)
		return errors.New(c.t("cli.guard.error.failed", map[string]any{"Detail": detail}))
	}
	return err
}
