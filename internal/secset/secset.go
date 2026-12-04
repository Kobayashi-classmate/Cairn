// SPDX-License-Identifier: AGPL-3.0-only

// Package secset is the registry of the panel's security settings: the
// counts, durations, switches and choices an administrator may tune while
// the panel runs, instead of constants in the code.
//
// Every setting is defined once (Def): its key, its kind, its default and
// the range it may take. The values an administrator changed are rows of
// the kv table under the setting's key; a setting without a row has its
// default, so a new default reaches every install that never changed it.
// The registry caches the values: reading one is a map lookup under a
// read lock, cheap enough for every request. Changes are checked as a
// whole before anything is stored (each value against its range, then the
// rules between settings), and a stored value that no longer fits its
// definition is ignored in favour of the default rather than trusted.
//
// What does not belong here: settings other programs than cairn-web read
// (the entry path and Basic Auth in the configuration file, intrusion
// prevention's in the helper's state), and what must never be tuned
// (cryptographic parameters, token lengths, cookie names).
package secset

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kind is what a setting's value is.
type Kind string

const (
	// KindInt is a whole number within Min..Max.
	KindInt Kind = "int"
	// KindDuration is a time in whole seconds within Min..Max.
	KindDuration Kind = "duration"
	// KindBool is a switch, stored as "on" or "off".
	KindBool Kind = "bool"
	// KindEnum is one of Options.
	KindEnum Kind = "enum"
	// KindList is a list of up to MaxItems entries, each checked and
	// written in its canonical form by Item (see Def.List).
	KindList Kind = "list"
)

// listSep joins the entries of a KindList in its stored form: one row of
// the kv table, the entries in their order, one per line. Entries are
// canonical tokens (Item refuses anything with spaces or line breaks), so
// a line break cannot be part of one; plain text keeps the row readable
// with sqlite3 and the command line, and "" is the empty list.
const listSep = "\n"

// Stored forms of a switch.
const (
	On  = "on"
	Off = "off"
)

// keyPrefix starts every key: the registry owns nothing else in the kv
// table.
const keyPrefix = "security."

// Def defines one setting.
type Def struct {
	// Key is the setting's name and its key in the kv table, starting
	// with "security.".
	Key  string
	Kind Kind
	// Group is where the setting shows on the settings page.
	Group string
	// Default is the value of a setting nobody changed, in its stored
	// form: a number, seconds, "on"/"off" or an option.
	Default string
	// Min and Max bound a KindInt (the number) and a KindDuration
	// (seconds), both included.
	Min, Max int64
	// Options are the values of a KindEnum.
	Options []string
	// Item checks one entry of a KindList and returns it in its canonical
	// form; an error (ErrTooWide among them) refuses it. MaxItems bounds
	// the number of entries, duplicates removed.
	Item     func(string) (string, error)
	MaxItems int
	// Zero: 0 means something of its own for a KindInt (no limit, off),
	// which the settings page says with the text items.<name>.zero
	// instead of the number.
	Zero bool
	// Stricter is the direction in which a KindInt or KindDuration
	// protects more (StricterHigher, StricterLower), or "" when neither
	// does: the settings page warns while a value is weaker than the
	// default. With Zero and StricterLower, 0 (no limit, off) is the
	// weakest value of all.
	Stricter string
}

// Directions of Def.Stricter.
const (
	StricterHigher = "higher"
	StricterLower  = "lower"
)

// Weaker reports whether the stored value v of a count or a duration
// protects less than the setting's default (Stricter).
func (d Def) Weaker(v string) bool {
	if d.Stricter == "" || (d.Kind != KindInt && d.Kind != KindDuration) {
		return false
	}
	n, err1 := strconv.ParseInt(v, 10, 64)
	def, err2 := strconv.ParseInt(d.Default, 10, 64)
	if err1 != nil || err2 != nil {
		return false
	}
	if d.Stricter == StricterHigher {
		return n < def
	}
	// Lower is stricter; with Zero, 0 is no limit: weaker than any.
	if d.Zero {
		switch {
		case n == def:
			return false
		case n == 0:
			return true
		case def == 0:
			return false
		}
	}
	return n > def
}

