// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// The security policies (P2 plan 4.6): sign-in limits, account rules and
// API tokens, read from the security settings where they apply, so that a
// change takes effect with the next request.

const day = 24 * time.Hour

// Throttle returns the sign-in limits the security settings give now. A
// value that is not positive (which the registry's ranges never give) is
// replaced by the old constant (auth.Throttle.Normalized).
func (s *Settings) Throttle() auth.Throttle {
	return auth.Throttle{
		Free:       int(s.security.Int(secset.SignInFreeFailures)),
		Base:       s.security.Duration(secset.SignInLockBase),
		MaxAddress: s.security.Duration(secset.SignInLockMaxAddress),
		MaxUser:    s.security.Duration(secset.SignInLockMaxUser),
	}.Normalized()
}

// TokenPolicy returns the API token policy the security settings give now.
func (s *Settings) TokenPolicy() auth.TokenPolicy {
	return auth.TokenPolicy{
		MaxDays:     int(s.security.Int(secset.TokenMaxDays)),
		DefaultDays: int(s.security.Int(secset.TokenDefaultDays)),
		IdleDays:    int(s.security.Int(secset.TokenIdleDays)),
	}
}

// SecondFactor returns the requirement of two-step sign-in the security
// settings give now.
func (s *Settings) SecondFactor() auth.SecondFactorPolicy {
	return AccountPolicyOf(s.security).SecondFactor
}

// Accounts returns the account policy the security settings give now.
func (s *Settings) Accounts() auth.AccountPolicy { return AccountPolicyOf(s.security) }

// AccountPolicyOf reads the account policy from a registry of the panel's
// security settings: the panel's, or one the command line loaded.
func AccountPolicyOf(reg *secset.Registry) auth.AccountPolicy {
	return auth.AccountPolicy{
		MinPassword: int(reg.Int(secset.PasswordMinLength)),
		SecondFactor: auth.SecondFactorPolicy{
			Scope: reg.String(secset.Require2FA),
			Grace: time.Duration(reg.Int(secset.Require2FAGraceDays)) * day,
		},
	}
}

// SecondFactorBlocked returns a check whether an account is past the grace
// period of the two-step verification requirement now: for what outlives
// the request that opened it (terminals), so that it ends then.
func (s *Settings) SecondFactorBlocked(db *sql.DB) func(ctx context.Context, userID int64) bool {
	return func(ctx context.Context, userID int64) bool {
		st, err := auth.SecondFactorOf(ctx, db, s.SecondFactor(), userID, time.Now())
		return err == nil && st.Blocked
	}
}

// FollowSecondFactor keeps every account's start of the two-step sign-in
// requirement in line with the policy: once now (call it at startup, after
// LoadSecurity) and after every change of security.require_2fa, made
// through the API or found in the database (the command line). A failure
// is logged; the next change, or the first request of an account the
// policy covers (auth.SecondFactorOf), makes up for it.
func (s *Settings) FollowSecondFactor(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	if err := auth.SyncSecondFactor(ctx, db, s.SecondFactor(), time.Now()); err != nil {
		return err
	}
	s.security.OnChange(func(changes []secset.Change) {
		if !slices.ContainsFunc(changes, func(c secset.Change) bool { return c.Key == secset.Require2FA }) {
			return
		}
		if err := auth.SyncSecondFactor(context.WithoutCancel(ctx), db, s.SecondFactor(), time.Now()); err != nil {
			log.Error("updating the accounts' two-step sign-in requirement failed", "err", err)
		}
	})
	return nil
}

// errSecondFactorRequired refuses a request of an account that has to set
// up two-step sign-in first.
func errSecondFactorRequired(st auth.SecondFactorState) error {
	return api.NewError(http.StatusForbidden, "auth.second_factor_required", map[string]any{"deadline": st.Deadline})
}

// secondFactorCheck is the router's second-factor check
// (api.Router.SetSecondFactorCheck): an account the requirement covers,
// without a second factor and past its grace period, is refused
// everything but the routes registered with api.Enrolment, with its
// sessions and its API tokens alike. A token is no way around the
// requirement: the account's password alone made it, and it acts as the
// account. Accounts with a second factor, or not covered, cost no query.
func (m *Module) secondFactorCheck(r *http.Request, p *api.Principal) error {
	policy := m.Settings.SecondFactor()
	if p.TOTPEnabled || !policy.Covers(p.Role) {
		return nil
	}
	st, err := auth.SecondFactorOf(r.Context(), m.DB, policy, p.UserID, time.Now())
	if err != nil {
		return err
	}
	if st.Blocked {
		return errSecondFactorRequired(st)
	}
	return nil
}

// secondFactorOf is where the user stands with the requirement, for the
// page (the enrolment page and the banner before it).
func (m *Module) secondFactorOf(ctx context.Context, userID int64) (auth.SecondFactorState, error) {
	return auth.SecondFactorOf(ctx, m.DB, m.Settings.SecondFactor(), userID, time.Now())
}
