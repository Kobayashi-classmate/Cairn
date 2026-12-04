// SPDX-License-Identifier: AGPL-3.0-only

package core

// Where the panel listens: on its listen address (all), or on this
// machine only (local), reached through an SSH tunnel. The root helper
// makes a switch at once, cairn-web restarts listening per both scopes,
// and the switch is rolled back unless a browser confirms it in time over
// the new way in: for local, a request over a connection from this
// machine (the tunnel ends there) that carries no forwarding header (a
// reverse proxy on the same host would make every request look local);
// for all, a request over a connection from another host. The connection's
// peer decides, never an address a proxy names. Confirming takes a signed
// in browser of an administrator, there: the browser opened the panel
// that way, which is what has to work.

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// panelListenReportedKey keeps the last rolled back switch that was
// reported, across restarts of cairn-web (a rollback restarts it).
const panelListenReportedKey = "panel.listen_rollback_reported"

// panelListenConnection is how the request reached the panel, as far as
// confirming a switch goes.
type panelListenConnection struct {
	// Peer is the connection's address.
	Peer string `json:"peer"`
	// Tunnel: the connection comes from this machine and the request
	// carries no forwarding header; it confirms a switch to local.
	Tunnel bool `json:"tunnel"`
	// Outside: the connection comes from another host; it confirms a
	// switch to all.
	Outside bool `json:"outside"`
	// ViaProxy: a trusted proxy forwarded the request (its host name is
	// the proxy's, no address to tunnel to).
	ViaProxy bool `json:"viaProxy"`
}

// panelListenView is the scope, what waits, and this request's
// connection.
type panelListenView struct {
	helperapi.PanelListenStatus
	Connection panelListenConnection `json:"connection"`
	// Effective is what this process listens on now; nil when not known.
	Effective *Listening `json:"effective"`
	// RestartNeeded: cairn-web does not listen as the configuration says
	// (its listeners differ from the scope in force, or the helper still
	// owes a restart after a switch).
	RestartNeeded bool `json:"restartNeeded"`
}

// restartNeeded reports a restart the helper still owes after a switch,
// or the scope in force being local (nothing waiting) while this process
// listens outside: the panel then listens wider than its settings say.
// The other way round (local listeners, scope all) is not taken for a
// mismatch: a listen address set to 127.0.0.1 by hand is just that, and a
// switch back to all whose restart failed is an owed restart.
func restartNeeded(st helperapi.PanelListenStatus, l *Listening) bool {
	if st.RestartOwed {
		return true
	}
	return l != nil && st.Scope == helperapi.PanelListenLocal && st.Pending == nil && !l.LocalOnly
}

type panelListenConfirm struct {
	ID string `json:"id"`
}

// panelListenRoutes registers the routes that switch where the panel
// listens.
func (m *Module) panelListenRoutes(r *api.Router) {
	doc := func(s string) api.RouteOption { return api.Doc("settings", s) }
	r.Handle("GET /api/v1/settings/panel-listen", m.panelListenStatus, api.Require(authz.SettingsRead),
		doc("Where the panel listens (all its addresses, or this machine only), a switch waiting for confirmation, the last one rolled back"),
		api.Returns(200, panelListenView{}))
	r.Handle("PUT /api/v1/settings/panel-listen", m.switchPanelListen, api.Require(authz.SettingsManage), api.StepUp(), api.SessionOnly(),
		api.Body(helperapi.PanelListenRequest{}),
		doc("Switch where the panel listens: it listens per both until confirmed over the new way in within 2 minutes, else it goes back"),
		api.Returns(200, helperapi.PanelListenPending{}))
	r.Handle("POST /api/v1/settings/panel-listen/confirm", m.confirmPanelListen, api.Require(authz.SettingsManage), api.SessionOnly(),
		api.Body(panelListenConfirm{}),
		doc("Keep a switch of where the panel listens; only through the SSH tunnel for this machine only, only from another host for all"),
		api.Returns(200, struct{}{}))
}

