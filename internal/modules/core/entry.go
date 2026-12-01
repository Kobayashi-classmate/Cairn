// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"errors"
	"net/http"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// entryBody is the panel's secret entry path as the API reads and sets it;
// "" is none.
type entryBody struct {
	Entry string `json:"entry"`
}

func (m *Module) getEntry(w http.ResponseWriter, _ *http.Request) error {
	if m.Entry == nil {
		return api.ErrNotFound
	}
	return api.WriteJSON(w, http.StatusOK, entryBody{Entry: m.Entry.Path()})
}

// setEntry changes the entry path. The config file belongs to root, so the
// change goes through the helper; then the gate changes at once (the old
// path and every cookie given for it stop working) and this browser gets a
// cookie for the new path in the same answer. The path itself is a secret:
// neither the audit log nor the notification names it.
func (m *Module) setEntry(w http.ResponseWriter, r *http.Request) error {
	if m.Entry == nil {
		return api.ErrNotFound
	}
	var req entryBody
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	if req.Entry != "" {
		if err := config.CheckNewEntry(req.Entry); err != nil {
			rule := config.EntryRuleFormat
			var ee *config.EntryError
			if errors.As(err, &ee) {
				rule = ee.Rule
			}
			return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "entry", "rule": rule})
		}
	}
	enabled := req.Entry != ""
	params := map[string]any{"enabled": enabled}
	p, _ := api.PrincipalFrom(r.Context())
	caller := helperapi.Caller{UserID: p.UserID, Username: p.Username, Remote: api.ClientIP(r), Source: "web"}
	err := m.Helper.Call(r.Context(), helperapi.ActionSetEntry, caller, helperapi.SetEntryRequest{Entry: req.Entry}, nil)
	if he, ok := helperapi.AsError(err); ok {
		m.audit(r, modutil.ActorOf(r), "settings.entry", he.Code, params)
		status := http.StatusBadGateway
		if he.Code == "validation.invalid" {
			status = http.StatusBadRequest
		}
		return api.NewError(status, he.Code, he.Params)
	}
	if err != nil {
		m.audit(r, modutil.ActorOf(r), "settings.entry", api.ErrInternal.Code, params)
		return err
	}
	m.Entry.Set(req.Entry)
	m.Entry.Grant(w)
	m.audit(r, modutil.ActorOf(r), "settings.entry", "ok", params)
	m.Events.Publish(events.Event{Type: events.SecurityEntryChanged, Level: events.Warning,
		Params: map[string]any{"user": p.Username, "ip": api.ClientIP(r), "enabled": enabled}})
	return api.WriteJSON(w, http.StatusOK, req)
}

// entryNotice recommends an entry path to those who may set one, when there
// is none: an installation upgraded from a version without it keeps
// answering at any address until an administrator chooses one.
func (m *Module) entryNotice() (module.Check, bool) {
	if m.Entry == nil || m.Entry.Path() != "" {
		return module.Check{}, false
	}
	return module.Check{Code: "panel.entry_off", Status: module.StatusWarn, Route: "settings"}, true
}
