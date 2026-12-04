// SPDX-License-Identifier: AGPL-3.0-only

// Package guard serves intrusion prevention in the panel (the "Intrusion
// prevention" tab of the firewall page): the guard's state and bans, its
// settings, its list of addresses never banned, unbans and manual bans.
// Everything goes through the root helper's guard.* actions; the daemon
// itself (internal/guard, cairn-guard.service) works whether this module
// is on or not.
//
// The module also watches the guard (watch.go): new bans and a guard that
// is on but down become notifications, and an administrator at work in
// the panel has their address kept out of the bans' reach.
package guard

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/jobs"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// Permissions of this module.
const (
	Read   authz.Permission = "guard.read"
	Manage authz.Permission = "guard.manage"
)

// ID is the module's ID.
const ID = "guard"

const (
	// helperTimeout bounds one helper call of a request.
	helperTimeout = 30 * time.Second
	// historyDefault and historyMax bound GET /guard/history.
	historyDefault = 200
	historyMax     = helperapi.GuardMaxHistory
)

// Module implements module.Module.
type Module struct {
	Helper jobs.HelperClient
	DB     *sql.DB
	Events *events.Bus
	Log    *slog.Logger
	// Modules is the registry of the running panel: the watcher and the
	// administrator's exemption do nothing while this module is off. Nil
	// counts as on (tests).
	Modules *module.Registry
	// Now is the clock (nil: time.Now); tests set it.
	Now func() time.Time
	// TunnelScope reports whether the panel is reached through SSH
	// tunnels (core.TunnelScope; nil: never). Then the administrator's
	// exemption covers the tunnels' clients on the SSH ports instead of
	// the administrator's address on the panel's (exemptTunnels).
	TunnelScope func() bool
	// Proxies gives the panel's trusted proxies (the security setting
	// security.trusted_proxies), which the guard never bans: the watcher
	// tells the helper (proxies.go). Nil: not sent.
	Proxies func() []string

	// on caches whether the guard is switched on, from the last check:
	// the exemption asks it on every request of an administrator.
	on atomic.Bool

	// watchMu guards the watcher's state (watch.go).
	watchMu   sync.Mutex
	lastSeq   uint64
	seqLoaded bool
	downPolls int
	downSent  bool
	cached    *helperapi.GuardStatus
	cachedAt  time.Time

	// exemptMu guards exempted, when each address was last exempted.
	exemptMu sync.Mutex
	exempted map[netip.Prefix]time.Time
	// exemptWarned is when a failed exemption was last logged as a warning.
	exemptWarned time.Time
	// exempting counts exemptions under way (tests wait for them).
	exempting sync.WaitGroup
	// tunnelsExempted is when the tunnels' clients were last exempted.
	tunnelsExempted time.Time
	// exemptSecs is the administrator's exemption time the last status
	// gave (the guard's tuning); 0: not known yet, ExemptFor.
	exemptSecs atomic.Int64
	// adminProbeDays is the guard's AdminProbeDays plus one; 0: not known.
	adminProbeDays atomic.Int64

	// adminsMu guards admins, when an administrator last worked from each
	// address (admins.go).
	adminsMu sync.Mutex
	admins   map[netip.Prefix]time.Time

	// refusedMu guards refused, the requests the panel refused for a ban
	// per hour (bans.go); lifted, the bans lifted lately.
	refusedMu sync.Mutex
	refused   map[int64]int
	lifted    map[netip.Prefix]int64

	// banned is the bans of the panel the last status showed, which the
	// panel enforces itself for clients behind a trusted proxy (bans.go).
	banned atomic.Pointer[banSet]

	// proxyMu guards what was last sent of the trusted proxies.
	proxyMu   sync.Mutex
	proxySent []string
	proxyAt   time.Time
}

// ID implements module.Module.
func (m *Module) ID() string { return ID }

