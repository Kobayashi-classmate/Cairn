// SPDX-License-Identifier: AGPL-3.0-only

package core

// Moving the panel to another port. The root helper makes the move at once
// (the firewall lets the new port in, cairn-web restarts on it) and rolls
// it back unless the browser confirms it from the new address in time: the
// page is sent there with a token, and the confirmation must come in on the
// new port. The browser has no session there yet (the session key belongs
// to the page's origin, which includes the port), so the token alone
// confirms, and it can do nothing else.

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// panelPortCheckEvery is how often rolled back moves are looked for.
const panelPortCheckEvery = 30 * time.Second

// panelPortReportedKey keeps the last rolled back move that was reported,
// across restarts of cairn-web (a rollback restarts it).
const panelPortReportedKey = "panel.port_rollback_reported"

type panelPortConfirm struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// panelPortRoutes registers the routes that move the panel.
func (m *Module) panelPortRoutes(r *api.Router) {
	doc := func(s string) api.RouteOption { return api.Doc("settings", s) }
	r.Handle("GET /api/v1/settings/panel-port", m.panelPortStatus, api.Require(authz.SettingsRead),
		doc("The panel's port, a move waiting for confirmation and the last move rolled back"), api.Returns(200, helperapi.PanelPortStatus{}))
	r.Handle("GET /api/v1/settings/panel-port/random", m.panelPortRandom, api.Require(authz.SettingsManage),
		doc("A free port to suggest for the panel (nothing changes)"), api.Returns(200, helperapi.PanelPortRandom{}))
	r.Handle("PUT /api/v1/settings/panel-port", m.movePanel, api.Require(authz.SettingsManage), api.StepUp(), api.Body(helperapi.PanelPortRequest{}),
		doc("Move the panel to another port: it restarts there and goes back unless confirmed from the new address within 2 minutes"),
		api.Returns(200, helperapi.PanelPortChange{}))
	r.Handle("POST /api/v1/settings/panel-port/confirm", m.confirmPanelPort, api.Public(), api.Body(panelPortConfirm{}),
		doc("Keep a move of the panel, with the token its answer gave; only over the new port"), api.Returns(200, struct{}{}))
}

// panelCaller is the caller of a move of the panel's port, with both of
// its addresses behind a trusted proxy: the helper checks that the
// firewall lets the connection (the proxy) reach the new port, and that
// no blocked address holds either of them.
func panelCaller(r *http.Request) helperapi.Caller {
	who := modutil.ActorOf(r)
	remote, peer := modutil.Addresses(r)
	return helperapi.Caller{UserID: who.UserID, Username: who.Username, Remote: remote, Peer: peer, Source: who.Source}
}

func panelPortError(err error) error {
	he, ok := helperapi.AsError(err)
	if !ok {
		return err
	}
	switch he.Code {
	case "validation.invalid", helperapi.CodePanelPortInvalid, helperapi.CodeFirewallSelfBlock, helperapi.CodeFirewallPanelSelf:
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return api.NewError(http.StatusConflict, he.Code, he.Params)
}

func (m *Module) panelPortState(ctx context.Context) (helperapi.PanelPortStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var st helperapi.PanelPortStatus
	err := m.Helper.Call(ctx, helperapi.ActionPanelPortStatus, helperapi.Caller{Source: "system", Username: "cairn"}, nil, &st)
	return st, err
}

func (m *Module) panelPortStatus(w http.ResponseWriter, r *http.Request) error {
	st, err := m.panelPortState(r.Context())
	if err != nil {
		return panelPortError(err)
	}
	return api.WriteJSON(w, http.StatusOK, st)
}

func (m *Module) panelPortRandom(w http.ResponseWriter, r *http.Request) error {
	var res helperapi.PanelPortRandom
	if err := m.Helper.Call(r.Context(), helperapi.ActionPanelPortRandom, panelCaller(r), nil, &res); err != nil {
		return panelPortError(err)
	}
	return api.WriteJSON(w, http.StatusOK, res)
}

// movePanel moves the panel. The helper restarts cairn-web on the new port once
// the move is in place; this answer still gets out (the restart lets the
// requests in flight finish), with the token the page confirms with.
func (m *Module) movePanel(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.PanelPortRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return panelPortError(err)
	}
	// The move is finished and audited even if the browser goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute)
	defer cancel()
	r = r.WithContext(ctx)
	params := map[string]any{"port": q.Port}
	var ch helperapi.PanelPortChange
	if err := m.Helper.Call(ctx, helperapi.ActionPanelPortSet, panelCaller(r), q, &ch); err != nil {
		err = panelPortError(err)
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "settings.panel_port", modutil.ErrorCode(err), params)
		return err
	}
	params["old"], params["pending"] = ch.Pending.OldPort, ch.Pending.ID
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "settings.panel_port", "ok", params)
	return api.WriteJSON(w, http.StatusOK, ch)
}

