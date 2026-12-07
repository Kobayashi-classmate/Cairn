// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// Exemption times an administrator's address may be given.
const (
	// MinExempt is twice the panel's renewal interval (a minute): an
	// exemption renewed a minute ago still has a minute left.
	MinExempt = 2 * time.Minute
	MaxExempt = 24 * time.Hour
)

const (
	// maxBans bounds the bans in force at once, below what one set holds:
	// an attack from more addresses than this (IPv6 gives an attacker as
	// many /64s as it likes) is not banned further until bans expire.
	maxBans = 50000
	// maxOffences bounds the addresses whose earlier bans are remembered.
	maxOffences = 200000
	// saveInterval is the least time between two writes of the state; a
	// change in between is written by the next Tick.
	saveInterval = time.Second
	// futureSlack is how far ahead of the clock a journal entry's time
	// may be before it is taken for now.
	futureSlack = time.Minute
)

// Errors of the requests an administrator makes.
var (
	ErrDisabled   = errors.New("guard: the guard is off")
	ErrAddress    = errors.New("guard: not an address that can be banned")
	ErrAllowed    = errors.New("guard: the address is on the list of those never banned")
	ErrDuration   = errors.New("guard: time out of range")
	ErrNotBanned  = errors.New("guard: no such ban")
	ErrUnknownSet = errors.New("guard: unknown set")
)

// Status is the guard's state for the panel.
type Status struct {
	Enabled bool `json:"enabled"`
	// Table: the nftables table is loaded.
	Table bool `json:"table"`
	// Seq is the number of the last ban made.
	Seq  uint64 `json:"seq"`
	Bans []Ban  `json:"bans"`
	// History holds the bans that ended, newest first.
	History []Record `json:"history"`
	// Exempt lists the addresses currently exempt: they reach the panel's
	// ports whatever they are banned in.
	Exempt []string `json:"exempt"`
	// ExemptSSH lists the addresses that reach the SSH ports whatever
	// they are banned in: the clients of SSH tunnels to a panel that
	// listens on this machine only (ExemptSSH).
	ExemptSSH []string `json:"exemptSsh"`
	// Tracked counts the addresses with failures in their window.
	Tracked int `json:"tracked"`
	// Last24h counts the bans made in the last 24 hours, in whole hours
	// (the current one and the 23 before it); Daily the bans made on each
	// of the last days (UTC) that had any, oldest first. Unlike History,
	// neither is cut short on a busy day.
	Last24h int        `json:"last24h"`
	Daily   []DayCount `json:"daily"`
}

// DayCount is how many bans were made on a day (UTC, "2006-01-02").
type DayCount struct {
	Day   string `json:"day"`
	Count int    `json:"count"`
}

// Engine decides. Its methods may be called from several goroutines.
type Engine struct {
	mu    sync.Mutex
	cfg   Config
	allow []netip.Prefix
	// proxies are the trusted proxies: never blocked from the panel.
	proxies []netip.Prefix
	rules   Rules
	tr      *tracker
	st      state
	exempt  map[netip.Prefix]time.Time
	// exemptSSH is ExemptSSH's: until when each address reaches SSH.
	exemptSSH map[netip.Prefix]time.Time
	fw        Firewall
	now       func() time.Time
	log       *slog.Logger
	// statePath is where the state is saved ("" in tests: nowhere).
	statePath string
	dirty     bool
	saved     time.Time
	saveEvery time.Duration
	// stale: an nft command failed, so the table may not be what the
	// records say. Tick loads it again.
	stale bool
	// fullWarned is when the limit of bans was last logged.
	fullWarned time.Time
}

