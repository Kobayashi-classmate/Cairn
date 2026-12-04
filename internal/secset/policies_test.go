// SPDX-License-Identifier: AGPL-3.0-only

package secset

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/auth"
)

// The policies' defaults are the behaviour from before they were settings
// (S4): the constants of login throttling, no two-step requirement, the
// shortest password of internal/auth, no token limits, the 30 days the
// token form offered, step-up on.
func TestPolicyDefaults(t *testing.T) {
	r := Panel()
	for key, want := range map[string]string{
		SignInFreeFailures: "5", SignInLockBase: "60", SignInLockMaxAddress: "3600", SignInLockMaxUser: "900",
		Require2FA: Require2FAOff, Require2FAGraceDays: "7", PasswordMinLength: "12",
		TokenMaxDays: "0", TokenDefaultDays: "30", TokenIdleDays: "0", StepUp: On,
	} {
		if got := r.String(key); got != want {
			t.Errorf("%s: default %q, want %q", key, got, want)
		}
	}
	th := auth.DefaultThrottle
	if r.Int(SignInFreeFailures) != int64(th.Free) || r.Duration(SignInLockBase) != th.Base ||
		r.Duration(SignInLockMaxAddress) != th.MaxAddress || r.Duration(SignInLockMaxUser) != th.MaxUser {
		t.Errorf("sign-in defaults differ from auth.DefaultThrottle %+v", th)
	}
	if PasswordFloor != auth.MinPasswordLen {
		t.Errorf("PasswordFloor %d, auth.MinPasswordLen %d", PasswordFloor, auth.MinPasswordLen)
	}
	if maxTokenDays != auth.MaxTokenLifeDays {
		t.Errorf("maxTokenDays %d, auth.MaxTokenLifeDays %d", maxTokenDays, auth.MaxTokenLifeDays)
	}
	if Require2FAOff != auth.SecondFactorOff || Require2FAAdmins != auth.SecondFactorAdmins || Require2FAAll != auth.SecondFactorAll {
		t.Error("the options of require_2fa differ from auth's scopes")
	}
	if th.MaxUser != 15*time.Minute || th.MaxAddress != time.Hour || th.Base != time.Minute || th.Free != 5 {
		t.Errorf("auth.DefaultThrottle changed: %+v", th)
	}
}

// Ranges and the rules between the policies.
func TestPolicyRules(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := Panel()
	refused := func(values map[string]*string, key, rule, other string) {
		t.Helper()
		var se *Error
		if _, err := r.Apply(ctx, db, values); !errors.As(err, &se) || se.Key != key || se.Rule != rule || se.Other != other {
			t.Errorf("%v: %v, want %s %s %s", values, err, key, rule, other)
		}
	}
	for key, bad := range map[string][]string{
		SignInFreeFailures: {"2", "11"}, SignInLockBase: {"29", "601"}, SignInLockMaxAddress: {"899", "86401"},
		SignInLockMaxUser: {"299", "86401"}, Require2FAGraceDays: {"-1", "31"}, PasswordMinLength: {"11", "65"},
		TokenMaxDays: {"-1", "3651"}, TokenDefaultDays: {"-1", "3651"}, TokenIdleDays: {"-1", "3651"},
	} {
		for _, v := range bad {
			var se *Error
			if _, err := r.Apply(ctx, db, map[string]*string{key: ptr(v)}); !errors.As(err, &se) || se.Rule != RuleRange {
				t.Errorf("%s = %s: %v", key, v, err)
			}
		}
	}
	refused(map[string]*string{Require2FA: ptr("some")}, Require2FA, RuleOption, "")
	refused(map[string]*string{StepUp: ptr("maybe")}, StepUp, RuleType, "")
	// The first wait is no longer than either longest wait.
	refused(map[string]*string{SignInLockBase: ptr("600"), SignInLockMaxUser: ptr("300")}, SignInLockBase, RuleConflict, SignInLockMaxUser)
	// (Against the address's longest wait the rule cannot fail within the
	// ranges, 10 minutes against at least 15; it stays as a guard.)
	if _, err := r.Apply(ctx, db, map[string]*string{SignInLockBase: ptr("600"), SignInLockMaxUser: ptr("600"), SignInLockMaxAddress: ptr("900")}); err != nil {
		t.Errorf("equal waits: %v", err)
	}
	// With a longest token lifetime, the offered one is a lifetime within it.
	refused(map[string]*string{TokenMaxDays: ptr("10")}, TokenDefaultDays, RuleConflict, TokenMaxDays)
	refused(map[string]*string{TokenMaxDays: ptr("90"), TokenDefaultDays: ptr("0")}, TokenDefaultDays, RuleConflict, TokenMaxDays)
	if _, err := r.Apply(ctx, db, map[string]*string{TokenMaxDays: ptr("90"), TokenDefaultDays: ptr("90")}); err != nil {
		t.Errorf("default at the limit: %v", err)
	}
	// Without a limit, "never" may be offered again.
	if _, err := r.Apply(ctx, db, map[string]*string{TokenMaxDays: ptr("0"), TokenDefaultDays: ptr("0")}); err != nil {
		t.Errorf("no limit, never: %v", err)
	}
}

