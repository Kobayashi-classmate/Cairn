// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// The default throttle waits exactly as the constants did before they were
// settings: 5 free failures, then 1 minute doubling up to an hour for an
// address or a session, up to 15 minutes for a user name. Changed numbers
// change the waits.
func TestThrottleNumbers(t *testing.T) {
	m := time.Minute
	for _, tc := range []struct {
		th       Throttle
		key      string
		failures int
		want     time.Duration
	}{
		// The zero Throttle is the default.
		{Throttle{}, "ip:198.51.100.7", 4, 0},
		{Throttle{}, "ip:198.51.100.7", 5, m},
		{DefaultThrottle, "ip:198.51.100.7", 4, 0},
		{DefaultThrottle, "ip:198.51.100.7", 5, m},
		{DefaultThrottle, "ip:198.51.100.7", 6, 2 * m},
		{DefaultThrottle, "ip:198.51.100.7", 10, 32 * m},
		{DefaultThrottle, "ip:198.51.100.7", 11, time.Hour},
		{DefaultThrottle, "ip:198.51.100.7", 100, time.Hour},
		{DefaultThrottle, "session:abc", 11, time.Hour},
		{DefaultThrottle, "user:alice", 5, m},
		{DefaultThrottle, "user:alice", 8, 8 * m},
		{DefaultThrottle, "user:alice", 9, 15 * m},
		{DefaultThrottle, "user:alice", 100, 15 * m},
		// Other numbers.
		{Throttle{Free: 3, Base: 10 * time.Second, MaxAddress: 2 * m, MaxUser: m}, "ip:x", 2, 0},
		{Throttle{Free: 3, Base: 10 * time.Second, MaxAddress: 2 * m, MaxUser: m}, "ip:x", 3, 10 * time.Second},
		{Throttle{Free: 3, Base: 10 * time.Second, MaxAddress: 2 * m, MaxUser: m}, "ip:x", 6, 80 * time.Second},
		{Throttle{Free: 3, Base: 10 * time.Second, MaxAddress: 2 * m, MaxUser: m}, "ip:x", 7, 2 * m},
		{Throttle{Free: 3, Base: 10 * time.Second, MaxAddress: 2 * m, MaxUser: m}, "user:x", 7, m},
		{Throttle{Free: 3, Base: 10 * time.Second, MaxAddress: 2 * m, MaxUser: m}, "session:x", 7, 2 * m},
		{Throttle{Free: 20, Base: 10 * m, MaxAddress: 24 * time.Hour, MaxUser: 24 * time.Hour}, "user:x", 19, 0},
		{Throttle{Free: 20, Base: 10 * m, MaxAddress: 24 * time.Hour, MaxUser: 24 * time.Hour}, "user:x", 1000, 24 * time.Hour},
	} {
		if got := tc.th.lockAfter(tc.key, tc.failures); got != tc.want {
			t.Errorf("%+v %s after %d: %v, want %v", tc.th, tc.key, tc.failures, got, tc.want)
		}
	}
	// Through the database: Attempt locks after Free attempts.
	db := testDB(t)
	ctx := context.Background()
	th := Throttle{Free: 3, Base: 10 * time.Minute, MaxAddress: time.Hour, MaxUser: time.Hour}
	for i := 0; i < 3; i++ {
		if wait, err := Attempt(ctx, db, th, "ip:203.0.113.9"); err != nil || wait != 0 {
			t.Fatalf("attempt %d: %v %v", i+1, wait, err)
		}
	}
	if wait, err := Attempt(ctx, db, th, "ip:203.0.113.9"); err != nil || wait <= 9*time.Minute || wait > 10*time.Minute {
		t.Fatalf("after 3 failures: wait %v, %v", wait, err)
	}
}

