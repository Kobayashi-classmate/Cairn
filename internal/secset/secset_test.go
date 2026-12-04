// SPDX-License-Identifier: AGPL-3.0-only

package secset

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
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
		"kind":          {{Key: "security.x", Kind: "table", Group: "g", Default: "a"}},
		"list no check": {{Key: "security.x", Kind: KindList, Group: "g", Default: "", MaxItems: 3}},
		"list no max":   {{Key: "security.x", Kind: KindList, Group: "g", Default: "", Item: ProxyNetwork}},
		"list default":  {{Key: "security.x", Kind: KindList, Group: "g", Default: "10.0.0.0/1", Item: ProxyNetwork, MaxItems: 3}},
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

	// Values that fit one by one but not together: the two the rule names
	// go back to their defaults; a setting the rule does not name keeps
	// its stored value.
	if _, err := db.Exec(`INSERT INTO kv(key, value) VALUES('security.wait', '600'), ('security.cap', '60'), ('security.count', '9')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
		t.Fatal(err)
	}
	r = testRegistry(t)
	if ignored, err := r.Load(ctx, db); err != nil || !slices.Equal(ignored, []string{"security.cap", "security.wait"}) {
		t.Fatalf("conflicting rows: ignored = %v, %v", ignored, err)
	}
	if r.Duration("security.wait") != time.Minute || r.Duration("security.cap") != time.Hour {
		t.Fatal("conflicting stored values were used")
	}
	if r.Int("security.count") != 9 {
		t.Fatalf("an unrelated setting lost its stored value: %d", r.Int("security.count"))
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
	// No value locks an administrator out for want of time to undo it (a
	// short sign-in wait locks out less, not more).
	for _, d := range PanelDefs() {
		if d.Kind == KindDuration && d.Group != GroupSignIn && d.Min < 60 {
			t.Errorf("%s may be set to %d seconds", d.Key, d.Min)
		}
	}
}

func listRegistry(t *testing.T) *Registry {
	t.Helper()
	return Must([]Def{
		{Key: "security.nets", Kind: KindList, Group: "g", Default: "", Item: ProxyNetwork, MaxItems: 3},
		{Key: "security.count", Kind: KindInt, Group: "g", Default: "5", Min: 3, Max: 20},
	})
}

// A list's stored form is canonical: entries checked and rewritten by the
// definition's Item, duplicates dropped, the order kept, one per line.
func TestList(t *testing.T) {
	d, _ := listRegistry(t).Def("security.nets")
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{}, ""},
		{[]string{" 10.1.2.3/8 ", "192.0.2.7"}, "10.0.0.0/8\n192.0.2.7"},
		{[]string{"192.0.2.7", "10.0.0.0/8", "192.0.2.7/32", "10.9.9.9/8"}, "192.0.2.7\n10.0.0.0/8"},
		{[]string{"::ffff:192.0.2.7", "::ffff:198.51.100.0/120", "2001:DB8::1/128"}, "192.0.2.7\n198.51.100.0/24\n2001:db8::1"},
		// Three different, and duplicates that do not count.
		{[]string{"192.0.2.1", "192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.3"}, "192.0.2.1\n192.0.2.2\n192.0.2.3"},
	} {
		got, err := d.List(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%q: %q, %v", tc.in, got, err)
		}
		if err == nil && d.check(got) != nil {
			t.Errorf("%q: the canonical form %q does not pass its own check", tc.in, got)
		}
	}
	for _, tc := range []struct {
		in   []string
		rule string
		item string
	}{
		{[]string{"192.0.2.1", "nope"}, RuleItem, "nope"},
		{[]string{""}, RuleItem, ""},
		{[]string{"fe80::1%eth0"}, RuleItem, "fe80::1%eth0"},
		{[]string{"fe80::%eth0/64"}, RuleItem, "fe80::%eth0/64"},
		{[]string{"192.0.2.1:80"}, RuleItem, "192.0.2.1:80"},
		{[]string{"example.com"}, RuleItem, "example.com"},
		{[]string{"10.0.0.0/8\n192.0.2.1"}, RuleItem, "10.0.0.0/8\n192.0.2.1"},
		{[]string{"192.0.2.1", "0.0.0.0/0"}, RuleTooWide, "0.0.0.0/0"},
		{[]string{"::/0"}, RuleTooWide, "::/0"},
		{[]string{"10.0.0.0/7"}, RuleTooWide, "10.0.0.0/7"},
		{[]string{"2001::/15"}, RuleTooWide, "2001::/15"},
		{[]string{"::ffff:0.0.0.0/96"}, RuleTooWide, "::ffff:0.0.0.0/96"},
		{[]string{"::ffff:0:0/95"}, RuleTooWide, "::ffff:0:0/95"},
		{[]string{"2002::/16"}, RuleTooWide, "2002::/16"},
		{[]string{"2001::/32"}, RuleTooWide, "2001::/32"},
		{[]string{"2001::/24"}, RuleTooWide, "2001::/24"},
		{[]string{"64:ff9b::/96"}, RuleTooWide, "64:ff9b::/96"},
		{[]string{"64:ff9b::/64"}, RuleTooWide, "64:ff9b::/64"},
		{[]string{"64:ff9b:1::/48"}, RuleTooWide, "64:ff9b:1::/48"},
		{[]string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4"}, RuleCount, ""},
	} {
		_, err := d.List(tc.in)
		var se *Error
		if !errors.As(err, &se) || se.Rule != tc.rule || se.Item != tc.item || se.Key != "security.nets" {
			t.Errorf("%q: %+v", tc.in, err)
			continue
		}
		if tc.rule == RuleCount && se.Max != 3 {
			t.Errorf("%q: max %d", tc.in, se.Max)
		}
	}
	// The narrowest networks still accepted.
	for _, ok := range []string{"10.0.0.0/8", "127.0.0.1", "::1", "fd00::/8", "fc00::/7", "192.168.0.0/16", "172.16.0.0/12", "2001:db8::/32", "2002:c000:204::/48", "64:ff9b::c000:204"} {
		if _, err := ProxyNetwork(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	if _, err := (Def{Key: "security.count", Kind: KindInt}).List([]string{"1"}); err == nil {
		t.Error("List of a setting that is not a list")
	}
}

// A list goes through the table and the cache, and is typed for the API
// and the audit log as an array.
func TestListRoundTrip(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := listRegistry(t)
	if got := r.List("security.nets"); got == nil || len(got) != 0 {
		t.Fatalf("default: %#v", got)
	}
	d, _ := r.Def("security.nets")
	stored, err := d.List([]string{"192.0.2.7", "10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	changes, err := r.Apply(ctx, db, map[string]*string{"security.nets": &stored})
	if err != nil || len(changes) != 1 {
		t.Fatalf("apply: %+v %v", changes, err)
	}
	if v, ok := row(t, db, "security.nets"); !ok || v != "192.0.2.7\n10.0.0.0/8" {
		t.Fatalf("row %q %v", v, ok)
	}
	if got := r.List("security.nets"); !slices.Equal(got, []string{"192.0.2.7", "10.0.0.0/8"}) {
		t.Fatalf("cache: %q", got)
	}
	r2 := listRegistry(t)
	if ignored, err := r2.Load(ctx, db); err != nil || len(ignored) != 0 || !slices.Equal(r2.List("security.nets"), r.List("security.nets")) {
		t.Fatalf("load: %v %v %q", ignored, err, r2.List("security.nets"))
	}
	params := r.Params(changes)
	if p := params[0]; p["kind"] != "list" || !slices.Equal(p["old"].([]string), []string{}) ||
		!slices.Equal(p["new"].([]string), []string{"192.0.2.7", "10.0.0.0/8"}) {
		t.Fatalf("params %#v", params)
	}
	// A list the API never wrote is refused as a stored form.
	for _, v := range []string{"10.1.2.3/8", "192.0.2.7\n192.0.2.7", " 192.0.2.7", "192.0.2.7\n", "0.0.0.0/0", "a\nb\nc\nd"} {
		if _, err := r.Apply(ctx, db, map[string]*string{"security.nets": ptr(v)}); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
	// Back to the default: the row goes, the list is empty.
	if _, err := r.Reset(ctx, db, "security.nets"); err != nil || len(r.List("security.nets")) != 0 {
		t.Fatalf("reset: %v %q", err, r.List("security.nets"))
	}
}

// A stored list that does not fit (written by hand, or by a version that
// allowed more) is ignored in favour of the default.
func TestListBadRowIgnored(t *testing.T) {
	for _, v := range []string{"0.0.0.0/0", "192.0.2.7\nnope", "10.1.2.3/8", strings.Repeat("192.0.2.1\n", 3) + "192.0.2.9", "192.0.2.1\n192.0.2.2\n192.0.2.3\n192.0.2.4"} {
		db, ctx := testDB(t), context.Background()
		if _, err := db.Exec(`INSERT INTO kv(key, value) VALUES('security.nets', ?), ('security.count', '8')`, v); err != nil {
			t.Fatal(err)
		}
		r := listRegistry(t)
		ignored, err := r.Load(ctx, db)
		if err != nil || !slices.Equal(ignored, []string{"security.nets"}) {
			t.Fatalf("%q: ignored %v, %v", v, ignored, err)
		}
		if len(r.List("security.nets")) != 0 || r.Int("security.count") != 8 {
			t.Fatalf("%q: %q %d", v, r.List("security.nets"), r.Int("security.count"))
		}
	}
}

// The trusted-proxy settings: none by default, X-Forwarded-For the
// header; the API's header names are the options.
func TestProxyDefaults(t *testing.T) {
	r := Panel()
	if got := r.List(TrustedProxies); len(got) != 0 || r.String(ClientIPHeader) != "x-forwarded-for" {
		t.Fatalf("%q %q", got, r.String(ClientIPHeader))
	}
}
