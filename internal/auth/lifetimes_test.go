// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The lifetimes are settings read when a session is used: a shorter idle
// or absolute timeout ends the sessions it is already past, a longer idle
// timeout keeps sessions it would have ended, and a longer absolute
// timeout never lets a session outlive the end it got at sign-in. Every
// function that looks at sessions agrees with LookupSession about which
// are live.
func TestLifetimesApplyToExistingSessions(t *testing.T) {
	ctx := context.Background()
	h, m := time.Hour, time.Minute
	for _, tc := range []struct {
		name string
		// age is how long ago the session started, idle how long ago it
		// was last used, given how long it was given at sign-in.
		age, idle, given time.Duration
		lt               Lifetimes
		live             bool
	}{
		{"fresh, defaults", m, m, 12 * h, testLT, true},
		{"idle past a shorter idle timeout", h, 50 * m, 12 * h, Lifetimes{Idle: 30 * m, Absolute: 12 * h}, false},
		{"idle within a shorter idle timeout", h, 20 * m, 12 * h, Lifetimes{Idle: 30 * m, Absolute: 12 * h}, true},
		{"idle past the default, within a longer one", 4 * h, 3 * h, 12 * h, Lifetimes{Idle: 4 * h, Absolute: 12 * h}, true},
		{"idle past the default", 4 * h, 3 * h, 12 * h, testLT, false},
		{"older than a shorter absolute timeout", 5 * h, m, 12 * h, Lifetimes{Idle: 2 * h, Absolute: 4 * h}, false},
		{"younger than a shorter absolute timeout", 3 * h, m, 12 * h, Lifetimes{Idle: 2 * h, Absolute: 4 * h}, true},
		// A longer setting does not extend what the session was given.
		{"past its own end, within a longer absolute timeout", 13 * h, m, 12 * h, Lifetimes{Idle: 2 * h, Absolute: 24 * h}, false},
		{"given a longer end at sign-in", 13 * h, m, 24 * h, Lifetimes{Idle: 2 * h, Absolute: 24 * h}, true},
		{"given a longer end, the setting shortened since", 13 * h, m, 24 * h, testLT, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			u, _ := CreateUser(ctx, db, "admin", goodPassword, "", "admin")
			// A session as it looks after tc.age, made fresh for each
			// check, since checks change it (a lookup deletes a dead one,
			// a touch moves its last use).
			session := func() (token, key, id string) {
				t.Helper()
				token, key, err := CreateSession(ctx, db, testLT, u.ID, "", "")
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				start := now.Add(-tc.age)
				if _, err := db.Exec(`UPDATE sessions SET created_at = ?, last_seen_at = ?, expires_at = ? WHERE id = ?`,
					start.Unix(), now.Add(-tc.idle).Unix(), start.Add(tc.given).Unix(), SessionID(token)); err != nil {
					t.Fatal(err)
				}
				return token, key, SessionID(token)
			}
			exists := func(id string) bool {
				var n int
				_ = db.QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, id).Scan(&n)
				return n == 1
			}

			token, key, id := session()
			if _, _, err := LookupSession(ctx, db, tc.lt, token, key); (err == nil) != tc.live {
				t.Errorf("lookup: %v, want live %v", err, tc.live)
			} else if err != nil && !errors.Is(err, ErrSessionInvalid) {
				t.Errorf("lookup: %v", err)
			}
			if !tc.live && exists(id) {
				t.Error("lookup left a dead session behind")
			}
			_ = DeleteUserSessions(ctx, db, u.ID)

			_, _, id = session()
			if alive, err := SessionAlive(ctx, db, tc.lt, id); err != nil || alive != tc.live {
				t.Errorf("alive: %v %v, want %v", alive, err, tc.live)
			}
			list, err := ListSessions(ctx, db, tc.lt, u.ID, id)
			if err != nil || (len(list) == 1) != tc.live {
				t.Errorf("listed %d sessions (%v), want live %v", len(list), err, tc.live)
			}
			if err := TouchSession(ctx, db, tc.lt, id); err != nil {
				t.Fatal(err)
			}
			var seen int64
			_ = db.QueryRow(`SELECT last_seen_at FROM sessions WHERE id = ?`, id).Scan(&seen)
			if touched := time.Since(time.Unix(seen, 0)) < 5*time.Second; touched != tc.live {
				t.Errorf("touched %v, want %v", touched, tc.live)
			}
			_ = DeleteUserSessions(ctx, db, u.ID)

			_, _, id = session()
			if err := PurgeExpired(ctx, db, tc.lt); err != nil {
				t.Fatal(err)
			}
			if exists(id) != tc.live {
				t.Errorf("after the purge the session exists: %v, want %v", exists(id), tc.live)
			}
		})
	}
}

// A session is given the absolute timeout in force when it starts; a
// re-authentication the step-up window in force when it is granted, and
// a later change does not move it.
func TestLifetimesAtTheStart(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	u, _ := CreateUser(ctx, db, "admin", goodPassword, "", "admin")
	lt := Lifetimes{Idle: time.Hour, Absolute: 3 * time.Hour, StepUp: 30 * time.Minute}
	token, key, err := CreateSession(ctx, db, lt, u.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var created, expires int64
	_ = db.QueryRow(`SELECT created_at, expires_at FROM sessions WHERE id = ?`, SessionID(token)).Scan(&created, &expires)
	if expires-created != 3*3600 {
		t.Fatalf("given %ds, want %ds", expires-created, 3*3600)
	}
	until, err := Elevate(ctx, db, lt, SessionID(token))
	if err != nil {
		t.Fatal(err)
	}
	if d := until - time.Now().Unix(); d < 30*60-5 || d > 30*60 {
		t.Fatalf("step-up for %ds, want %ds", d, 30*60)
	}
	shorter := Lifetimes{Idle: time.Hour, Absolute: 3 * time.Hour, StepUp: time.Minute}
	s, _, err := LookupSession(ctx, db, shorter, token, key)
	if err != nil || s.ElevatedUntil != until || !s.Elevated(time.Now().Add(20*time.Minute)) {
		t.Fatalf("after the window was shortened: %+v %v", s, err)
	}
	// The zero value is no default: it ends the session.
	if _, err := db.Exec(`UPDATE sessions SET created_at = created_at - 10, last_seen_at = last_seen_at - 10`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LookupSession(ctx, db, Lifetimes{}, token, key); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("zero lifetimes: %v", err)
	}
}