// ErrTooWide is what Item returns for an entry that covers too much (a
// network that holds a large part of the Internet).
var ErrTooWide = errors.New("secset: the entry covers too much")

// Rules a value can break (Error.Rule).
const (
	RuleUnknown  = "unknown"
	RuleType     = "type"
	RuleRange    = "range"
	RuleOption   = "option"
	RuleConflict = "conflict"
	// RuleItem: an entry of a list is not valid (Error.Item names it).
	RuleItem = "item"
	// RuleTooWide: an entry of a list covers too much (ErrTooWide).
	RuleTooWide = "too_wide"
	// RuleCount: a list has more than Max entries.
	RuleCount = "count"
)

// Error refuses a value.
type Error struct {
	Key  string
	Rule string
	// Min and Max are the bounds a RuleRange value is outside of (Max is
	// the most entries for RuleCount); Other is the setting a
	// RuleConflict value does not go with.
	Min, Max int64
	Other    string
	// Item is the refused entry of a list, as it was given (RuleItem,
	// RuleTooWide).
	Item string
}

func (e *Error) Error() string {
	switch e.Rule {
	case RuleRange:
		return fmt.Sprintf("secset: %s must be within %d..%d", e.Key, e.Min, e.Max)
	case RuleConflict:
		return fmt.Sprintf("secset: %s does not go with %s", e.Key, e.Other)
	case RuleCount:
		return fmt.Sprintf("secset: %s takes at most %d entries", e.Key, e.Max)
	case RuleItem, RuleTooWide:
		return fmt.Sprintf("secset: %s: entry %q: %s", e.Key, e.Item, e.Rule)
	}
	return "secset: " + e.Key + ": " + e.Rule
}

// List turns entries into a KindList's stored form: each one trimmed and
// put in its canonical form by Item, duplicates (after that) dropped with
// the first one kept, the administrator's order otherwise kept. It refuses
// the first entry Item refuses (an empty one too) and a list of more than
// MaxItems entries.
func (d Def) List(entries []string) (string, error) {
	if d.Kind != KindList || d.Item == nil {
		return "", &Error{Key: d.Key, Rule: RuleType}
	}
	out := make([]string, 0, min(len(entries), d.MaxItems))
	seen := map[string]bool{}
	for _, e := range entries {
		c, err := d.Item(strings.TrimSpace(e))
		if err != nil {
			rule := RuleItem
			if errors.Is(err, ErrTooWide) {
				rule = RuleTooWide
			}
			return "", &Error{Key: d.Key, Rule: rule, Item: e}
		}
		if seen[c] {
			continue
		}
		if len(out) == d.MaxItems {
			return "", &Error{Key: d.Key, Rule: RuleCount, Max: int64(d.MaxItems)}
		}
		seen[c] = true
		out = append(out, c)
	}
	return strings.Join(out, listSep), nil
}

// splitList reads a KindList's stored form.
func splitList(stored string) []string {
	if stored == "" {
		return []string{}
	}
	return strings.Split(stored, listSep)
}

// check validates a stored form against the definition.
func (d Def) check(v string) error {
	switch d.Kind {
	case KindInt, KindDuration:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || strconv.FormatInt(n, 10) != v {
			return &Error{Key: d.Key, Rule: RuleType}
		}
		if n < d.Min || n > d.Max {
			return &Error{Key: d.Key, Rule: RuleRange, Min: d.Min, Max: d.Max}
		}
	case KindBool:
		if v != On && v != Off {
			return &Error{Key: d.Key, Rule: RuleType}
		}
	case KindEnum:
		if !slices.Contains(d.Options, v) {
			return &Error{Key: d.Key, Rule: RuleOption}
		}
	case KindList:
		// A stored list is canonical: what List would write for it.
		if d.Item == nil {
			return &Error{Key: d.Key, Rule: RuleType}
		}
		entries := splitList(v)
		if len(entries) > d.MaxItems {
			return &Error{Key: d.Key, Rule: RuleCount, Max: int64(d.MaxItems)}
		}
		if c, err := d.List(entries); err != nil {
			return err
		} else if c != v {
			return &Error{Key: d.Key, Rule: RuleType}
		}
	default:
		return &Error{Key: d.Key, Rule: RuleType}
	}
	return nil
}