// NewEngine makes an engine that is off until SetConfig.
func NewEngine(fw Firewall, rules Rules, statePath string, log *slog.Logger) *Engine {
	e := &Engine{rules: rules, tr: newTracker(trackerMax), fw: fw, now: time.Now, log: log, statePath: statePath, saveEvery: saveInterval,
		st: state{Offences: map[string]offence{}}, exempt: map[netip.Prefix]time.Time{}, exemptSSH: map[netip.Prefix]time.Time{}}
	if statePath != "" {
		st, err := loadState(statePath)
		if err != nil {
			log.Error("state not read, starting without the earlier bans", "path", statePath, "err", err)
		}
		e.st = st
		keptExempt(st.Exempt, e.exempt)
		keptExempt(st.ExemptSSH, e.exemptSSH)
	}
	return e
}

// keptExempt reads the exemptions a state file kept.
func keptExempt(kept map[string]int64, into map[netip.Prefix]time.Time) {
	for k, until := range kept {
		if key, err := netip.ParsePrefix(k); err == nil {
			into[key] = time.Unix(until, 0)
		}
	}
}

// exemptKept is the exemptions as the state file keeps them.
func exemptKept(m map[netip.Prefix]time.Time) map[string]int64 {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]int64, len(m))
	for key, until := range m {
		out[key.String()] = until.Unix()
	}
	return out
}

func setKnown(set string) bool {
	return set == SetAll || set == SourceSSH || set == SourcePanel
}

// spec is the table for the current configuration and bans.
func (e *Engine) spec(now time.Time) TableSpec {
	spec := TableSpec{SSHPorts: e.cfg.SSHPorts, PanelPorts: e.cfg.PanelPorts, Allow: e.allow, Proxies: e.proxies, Elements: map[string][]Element{}}
	for _, b := range e.st.Bans {
		key, err := netip.ParsePrefix(b.Key)
		if ttl := time.Unix(b.End, 0).Sub(now); err == nil && setKnown(b.Set) && ttl > 0 {
			spec.Elements[b.Set] = append(spec.Elements[b.Set], Element{key, ttl})
		}
	}
	for key, until := range e.exempt {
		if ttl := until.Sub(now); ttl > 0 {
			spec.Elements[setExempt] = append(spec.Elements[setExempt], Element{key, ttl})
		}
	}
	for key, until := range e.exemptSSH {
		if ttl := until.Sub(now); ttl > 0 {
			spec.Elements[setExemptSSH] = append(spec.Elements[setExemptSSH], Element{key, ttl})
		}
	}
	return spec
}

// apply makes the table what the records say: gone while the guard is
// off. A failure leaves it marked stale for Tick to try again.
func (e *Engine) apply(ctx context.Context) error {
	var err error
	switch {
	case e.cfg.Enabled:
		err = e.fw.Load(ctx, e.spec(e.now()))
	case e.fw.Present(ctx):
		err = e.fw.Delete(ctx)
	}
	e.stale = err != nil
	return err
}

// end moves the bans keep refuses into the history.
func (e *Engine) end(now time.Time, reason string, ended func(Ban) bool) []Ban {
	var gone []Ban
	e.st.Bans = slices.DeleteFunc(e.st.Bans, func(b Ban) bool {
		if !ended(b) {
			return false
		}
		gone = append(gone, b)
		e.st.History = append(e.st.History, Record{Ban: b, Ended: now.Unix(), EndReason: reason})
		return true
	})
	if len(gone) > 0 {
		e.dirty = true
	}
	return gone
}

// within reports whether every address of key is in one of the networks.
func within(key netip.Prefix, nets []netip.Prefix) bool {
	for _, n := range nets {
		if n.Bits() <= key.Bits() && n.Contains(key.Addr()) {
			return true
		}
	}
	return false
}