// The step-up switch keeps its row and its meaning: "on" and "off" are
// its values, anything else stored is ignored, which is on.
func TestStepUpRow(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	r := Panel()
	for _, tc := range []struct {
		stored string
		want   bool
	}{{"off", false}, {"on", true}, {"OFF", true}, {"", true}, {"off", false}} {
		if _, err := db.Exec(`INSERT INTO kv(key, value) VALUES('security.step_up', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, tc.stored); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Load(ctx, db); err != nil {
			t.Fatal(err)
		}
		if got := r.Bool(StepUp); got != tc.want {
			t.Errorf("stored %q: on %v, want %v", tc.stored, got, tc.want)
		}
	}
	if _, err := db.Exec(`DELETE FROM kv WHERE key = 'security.step_up'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Load(ctx, db); err != nil || !r.Bool(StepUp) {
		t.Errorf("no row: on %v, %v", r.Bool(StepUp), err)
	}
}

// The weakest value every count and duration allows, in the direction that
// protects less (Stricter), is this table: widening a range takes a
// deliberate change here. 0 is the weakest of a Zero setting that is
// stricter lower (no limit, off).
func TestWeakestAllowedValues(t *testing.T) {
	weakest := map[string]string{
		SessionIdle:          "86400",  // 1 day without activity
		SessionAbsolute:      "604800", // 7 days
		StepUpWindow:         "3600",   // 1 hour
		SignInFreeFailures:   "10",
		SignInLockBase:       "30",
		SignInLockMaxAddress: "900",
		SignInLockMaxUser:    "300",
		Require2FAGraceDays:  "30",
		PasswordMinLength:    "12",
		TokenMaxDays:         "0",
		TokenDefaultDays:     "0",
		TokenIdleDays:        "0",
	}
	seen := map[string]bool{}
	for _, d := range PanelDefs() {
		if d.Kind != KindInt && d.Kind != KindDuration {
			continue
		}
		if d.Stricter == "" {
			t.Errorf("%s has no direction", d.Key)
			continue
		}
		seen[d.Key] = true
		var got int64
		switch {
		case d.Stricter == StricterHigher:
			got = d.Min
		case d.Zero && d.Min == 0:
			got = 0
		default:
			got = d.Max
		}
		if want, ok := weakest[d.Key]; !ok || strconv.FormatInt(got, 10) != want {
			t.Errorf("%s: weakest allowed %d, the table says %q", d.Key, got, want)
		}
		if d.Weaker(d.Default) {
			t.Errorf("%s: the default is weaker than itself", d.Key)
		}
		if w := strconv.FormatInt(got, 10); w != d.Default && !d.Weaker(w) {
			t.Errorf("%s: the weakest value %s is not reported weaker", d.Key, w)
		}
	}
	for key := range weakest {
		if !seen[key] {
			t.Errorf("%s in the table is no count or duration with a direction", key)
		}
	}
}

func TestWeaker(t *testing.T) {
	r := Panel()
	for _, tc := range []struct {
		key, value string
		want       bool
	}{
		{SignInFreeFailures, "6", true}, {SignInFreeFailures, "4", false},
		{SignInLockMaxUser, "600", true}, {SignInLockMaxUser, "3600", false},
		{PasswordMinLength, "16", false},
		{TokenMaxDays, "90", false}, // a limit where there was none
		{TokenDefaultDays, "0", true}, {TokenDefaultDays, "90", true}, {TokenDefaultDays, "7", false},
		{TokenIdleDays, "30", false},
		{SessionIdle, "86400", true},
	} {
		d, _ := r.Def(tc.key)
		if got := d.Weaker(tc.value); got != tc.want {
			t.Errorf("%s = %s: weaker %v", tc.key, tc.value, got)
		}
	}
}

// A conflict between two stored sign-in waits (written by hand) puts only
// those two back to their defaults: the two-step requirement and the
// shortest password stay as stored, and the next change through Apply
// deletes only the two rows.
func TestConflictKeepsUnrelatedPolicies(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	if _, err := db.Exec(`INSERT INTO kv(key, value) VALUES
		('security.signin_lock_base', '600'), ('security.signin_lock_max_user', '300'),
		('security.require_2fa', 'admins'), ('security.password_min_length', '20')`); err != nil {
		t.Fatal(err)
	}
	r := Panel()
	ignored, err := r.Load(ctx, db)
	if err != nil || len(ignored) != 2 || ignored[0] != SignInLockBase || ignored[1] != SignInLockMaxUser {
		t.Fatalf("ignored %v, %v", ignored, err)
	}
	if r.String(Require2FA) != Require2FAAdmins || r.Int(PasswordMinLength) != 20 {
		t.Fatalf("unrelated policies lost: %s %d", r.String(Require2FA), r.Int(PasswordMinLength))
	}
	if r.Duration(SignInLockBase) != time.Minute || r.Duration(SignInLockMaxUser) != 15*time.Minute {
		t.Fatal("conflicting waits used")
	}
	if _, err := r.Apply(ctx, db, map[string]*string{TokenIdleDays: ptr("90")}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM kv WHERE key IN ('security.signin_lock_base', 'security.signin_lock_max_user')`).Scan(&n)
	var kept string
	_ = db.QueryRow(`SELECT value FROM kv WHERE key = 'security.require_2fa'`).Scan(&kept)
	if n != 0 || kept != "admins" {
		t.Fatalf("after Apply: %d conflicting rows left, require_2fa %q", n, kept)
	}
}