// Values reads settings by key: the registry's, or a set of changes on
// top of it while they are checked.
type Values interface {
	String(key string) string
	Int(key string) int64
	Duration(key string) time.Duration
	Bool(key string) bool
	List(key string) []string
}

// Rule is a condition between settings. It returns an *Error (with
// RuleConflict) for values that do not go together.
type Rule func(v Values) error

// Change is one setting that got a new value.
type Change struct {
	Key string
	// Old and New are stored forms; Reset: the new value is the default,
	// asked for as such.
	Old, New string
	Reset    bool
}

// Registry holds the definitions and the current values.
type Registry struct {
	defs  map[string]Def
	order []string
	rules []Rule

	mu sync.RWMutex
	// set holds the values that differ from nothing: every row read from
	// the kv table that fits its definition.
	set map[string]string
	// saveMu orders changes, so that the cache ends up as the table.
	saveMu sync.Mutex
	hooks  []func([]Change)
}

// New builds a registry. It refuses definitions that contradict
// themselves: that is a mistake in the code, found by the first test.
func New(defs []Def, rules ...Rule) (*Registry, error) {
	r := &Registry{defs: map[string]Def{}, rules: rules, set: map[string]string{}}
	for _, d := range defs {
		if len(d.Key) <= len(keyPrefix) || d.Key[:len(keyPrefix)] != keyPrefix {
			return nil, fmt.Errorf("secset: key %q does not start with %q", d.Key, keyPrefix)
		}
		if _, dup := r.defs[d.Key]; dup {
			return nil, fmt.Errorf("secset: %s defined twice", d.Key)
		}
		if d.Group == "" {
			return nil, fmt.Errorf("secset: %s has no group", d.Key)
		}
		if (d.Kind == KindInt || d.Kind == KindDuration) && d.Min > d.Max {
			return nil, fmt.Errorf("secset: %s has an empty range", d.Key)
		}
		if d.Stricter != "" && (d.Stricter != StricterHigher && d.Stricter != StricterLower || d.Kind != KindInt && d.Kind != KindDuration) {
			return nil, fmt.Errorf("secset: %s has a direction it cannot have", d.Key)
		}
		if d.Kind == KindList && (d.Item == nil || d.MaxItems <= 0) {
			return nil, fmt.Errorf("secset: %s needs Item and MaxItems", d.Key)
		}
		if err := d.check(d.Default); err != nil {
			return nil, fmt.Errorf("secset: the default of %s: %w", d.Key, err)
		}
		r.defs[d.Key] = d
		r.order = append(r.order, d.Key)
	}
	if err := r.checkRules(view{r: r}); err != nil {
		return nil, fmt.Errorf("secset: the defaults: %w", err)
	}
	return r, nil
}

// Must is New for definitions written in the code.
func Must(defs []Def, rules ...Rule) *Registry {
	r, err := New(defs, rules...)
	if err != nil {
		panic(err)
	}
	return r
}

// view reads the registry's values with changes on top; it takes no lock
// (its users hold one, or the registry is not shared yet).
type view struct {
	r       *Registry
	changes map[string]string
}

func (v view) String(key string) string {
	d, ok := v.r.defs[key]
	if !ok {
		// A key the code asks for and never defined: a mistake no input
		// can cause, caught by any test that reaches it.
		panic("secset: unknown setting " + key)
	}
	if s, ok := v.changes[key]; ok {
		return s
	}
	if s, ok := v.r.set[key]; ok {
		return s
	}
	return d.Default
}

func (v view) Int(key string) int64 {
	n, _ := strconv.ParseInt(v.String(key), 10, 64)
	return n
}

func (v view) Duration(key string) time.Duration { return time.Duration(v.Int(key)) * time.Second }
func (v view) Bool(key string) bool              { return v.String(key) == On }
func (v view) List(key string) []string          { return splitList(v.String(key)) }