func contains(nets []netip.Prefix, a netip.Addr) bool {
	for _, n := range nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

// SetConfig takes a new configuration and rebuilds the table: the bans
// keep the time they have left. Bans of a source that is now off, and of
// addresses now never banned, end; with the guard off all of them do.
func (e *Engine) SetConfig(ctx context.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg, e.allow, e.proxies = cfg, cfg.allowed(), cfg.proxies()
	now := e.now()
	e.unlisted(now)
	if !cfg.Enabled {
		e.end(now, EndUnbanned, func(Ban) bool { return true })
		e.tr = newTracker(trackerMax)
		clear(e.exempt)
		clear(e.exemptSSH)
		e.dirty = true
	} else {
		// The guard was switched on anew since the bans on record were
		// made: switching it off lifted them, whether or not the daemon
		// was there to hear. Told by the time changing, not by comparing
		// it with the bans' own, which a step of the clock could upset.
		if cfg.EnabledSince != 0 && cfg.EnabledSince != e.st.Since {
			e.end(now, EndUnbanned, func(Ban) bool { return true })
			e.st.Since = cfg.EnabledSince
			e.dirty = true
		}
		e.end(now, EndAllowed, func(b Ban) bool {
			key, err := netip.ParsePrefix(b.Key)
			if err != nil || within(key, e.allow) {
				return true
			}
			// A trusted proxy reaches the panel whatever happens: its bans
			// for the panel's sake end; those for SSH stay.
			if (b.Source == SourcePanel || b.Source == SourceProbe) && within(key, e.proxies) {
				return true
			}
			_, on := cfg.source(b.Source)
			return b.Source != SourceManual && !on
		})
	}
	e.expire(now)
	err := e.apply(ctx)
	e.save()
	return err
}

// unlisted notes the networks that were on the list of addresses never
// banned in the configuration before and are not in this one, with the
// time: Handle leaves alone what their addresses did until then. The list
// before comes from the state, so that a change made while the daemon was
// not running is seen too.
func (e *Engine) unlisted(now time.Time) {
	listed := make([]string, 0, len(e.allow))
	for _, p := range e.allow {
		listed = append(listed, p.String())
	}
	slices.Sort(listed)
	if slices.Equal(listed, e.st.Allow) {
		return
	}
	for _, was := range e.st.Allow {
		if !slices.Contains(listed, was) {
			if e.st.Unlisted == nil {
				e.st.Unlisted = map[string]int64{}
			}
			e.st.Unlisted[was] = now.Unix()
		}
	}
	for _, is := range listed {
		delete(e.st.Unlisted, is)
	}
	e.st.Allow = listed
	e.dirty = true
}

// wasListed reports whether a was on the list of addresses never banned
// at the time at.
func (e *Engine) wasListed(a netip.Addr, at time.Time) bool {
	for k, until := range e.st.Unlisted {
		if at.Unix() <= until {
			if p, err := netip.ParsePrefix(k); err == nil && p.Contains(a) {
				return true
			}
		}
	}
	return false
}

// Since is the time from which the journal has to be read for the
// counts to be whole.
func (e *Engine) Since() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	since := e.now().Add(-e.cfg.maxWindow())
	if on := time.Unix(e.cfg.EnabledSince, 0); e.cfg.EnabledSince != 0 && on.After(since) {
		return on
	}
	return since
}

func (e *Engine) banned(set string, key netip.Prefix) bool {
	k := key.String()
	return slices.ContainsFunc(e.st.Bans, func(b Ban) bool { return b.Set == set && b.Key == k })
}