// Info implements module.Describer. The page is a tab of the firewall's:
// the module has no menu entry of its own.
func (m *Module) Info() module.Info {
	return module.Info{
		Optional: true,
		Permissions: []module.Permission{
			{Name: Read, Roles: []authz.Role{authz.Operator, authz.Auditor}},
			{Name: Manage},
		},
	}
}

func (m *Module) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// enabled reports whether this module is switched on.
func (m *Module) enabled() bool {
	return m.Modules == nil || m.Modules.Enabled(ID)
}

// View is the tab's data: the helper's status (without the ended bans,
// which GET /guard/history lists), the caller's addresses and how many
// bans were made in the last 24 hours.
type View struct {
	helperapi.GuardStatus
	// Daemon replaces the status's: the same, with what only those who
	// manage the guard see left out for the others.
	Daemon *DaemonView `json:"daemon,omitempty"`
	// ClientIP is the caller's address (api.ClientIP); Peer, for callers
	// with guard.manage, the trusted proxy the request came through ("":
	// none). A manual ban of either is refused.
	ClientIP string `json:"clientIp"`
	Peer     string `json:"peer,omitempty"`
	// TunnelScope: the panel is reached through SSH tunnels (it listens on
	// this machine only, or a switch to that waits): SSH is the only way
	// in, its clients are exempt from the SSH bans while a tunnel is open.
	TunnelScope bool `json:"tunnelScope"`
	// Last24h counts the bans made in the last 24 hours (in whole hours,
	// by the daemon's own count: not cut short on a busy day).
	Last24h int `json:"last24h"`
	// Daily is the daemon's count of bans made per day (UTC), the last
	// 30 days that had any.
	Daily []guard.DayCount `json:"daily"`
	// ProxyEnforced: trusted proxies are set, so the panel itself keeps
	// banned clients that come through them out (the network cannot: their
	// packets come from the proxy).
	ProxyEnforced bool `json:"proxyEnforced"`
	// RefusedLast24h counts the requests through a trusted proxy the panel
	// refused for a ban in the last 24 hours (since cairn-web started).
	RefusedLast24h int `json:"refusedLast24h"`
}

// DaemonView is the daemon's state (guard.Status) as a caller sees it.
// Without guard.manage, the bans carry no user name (the attacker's text,
// at times a password typed into the name field) and Exempt is left out
// (administrators' addresses).
type DaemonView struct {
	Enabled bool        `json:"enabled"`
	Table   bool        `json:"table"`
	Seq     uint64      `json:"seq"`
	Bans    []guard.Ban `json:"bans"`
	// Exempt lists the addresses that reach the panel's ports whatever
	// they are banned in (administrators at work in the panel).
	Exempt *[]string `json:"exempt,omitempty"`
	// ExemptSSH lists the clients of SSH tunnels to a panel that listens
	// on this machine only, which reach the SSH ports whatever they are
	// banned in (only for guard.manage).
	ExemptSSH *[]string `json:"exemptSsh,omitempty"`
	Tracked   int       `json:"tracked"`
}

// HistoryView is the list of ended bans, newest first (without the user
// names for callers without guard.manage).
type HistoryView struct {
	History []guard.Record `json:"history"`
}

// manages reports whether the request's principal may manage the guard.
func manages(r *http.Request) bool {
	p, ok := api.PrincipalFrom(r.Context())
	return ok && p.Can(Manage)
}

// withoutUsers returns bans without the user names tried.
func withoutUsers(bans []guard.Ban) []guard.Ban {
	out := make([]guard.Ban, len(bans))
	for i, b := range bans {
		b.User = ""
		out[i] = b
	}
	return out
}

// bansResponse names the bans an unban lifted, or the ban a ban made.
type bansResponse = helperapi.GuardBans

