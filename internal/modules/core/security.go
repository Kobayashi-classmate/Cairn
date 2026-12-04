// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// Security returns the registry of the panel's security settings.
func (s *Settings) Security() *secset.Registry { return s.security }

// Lifetimes returns the session lifetimes the security settings give now.
func (s *Settings) Lifetimes() auth.Lifetimes {
	return auth.Lifetimes{
		Idle:     s.security.Duration(secset.SessionIdle),
		Absolute: s.security.Duration(secset.SessionAbsolute),
		StepUp:   s.security.Duration(secset.StepUpWindow),
	}
}

// LoadSecurity reads the stored security settings into the registry; call
// it at startup, before serving requests. A stored value that does not fit
// its setting any more is ignored (the default applies) and named in a
// warning. From then on, every change of a value is logged.
func (s *Settings) LoadSecurity(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	if _, err := s.loadSecurity(ctx, db, log); err != nil {
		return err
	}
	s.securityLog.Do(func() {
		s.security.OnChange(func(changes []secset.Change) {
			for _, c := range changes {
				log.Info("security setting changed", "key", c.Key, "old", c.Old, "new", c.New)
			}
		})
	})
	return nil
}

// loadSecurity reads the stored values and returns what changed since the
// registry last read or wrote them. It warns about ignored values when
// they are not those of the last read, so that a value left wrong is not
// reported again at every read.
func (s *Settings) loadSecurity(ctx context.Context, db *sql.DB, log *slog.Logger) ([]secset.Change, error) {
	changes, ignored, err := s.security.LoadChanges(ctx, db)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	repeated := slices.Equal(ignored, s.securityIgnored)
	s.securityIgnored = ignored
	s.mu.Unlock()
	if len(ignored) > 0 && !repeated {
		log.Warn("stored security settings ignored: they do not fit their range or each other, the defaults apply",
			"keys", strings.Join(ignored, ","))
		if proxiesIgnored(ignored) {
			log.Warn("no proxy is trusted until the trusted-proxy settings are saved again: a stored value of them was ignored")
		}
	}
	// What the read ignored decides whether the trusted proxies are in
	// force (applyProxies), also when no value changed.
	s.applyProxies()
	return changes, nil
}

// Where a change of the security settings came from (the "source" of the
// security.settings_changed event): the panel's API, or the database
// changed outside the panel (cairn security defaults on the console).
const (
	securitySourceWeb     = "web"
	securitySourceConsole = "console"
)

// WatchSecurity reads the stored security settings again every interval
// (secset.Reload in the panel) until ctx ends, to take up what the command
// line changed in the database (cairn security defaults). What it finds
// changed is published as security.settings_changed from the console, so
// that administrators hear of a reset there too; changes made through the
// API are in the registry already and are not found again. A failed read
// is logged and the values in use stay.
func (s *Settings) WatchSecurity(ctx context.Context, db *sql.DB, every time.Duration, bus *events.Bus, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		changes, err := s.loadSecurity(ctx, db, log)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("reading the security settings again failed; the values in use stay", "err", err)
			}
			continue
		}
		if len(changes) > 0 {
			bus.Publish(events.Event{Type: events.SecuritySettingsChanged, Level: events.Warning,
				Params: map[string]any{"source": securitySourceConsole, "changes": s.security.Params(changes)}})
		}
	}
}

// securityItem is a security setting as the settings page shows it.
// Counts and durations (in seconds) are numbers, switches booleans,
// choices strings, lists arrays of strings; Min and Max bound counts and
// durations, Options are a choice's values, MaxItems bounds a list.
type securityItem struct {
	Key string `json:"key"`
	// Name is the key without "security.": the settings page's texts are
	// settings.security.items.<name>.
	Name     string   `json:"name"`
	Group    string   `json:"group"`
	Kind     string   `json:"kind"`
	Value    any      `json:"value"`
	Default  any      `json:"default"`
	Min      *int64   `json:"min"`
	Max      *int64   `json:"max"`
	Options  []string `json:"options"`
	MaxItems *int     `json:"maxItems"`
	// Changed: an administrator set the value (it may equal the default).
	Changed bool `json:"changed"`
	// Zero: 0 means something of its own for this count (no limit, off),
	// which the page says in words (settings.security.items.<name>.zero).
	Zero bool `json:"zero,omitempty"`
	// Stricter is the direction ("higher", "lower") in which a count or a
	// duration protects more; the page warns while the value is weaker
	// than the default.
	Stricter string `json:"stricter,omitempty"`
}

type securityResponse struct {
	Items []securityItem `json:"items"`
	// Client is where this request came from under the trusted-proxy
	// settings as they are now: the address the panel uses for the
	// caller, the connection's peer, whether a trusted proxy named the
	// address, and whether the request carries forwarding headers that
	// were not used (a proxy in front that is not on the list); and the
	// TLS version of the connection.
	Client securityClientInfo `json:"client"`
}

// securityClientInfo is the request's client and its connection's TLS
// version ("1.2", "1.3"; "" for another or none): what the page shows
// next to security.tls_min_version, to warn before a minimum cuts this
// browser off. Behind a proxy, it is the proxy's connection, the one the
// minimum applies to.
type securityClientInfo struct {
	api.Client
	TLS string `json:"tls"`
}