// Handle reads one journal entry and bans its address when that is due.
func (e *Engine) Handle(ctx context.Context, entry Entry) {
	ev, ok := e.rules.Match(entry)
	if !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	src, on := e.cfg.source(ev.Source)
	if !on || !Bannable(ev.Addr) {
		return
	}
	key := KeyOf(ev.Addr)
	tk := trackKey{ev.Source, key}
	if !ev.Failure {
		// A sign-in that worked neither exempts the address nor clears
		// its count: whoever holds one low-privileged account would
		// otherwise buy unlimited guesses at the others.
		return
	}
	now := e.now()
	// The window is counted on the entries' own times (the journal is
	// read again after a restart), within reason: an entry from before
	// the window means nothing any more, one from the future is from now.
	if ev.Time.After(now.Add(futureSlack)) {
		ev.Time = now
	}
	if now.Sub(ev.Time) > src.Window() {
		return
	}
	// What happened before the guard was last switched on is none of its
	// business: it was off then, and the journal read again after it
	// comes back must not turn old failures into new bans.
	if e.cfg.EnabledSince != 0 && ev.Time.Unix() < e.cfg.EnabledSince {
		return
	}
	if contains(e.allow, ev.Addr) || e.wasListed(ev.Addr, ev.Time) {
		return
	}
	// A trusted proxy forwards everyone's requests: its panel failures and
	// probes are not its own. Its SSH failures count as anyone's.
	if (ev.Source == SourcePanel || ev.Source == SourceProbe) && contains(e.proxies, ev.Addr) {
		return
	}
	// An exempt address is an administrator at work in the panel: its
	// panel failures and probes do not count (it reaches the panel
	// whatever happens, see Render). Its SSH failures count as anyone's:
	// the exemption may cover a NAT address or a /64 others share.
	// Judged at the entry's own time, not now: read again after a
	// restart, what an address did while it was exempt (or before, the
	// exemption having cleared its count) still does not count.
	if (ev.Source == SourcePanel || ev.Source == SourceProbe) && !e.exempt[key].Before(ev.Time) {
		return
	}
	// The client of an SSH tunnel to a panel that listens on this machine
	// only reaches SSH whatever happens (ExemptSSH): its SSH failures do
	// not count either.
	if ev.Source == SourceSSH && !e.exemptSSH[key].Before(ev.Time) {
		return
	}
	if ev.Time.Unix() <= e.st.Offences[offenceKey(ev.Source, key.String())].LastStart {
		// Part of a ban already made (the journal read again).
		return
	}
	set := setOf(ev.Source, src)
	if e.banned(set, key) {
		return
	}
	if len(e.st.Bans) >= maxBans {
		if now.Sub(e.fullWarned) > time.Hour {
			e.fullWarned = now
			e.log.Error("the limit of bans is reached, no further address is banned until some expire", "bans", len(e.st.Bans))
		}
		return
	}
	if e.tr.add(tk, ev.Time, src.Window(), src.MaxFailures) < src.MaxFailures {
		return
	}
	if _, err := e.ban(ctx, now, set, key, ev.Source, src.Ban(), ev.Reason, ev.User); err != nil {
		// The count stays: the next failure tries again.
		e.log.Error("ban failed", "address", key.String(), "source", ev.Source, "err", err)
	}
}

// ban blocks key in set. base is the source's ban time, doubled for each
// earlier ban of the address by the source; a manual ban lasts base.
func (e *Engine) ban(ctx context.Context, now time.Time, set string, key netip.Prefix, source string, base time.Duration, reason, user string) (Ban, error) {
	id := offenceKey(source, key.String())
	off := e.st.Offences[id]
	if off.LastEnd > 0 && now.Sub(time.Unix(off.LastEnd, 0)) > e.cfg.Tuning.Forget() {
		off.Count = 0
	}
	off.Count++
	dur := base
	if source != SourceManual {
		dur = banDuration(base, off.Count, e.cfg.Tuning.Escalated())
	}
	if err := e.fw.Put(ctx, set, key, dur); err != nil {
		e.stale = true
		return Ban{}, err
	}
	e.st.Seq++
	b := Ban{Seq: e.st.Seq, Key: key.String(), Set: set, Source: source, Start: now.Unix(), End: now.Add(dur).Unix(),
		Offence: off.Count, Reason: reason, User: user}
	off.LastStart, off.LastEnd = b.Start, b.End
	e.st.Offences[id] = off
	e.st.Bans = append(e.st.Bans, b)
	if e.st.Made == nil {
		e.st.Made = map[int64]int{}
	}
	e.st.Made[hourOf(now)]++
	e.tr.reset(trackKey{source, key})
	e.dirty = true
	e.save()
	e.log.Warn("banned", "address", b.Key, "source", source, "set", set, "seconds", int64(dur/time.Second), "offence", off.Count)
	return b, nil
}