// Routes implements module.Module.
func (m *Module) Routes(r *api.Router) {
	doc := func(s string) api.RouteOption { return api.Doc("guard", s) }
	view := api.Returns(200, View{})
	r.Handle("GET /api/v1/guard", m.status, api.Require(Read),
		doc("Intrusion prevention: settings, sources' ports, the addresses never banned, whether its service runs, the current bans"), view)
	r.Handle("GET /api/v1/guard/history", m.history, api.Require(Read),
		doc("Bans that ended, newest first (?limit=1-10000, default 200)"), api.Returns(200, HistoryView{}))
	r.Handle("PUT /api/v1/guard/settings", m.settings, api.Require(Manage), api.StepUp(), api.Body(helperapi.GuardSettings{}),
		doc("Switch intrusion prevention on or off and set its sources (failures, window, ban time, scope)"), view)
	r.Handle("POST /api/v1/guard/allow", m.allowAdd, api.Require(Manage), api.StepUp(), api.Body(helperapi.GuardAllowRequest{}),
		doc("Add an address or network to those never banned"), api.Returns(200, helperapi.GuardAllow{}))
	r.Handle("DELETE /api/v1/guard/allow", m.allowDelete, api.Require(Manage), api.StepUp(),
		doc("Remove an address or network (?address=) from the guard's own list of those never banned"), api.Returns(204, nil))
	r.Handle("POST /api/v1/guard/unban", m.unban, api.Require(Manage), api.StepUp(), api.Body(helperapi.GuardUnbanRequest{}),
		doc("Lift the ban of an address (in one set or all), or with all every ban"), api.Returns(200, bansResponse{}))
	r.Handle("POST /api/v1/guard/ban", m.ban, api.Require(Manage), api.StepUp(), api.Body(helperapi.GuardBanRequest{}),
		doc("Ban an address on every port for a time (up to 10 years: permanent); never the caller's own"), api.Returns(200, bansResponse{}))
}

// callerOf is the caller of the guard's actions with both of its
// addresses behind a trusted proxy (the client and the proxy), as the
// firewall's: the helper refuses to ban either.
func callerOf(r *http.Request) helperapi.Caller {
	who := modutil.ActorOf(r)
	remote, peer := modutil.Addresses(r)
	return helperapi.Caller{UserID: who.UserID, Username: who.Username, Remote: remote, Peer: peer, Source: who.Source}
}

// helperError maps the helper's errors onto API errors.
func helperError(err error) error {
	he, ok := helperapi.AsError(err)
	if !ok {
		return err
	}
	switch he.Code {
	case "validation.invalid", helperapi.CodeGuardAddress, helperapi.CodeGuardDuration, helperapi.CodeGuardSelfBan,
		helperapi.CodeGuardTunnelBan:
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	case helperapi.CodeGuardNotBanned, helperapi.CodeGuardAllowNotFound:
		return api.NewError(http.StatusNotFound, he.Code, he.Params)
	}
	return api.NewError(http.StatusConflict, he.Code, he.Params)
}

