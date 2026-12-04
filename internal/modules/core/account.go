// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/i18n"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

type localeRequest struct {
	Locale string `json:"locale"`
}

func (m *Module) setMyLocale(w http.ResponseWriter, r *http.Request) error {
	var req localeRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	if !i18n.IsSupported(req.Locale) {
		return localeError(req.Locale)
	}
	p, _ := api.PrincipalFrom(r.Context())
	if err := auth.SetLocale(r.Context(), m.DB, p.UserID, req.Locale); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type themeRequest struct {
	Theme string `json:"theme"` // light, dark or system
}

// setMyTheme stores the signed-in user's colour scheme; the UI applies it on
// every device the user signs in from.
func (m *Module) setMyTheme(w http.ResponseWriter, r *http.Request) error {
	var req themeRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	p, _ := api.PrincipalFrom(r.Context())
	if err := auth.SetTheme(r.Context(), m.DB, p.UserID, req.Theme); err != nil {
		return modutil.MapError(err, nil)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type terminalSchemeRequest struct {
	Scheme string `json:"scheme"` // one of auth.TerminalSchemes
}

// setMyTerminalScheme stores the colour scheme of the signed-in user's web
// terminal, for every device the user signs in from.
func (m *Module) setMyTerminalScheme(w http.ResponseWriter, r *http.Request) error {
	var req terminalSchemeRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	p, _ := api.PrincipalFrom(r.Context())
	if err := auth.SetTerminalScheme(r.Context(), m.DB, p.UserID, req.Scheme); err != nil {
		return modutil.MapError(err, nil)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type changePasswordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

// changePassword requires the current password and signs out every other
// session of the user.
func (m *Module) changePassword(w http.ResponseWriter, r *http.Request) error {
	var req changePasswordRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	p, _ := api.PrincipalFrom(ctx)
	// As for step-up, failures count for this session only.
	keys := []string{auth.SessionKey(p.SessionID)}
	if err := m.attempt(r, keys...); err != nil {
		return err
	}
	err := auth.CheckPassword(ctx, m.DB, p.UserID, req.CurrentPassword)
	// The new password and signing out the other sessions go together,
	// whatever becomes of the request (see finish).
	r, cancel := finish(r)
	defer cancel()
	ctx = r.Context()
	if errors.Is(err, auth.ErrWrongPassword) {
		m.failed(r, p.Username, keys...)
		m.audit(r, modutil.ActorOf(r), "auth.change_password", "auth.wrong_password", nil)
		return modutil.MapError(err, nil)
	} else if err != nil {
		return modutil.MapError(err, nil)
	}
	if err := auth.ResetFailures(ctx, m.DB, keys...); err != nil {
		return err
	}
	if err := auth.CheckNewPassword(req.NewPassword, m.Settings.Accounts().MinPassword); err != nil {
		return modutil.MapError(err, map[string]string{"password": "newPassword"})
	}
	if err := auth.SetPassword(ctx, m.DB, p.UserID, req.NewPassword); err != nil {
		return modutil.MapError(err, map[string]string{"password": "newPassword"})
	}
	if _, err := auth.DeleteOtherSessions(ctx, m.DB, p.UserID, p.SessionID); err != nil {
		return err
	}
	m.audit(r, modutil.ActorOf(r), "auth.change_password", "ok", nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type sessionsResponse struct {
	Sessions []*auth.Session `json:"sessions"`
}

func (m *Module) listSessions(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	list, err := auth.ListSessions(r.Context(), m.DB, m.Settings.Lifetimes(), p.UserID, p.SessionID)
	if err != nil {
		return err
	}
	if list == nil {
		list = []*auth.Session{}
	}
	return api.WriteJSON(w, http.StatusOK, sessionsResponse{Sessions: list})
}

func (m *Module) revokeSession(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	id := r.PathValue("id")
	ok, err := auth.DeleteSessionByID(r.Context(), m.DB, p.UserID, id)
	if err != nil {
		return err
	}
	if !ok {
		return api.ErrNotFound
	}
	m.audit(r, modutil.ActorOf(r), "auth.session_revoke", "ok", map[string]any{"count": 1})
	if id == p.SessionID {
		clearCookie(w)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type revokedResponse struct {
	Revoked int64 `json:"revoked"`
}

func (m *Module) revokeOtherSessions(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	n, err := auth.DeleteOtherSessions(r.Context(), m.DB, p.UserID, p.SessionID)
	if err != nil {
		return err
	}
	m.audit(r, modutil.ActorOf(r), "auth.session_revoke", "ok", map[string]any{"count": n})
	return api.WriteJSON(w, http.StatusOK, revokedResponse{Revoked: n})
}

type totpBeginResponse struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
}

func (m *Module) beginTOTP(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	u, err := auth.UserByID(r.Context(), m.DB, p.UserID)
	if err != nil {
		return err
	}
	secret, uri, err := auth.BeginTOTP(r.Context(), m.DB, m.Box, u)
	if err != nil {
		return modutil.MapError(err, nil)
	}
	return api.WriteJSON(w, http.StatusOK, totpBeginResponse{Secret: secret, URI: uri})
}

type codeRequest struct {
	Code string `json:"code"`
}

type recoveryCodesResponse struct {
	RecoveryCodes []string `json:"recoveryCodes"`
}

func (m *Module) confirmTOTP(w http.ResponseWriter, r *http.Request) error {
	var req codeRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	p, _ := api.PrincipalFrom(r.Context())
	codes, err := auth.ConfirmTOTP(r.Context(), m.DB, m.Box, p.UserID, req.Code)
	if err != nil {
		return modutil.MapError(err, nil)
	}
	// Its start of the two-step sign-in requirement goes.
	if err := auth.SyncSecondFactor(r.Context(), m.DB, m.Settings.SecondFactor(), time.Now()); err != nil {
		m.Log.Error("updating the two-step sign-in requirement failed", "user", p.Username, "err", err)
	}
	m.audit(r, modutil.ActorOf(r), "auth.totp_enable", "ok", nil)
	return api.WriteJSON(w, http.StatusOK, recoveryCodesResponse{RecoveryCodes: codes})
}

// errSecondFactorEnforced refuses turning off two-step sign-in while the
// panel requires it of the account. An administrator can still reset it
// (Users, or cairn reset-2fa), which starts a new grace period.
var errSecondFactorEnforced = api.NewError(http.StatusConflict, "auth.second_factor_enforced", nil)

func (m *Module) disableTOTP(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	if m.Settings.SecondFactor().Covers(p.Role) {
		m.audit(r, modutil.ActorOf(r), "auth.totp_disable", "auth.second_factor_enforced", nil)
		return errSecondFactorEnforced
	}
	if err := auth.DisableTOTP(r.Context(), m.DB, p.UserID); err != nil {
		return err
	}
	m.audit(r, modutil.ActorOf(r), "auth.totp_disable", "ok", nil)
	m.Events.Publish(events.Event{Type: events.SecurityTOTPDisabled, Level: events.Warning,
		Params: map[string]any{"username": p.Username, "actor": p.Username}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// listedToken is a token as its owner's list shows it: Idle, it went
// unused for longer than the token policy allows and is refused until
// taken back into use.
type listedToken struct {
	*auth.Token
	Idle bool `json:"idle"`
}

// tokenPolicyBody is the token policy of the security settings, as the
// tokens page uses it (0: no limit, or off).
type tokenPolicyBody struct {
	MaxDays     int `json:"maxDays"`
	DefaultDays int `json:"defaultDays"`
	IdleDays    int `json:"idleDays"`
}

type tokensResponse struct {
	Tokens []listedToken   `json:"tokens"`
	Policy tokenPolicyBody `json:"policy"`
}

func (m *Module) listTokens(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	list, err := auth.ListTokens(r.Context(), m.DB, p.UserID)
	if err != nil {
		return err
	}
	policy := m.Settings.TokenPolicy()
	now := time.Now()
	out := make([]listedToken, 0, len(list))
	for _, t := range list {
		out = append(out, listedToken{Token: t, Idle: policy.Idle(t, now)})
	}
	return api.WriteJSON(w, http.StatusOK, tokensResponse{Tokens: out,
		Policy: tokenPolicyBody{MaxDays: policy.MaxDays, DefaultDays: policy.DefaultDays, IdleDays: policy.IdleDays}})
}

// reenableToken takes one of the user's tokens back into use after it went
// unused for too long. It is a step-up route, as creating a token is: it
// gives a credential its power back.
func (m *Module) reenableToken(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return api.ErrNotFound
	}
	p, _ := api.PrincipalFrom(r.Context())
	name, err := auth.ReenableToken(r.Context(), m.DB, p.UserID, id)
	if err != nil {
		return modutil.MapError(err, nil)
	}
	m.audit(r, modutil.ActorOf(r), "auth.token_reenable", "ok", map[string]any{"name": name})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type createTokenRequest struct {
	Name          string   `json:"name"`
	Permissions   []string `json:"permissions"`
	ExpiresInDays int      `json:"expiresInDays"`
	AllowedIPs    []string `json:"allowedIps"`
}

type createTokenResponse struct {
	Token string      `json:"token"`
	Info  *auth.Token `json:"info"`
}

func (m *Module) createToken(w http.ResponseWriter, r *http.Request) error {
	var req createTokenRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	p, _ := api.PrincipalFrom(r.Context())
	u, err := auth.UserByID(r.Context(), m.DB, p.UserID)
	if err != nil {
		return err
	}
	// Existing tokens keep their lifetimes; the policy is for new ones.
	if err := m.Settings.TokenPolicy().CheckLifetime(req.ExpiresInDays); err != nil {
		return modutil.MapError(err, nil)
	}
	token, info, err := auth.CreateToken(r.Context(), m.DB, u, auth.TokenRequest{
		Name: req.Name, Permissions: req.Permissions, ExpiresInDays: req.ExpiresInDays, AllowedIPs: req.AllowedIPs,
	})
	if err != nil {
		return modutil.MapError(err, nil)
	}
	m.audit(r, modutil.ActorOf(r), "auth.token_create", "ok", map[string]any{"name": info.Name})
	return api.WriteJSON(w, http.StatusCreated, createTokenResponse{Token: token, Info: info})
}

func (m *Module) deleteToken(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return api.ErrNotFound
	}
	p, _ := api.PrincipalFrom(r.Context())
	name, err := auth.DeleteToken(r.Context(), m.DB, p.UserID, id)
	if err != nil {
		return modutil.MapError(err, nil)
	}
	m.audit(r, modutil.ActorOf(r), "auth.token_revoke", "ok", map[string]any{"name": name})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) regenerateRecoveryCodes(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	u, err := auth.UserByID(r.Context(), m.DB, p.UserID)
	if err != nil {
		return err
	}
	codes, err := auth.RegenerateRecoveryCodes(r.Context(), m.DB, u)
	if err != nil {
		return modutil.MapError(err, nil)
	}
	m.audit(r, modutil.ActorOf(r), "auth.recovery_codes", "ok", nil)
	return api.WriteJSON(w, http.StatusOK, recoveryCodesResponse{RecoveryCodes: codes})
}