// expire moves the bans whose time is up into the history and forgets
// what is too old to matter.
func (e *Engine) expire(now time.Time) {
	for _, b := range e.end(now, EndExpired, func(b Ban) bool { return b.End <= now.Unix() }) {
		e.log.Info("ban expired", "address", b.Key, "source", b.Source)
	}
	cut := now.Add(-e.cfg.Tuning.History()).Unix()
	if n := len(e.st.History); n > 0 {
		e.st.History = slices.DeleteFunc(e.st.History, func(r Record) bool { return r.Ended < cut })
		if len(e.st.History) != n {
			e.dirty = true
		}
	}
	if n := len(e.st.History) - historyMax; n > 0 {
		e.st.History = slices.Delete(e.st.History, 0, n)
	}
	for h := range e.st.Made {
		if h <= hourOf(now)-madeHours {
			delete(e.st.Made, h)
			e.dirty = true
		}
	}
	forget := e.cfg.Tuning.Forget()
	for id, off := range e.st.Offences {
		if now.Sub(time.Unix(off.LastEnd, 0)) > forget {
			delete(e.st.Offences, id)
			e.dirty = true
		}
	}
	if over := len(e.st.Offences) - maxOffences; over > 0 {
		// Too many to remember: the ones whose ban ended longest ago go
		// first (a ban in force ends in the future).
		type ended struct {
			id string
			at int64
		}
		all := make([]ended, 0, len(e.st.Offences))
		for id, off := range e.st.Offences {
			all = append(all, ended{id, off.LastEnd})
		}
		slices.SortFunc(all, func(a, b ended) int { return cmp.Compare(a.at, b.at) })
		for _, o := range all[:over+maxOffences/10] {
			delete(e.st.Offences, o.id)
		}
		e.dirty = true
	}
	// An exemption that ran out, and the note of a network that left the
	// list of those never banned, are kept for as long as an entry from
	// their time could still be counted (Handle, the journal read again).
	keep := e.cfg.maxWindow()
	for k, until := range e.st.Unlisted {
		if now.Sub(time.Unix(until, 0)) > keep {
			delete(e.st.Unlisted, k)
			e.dirty = true
		}
	}
	for _, m := range []map[netip.Prefix]time.Time{e.exempt, e.exemptSSH} {
		for key, until := range m {
			if now.Sub(until) > keep {
				delete(m, key)
				e.dirty = true
			}
		}
	}
}

// Tick does the periodic work: expiry, and making the table what the
// records say when it is not: something outside removed it (a flush of
// the whole ruleset), an nft command failed earlier, or it is still there
// with the guard off.
func (e *Engine) Tick(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	e.expire(now)
	if w := e.cfg.maxWindow(); w > 0 {
		e.tr.sweep(now, w)
	}
	e.check(ctx)
	e.write()
}

// Check is the table's part of Tick alone, which the daemon does more
// often than the rest: a flush of the whole ruleset (nftables.service
// stopped, nft flush ruleset by hand) leaves nothing banned until the
// table is back. It costs one "nft -t list table" when all is well.
func (e *Engine) Check(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expire(e.now())
	e.check(ctx)
}

func (e *Engine) check(ctx context.Context) {
	if present := e.fw.Present(ctx); e.stale || present != e.cfg.Enabled {
		e.log.Warn("the table is not what it should be, setting it right", "present", present, "enabled", e.cfg.Enabled, "stale", e.stale)
		if err := e.apply(ctx); err != nil {
			e.log.Error("table not set right", "err", err)
		}
	}
}

// Flush writes the state now (the daemon stopping).
func (e *Engine) Flush() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.write()
}

// save writes the state when it changed, but not more often than
// saveEvery: under attack every ban would otherwise rewrite the file.
// What it leaves, the next Tick writes; a crash in between loses at most
// that, and the lost bans' elements still expire in the table.
func (e *Engine) save() {
	if e.dirty && time.Since(e.saved) < e.saveEvery {
		return
	}
	e.write()
}