// localPort is the port the request's connection came in on (0: unknown).
func localPort(r *http.Request) int {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return 0
	}
	_, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(port)
	return n
}

// confirmPanelPort keeps a move. It needs no session: the token, told only to the
// page that made the move, is what it takes, and it can do nothing else.
// Only a request that came in on the new port counts: it shows the browser
// reaches the panel there.
func (m *Module) confirmPanelPort(w http.ResponseWriter, r *http.Request) error {
	var q panelPortConfirm
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	req := helperapi.PanelPortConfirmRequest{ID: q.ID, Token: q.Token}
	noPending := api.NewError(http.StatusConflict, helperapi.CodePanelPortNoPending, nil)
	if req.Validate() != nil {
		return noPending
	}
	st, err := m.panelPortState(r.Context())
	if err != nil {
		return panelPortError(err)
	}
	if st.Pending == nil || st.Pending.ID != q.ID {
		return noPending
	}
	if port := localPort(r); port != st.Pending.NewPort {
		return api.NewError(http.StatusConflict, helperapi.CodePanelPortElsewhere, map[string]any{"port": st.Pending.NewPort})
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	r = r.WithContext(ctx)
	var kept helperapi.PanelPortPending
	if err := m.Helper.Call(ctx, helperapi.ActionPanelPortConfirm, panelConfirmCaller(r), req, &kept); err != nil {
		if he, ok := helperapi.AsError(err); ok && he.Code == helperapi.CodePanelPortNoPending {
			return noPending
		}
		return panelPortError(err)
	}
	params := map[string]any{"port": kept.NewPort, "old": kept.OldPort, "pending": kept.ID}
	modutil.Audit(r, m.DB, m.Log, modutil.Actor{Username: kept.User, Source: "web"}, "settings.panel_port_confirm", "ok", params)
	m.Events.Publish(events.Event{Type: events.SystemPanelPort, Level: events.Warning,
		Params: map[string]any{"user": kept.User, "port": kept.NewPort, "old": kept.OldPort}, DedupeKey: "panel.port:" + kept.ID})
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

// RunPanelPort reports moves of the panel and switches of where it listens
// that were rolled back, until ctx ends.
func (m *Module) RunPanelPort(ctx context.Context) {
	t := time.NewTicker(panelPortCheckEvery)
	defer t.Stop()
	for {
		m.CheckPanelPort(ctx)
		m.CheckPanelListen(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CheckPanelPort publishes system.panel_port_rolled_back once for a move that was
// rolled back, and records it in the audit log as the system's. A rollback
// restarts cairn-web, so which one was reported is kept in the database; a
// rollback found without that record (the first start after an upgrade)
// is reported only if it is recent.
func (m *Module) CheckPanelPort(ctx context.Context) {
	st, err := m.panelPortState(ctx)
	if err != nil || st.LastRollback == nil {
		return
	}
	rb := st.LastRollback
	var reported string
	err = m.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, panelPortReportedKey).Scan(&reported)
	if err != nil && !errors.Is(err, sql.ErrNoRows) || reported == rb.ID {
		return
	}
	fresh := !errors.Is(err, sql.ErrNoRows) || time.Unix(rb.At, 0).After(time.Now().Add(-10*time.Minute))
	if _, err := m.DB.ExecContext(ctx, `INSERT INTO kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		panelPortReportedKey, rb.ID); err != nil {
		m.Log.Error("recording a reported rollback of the panel's port failed", "err", err)
		return
	}
	if !fresh {
		return
	}
	params := map[string]any{"port": rb.OldPort, "unconfirmed": rb.NewPort, "pending": rb.ID}
	if err := audit.Record(context.WithoutCancel(ctx), m.DB, audit.Entry{Action: "settings.panel_port_rollback", Result: "ok",
		Params: params, Source: "system"}); err != nil {
		m.Log.Error("audit write failed", "action", "settings.panel_port_rollback", "err", err)
	}
	m.Events.Publish(events.Event{Type: events.SystemPanelPortRolledBack, Level: events.Warning,
		Params: map[string]any{"port": rb.OldPort, "unconfirmed": rb.NewPort, "user": rb.User}, DedupeKey: "panel.port_rollback:" + rb.ID})
}

// panelConfirmCaller is the caller of a confirmation, which comes without
// a session: its addresses only.
func panelConfirmCaller(r *http.Request) helperapi.Caller {
	remote, peer := modutil.Addresses(r)
	return helperapi.Caller{Remote: remote, Peer: peer, Source: "web"}
}