func (r *Registry) checkRules(v Values) error {
	for _, rule := range r.rules {
		if err := rule(v); err != nil {
			return err
		}
	}
	return nil
}

// String returns a setting's value in its stored form. Asking for a key
// that was never defined panics.
func (r *Registry) String(key string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return view{r: r}.String(key)
}

// Int returns a KindInt setting.
func (r *Registry) Int(key string) int64 {
	n, _ := strconv.ParseInt(r.String(key), 10, 64)
	return n
}

// Duration returns a KindDuration setting.
func (r *Registry) Duration(key string) time.Duration {
	return time.Duration(r.Int(key)) * time.Second
}

// Bool returns a KindBool setting.
func (r *Registry) Bool(key string) bool { return r.String(key) == On }

// List returns a KindList setting's entries (a new slice, empty for none).
func (r *Registry) List(key string) []string { return splitList(r.String(key)) }

// Item is a setting as the settings page shows it.
type Item struct {
	Def
	// Value is the current value in its stored form; Changed: it has a
	// row of its own (which may equal the default).
	Value   string
	Changed bool
}

// Items lists every setting in the order it was defined.
func (r *Registry) Items() []Item {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Item, 0, len(r.order))
	for _, key := range r.order {
		d := r.defs[key]
		d.Options = slices.Clone(d.Options)
		v, changed := r.set[key]
		if !changed {
			v = d.Default
		}
		out = append(out, Item{Def: d, Value: v, Changed: changed})
	}
	return out
}

// Def returns a setting's definition.
func (r *Registry) Def(key string) (Def, bool) {
	d, ok := r.defs[key]
	return d, ok
}