func (e *Engine) write() {
	if !e.dirty || e.statePath == "" {
		e.dirty = false
		return
	}
	e.saved = time.Now()
	e.st.Exempt, e.st.ExemptSSH = exemptKept(e.exempt), exemptKept(e.exemptSSH)
	if err := saveState(e.statePath, e.st); err != nil {
		e.log.Error("state not saved", "path", e.statePath, "err", err)
		return
	}
	e.dirty = false
}

// Status reports the bans, and up to history ended ones.
func (e *Engine) Status(ctx context.Context, history int) Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	s := Status{Enabled: e.cfg.Enabled, Seq: e.st.Seq, Bans: slices.Clone(e.st.Bans), History: []Record{}, Exempt: []string{}, Tracked: len(e.tr.hits)}
	if s.Bans == nil {
		s.Bans = []Ban{}
	}
	s.Table = e.fw.Present(ctx)
	for i := len(e.st.History) - 1; i >= 0 && len(s.History) < history; i-- {
		s.History = append(s.History, e.st.History[i])
	}
	for key, until := range e.exempt {
		if until.After(now) {
			s.Exempt = append(s.Exempt, key.String())
		}
	}
	slices.Sort(s.Exempt)
	s.ExemptSSH = []string{}
	for key, until := range e.exemptSSH {
		if until.After(now) {
			s.ExemptSSH = append(s.ExemptSSH, key.String())
		}
	}
	slices.Sort(s.ExemptSSH)
	s.Last24h, s.Daily = e.made(now)
	return s
}

// madeHours is how many hours of counts of bans made are kept: 30 days.
const madeHours = 30 * 24

// hourOf numbers the hour t falls in (hours since the Unix epoch, UTC).
func hourOf(t time.Time) int64 { return t.Unix() / 3600 }

// made counts the bans made in the last 24 hours and on each day.
func (e *Engine) made(now time.Time) (last24h int, daily []DayCount) {
	daily = []DayCount{}
	cur := hourOf(now)
	days := map[string]int{}
	for h, n := range e.st.Made {
		if h > cur-24 && h <= cur {
			last24h += n
		}
		if h > cur-madeHours && h <= cur {
			days[time.Unix(h*3600, 0).UTC().Format(time.DateOnly)] += n
		}
	}
	for day, n := range days {
		daily = append(daily, DayCount{Day: day, Count: n})
	}
	slices.SortFunc(daily, func(a, b DayCount) int { return cmp.Compare(a.Day, b.Day) })
	return last24h, daily
}

// parseKey reads an address, or a key as a ban shows it.
func parseKey(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		if a := p.Addr(); a.Zone() == "" && Bannable(a) && KeyOf(a) == p {
			return p, nil
		}
		return netip.Prefix{}, ErrAddress
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" || !Bannable(a.Unmap()) {
		return netip.Prefix{}, ErrAddress
	}
	return KeyOf(a), nil
}