func validation(err error) error {
	if he, ok := helperapi.AsError(err); ok {
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return err
}

// helperStatus asks the helper for the guard's status with up to history
// ended bans.
func (m *Module) helperStatus(ctx context.Context, c helperapi.Caller, history int) (helperapi.GuardStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	var st helperapi.GuardStatus
	err := m.Helper.Call(ctx, helperapi.ActionGuardStatus, c, helperapi.GuardStatusRequest{History: history}, &st)
	return st, err
}

// normalize fills the lists the helper may leave out, so that the page
// always gets arrays. It sets fields of st only, never what they point
// to: the same status may be cached for the overview (remember).
func normalize(st *helperapi.GuardStatus) {
	if st.Own == nil {
		st.Own = []helperapi.GuardAllow{}
	}
	if st.Allow == nil {
		st.Allow = []helperapi.GuardAllowed{}
	}
	if st.SSHPorts == nil {
		st.SSHPorts = []int{}
	}
	if st.PanelPorts == nil {
		st.PanelPorts = []int{}
	}
	if st.Proxies == nil {
		st.Proxies = []string{}
	}
}

// daemonView is the daemon's state for the caller of r, in new slices.
func daemonView(d *guard.Status, full bool) *DaemonView {
	if d == nil {
		return nil
	}
	v := &DaemonView{Enabled: d.Enabled, Table: d.Table, Seq: d.Seq, Bans: append([]guard.Ban{}, d.Bans...), Tracked: d.Tracked}
	if !full {
		v.Bans = withoutUsers(v.Bans)
		return v
	}
	exempt := append([]string{}, d.Exempt...)
	v.Exempt = &exempt
	exemptSSH := append([]string{}, d.ExemptSSH...)
	v.ExemptSSH = &exemptSSH
	return v
}

// view reads the status for the page.
func (m *Module) view(r *http.Request) (View, error) {
	// The ended bans have a route of their own: one is the least a status
	// asks for.
	st, err := m.helperStatus(r.Context(), callerOf(r), 1)
	if err != nil {
		return View{}, helperError(err)
	}
	m.remember(st)
	normalize(&st)
	full := manages(r)
	v := View{GuardStatus: st, Daemon: daemonView(st.Daemon, full), ClientIP: api.ClientIP(r), Daily: []guard.DayCount{},
		ProxyEnforced: len(m.currentProxies()) > 0, TunnelScope: m.TunnelScope != nil && m.TunnelScope(), RefusedLast24h: m.refusedLast24h()}
	if st.Daemon != nil {
		v.Last24h = st.Daemon.Last24h
		v.Daily = append(v.Daily, st.Daemon.Daily...)
	}
	v.GuardStatus.Daemon = nil
	if full {
		_, v.Peer = modutil.Addresses(r)
	}
	return v, nil
}

func (m *Module) status(w http.ResponseWriter, r *http.Request) error {
	v, err := m.view(r)
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, v)
}

func (m *Module) history(w http.ResponseWriter, r *http.Request) error {
	limit := historyDefault
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > historyMax {
			return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "limit", "rule": "range", "min": 1, "max": historyMax})
		}
		limit = n
	}
	st, err := m.helperStatus(r.Context(), callerOf(r), limit)
	if err != nil {
		return helperError(err)
	}
	out := HistoryView{History: []guard.Record{}}
	if st.Daemon != nil {
		out.History = append(out.History, st.Daemon.History...)
	}
	if len(out.History) > limit {
		out.History = out.History[:limit]
	}
	if !manages(r) {
		for i := range out.History {
			out.History[i].User = ""
		}
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

// detach gives a change a context of its own: a browser that goes away
// while the helper works does not leave the change half done or
// unaudited.
func detach(r *http.Request) (*http.Request, context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	return r.WithContext(ctx), ctx, cancel
}

// change calls the helper for an audited change.
func (m *Module) change(r *http.Request, action, auditAction string, req, resp any, params map[string]any) error {
	r, ctx, cancel := detach(r)
	defer cancel()
	if err := m.Helper.Call(ctx, action, callerOf(r), req, resp); err != nil {
		err = helperError(err)
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), auditAction, modutil.ErrorCode(err), params)
		return err
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), auditAction, "ok", params)
	return nil
}

func sourceParams(s guard.Source) map[string]any {
	return map[string]any{"enabled": s.Enabled, "max_failures": s.MaxFailures, "window_seconds": s.WindowSeconds,
		"ban_seconds": s.BanSeconds, "scope": s.Scope}
}

func (m *Module) settings(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.GuardSettings
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := map[string]any{"enabled": q.Enabled, "ssh": sourceParams(q.SSH), "panel": sourceParams(q.Panel)}
	if q.Probe != nil {
		params["probe"] = sourceParams(*q.Probe)
	}
	if q.Tuning != nil {
		params["tuning"] = map[string]any{"max_escalated_seconds": q.Tuning.MaxEscalatedSeconds, "forget_seconds": q.Tuning.ForgetSeconds,
			"history_days": q.Tuning.HistoryDays, "exempt_seconds": q.Tuning.ExemptSeconds}
	}
	if err := m.change(r, helperapi.ActionGuardSettings, "guard.settings", q, nil, params); err != nil {
		return err
	}
	// Exemptions follow the switch at once, not with the next check.
	m.on.Store(q.Enabled && m.enabled())
	if q.Enabled {
		// The administrator who switched it on keeps their way in.
		m.noteAdmin(r)
	}
	v, err := m.view(r)
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, v)
}

