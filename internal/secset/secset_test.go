// SPDX-License-Identifier: AGPL-3.0-only

package secset

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/store"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "cairn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func ptr(s string) *string { return &s }

func row(t *testing.T, db *sql.DB, key string) (string, bool) {
	t.Helper()
	var v string
	err := db.QueryRow(`SELECT value FROM kv WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return v, true
}

func TestPanelDefaults(t *testing.T) {
	r := Panel()
	// The defaults are what the constants were.
	if r.Duration(SessionIdle) != 2*time.Hour || r.Duration(SessionAbsolute) != 12*time.Hour || r.Duration(StepUpWindow) != 10*time.Minute {
		t.Fatalf("defaults: %v %v %v", r.Duration(SessionIdle), r.Duration(SessionAbsolute), r.Duration(StepUpWindow))
	}
	items := r.Items()
	if len(items) != len(PanelDefs()) {
		t.Fatalf("%d items", len(items))
	}
	for _, it := range items {
		if it.Changed || it.Value != it.Default || it.Group == "" {
			t.Errorf("%s: %+v", it.Key, it)
		}
	}
}

func TestNewRefusesBadDefinitions(t *testing.T) {
	good := Def{Key: "security.x", Kind: KindInt, Group: "g", Default: "5", Min: 1, Max: 9}
	for name, defs := range map[string][]Def{
		"prefix":        {{Key: "other.x", Kind: KindInt, Group: "g", Default: "5", Min: 1, Max: 9}},
		"bare prefix":   {{Key: "security.", Kind: KindInt, Group: "g", Default: "5", Min: 1, Max: 9}},
		"twice":         {good, good},
		"no group":      {{Key: "security.x", Kind: KindInt, Default: "5", Min: 1, Max: 9}},
		"empty range":   {{Key: "security.x", Kind: KindInt, Group: "g", Default: "5", Min: 9, Max: 1}},
		"default range": {{Key: "security.x", Kind: KindInt, Group: "g", Default: "50", Min: 1, Max: 9}},
		"default type":  {{Key: "security.x", Kind: KindBool, Group: "g", Default: "yes"}},
		"default enum":  {{Key: "security.x", Kind: KindEnum, Group: "g", Default: "c", Options: []string{"a", "b"}}},
		"kind":          {{Key: "security.x", Kind: "list", Group: "g", Default: "a"}},
	} {
		if _, err := New(defs); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Defaults that break a rule.
	rule := func(v Values) error {
		if v.Int("security.x") > 3 {
			return &Error{Key: "security.x", Rule: RuleConflict}
		}
		return nil
	}
	if _, err := New([]Def{good}, rule); err == nil {
		t.Error("defaults that break a rule: accepted")
	}
}

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	return Must([]Def{
		{Key: "security.count", Kind: KindInt, Group: "g", Default: "5", Min: 3, Max: 20},
		{Key: "security.wait", Kind: KindDuration, Group: "g", Default: "60", Min: 10, Max: 600},
		{Key: "security.cap", Kind: KindDuration, Group: "g", Default: "3600", Min: 60, Max: 86400},
		{Key: "security.switch", Kind: KindBool, Group: "h", Default: Off},
		{Key: "security.mode", Kind: KindEnum, Group: "h", Default: "off", Options: []string{"off", "admins", "all"}},
	}, func(v Values) error {
		if v.Duration("security.wait") > v.Duration("security.cap") {
			return &Error{Key: "security.wait", Rule: RuleConflict, Other: "security.cap"}
		}
		return nil
	})
}

func TestApply(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := testRegistry(t)
	var seen [][]Change
	r.OnChange(func(c []Change) { seen = append(seen, c) })

	changes, err := r.Apply(ctx, db, map[string]*string{"security.count": ptr("8"), "security.switch": ptr(On), "security.mode": ptr("admins"), "security.wait": ptr("60")})
	if err != nil {
		t.Fatal(err)
	}
	// "security.wait" was set to its default: stored, but no change.
	want := []Change{{Key: "security.count", Old: "5", New: "8"}, {Key: "security.mode", Old: "off", New: "admins"}, {Key: "security.switch", Old: Off, New: On}}
	if !slices.Equal(changes, want) {
		t.Fatalf("changes = %+v", changes)
	}
	if len(seen) != 1 || !slices.Equal(seen[0], want) {
		t.Fatalf("hooks saw %+v", seen)
	}
	if r.Int("security.count") != 8 || !r.Bool("security.switch") || r.String("security.mode") != "admins" || r.Duration("security.wait") != time.Minute {
		t.Fatal("the cache does not hold the new values")
	}
	if v, ok := row(t, db, "security.wait"); !ok || v != "60" {
		t.Errorf("a value equal to the default has no row: %q %v", v, ok)
	}
	for _, it := range r.Items() {
		if wantChanged := it.Key != "security.cap"; it.Changed != wantChanged {
			t.Errorf("%s: changed = %v", it.Key, it.Changed)
		}
	}

	// A new registry reads the same from the table.
	r2 := testRegistry(t)
	if ignored, err := r2.Load(ctx, db); err != nil || len(ignored) != 0 {
		t.Fatalf("load: %v %v", ignored, err)
	}
	if r2.Int("security.count") != 8 || !r2.Bool("security.switch") {
		t.Fatal("a second registry does not read the stored values")
	}

	// Back to the default: the row goes.
	changes, err = r.Apply(ctx, db, map[string]*string{"security.count": nil})
	if err != nil || len(changes) != 1 || !changes[0].Reset || changes[0].New != "5" {
		t.Fatalf("reset: %+v %v", changes, err)
	}
	if _, ok := row(t, db, "security.count"); ok {
		t.Error("the row of a reset setting is still there")
	}
	if changes, err := r.Reset(ctx, db); err != nil || len(changes) != 2 || r.Bool("security.switch") {
		t.Fatalf("reset all: %+v %v", changes, err)
	}
	if _, err := r.Apply(ctx, db, nil); !errors.Is(err, ErrNothing) {
		t.Errorf("nothing to apply: %v", err)
	}
}

func TestApplyRefuses(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := testRegistry(t)
	calls := 0
	r.OnChange(func([]Change) { calls++ })
	for name, tc := range map[string]struct {
		values map[string]*string
		rule   string
	}{
		"unknown":        {map[string]*string{"security.nope": ptr("1")}, RuleUnknown},
		"other prefix":   {map[string]*string{"cloud.token": ptr("1")}, RuleUnknown},
		"below":          {map[string]*string{"security.count": ptr("2")}, RuleRange},
		"above":          {map[string]*string{"security.count": ptr("21")}, RuleRange},
		"not a number":   {map[string]*string{"security.count": ptr("many")}, RuleType},
		"spaces":         {map[string]*string{"security.count": ptr(" 8")}, RuleType},
		"plus sign":      {map[string]*string{"security.count": ptr("+8")}, RuleType},
		"leading zero":   {map[string]*string{"security.count": ptr("08")}, RuleType},
		"fraction":       {map[string]*string{"security.wait": ptr("60.5")}, RuleType},
		"overflow":       {map[string]*string{"security.wait": ptr("99999999999999999999")}, RuleType},
		"bool":           {map[string]*string{"security.switch": ptr("true")}, RuleType},
		"option":         {map[string]*string{"security.mode": ptr("everyone")}, RuleOption},
		"empty":          {map[string]*string{"security.mode": ptr("")}, RuleOption},
		"conflict":       {map[string]*string{"security.wait": ptr("600"), "security.cap": ptr("300")}, RuleConflict},
		"one bad of two": {map[string]*string{"security.count": ptr("8"), "security.switch": ptr("maybe")}, RuleType},
	} {
		_, err := r.Apply(ctx, db, tc.values)
		var se *Error
		if !errors.As(err, &se) || se.Rule != tc.rule {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Nothing was stored, not even the good half of a bad change.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kv WHERE key LIKE 'security.%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows stored by refused changes (%v)", n, err)
	}
	if r.Int("security.count") != 5 || calls != 0 {
		t.Fatalf("a refused change reached the cache or the hooks: %d, %d calls", r.Int("security.count"), calls)
	}
	var se *Error
	if _, err := r.Apply(ctx, db, map[string]*string{"security.count": ptr("99")}); !errors.As(err, &se) || se.Min != 3 || se.Max != 20 {
		t.Errorf("the range in the error: %+v", se)
	}

	// A rule is checked against the other setting's stored value too, and
	// a reset counts as the default.
	if _, err := r.Apply(ctx, db, map[string]*string{"security.cap": ptr("120")}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Apply(ctx, db, map[string]*string{"security.wait": ptr("300")}); !errors.As(err, &se) || se.Rule != RuleConflict || se.Other != "security.cap" {
		t.Errorf("conflict with a stored value: %v", err)
	}
	if _, err := r.Apply(ctx, db, map[string]*string{"security.wait": ptr("300"), "security.cap": nil}); err != nil {
		t.Errorf("a reset that resolves the conflict: %v", err)
	}
}

// Stored values that no longer fit are ignored, not trusted.
func TestLoadIgnoresBadRows(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	for k, v := range map[string]string{
		"security.count":   "500",   // out of range
		"security.switch":  "maybe", // not a switch
		"security.mode":    "all",   // fine
		"security.step_up": "off",   // another owner's row
		"security.gone":    "1",     // a setting of another version
	} {
		if _, err := db.Exec(`INSERT INTO kv(key, value) VALUES(?, ?)`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	r := testRegistry(t)
	ignored, err := r.Load(ctx, db)
	if err != nil || !slices.Equal(ignored, []string{"security.count", "security.switch"}) {
		t.Fatalf("ignored = %v, %v", ignored, err)
	}
	if r.Int("security.count") != 5 || r.Bool("security.switch") || r.String("security.mode") != "all" {
		t.Fatal("bad rows were not replaced by the defaults, or a good one was")
	}
	// Rows of other owners are left alone by a reset of everything.
	if _, err := r.Reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	if v, ok := row(t, db, "security.step_up"); !ok || v != "off" {
		t.Errorf("another owner's row after a reset: %q %v", v, ok)
	}

	// Values that fit one by one but not together: all defaults.
	if _, err := db.Exec(`INSERT INTO kv(key, value) VALUES('security.wait', '600'), ('security.cap', '60')`); err != nil {
		t.Fatal(err)
	}
	r = testRegistry(t)
	if ignored, err := r.Load(ctx, db); err != nil || len(ignored) == 0 {
		t.Fatalf("conflicting rows: ignored = %v, %v", ignored, err)
	}
	if r.Duration("security.wait") != time.Minute || r.Duration("security.cap") != time.Hour {
		t.Fatal("conflicting stored values were used")
	}
}

// What the command line changes in the table reaches a running panel with
// the next Load, and its hooks.
func TestLoadTakesUpOutsideChanges(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := testRegistry(t)
	if _, err := r.Apply(ctx, db, map[string]*string{"security.count": ptr("8")}); err != nil {
		t.Fatal(err)
	}
	var seen []Change
	r.OnChange(func(c []Change) { seen = append(seen, c...) })
	other := testRegistry(t)
	if _, err := other.Load(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	if r.Int("security.count") != 8 {
		t.Fatal("changed without a Load")
	}
	if _, err := r.Load(ctx, db); err != nil {
		t.Fatal(err)
	}
	if r.Int("security.count") != 5 || !slices.Equal(seen, []Change{{Key: "security.count", Old: "8", New: "5"}}) {
		t.Fatalf("after Load: %d, hooks %+v", r.Int("security.count"), seen)
	}
	// Nothing new: no call.
	seen = nil
	if _, err := r.Load(ctx, db); err != nil || seen != nil {
		t.Fatalf("a Load without changes called the hooks: %+v %v", seen, err)
	}
}

// Rows that are read and not used do not stay in the table past the next
// change: a later change could make them fit, and a value nobody chose
// would come into force.
func TestApplyClearsIgnoredRows(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	if _, err := db.Exec(`INSERT INTO kv(key, value) VALUES('security.wait', '600'), ('security.cap', '60'), ('security.step_up', 'off')`); err != nil {
		t.Fatal(err)
	}
	r := testRegistry(t)
	if _, err := r.Load(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Apply(ctx, db, map[string]*string{"security.count": ptr("8")}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"security.wait", "security.cap"} {
		if v, ok := row(t, db, k); ok {
			t.Errorf("%s = %q is still stored", k, v)
		}
	}
	if v, ok := row(t, db, "security.step_up"); !ok || v != "off" {
		t.Errorf("another owner's row: %q %v", v, ok)
	}
	// Nothing to find at the next Load: the table is what the cache says.
	changes, ignored, err := r.LoadChanges(ctx, db)
	if err != nil || len(changes) != 0 || len(ignored) != 0 {
		t.Fatalf("after the change: %+v, %v, %v", changes, ignored, err)
	}
	// A cap that would have made the old wait fit brings nothing back.
	if _, err := r.Apply(ctx, db, map[string]*string{"security.cap": ptr("86400")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.LoadChanges(ctx, db); err != nil || r.Duration("security.wait") != time.Minute {
		t.Fatalf("the wait nobody chose is in force: %v %v", r.Duration("security.wait"), err)
	}
}

// A change made outside (the command line) is not swallowed by a change
// made here before the next Load: that Load still finds and reports it.
func TestApplyLeavesOutsideChangesToLoad(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := testRegistry(t)
	if _, err := r.Apply(ctx, db, map[string]*string{"security.count": ptr("8"), "security.switch": ptr(On)}); err != nil {
		t.Fatal(err)
	}
	outside := testRegistry(t)
	if _, err := outside.Load(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := outside.Reset(ctx, db, "security.count"); err != nil {
		t.Fatal(err)
	}
	changes, err := r.Apply(ctx, db, map[string]*string{"security.mode": ptr("all")})
	if err != nil || len(changes) != 1 || changes[0].Key != "security.mode" {
		t.Fatalf("the change made here: %+v %v", changes, err)
	}
	if r.Int("security.count") != 8 {
		t.Fatal("the outside change was taken up without a Load")
	}
	found, _, err := r.LoadChanges(ctx, db)
	if err != nil || !slices.Equal(found, []Change{{Key: "security.count", Old: "8", New: "5"}}) {
		t.Fatalf("the next Load found %+v, %v", found, err)
	}
	if r.String("security.mode") != "all" || !r.Bool("security.switch") {
		t.Fatal("the values set here did not stay")
	}
}

func TestUnknownKeyPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("reading a setting that was never defined did not panic")
		}
	}()
	testRegistry(t).Int("security.nope")
}

func TestPanelRules(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := Panel()
	var se *Error
	if _, err := r.Apply(ctx, db, map[string]*string{SessionIdle: ptr("86400")}); !errors.As(err, &se) || se.Rule != RuleConflict || se.Other != SessionAbsolute {
		t.Errorf("idle longer than the session: %v", err)
	}
	if _, err := r.Apply(ctx, db, map[string]*string{SessionIdle: ptr("86400"), SessionAbsolute: ptr("86400")}); err != nil {
		t.Errorf("both at once: %v", err)
	}
	// No value locks an administrator out for want of time to undo it.
	for _, d := range PanelDefs() {
		if d.Kind == KindDuration && d.Min < 60 {
			t.Errorf("%s may be set to %d seconds", d.Key, d.Min)
		}
	}
}