// Unban lifts the ban of address in set; an empty set means every set,
// an empty address every ban. It returns the bans lifted.
func (e *Engine) Unban(ctx context.Context, set, address string) ([]Ban, error) {
	if set != "" && !setKnown(set) {
		return nil, ErrUnknownSet
	}
	key := ""
	if address != "" {
		p, err := parseKey(address)
		if err != nil {
			return nil, err
		}
		key = p.String()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	gone := e.end(now, EndUnbanned, func(b Ban) bool {
		return (set == "" || b.Set == set) && (key == "" || b.Key == key)
	})
	if len(gone) == 0 && key != "" {
		return nil, ErrNotBanned
	}
	for _, b := range gone {
		// A ban lifted by hand was likely a mistake: it does not make the
		// next one longer. LastStart stays, so that the failures behind
		// it are not counted again.
		id := offenceKey(b.Source, b.Key)
		if off, ok := e.st.Offences[id]; ok {
			off.Count, off.LastEnd = max(0, off.Count-1), now.Unix()
			e.st.Offences[id] = off
		}
		e.log.Info("unbanned", "address", b.Key, "set", b.Set)
	}
	// One element is taken out; for more the table is loaded anew, in
	// one transaction however many there are.
	var err error
	switch {
	case len(gone) == 0:
	case len(gone) == 1 && !e.stale:
		p, perr := netip.ParsePrefix(gone[0].Key)
		if perr != nil || !setKnown(gone[0].Set) || e.fw.Remove(ctx, gone[0].Set, p) != nil {
			err = e.apply(ctx)
		}
	default:
		err = e.apply(ctx)
	}
	e.save()
	return gone, err
}

// BanManual blocks address on every port for d, replacing a manual ban
// it already has.
func (e *Engine) BanManual(ctx context.Context, address string, d time.Duration) (Ban, error) {
	key, err := parseKey(address)
	if err != nil {
		return Ban{}, err
	}
	if d < MinBan || d > Permanent {
		return Ban{}, ErrDuration
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.cfg.Enabled {
		return Ban{}, ErrDisabled
	}
	if within(key, e.allow) {
		return Ban{}, ErrAllowed
	}
	now := e.now()
	b, err := e.ban(ctx, now, SetAll, key, SourceManual, d, "manual", "")
	if err != nil {
		return Ban{}, err
	}
	// The new ban took the place of an earlier one in the set.
	e.end(now, EndUnbanned, func(old Ban) bool { return old.Set == SetAll && old.Key == b.Key && old.Seq != b.Seq })
	e.save()
	return b, nil
}

// Exempt keeps address able to reach the panel's ports for d, whatever
// it is banned in, and keeps its failed panel sign-ins and its probes
// from counting: the
// address of an administrator at work in the panel. It is no way past the
// other bans: SSH failures from it count and ban as anyone's, and a ban
// blocks its other ports. With the guard off it does nothing.
func (e *Engine) Exempt(ctx context.Context, address string, d time.Duration) error {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return ErrAddress
	}
	if d < MinExempt || d > MaxExempt {
		return ErrDuration
	}
	a = a.WithZone("").Unmap()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.cfg.Enabled || !Bannable(a) {
		// Loopback (the panel behind a proxy) is never banned anyway.
		return nil
	}
	key := KeyOf(a)
	if err := e.fw.Put(ctx, setExempt, key, d); err != nil {
		e.stale = true
		return fmt.Errorf("guard: exempt %s: %w", key, err)
	}
	e.exempt[key] = e.now().Add(d)
	e.tr.reset(trackKey{SourcePanel, key})
	e.tr.reset(trackKey{SourceProbe, key})
	e.dirty = true
	e.save()
	return nil
}

// ExemptSSH keeps address able to reach the SSH ports for d, whatever it
// is banned in, and keeps its failed SSH sign-ins from counting: the
// client of an SSH tunnel to a panel that listens on this machine only,
// for which SSH is the only way to the panel. The root helper asks it only
// for addresses it read from such tunnels itself, and only in that mode;
// the cost, that the address is not blocked on SSH meanwhile, is accepted
// there alone. Its other ports stay banned. With the guard off it does
// nothing.
func (e *Engine) ExemptSSH(ctx context.Context, address string, d time.Duration) error {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return ErrAddress
	}
	if d < MinExempt || d > MaxExempt {
		return ErrDuration
	}
	a = a.WithZone("").Unmap()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.cfg.Enabled || !Bannable(a) {
		return nil
	}
	key := KeyOf(a)
	if err := e.fw.Put(ctx, setExemptSSH, key, d); err != nil {
		e.stale = true
		return fmt.Errorf("guard: exempt %s from SSH bans: %w", key, err)
	}
	e.exemptSSH[key] = e.now().Add(d)
	e.tr.reset(trackKey{SourceSSH, key})
	e.dirty = true
	e.save()
	return nil
}
