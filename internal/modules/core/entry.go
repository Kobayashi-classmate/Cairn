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

// entryBody is the panel's secret entry path as the API sets it; "" is
// none.
type entryBody struct {
	Entry string `json:"entry"`
}

// entryResponse is the entry path and how long a browser keeps access once
// it opened it.
type entryResponse struct {
	Entry string `json:"entry"`
	// Hours counts from when the browser opened the entry path, or signed
	// in; then it has to open the path again.
	Hours int `json:"hours"`
}

// entryHoursBody sets how long a browser keeps access through the entry
// path (config.EntryHoursMin to config.EntryHoursMax).
type entryHoursBody struct {
	Hours int `json:"hours"`
}

func (m *Module) getEntry(w http.ResponseWriter, _ *http.Request) error {
	if m.Entry == nil {
		return api.ErrNotFound
	}
	return api.WriteJSON(w, http.StatusOK, entryResponse{Entry: m.Entry.Path(), Hours: m.Entry.Hours()})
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
	return api.WriteJSON(w, http.StatusOK, entryResponse{Entry: req.Entry, Hours: m.Entry.Hours()})
}

// setEntryHours changes how long a browser keeps access once it opened the
// entry path. Like the path it lives in the root-owned config file, written
// by the helper. It applies at once to the cookies given out before: a
// shorter time turns the older ones away. The browser that made the change
// gets a new cookie for the new time in the same answer, so that a shorter
// time does not shut it out on the spot.
func (m *Module) setEntryHours(w http.ResponseWriter, r *http.Request) error {
	if m.Entry == nil {
		return api.ErrNotFound
	}
	var req entryHoursBody
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	if !config.ValidEntryHours(req.Hours) {
		return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "hours", "rule": "range",
			"min": config.EntryHoursMin, "max": config.EntryHoursMax})
	}
	params := map[string]any{"hours": req.Hours}
	p, _ := api.PrincipalFrom(r.Context())
	caller := helperapi.Caller{UserID: p.UserID, Username: p.Username, Remote: api.ClientIP(r), Source: "web"}
	err := m.Helper.Call(r.Context(), helperapi.ActionSetEntryHours, caller, helperapi.SetEntryHoursRequest{Hours: req.Hours}, nil)
	if he, ok := helperapi.AsError(err); ok {
		m.audit(r, modutil.ActorOf(r), "settings.entry_hours", he.Code, params)
		status := http.StatusBadGateway
		if he.Code == "validation.invalid" {
			status = http.StatusBadRequest
		}
		return api.NewError(status, he.Code, he.Params)
	}
	if err != nil {
		m.audit(r, modutil.ActorOf(r), "settings.entry_hours", api.ErrInternal.Code, params)
		return err
	}
	// Whether this browser came in through the entry, and through Basic
	// Auth, is decided by the time before the change.
	entered, basic := m.Entry.Entered(r), m.Entry.PassedBasic(r)
	m.Entry.SetHours(req.Hours)
	if entered {
		m.Entry.Grant(w)
	}
	if basic {
		m.Entry.GrantBasic(w)
	}
	m.audit(r, modutil.ActorOf(r), "settings.entry_hours", "ok", params)
	return api.WriteJSON(w, http.StatusOK, entryHoursBody{Hours: req.Hours})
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