// listenConnection describes the request's connection by its peer (never
// a proxy's word), the listener it came in on and its headers. A tunnel's
// connection is loopback at both ends: a program on this machine can
// connect from 127.0.0.1 to an outside address of it, which proves
// nothing about the loopback listener.
func listenConnection(r *http.Request) panelListenConnection {
	peer := api.PeerIP(r)
	out := panelListenConnection{Peer: peer, ViaProxy: api.ClientOf(r).ViaProxy}
	a, err := netip.ParseAddr(peer)
	if err != nil {
		return out
	}
	a = a.Unmap()
	out.Tunnel = a.IsLoopback() && localLoopback(r) && !api.Forwarded(r)
	out.Outside = !a.IsLoopback()
	return out
}

// localLoopback reports whether the request came in on a loopback
// address of this machine.
func localLoopback(r *http.Request) bool {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	ap, err := netip.ParseAddrPort(addr.String())
	return err == nil && ap.Addr().Unmap().IsLoopback()
}

// listenConfirmError says why the request cannot confirm a switch to to,
// or nil.
func listenConfirmError(to string, c panelListenConnection) error {
	switch {
	case to == helperapi.PanelListenLocal && !c.Tunnel:
		return api.NewError(http.StatusConflict, helperapi.CodePanelListenNotTunnel, nil)
	case to == helperapi.PanelListenAll && !c.Outside:
		return api.NewError(http.StatusConflict, helperapi.CodePanelListenNotOutside, nil)
	}
	return nil
}

func panelListenError(err error) error {
	he, ok := helperapi.AsError(err)
	if !ok {
		return err
	}
	if he.Code == "validation.invalid" {
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return api.NewError(http.StatusConflict, he.Code, he.Params)
}

func (m *Module) panelListenState(ctx context.Context) (helperapi.PanelListenStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var st helperapi.PanelListenStatus
	err := m.Helper.Call(ctx, helperapi.ActionPanelListenStatus, helperapi.Caller{Source: "system", Username: "cairn"}, nil, &st)
	return st, err
}

func (m *Module) panelListenStatus(w http.ResponseWriter, r *http.Request) error {
	st, err := m.panelListenState(r.Context())
	if err != nil {
		return panelListenError(err)
	}
	l := m.Listening()
	return api.WriteJSON(w, http.StatusOK, panelListenView{PanelListenStatus: st, Connection: listenConnection(r), Effective: l,
		RestartNeeded: restartNeeded(st, l)})
}

// switchPanelListen switches where the panel listens. The helper restarts
// cairn-web once the switch is in place; this answer still gets out (the
// restart lets the requests in flight finish).
func (m *Module) switchPanelListen(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.PanelListenRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return panelListenError(err)
	}
	// The switch is finished and audited even if the browser goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute)
	defer cancel()
	r = r.WithContext(ctx)
	params := map[string]any{"scope": q.Scope}
	var pending helperapi.PanelListenPending
	if err := m.Helper.Call(ctx, helperapi.ActionPanelListenSet, panelCaller(r), q, &pending); err != nil {
		err = panelListenError(err)
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "settings.panel_listen", modutil.ErrorCode(err), params)
		return err
	}
	params["from"], params["pending"] = pending.From, pending.ID
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "settings.panel_listen", "ok", params)
	return api.WriteJSON(w, http.StatusOK, pending)
}