// querier is what Load and Apply need of the database.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// read fetches the registry's rows; ignored lists the keys whose stored
// value does not fit the definition any more.
func (r *Registry) read(ctx context.Context, q querier) (set map[string]string, ignored []string, err error) {
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM kv WHERE key LIKE ?`, keyPrefix+"%")
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	set = map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, nil, err
		}
		d, ok := r.defs[k]
		if !ok {
			// A row under the prefix that is no setting (any more).
			continue
		}
		if d.check(v) != nil {
			ignored = append(ignored, k)
			continue
		}
		set[k] = v
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// Stored values that fit one by one but not together (written by an
	// older version, or by hand): the defaults stand in for the settings
	// the broken rule names, and the rules are checked again, until they
	// hold. Every other setting keeps its stored value: a conflict between
	// two sign-in waits must not switch the two-step requirement off.
	set, dropped := r.dropConflicts(set)
	ignored = append(ignored, dropped...)
	slices.Sort(ignored)
	return set, ignored, nil
}

// dropConflicts takes the settings a failing rule names (Error.Key and
// Error.Other) out of set until every rule holds, at most once per rule
// and once more; should a rule still fail (one that names no stored
// setting), every stored value goes, as the last resort. It returns the
// set left and the keys taken out.
func (r *Registry) dropConflicts(set map[string]string) (map[string]string, []string) {
	var dropped []string
	for range len(r.rules) + 1 {
		err := r.checkRules(view{r: &Registry{defs: r.defs, set: set}})
		if err == nil {
			return set, dropped
		}
		var se *Error
		took := false
		if errors.As(err, &se) {
			for _, k := range []string{se.Key, se.Other} {
				if _, ok := set[k]; ok {
					delete(set, k)
					dropped = append(dropped, k)
					took = true
				}
			}
		}
		if !took {
			break
		}
	}
	if r.checkRules(view{r: &Registry{defs: r.defs, set: set}}) == nil {
		return set, dropped
	}
	for k := range set {
		dropped = append(dropped, k)
	}
	return map[string]string{}, dropped
}

// Load reads the stored values into the cache: at startup, and again
// from time to time to take up what the command line changed in the
// database. It returns the keys whose stored value was ignored, and
// tells the change hooks what differs from before.
func (r *Registry) Load(ctx context.Context, db *sql.DB) (ignored []string, err error) {
	_, ignored, err = r.LoadChanges(ctx, db)
	return ignored, err
}

// LoadChanges is Load that also returns what differs from before: the
// values someone else changed in the database since the registry last
// read or wrote them (Apply updates the cache, so its own changes are
// not found again).
func (r *Registry) LoadChanges(ctx context.Context, db *sql.DB) (changes []Change, ignored []string, err error) {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	set, ignored, err := r.read(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	for _, key := range r.order {
		old, was := r.set[key]
		now, is := set[key]
		if !was {
			old = r.defs[key].Default
		}
		if !is {
			now = r.defs[key].Default
		}
		if old != now {
			changes = append(changes, Change{Key: key, Old: old, New: now})
		}
	}
	r.set = set
	hooks := slices.Clone(r.hooks)
	r.mu.Unlock()
	notify(hooks, changes)
	return changes, ignored, nil
}

// OnChange registers a function called after values changed (by Apply or
// found by Load), outside the registry's locks.
func (r *Registry) OnChange(f func([]Change)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hooks = append(r.hooks, f)
}

func notify(hooks []func([]Change), changes []Change) {
	if len(changes) == 0 {
		return
	}
	for _, f := range hooks {
		f(slices.Clone(changes))
	}
}

// ErrNothing refuses an Apply without a value to set.
var ErrNothing = errors.New("secset: nothing to change")

// Apply sets values: a nil value puts the setting back to its default
// (its row goes). All of them are checked first, each against its range
// and then the rules between settings with the new values in place;
// either every value is stored or none is. It returns the settings whose
// value differs from before.
func (r *Registry) Apply(ctx context.Context, db *sql.DB, values map[string]*string) ([]Change, error) {
	if len(values) == 0 {
		return nil, ErrNothing
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	next := map[string]string{}
	for _, k := range keys {
		d, ok := r.defs[k]
		if !ok {
			return nil, &Error{Key: k, Rule: RuleUnknown}
		}
		if v := values[k]; v != nil {
			if err := d.check(*v); err != nil {
				return nil, err
			}
			next[k] = *v
		} else {
			next[k] = d.Default
		}
	}

	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// The table is the truth: the rules are checked against what is
	// stored now, not against a cache the command line may have passed.
	set, ignored, err := r.read(ctx, tx)
	if err != nil {
		return nil, err
	}
	before := &Registry{defs: r.defs, set: set}
	if err := r.checkRules(view{r: before, changes: next}); err != nil {
		return nil, err
	}
	// Rows that were read and not used (out of range, or not fitting
	// each other) go with this change: left in the table, a later change
	// could make them fit again, and a value nobody chose and no page
	// showed would come into force.
	for _, k := range ignored {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, k); err != nil {
			return nil, err
		}
	}
	var changes []Change
	for _, k := range keys {
		old := view{r: before}.String(k)
		if values[k] == nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, k); err != nil {
				return nil, err
			}
			delete(set, k)
		} else {
			if _, err := tx.ExecContext(ctx, `INSERT INTO kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, next[k]); err != nil {
				return nil, err
			}
			set[k] = next[k]
		}
		if old != next[k] {
			changes = append(changes, Change{Key: k, Old: old, New: next[k], Reset: values[k] == nil})
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// Only the settings of this change move in the cache. Whatever else
	// the table holds that the cache does not yet (the command line wrote
	// it since the last Load) is left for the next Load to find and to
	// report as what it is, a change made outside.
	r.mu.Lock()
	cache := make(map[string]string, len(r.set)+len(keys))
	for k, v := range r.set {
		cache[k] = v
	}
	for _, k := range keys {
		if v, ok := set[k]; ok {
			cache[k] = v
		} else {
			delete(cache, k)
		}
	}
	r.set = cache
	hooks := slices.Clone(r.hooks)
	r.mu.Unlock()
	notify(hooks, changes)
	return changes, nil
}

// Reset puts settings back to their defaults: the keys given, or all of
// them with none.
func (r *Registry) Reset(ctx context.Context, db *sql.DB, keys ...string) ([]Change, error) {
	if len(keys) == 0 {
		keys = r.order
	}
	values := map[string]*string{}
	for _, k := range keys {
		values[k] = nil
	}
	return r.Apply(ctx, db, values)
}