func (m *Module) allowAdd(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.GuardAllowRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := map[string]any{"address": q.Address}
	if q.Note != "" {
		params["note"] = q.Note
	}
	var out helperapi.GuardAllow
	if err := m.change(r, helperapi.ActionGuardAllowAdd, "guard.allow.add", q, &out, params); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) allowDelete(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.GuardAllowDeleteRequest{Address: r.URL.Query().Get("address")}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	if err := m.change(r, helperapi.ActionGuardAllowDelete, "guard.allow.delete", q, nil, map[string]any{"address": q.Address}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) unban(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.GuardUnbanRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := map[string]any{"all": q.All}
	if q.Address != "" {
		params["address"] = q.Address
	}
	if q.Set != "" {
		params["set"] = q.Set
	}
	var out helperapi.GuardBans
	r, ctx, cancel := detach(r)
	defer cancel()
	if err := m.Helper.Call(ctx, helperapi.ActionGuardUnban, callerOf(r), q, &out); err != nil {
		err = helperError(err)
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "guard.unban", modutil.ErrorCode(err), params)
		return err
	}
	if out.Bans == nil {
		out.Bans = []guard.Ban{}
	}
	// Enforced by the panel no more, without waiting for the next check.
	m.forget(out.Bans)
	params["count"] = len(out.Bans)
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "guard.unban", "ok", params)
	return api.WriteJSON(w, http.StatusOK, out)
}

// selfBan returns which of the caller's addresses (the client, and the
// trusted proxy its request came through) address is, the way the guard
// bans (an IPv4 address, an IPv6 /64); "" when neither. A ban of the
// proxy would cut everyone behind it off the panel. The helper refuses
// both too; the panel says so before asking.
func selfBan(address string, own ...string) string {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return ""
	}
	for _, o := range own {
		if r, err := netip.ParseAddr(o); err == nil && guard.KeyOf(r) == guard.KeyOf(a) {
			return o
		}
	}
	return ""
}

func (m *Module) ban(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.GuardBanRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := map[string]any{"address": q.Address, "seconds": q.Seconds}
	remote, peer := modutil.Addresses(r)
	if own := selfBan(q.Address, remote, peer); own != "" {
		err := api.NewError(http.StatusBadRequest, helperapi.CodeGuardSelfBan, map[string]any{"address": own})
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "guard.ban", err.Code, params)
		return err
	}
	var out helperapi.GuardBans
	if err := m.change(r, helperapi.ActionGuardBan, "guard.ban", q, &out, params); err != nil {
		return err
	}
	if out.Bans == nil {
		out.Bans = []guard.Ban{}
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

// Summarize implements module.Summarizer: a row of the overview's security
// card, whether the guard is on (with the bans in force), off or down.
func (m *Module) Summarize(r *http.Request, can func(authz.Permission) bool) (module.Summary, error) {
	if !can(Read) {
		return module.Summary{}, nil
	}
	st, ok := m.recent()
	if !ok {
		var err error
		if st, err = m.helperStatus(r.Context(), callerOf(r), 1); err != nil {
			return module.Summary{}, err
		}
		m.remember(st)
	}
	c := module.Check{Route: "firewall"}
	switch {
	case !st.Configured || !st.Enabled:
		c.Code, c.Status, c.Params = "guard.off", module.StatusWarn, map[string]any{"configured": st.Configured}
	case down(st):
		c.Code, c.Status = "guard.down", module.StatusBad
	default:
		c.Code, c.Status, c.Params = "guard.on", module.StatusOK, map[string]any{"count": len(st.Daemon.Bans), "last24h": st.Daemon.Last24h}
	}
	return module.Summary{Checks: []module.Check{c}}, nil
}