// confirmPanelListen keeps a switch, over the new way in only.
func (m *Module) confirmPanelListen(w http.ResponseWriter, r *http.Request) error {
	var q panelListenConfirm
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	req := helperapi.PanelListenConfirmRequest{ID: q.ID}
	noPending := api.NewError(http.StatusConflict, helperapi.CodePanelListenNoPending, nil)
	if req.Validate() != nil {
		return noPending
	}
	st, err := m.panelListenState(r.Context())
	if err != nil {
		return panelListenError(err)
	}
	if st.Pending == nil || st.Pending.ID != q.ID {
		return noPending
	}
	conn := listenConnection(r)
	if err := listenConfirmError(st.Pending.To, conn); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	r = r.WithContext(ctx)
	who := modutil.ActorOf(r)
	caller := helperapi.Caller{UserID: who.UserID, Username: who.Username, Remote: api.ClientIP(r), Peer: conn.Peer, Source: who.Source}
	// The connection's own address and port: the helper finds the SSH
	// session that holds it (the tunnel this confirmation came through).
	if conn.Tunnel {
		req.Client = r.RemoteAddr
		if _, err := netip.ParseAddrPort(req.Client); err != nil {
			req.Client = ""
		}
	}
	var kept helperapi.PanelListenPending
	result := "ok"
	if err := m.Helper.Call(ctx, helperapi.ActionPanelListenConfirm, caller, req, &kept); err != nil {
		he, ok := helperapi.AsError(err)
		if ok && he.Code == helperapi.CodePanelListenNoPending {
			return noPending
		}
		if !ok || he.Code != helperapi.CodePanelListenRestartFailed {
			return panelListenError(err)
		}
		// The switch is kept; cairn-web did not restart. Recorded and
		// announced as made, and the page hears the restart failed.
		kept, result = *st.Pending, he.Code
		params := map[string]any{"scope": kept.To, "from": kept.From, "pending": kept.ID}
		modutil.Audit(r, m.DB, m.Log, who, "settings.panel_listen_confirm", result, params)
		m.announceListen(who.Username, kept, st.Port)
		return panelListenError(err)
	}
	params := map[string]any{"scope": kept.To, "from": kept.From, "pending": kept.ID}
	modutil.Audit(r, m.DB, m.Log, who, "settings.panel_listen_confirm", result, params)
	m.announceListen(who.Username, kept, st.Port)
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

// announceListen publishes a confirmed switch.
func (m *Module) announceListen(user string, kept helperapi.PanelListenPending, port int) {
	m.Events.Publish(events.Event{Type: events.SystemPanelListen, Level: events.Warning,
		Params: map[string]any{"user": user, "scope": kept.To, "from": kept.From, "port": port}, DedupeKey: "panel.listen:" + kept.ID})
}

// CheckPanelListen publishes system.panel_listen_rolled_back once for a
// switch that was rolled back, and records it in the audit log as the
// system's, the way CheckPanelPort does for moves of the port.
func (m *Module) CheckPanelListen(ctx context.Context) {
	st, err := m.panelListenState(ctx)
	if err != nil || st.LastRollback == nil {
		return
	}
	rb := st.LastRollback
	var reported string
	err = m.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, panelListenReportedKey).Scan(&reported)
	if err != nil && !errors.Is(err, sql.ErrNoRows) || reported == rb.ID {
		return
	}
	fresh := !errors.Is(err, sql.ErrNoRows) || time.Unix(rb.At, 0).After(time.Now().Add(-10*time.Minute))
	if _, err := m.DB.ExecContext(ctx, `INSERT INTO kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		panelListenReportedKey, rb.ID); err != nil {
		m.Log.Error("recording a reported rollback of where the panel listens failed", "err", err)
		return
	}
	if !fresh {
		return
	}
	params := map[string]any{"scope": rb.From, "unconfirmed": rb.To, "pending": rb.ID}
	if err := audit.Record(context.WithoutCancel(ctx), m.DB, audit.Entry{Action: "settings.panel_listen_rollback", Result: "ok",
		Params: params, Source: "system"}); err != nil {
		m.Log.Error("audit write failed", "action", "settings.panel_listen_rollback", "err", err)
	}
	m.Events.Publish(events.Event{Type: events.SystemPanelListenRolledBack, Level: events.Warning,
		Params: map[string]any{"scope": rb.From, "unconfirmed": rb.To, "user": rb.User, "port": st.Port}, DedupeKey: "panel.listen_rollback:" + rb.ID})
}

// PanelListensLocalOnly reports whether the panel listens on this machine
// only: every listener of this very process is on a loopback address, so
// its port is not reachable from other hosts at all (for the outward
// security check-up). It is the running process's fact, not the
// configuration's: after a switch whose restart failed, the old listeners
// are still there, and this says false. False until the listeners are
// known.
func (m *Module) PanelListensLocalOnly(context.Context) bool {
	l := m.Listening()
	return l != nil && l.LocalOnly
}

// PanelListenRestartNeeded reports whether cairn-web does not listen as
// the listen scope in force says (for the check-up: a warning). False
// when the helper cannot tell.
func (m *Module) PanelListenRestartNeeded(ctx context.Context) bool {
	if m.Helper == nil {
		return false
	}
	st, err := m.panelListenState(ctx)
	return err == nil && restartNeeded(st, m.Listening())
}