func TestCheckNewPassword(t *testing.T) {
	var fe *FieldError
	if err := CheckNewPassword(strings.Repeat("a", 12), 0); err != nil {
		t.Errorf("12 characters, no policy: %v", err)
	}
	if err := CheckNewPassword(strings.Repeat("a", 11), 0); !errors.As(err, &fe) || fe.Rule != "min_length" || fe.Min != MinPasswordLen {
		t.Errorf("11 characters: %v", err)
	}
	if err := CheckNewPassword(strings.Repeat("a", 15), 16); !errors.As(err, &fe) || fe.Rule != "min_length" || fe.Min != 16 {
		t.Errorf("15 of 16: %v", err)
	}
	if err := CheckNewPassword(strings.Repeat("\u5bc6", 16), 16); err != nil {
		t.Errorf("16 characters counted as characters: %v", err)
	}
	// A policy below the floor is the floor.
	if err := CheckNewPassword(strings.Repeat("a", 11), 8); !errors.As(err, &fe) || fe.Min != MinPasswordLen {
		t.Errorf("policy below the floor: %v", err)
	}
}

func TestTokenPolicy(t *testing.T) {
	var fe *FieldError
	for _, tc := range []struct {
		p    TokenPolicy
		days int
		ok   bool
	}{
		{TokenPolicy{}, 0, true}, {TokenPolicy{}, 3650, true},
		{TokenPolicy{MaxDays: 90}, 0, false}, {TokenPolicy{MaxDays: 90}, 91, false},
		{TokenPolicy{MaxDays: 90}, 90, true}, {TokenPolicy{MaxDays: 90}, 1, true},
	} {
		err := tc.p.CheckLifetime(tc.days)
		if tc.ok != (err == nil) || err != nil && (!errors.As(err, &fe) || fe.Field != "expiresInDays" || fe.Rule != "max_days" || fe.Max != tc.p.MaxDays) {
			t.Errorf("%+v %d days: %v", tc.p, tc.days, err)
		}
	}

	db := testDB(t)
	ctx := context.Background()
	u, _ := CreateUser(ctx, db, "ops", goodPassword, "", "operator")
	token, info, err := CreateToken(ctx, db, u, TokenRequest{Name: "ci", Permissions: []string{"system.read"}})
	if err != nil {
		t.Fatal(err)
	}
	idle := TokenPolicy{IdleDays: 30}
	now := time.Now()
	daysAgo := func(n int) int64 { return now.Add(-time.Duration(n) * 24 * time.Hour).Unix() }
	set := func(created, used, reenabled int64) {
		t.Helper()
		if _, err := db.Exec(`UPDATE api_tokens SET created_at = ?, last_used_at = ?, reenabled_at = ? WHERE id = ?`, created, used, reenabled, info.ID); err != nil {
			t.Fatal(err)
		}
	}
	lookup := func(p TokenPolicy) error {
		_, _, err := LookupToken(ctx, db, token, "203.0.113.1", p)
		return err
	}
	// Never used, created 29 days ago: fine; 31 days ago: idle.
	set(daysAgo(29), 0, 0)
	if err := lookup(idle); err != nil {
		t.Fatalf("29 days old, unused: %v", err)
	}
	set(daysAgo(31), 0, 0)
	if err := lookup(idle); !errors.Is(err, ErrTokenIdle) {
		t.Fatalf("31 days old, unused: %v", err)
	}
	// Using it does not revive it: it stays refused, its last use unchanged.
	if err := lookup(idle); !errors.Is(err, ErrTokenIdle) {
		t.Fatalf("second use: %v", err)
	}
	var used int64
	_ = db.QueryRow(`SELECT last_used_at FROM api_tokens WHERE id = ?`, info.ID).Scan(&used)
	if used != 0 {
		t.Fatalf("a refused use was recorded: %d", used)
	}
	// Off (the default), it works.
	if err := lookup(TokenPolicy{}); err != nil {
		t.Fatalf("no idle limit: %v", err)
	}
	// Used 10 days ago: fine.
	set(daysAgo(100), daysAgo(10), 0)
	if err := lookup(idle); err != nil {
		t.Fatalf("used 10 days ago: %v", err)
	}
	// Used 40 days ago, taken back into use now: fine again.
	set(daysAgo(100), daysAgo(40), 0)
	if err := lookup(idle); !errors.Is(err, ErrTokenIdle) {
		t.Fatalf("used 40 days ago: %v", err)
	}
	if _, err := ReenableToken(ctx, db, u.ID+1, info.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else's token re-enabled: %v", err)
	}
	if name, err := ReenableToken(ctx, db, u.ID, info.ID); err != nil || name != "ci" {
		t.Fatalf("re-enable: %q %v", name, err)
	}
	if err := lookup(idle); err != nil {
		t.Fatalf("after re-enabling: %v", err)
	}
	// A refused address learns nothing of the idle state.
	set(daysAgo(100), daysAgo(40), 0)
	restricted, _, err := CreateToken(ctx, db, u, TokenRequest{Name: "r", Permissions: []string{"system.read"}, AllowedIPs: []string{"192.0.2.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE api_tokens SET created_at = ? WHERE name = 'r'`, daysAgo(100)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LookupToken(ctx, db, restricted, "203.0.113.1", idle); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("idle token from a refused address: %v", err)
	}
}

func TestSecondFactorRequirement(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	admin, _ := CreateUser(ctx, db, "admin", goodPassword, "", "admin")
	ops, _ := CreateUser(ctx, db, "ops", goodPassword, "", "operator")
	since := func(u *User) int64 {
		t.Helper()
		var n int64
		if err := db.QueryRow(`SELECT mfa_required_since FROM users WHERE id = ?`, u.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	t0 := time.Unix(1_800_000_000, 0)
	week := 7 * 24 * time.Hour
	off := SecondFactorPolicy{Scope: SecondFactorOff, Grace: week}
	admins := SecondFactorPolicy{Scope: SecondFactorAdmins, Grace: week}
	all := SecondFactorPolicy{Scope: SecondFactorAll, Grace: week}

	// Off: nothing is required, nobody gets a start.
	if err := SyncSecondFactor(ctx, db, off, t0); err != nil {
		t.Fatal(err)
	}
	if st, _ := SecondFactorOf(ctx, db, off, admin.ID, t0); st != (SecondFactorState{}) || since(admin) != 0 {
		t.Fatalf("off: %+v since %d", st, since(admin))
	}
	// Administrators: the admin's grace starts now, the operator has none.
	if err := SyncSecondFactor(ctx, db, admins, t0); err != nil {
		t.Fatal(err)
	}
	if since(admin) != t0.Unix() || since(ops) != 0 {
		t.Fatalf("admins: since %d %d", since(admin), since(ops))
	}
	deadline := t0.Add(week).Unix()
	if st, _ := SecondFactorOf(ctx, db, admins, admin.ID, t0.Add(week-time.Second)); st != (SecondFactorState{Required: true, Deadline: deadline}) {
		t.Fatalf("within the grace period: %+v", st)
	}
	if st, _ := SecondFactorOf(ctx, db, admins, admin.ID, t0.Add(week)); st != (SecondFactorState{Required: true, Deadline: deadline, Blocked: true}) {
		t.Fatalf("after the grace period: %+v", st)
	}
	// A later sync keeps the start; the grace period follows the setting.
	if err := SyncSecondFactor(ctx, db, admins, t0.Add(time.Hour)); err != nil || since(admin) != t0.Unix() {
		t.Fatalf("resync moved the start: %d %v", since(admin), err)
	}
	longer := SecondFactorPolicy{Scope: SecondFactorAdmins, Grace: 2 * week}
	if st, _ := SecondFactorOf(ctx, db, longer, admin.ID, t0.Add(week)); st.Blocked {
		t.Fatalf("a longer grace period did not apply: %+v", st)
	}
	// Off and on again: a new grace period.
	t1 := t0.Add(30 * 24 * time.Hour)
	if err := SyncSecondFactor(ctx, db, off, t1); err != nil || since(admin) != 0 {
		t.Fatalf("off again: %d %v", since(admin), err)
	}
	if err := SyncSecondFactor(ctx, db, admins, t1); err != nil || since(admin) != t1.Unix() {
		t.Fatalf("on again: %d %v", since(admin), err)
	}
	// A role coming into the covered set starts its grace when synced, or
	// at its first request when a path did not sync.
	if err := SetRole(ctx, db, ops.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(time.Hour)
	if st, _ := SecondFactorOf(ctx, db, admins, ops.ID, t2); !st.Required || st.Blocked || st.Deadline != t2.Add(week).Unix() || since(ops) != t2.Unix() {
		t.Fatalf("promoted: %+v since %d", st, since(ops))
	}
	// Leaving the set clears it.
	if err := SetRole(ctx, db, ops.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := SyncSecondFactor(ctx, db, admins, t2); err != nil || since(ops) != 0 {
		t.Fatalf("demoted: %d %v", since(ops), err)
	}
	// "all" covers the operator too.
	if err := SyncSecondFactor(ctx, db, all, t2); err != nil || since(ops) != t2.Unix() || since(admin) != t1.Unix() {
		t.Fatalf("all: %d %d %v", since(ops), since(admin), err)
	}
	// An account with a second factor is not required and loses its start.
	if _, err := db.Exec(`UPDATE users SET totp_enabled = 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	if st, _ := SecondFactorOf(ctx, db, all, admin.ID, t2.Add(100*week)); st != (SecondFactorState{}) {
		t.Fatalf("enrolled: %+v", st)
	}
	if err := SyncSecondFactor(ctx, db, all, t2); err != nil || since(admin) != 0 {
		t.Fatalf("enrolled keeps a start: %d %v", since(admin), err)
	}
	// After a reset of the second factor: a fresh grace period.
	if err := DisableTOTP(ctx, db, admin.ID); err != nil {
		t.Fatal(err)
	}
	t3 := t2.Add(50 * week)
	if err := RestartSecondFactorGrace(ctx, db, all, admin.ID, t3); err != nil || since(admin) != t3.Unix() {
		t.Fatalf("reset: %d %v", since(admin), err)
	}
	// Also when the account had a stale start: the reset starts anew.
	if _, err := db.Exec(`UPDATE users SET mfa_required_since = 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	if err := RestartSecondFactorGrace(ctx, db, all, admin.ID, t3); err != nil || since(admin) != t3.Unix() {
		t.Fatalf("reset over a stale start: %d %v", since(admin), err)
	}
	// Grace 0: blocked at once.
	now := SecondFactorPolicy{Scope: SecondFactorAll}
	if st, _ := SecondFactorOf(ctx, db, now, admin.ID, t3); !st.Blocked {
		t.Fatalf("no grace: %+v", st)
	}
	if _, err := SecondFactorOf(ctx, db, all, 9999, t3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
}

// A Throttle with some numbers left at zero (or negative) takes the
// default for those: it never stops locking.
func TestThrottlePartlyZeroFailsClosed(t *testing.T) {
	for _, th := range []Throttle{{Free: 5}, {Base: time.Minute}, {Free: 3, Base: 10 * time.Second, MaxAddress: -1}, {MaxUser: time.Hour}} {
		n := th.Normalized()
		if n.Free <= 0 || n.Base <= 0 || n.MaxAddress <= 0 || n.MaxUser <= 0 {
			t.Errorf("%+v normalized to %+v", th, n)
		}
		if th.lockAfter("ip:x", 10) <= 0 || th.lockAfter("user:x", 10) <= 0 {
			t.Errorf("%+v does not lock after 10 failures", th)
		}
	}
	if got := (Throttle{Free: 5}).lockAfter("ip:x", 10); got != 32*time.Minute {
		t.Errorf("Free 5 with the rest zero: %v after 10 failures, want the default's 32m", got)
	}
}