// securityBody sets security settings by key; null puts one back to its
// default.
type securityBody struct {
	Values map[string]any `json:"values"`
}

func (m *Module) securityItems(r *http.Request) securityResponse {
	items := m.Settings.security.Items()
	out := make([]securityItem, 0, len(items))
	for _, it := range items {
		v := securityItem{
			Key: it.Key, Name: secset.Name(it.Key), Group: it.Group, Kind: string(it.Kind),
			Value: it.Typed(it.Value), Default: it.Typed(it.Default),
			Options: it.Options, Changed: it.Changed, Zero: it.Zero, Stricter: it.Stricter,
		}
		if it.Kind == secset.KindInt || it.Kind == secset.KindDuration {
			v.Min, v.Max = &it.Min, &it.Max
		}
		if it.Kind == secset.KindList {
			v.MaxItems = &it.MaxItems
		}
		out = append(out, v)
	}
	info := securityClientInfo{Client: m.securityClient(r)}
	if r.TLS != nil {
		info.TLS = tlsutil.VersionName(r.TLS.Version)
	}
	return securityResponse{Items: out, Client: info}
}

func (m *Module) getSecurity(w http.ResponseWriter, r *http.Request) error {
	return api.WriteJSON(w, http.StatusOK, m.securityItems(r))
}

// storedForm turns a value of the request into the setting's stored form,
// strictly by the setting's kind: a whole number for counts and durations,
// a boolean for switches, a string for choices, an array of strings for
// lists (each entry checked and made canonical, see secset.Def.List). nil
// is nil (the default).
func storedForm(d secset.Def, v any) (*string, error) {
	if v == nil {
		return nil, nil
	}
	bad := &secset.Error{Key: d.Key, Rule: secset.RuleType}
	var s string
	switch d.Kind {
	case secset.KindInt, secset.KindDuration:
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) {
			return nil, bad
		}
		// Past what a float64 holds exactly it is out of any range.
		if math.Abs(f) > 1<<53 {
			return nil, &secset.Error{Key: d.Key, Rule: secset.RuleRange, Min: d.Min, Max: d.Max}
		}
		s = strconv.FormatInt(int64(f), 10)
	case secset.KindBool:
		b, ok := v.(bool)
		if !ok {
			return nil, bad
		}
		s = secset.Off
		if b {
			s = secset.On
		}
	case secset.KindEnum:
		str, ok := v.(string)
		if !ok {
			return nil, bad
		}
		s = str
	case secset.KindList:
		arr, ok := v.([]any)
		if !ok {
			return nil, bad
		}
		entries := make([]string, len(arr))
		for i, e := range arr {
			if entries[i], ok = e.(string); !ok {
				return nil, bad
			}
		}
		list, err := d.List(entries)
		if err != nil {
			return nil, err
		}
		s = list
	default:
		return nil, bad
	}
	return &s, nil
}

// securityValues checks the request's values against the registry's
// definitions, in the order of their keys, and returns them in stored form.
func securityValues(reg *secset.Registry, in map[string]any) (map[string]*string, error) {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make(map[string]*string, len(in))
	for _, k := range keys {
		d, ok := reg.Def(k)
		if !ok {
			return nil, &secset.Error{Key: k, Rule: secset.RuleUnknown}
		}
		v, err := storedForm(d, in[k])
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

// maxErrorItem bounds the refused entry of a list in an error, which
// repeats what the request sent.
const maxErrorItem = 128

// securityError is the API's answer to a refused value.
func securityError(e *secset.Error) error {
	return api.NewError(http.StatusBadRequest, "settings.security_invalid", map[string]any{
		"key": e.Key, "name": secset.Name(e.Key), "rule": e.Rule, "min": e.Min, "max": e.Max, "other": e.Other, "item": clip(e.Item, maxErrorItem),
	})
}

// setSecurity changes security settings, all of them or none. A change is
// audited and notified; a request that changes nothing (the values were
// those already) is neither, and answers as one that did.
func (m *Module) setSecurity(w http.ResponseWriter, r *http.Request) error {
	var req securityBody
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	if len(req.Values) == 0 {
		return required("values")
	}
	reg := m.Settings.security
	refused := func(e *secset.Error) error {
		m.audit(r, modutil.ActorOf(r), "settings.security", "settings.security_invalid", map[string]any{"key": e.Key, "rule": e.Rule})
		return securityError(e)
	}
	var se *secset.Error
	values, err := securityValues(reg, req.Values)
	if errors.As(err, &se) {
		return refused(se)
	}
	if err != nil {
		return err
	}
	changes, err := reg.Apply(r.Context(), m.DB, values)
	if errors.As(err, &se) {
		return refused(se)
	}
	if err != nil {
		return err
	}
	// Apply removed the rows its read ignored.
	m.Settings.securityStoredClean()
	if len(changes) > 0 {
		list := reg.Params(changes)
		m.audit(r, modutil.ActorOf(r), "settings.security", "ok", map[string]any{"changes": list})
		p, _ := api.PrincipalFrom(r.Context())
		m.Events.Publish(events.Event{Type: events.SecuritySettingsChanged, Level: events.Warning,
			Params: map[string]any{"source": securitySourceWeb, "user": p.Username, "ip": api.ClientIP(r), "changes": list}})
	}
	return api.WriteJSON(w, http.StatusOK, m.securityItems(r))
}
