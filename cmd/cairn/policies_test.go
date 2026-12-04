// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/auth"
)

// cairn reset-2fa gives an account under the two-step sign-in requirement
// a fresh grace period: an administrator who lost the device signs in and
// sets up a new one instead of being locked out.
func TestReset2FAStartsANewGracePeriod(t *testing.T) {
	c := securityCLI(t, "en")
	ctx := context.Background()
	if _, err := auth.CreateUser(ctx, c.db, "admin", "a long enough password", "", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.Exec(`INSERT INTO kv(key, value) VALUES('security.require_2fa', 'admins');
		UPDATE users SET totp_enabled = 1, mfa_required_since = 1`); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix()
	var err error
	stdout(t, func() { err = c.reset2FA("admin") })
	if err != nil {
		t.Fatal(err)
	}
	var since int64
	var enabled bool
	if err := c.db.QueryRow(`SELECT mfa_required_since, totp_enabled FROM users WHERE username = 'admin'`).Scan(&since, &enabled); err != nil {
		t.Fatal(err)
	}
	if enabled || since < before {
		t.Fatalf("after reset-2fa: totp %v, start %d (want >= %d)", enabled, since, before)
	}
	st, err := auth.SecondFactorOf(ctx, c.db, auth.SecondFactorPolicy{Scope: auth.SecondFactorAdmins, Grace: 7 * 24 * time.Hour}, 1, time.Now())
	if err != nil || !st.Required || st.Blocked {
		t.Fatalf("state after reset-2fa: %+v %v", st, err)
	}

	// Without the requirement, nothing starts.
	if _, err := c.db.Exec(`DELETE FROM kv; UPDATE users SET totp_enabled = 1`); err != nil {
		t.Fatal(err)
	}
	stdout(t, func() { err = c.reset2FA("admin") })
	if err := c.db.QueryRow(`SELECT mfa_required_since FROM users WHERE username = 'admin'`).Scan(&since); err != nil || since != 0 {
		t.Fatalf("reset-2fa without the requirement: start %d %v", since, err)
	}
}

// cairn reset-password makes a password of 20 characters, or as long as
// the security settings ask if that is longer.
func TestResetPasswordLength(t *testing.T) {
	c := securityCLI(t, "en")
	if _, err := auth.CreateUser(context.Background(), c.db, "admin", "a long enough password", "", "admin"); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`[A-Za-z0-9]{20,}`)
	for _, tc := range []struct {
		stored string
		want   int
	}{{"", 20}, {"16", 20}, {"40", 40}} {
		if _, err := c.db.Exec(`DELETE FROM kv`); err != nil {
			t.Fatal(err)
		}
		if tc.stored != "" {
			if _, err := c.db.Exec(`INSERT INTO kv(key, value) VALUES('security.password_min_length', ?)`, tc.stored); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		out := stdout(t, func() { err = c.resetPassword("admin") })
		if err != nil {
			t.Fatal(err)
		}
		if got := len(re.FindString(out)); got != tc.want {
			t.Errorf("min %q: password of %d characters, want %d:\n%s", tc.stored, got, tc.want, out)
		}
	}
}
