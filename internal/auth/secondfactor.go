// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/authz"
)

// Who the panel's security settings require two-step sign-in of
// (security.require_2fa).
const (
	SecondFactorOff    = "off"
	SecondFactorAdmins = "admins"
	SecondFactorAll    = "all"
)

// SecondFactorPolicy is the requirement of two-step sign-in: whom it
// covers (Scope) and how long an account it covers may go on without a
// second factor (Grace), counted from when the requirement first applied
// to the account (users.mfa_required_since). The zero policy requires
// nothing.
//
// An account the requirement covers and that has no second factor signs
// in as before. Within its grace period it works as before; after it,
// only what setting up the second factor needs is open to it (the routes
// registered with api.Enrolment), for its sessions and its API tokens
// alike. Signing in is never refused: so every account, the last
// administrator too, can always reach the enrolment.
type SecondFactorPolicy struct {
	Scope string
	Grace time.Duration
}

// Covers reports whether the requirement applies to accounts of role.
func (p SecondFactorPolicy) Covers(role string) bool {
	switch p.Scope {
	case SecondFactorAll:
		return true
	case SecondFactorAdmins:
		return role == string(authz.Admin)
	}
	return false
}

// coveredSQL is the SQL condition for the accounts p covers.
func (p SecondFactorPolicy) coveredSQL() (string, []any) {
	switch p.Scope {
	case SecondFactorAll:
		return "1 = 1", nil
	case SecondFactorAdmins:
		return "role = ?", []any{string(authz.Admin)}
	}
	return "1 = 0", nil
}

// SecondFactorState is where an account stands with the requirement.
type SecondFactorState struct {
	// Required: the requirement covers the account and it has no second
	// factor yet.
	Required bool `json:"required"`
	// Deadline is when its grace period ends (Unix seconds; 0 when not
	// Required).
	Deadline int64 `json:"deadline"`
	// Blocked: the grace period is over; only enrolment is open.
	Blocked bool `json:"blocked"`
}

// SyncSecondFactor brings every account's start of the requirement in
// line with p at now: accounts it covers that have no second factor and
// no start get now; accounts it does not cover, or that have a second
// factor, lose theirs. Call it whenever the policy, an account's role or
// its second factor changes. So the grace period counts from when the
// requirement started to cover the account: switching the policy off and
// on again, or a role leaving the covered set and coming back, starts a
// new one.
func SyncSecondFactor(ctx context.Context, q queryer, p SecondFactorPolicy, now time.Time) error {
	cond, args := p.coveredSQL()
	if _, err := q.ExecContext(ctx, `UPDATE users SET mfa_required_since = 0
		WHERE mfa_required_since != 0 AND (totp_enabled = 1 OR NOT (`+cond+`))`, args...); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `UPDATE users SET mfa_required_since = ?
		WHERE mfa_required_since = 0 AND totp_enabled = 0 AND (`+cond+`)`, append([]any{now.Unix()}, args...)...)
	return err
}

// RestartSecondFactorGrace gives the account a new grace period from now,
// if the requirement covers it: after its second factor was reset (lost
// device), so that the reset does not lock it out at once. Under a policy
// that does not cover it, its start is just cleared.
func RestartSecondFactorGrace(ctx context.Context, q queryer, p SecondFactorPolicy, userID int64, now time.Time) error {
	if _, err := q.ExecContext(ctx, `UPDATE users SET mfa_required_since = 0 WHERE id = ?`, userID); err != nil {
		return err
	}
	return SyncSecondFactor(ctx, q, p, now)
}

// SecondFactorOf returns where the account stands with the requirement p
// at now. An account p covers that has no start yet (one created or
// changed by a path that did not sync) gets now as its start.
func SecondFactorOf(ctx context.Context, q queryer, p SecondFactorPolicy, userID int64, now time.Time) (SecondFactorState, error) {
	var role string
	var totp bool
	var since int64
	err := q.QueryRowContext(ctx, `SELECT role, totp_enabled, mfa_required_since FROM users WHERE id = ?`, userID).Scan(&role, &totp, &since)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SecondFactorState{}, ErrNotFound
		}
		return SecondFactorState{}, err
	}
	if totp || !p.Covers(role) {
		return SecondFactorState{}, nil
	}
	if since == 0 {
		since = now.Unix()
		if _, err := q.ExecContext(ctx, `UPDATE users SET mfa_required_since = ? WHERE id = ? AND mfa_required_since = 0`, since, userID); err != nil {
			return SecondFactorState{}, err
		}
	}
	deadline := since + int64(p.Grace/time.Second)
	return SecondFactorState{Required: true, Deadline: deadline, Blocked: now.Unix() >= deadline}, nil
}

// AccountPolicy is what the panel's security settings say about accounts:
// the shortest new password (CheckNewPassword) and the requirement of
// two-step sign-in. Modules that manage accounts take it from the panel
// (core.Settings.Accounts).
type AccountPolicy struct {
	MinPassword  int
	SecondFactor SecondFactorPolicy
}
