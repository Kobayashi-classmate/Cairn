// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"crypto/subtle"
	"errors"
	"net/http"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// basicAuthResponse is HTTP Basic Auth in front of the panel: on, and for
// which user name. The password's hash never leaves the server.
type basicAuthResponse struct {
	Enabled  bool   `json:"enabled"`
	Username string `json:"username"`
}

// basicAuthBody turns Basic Auth on, or gives it new credentials.
type basicAuthBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// CheckBasic checks the credentials a request sent with Basic Auth, for
// the entry gate (entry.BasicCheck). It goes like a sign-in: the client's
// address takes an attempt slot before the password is hashed (argon2id
// costs 64 MiB and noticeable CPU each time: unthrottled, it would be a
// way to wear the server down), a failure writes the failed sign-in's log
// line (reason basic, or locked) and counts toward a lockout notice, and a
// success clears the address's count. The user name is compared in
// constant time, after the password was hashed whatever it is.
func (m *Module) CheckBasic(r *http.Request, user, password string, want entry.Basic) bool {
	keys := []string{auth.IPKey(api.ClientIP(r))}
	if err := m.signInAttempt(r, user, keys...); err != nil {
		var ae *api.Error
		if !errors.As(err, &ae) {
			m.Log.Error("Basic Auth: the attempt could not be counted", "err", err)
		}
		return false
	}
	ok, err := auth.VerifyPassword(r.Context(), password, want.Hash)
	r, cancel := finish(r)
	defer cancel()
	if err != nil {
		// Busy hashing slots, a client that went away, or a hash in the
		// configuration that does not parse: the attempt stays counted.
		m.Log.Warn("Basic Auth: the password could not be checked", "err", err)
		return false
	}
	if !ok || subtle.ConstantTimeCompare([]byte(user), []byte(want.User)) != 1 {
		m.logFailedSignIn(r, user, signInBasic)
		m.failed(r, user, keys...)
		return false
	}
	if err := auth.ResetFailures(r.Context(), m.DB, keys...); err != nil {
		m.Log.Warn("Basic Auth: the failed attempts could not be cleared", "err", err)
	}
	return true
}

func (m *Module) getBasicAuth(w http.ResponseWriter, _ *http.Request) error {
	if m.Entry == nil {
		return api.ErrNotFound
	}
	user := m.Entry.BasicUser()
	return api.WriteJSON(w, http.StatusOK, basicAuthResponse{Enabled: user != "", Username: user})
}

// setBasicAuth turns Basic Auth on, or gives it a new user name and
// password. The password follows the rules of the panel's own; only its
// argon2id hash is kept.
func (m *Module) setBasicAuth(w http.ResponseWriter, r *http.Request) error {
	if m.Entry == nil {
		return api.ErrNotFound
	}
	var req basicAuthBody
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	if rule := config.BasicAuthUserRule(req.Username); rule != "" {
		params := map[string]any{"field": "username", "rule": rule}
		if rule == "max_length" {
			params["max"] = config.BasicAuthUserMax
		}
		return api.NewError(http.StatusBadRequest, "validation.invalid", params)
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		return modutil.MapError(err, nil)
	}
	hash, err := auth.HashPassword(r.Context(), req.Password)
	if err != nil {
		return modutil.MapError(err, nil)
	}
	return m.applyBasicAuth(w, r, entry.Basic{User: req.Username, Hash: hash})
}

// deleteBasicAuth turns Basic Auth off.
func (m *Module) deleteBasicAuth(w http.ResponseWriter, r *http.Request) error {
	if m.Entry == nil {
		return api.ErrNotFound
	}
	return m.applyBasicAuth(w, r, entry.Basic{})
}

// applyBasicAuth writes Basic Auth's credentials (zero: off). The config
// file belongs to root, so the change goes through the helper; then the
// gate takes it at once (every browser's Basic Auth cookie stops working)
// and this browser gets a cookie for the new credentials in the same
// answer, so that it is not asked for them right away. Neither the audit
// log nor the notification names the user name.
func (m *Module) applyBasicAuth(w http.ResponseWriter, r *http.Request, b entry.Basic) error {
	enabled := b.On()
	params := map[string]any{"enabled": enabled}
	p, _ := api.PrincipalFrom(r.Context())
	caller := helperapi.Caller{UserID: p.UserID, Username: p.Username, Remote: api.ClientIP(r), Source: "web"}
	err := m.Helper.Call(r.Context(), helperapi.ActionSetBasicAuth, caller, helperapi.SetBasicAuthRequest{User: b.User, Hash: b.Hash}, nil)
	if he, ok := helperapi.AsError(err); ok {
		m.audit(r, modutil.ActorOf(r), "settings.basic_auth", he.Code, params)
		status := http.StatusBadGateway
		if he.Code == "validation.invalid" {
			status = http.StatusBadRequest
		}
		return api.NewError(status, he.Code, he.Params)
	}
	if err != nil {
		m.audit(r, modutil.ActorOf(r), "settings.basic_auth", api.ErrInternal.Code, params)
		return err
	}
	m.Entry.SetBasic(b)
	m.Entry.GrantBasic(w)
	m.audit(r, modutil.ActorOf(r), "settings.basic_auth", "ok", params)
	m.Events.Publish(events.Event{Type: events.SecurityBasicAuthChanged, Level: events.Warning,
		Params: map[string]any{"user": p.Username, "ip": api.ClientIP(r), "enabled": enabled}})
	return api.WriteJSON(w, http.StatusOK, basicAuthResponse{Enabled: enabled, Username: b.User})
}
