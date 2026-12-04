// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

const (
	// checkEvery is how often the watcher asks the helper for the status.
	checkEvery = 30 * time.Second
	// cacheFor is how long a status read by the watcher (or a page) serves
	// the overview.
	cacheFor = 45 * time.Second
	// downAfter is how many checks in a row must find the guard on but
	// down before it is reported: a restart of its service, or of
	// nftables.service which takes the table with it, passes unnoticed.
	downAfter = 2
	// maxBanEvents is how many bans one check reports one by one; the
	// rest are summed up in one more event.
	maxBanEvents = 20
	// warnOffence is the offence from which a ban makes the check's
	// security.ban_repeat warning: an address that keeps coming back.
	warnOffence = 3
	// maxRepeatAddresses is how many of them the warning names.
	maxRepeatAddresses = 5
	// lastSeqKey keeps the number of the last ban reported, so that a
	// restart neither reports bans again nor misses those in between.
	lastSeqKey = "guard.last_seq"
)

// The administrator's exemption (plan P2 3.6).
const (
	// ExemptFor is how long an administrator's address stays exempt after
	// their last request while the guard's own setting (its tuning, in the
	// status) is not known yet; then it is that setting (exemptFor).
	ExemptFor = guard.DefaultExempt
	// exemptEvery is the least time between two exemptions of an address:
	// one helper call a minute per address renews it well before it ends.
	exemptEvery = time.Minute
	// exemptMax bounds the addresses remembered; the oldest goes first.
	exemptMax = 1024
	// exemptTimeout bounds one exemption's helper call.
	exemptTimeout = 15 * time.Second
	// exemptWarnEvery is the least time between two warnings of failed
	// exemptions.
	exemptWarnEvery = 10 * time.Minute
)

// systemCaller is the panel itself towards the helper.
var systemCaller = helperapi.Caller{Source: "system", Username: "cairn"}

// Run checks the guard until ctx ends.
func (m *Module) Run(ctx context.Context) {
	m.seedAdmins(ctx)
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		m.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Check asks the helper for the guard's status once: it keeps whether the
// guard is on for the exemptions, reports new bans and a guard that is on
// but down. While this module is off it does nothing, and exempts nobody.
func (m *Module) Check(ctx context.Context) {
	// The trusted proxies are the helper's to know whether this module is
	// on or not: the daemon bans without it.
	m.sendProxies(ctx, nil)
	if !m.enabled() {
		m.on.Store(false)
		m.watchMu.Lock()
		m.downPolls, m.downSent, m.cached = 0, false, nil
		m.watchMu.Unlock()
		m.banned.Store(nil)
		return
	}
	st, err := m.helperStatus(ctx, systemCaller, 0)
	if err != nil {
		// The helper did not answer: what was known stays.
		m.Log.Debug("intrusion prevention status not read", "err", err)
		return
	}
	m.remember(st)
	m.sendProxies(ctx, st.Proxies)
	on := st.Configured && st.Enabled
	m.on.Store(on)
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	m.watchHealth(st, on)
	if on && st.Running && st.Daemon != nil {
		m.announceBans(ctx, st)
	}
}

// remember keeps a status for the overview, the panel's bans enforced for
// clients behind a trusted proxy, and the exemption time.
func (m *Module) remember(st helperapi.GuardStatus) {
	m.keepBans(st)
	if st.Tuning != nil && st.Tuning.ExemptSeconds > 0 {
		m.exemptSecs.Store(int64(st.Tuning.ExemptSeconds))
	}
	if st.Tuning != nil {
		m.adminProbeDays.Store(int64(st.Tuning.AdminDays()) + 1)
	}
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	m.cached, m.cachedAt = &st, m.now()
}

// exemptFor is how long an administrator's address stays exempt after
// their last request: the guard's setting, ExemptFor until it is known.
func (m *Module) exemptFor() time.Duration {
	if s := m.exemptSecs.Load(); s > 0 {
		return time.Duration(s) * time.Second
	}
	return ExemptFor
}

// recent returns the status read last, while it is fresh.
func (m *Module) recent() (helperapi.GuardStatus, bool) {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	if m.cached == nil || m.now().Sub(m.cachedAt) > cacheFor {
		return helperapi.GuardStatus{}, false
	}
	return *m.cached, true
}

// down reports whether a guard that is on does not do its work: its
// service is not active (where there is systemd), its daemon does not
// answer, or its nftables table is not loaded.
func down(st helperapi.GuardStatus) bool {
	return !st.Running || st.Daemon == nil || !st.Daemon.Table || st.Systemd && !st.Active
}

// watchHealth reports a guard that is on but down for downAfter checks in
// a row, once, and again when it works again. Switching it off ends the
// matter without a word: the administrator did it.
func (m *Module) watchHealth(st helperapi.GuardStatus, on bool) {
	if !on {
		m.downPolls, m.downSent = 0, false
		return
	}
	if !down(st) {
		if m.downSent {
			m.Events.Publish(events.Event{Type: events.SecurityGuardUp, Level: events.Info})
		}
		m.downPolls, m.downSent = 0, false
		return
	}
	m.downPolls++
	if m.downPolls < downAfter || m.downSent {
		return
	}
	m.downSent = true
	params := map[string]any{"active": st.Active || !st.Systemd, "running": st.Running, "table": st.Daemon != nil && st.Daemon.Table}
	m.Events.Publish(events.Event{Type: events.SecurityGuardDown, Level: events.Warning, Params: params})
}

// loadSeq reads the number of the last ban reported; ok is false when
// none was ever kept.
func (m *Module) loadSeq(ctx context.Context) (uint64, bool, error) {
	var v string
	err := m.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, lastSeqKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		// A value that is not a number is as good as none.
		return 0, false, nil
	}
	return n, true, nil
}

func (m *Module) saveSeq(ctx context.Context, seq uint64) error {
	_, err := m.DB.ExecContext(ctx, `INSERT INTO kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		lastSeqKey, strconv.FormatUint(seq, 10))
	return err
}

// announceBans publishes the bans the daemon made since the last one
// reported: those in force and those that already ended. Each is an Info
// security.ban, the first maxBanEvents of a check one by one and the
// rest, counted exactly from the sequence numbers, in one more; one
// Warning security.ban_repeat per check names the addresses banned for
// the third time or more. Bans made by hand are an administrator's doing,
// audited when made, and not reported. The first check ever only takes
// note of where the daemon stands. When more bans were made than one
// status shows, the status is read again with as many ended bans as the
// daemon keeps. A daemon whose numbers went back (its records were lost)
// is reported once and followed from where it stands, nothing replayed.
func (m *Module) announceBans(ctx context.Context, st helperapi.GuardStatus) {
	d := st.Daemon
	if !m.seqLoaded {
		last, ok, err := m.loadSeq(ctx)
		if err != nil {
			m.Log.Warn("reading the last reported ban failed", "err", err)
			return
		}
		m.seqLoaded = true
		if !ok {
			m.keepSeq(ctx, d.Seq)
			return
		}
		m.lastSeq = last
	}
	if d.Seq < m.lastSeq {
		m.Events.Publish(events.Event{Type: events.SecurityGuardReset, Level: events.Warning,
			Params:    map[string]any{"seq": d.Seq, "last": m.lastSeq},
			DedupeKey: "security.guard_reset:" + strconv.FormatInt(m.now().Unix(), 10)})
		m.keepSeq(ctx, d.Seq)
		return
	}
	if d.Seq == m.lastSeq {
		return
	}
	made := d.Seq - m.lastSeq
	if made > uint64(len(d.Bans)+len(d.History)) {
		// More than this status shows: as many ended bans as the daemon
		// keeps (those it no longer keeps are only counted).
		more, err := m.helperStatus(ctx, systemCaller, int(min(made, helperapi.GuardMaxHistory)))
		if err == nil && more.Daemon != nil && more.Daemon.Seq >= d.Seq {
			st, d = more, more.Daemon
			made = d.Seq - m.lastSeq
		}
	}
	seen := map[uint64]bool{}
	var fresh []guard.Ban
	manual := uint64(0)
	add := func(b guard.Ban) {
		if b.Seq <= m.lastSeq || b.Seq > d.Seq || seen[b.Seq] {
			return
		}
		seen[b.Seq] = true
		if b.Source == guard.SourceManual {
			manual++
			return
		}
		fresh = append(fresh, b)
	}
	for _, b := range d.Bans {
		add(b)
	}
	for _, rec := range d.History {
		add(rec.Ban)
	}
	slices.SortFunc(fresh, func(a, b guard.Ban) int { return cmp.Compare(a.Seq, b.Seq) })
	shown := fresh[:min(len(fresh), maxBanEvents)]
	for _, b := range shown {
		m.Events.Publish(events.Event{Type: events.SecurityBan, Level: events.Info, Params: banParams(b, st),
			DedupeKey: "security.ban:" + strconv.FormatUint(b.Seq, 10) + ":" + strconv.FormatInt(b.Start, 10)})
	}
	// Every ban made since the last check but those shown and those made
	// by hand that were seen; a manual one the status no longer shows
	// counts here too.
	if rest := made - uint64(len(shown)) - manual; rest > 0 {
		m.Events.Publish(events.Event{Type: events.SecurityBan, Level: events.Info, Params: map[string]any{"more": rest},
			DedupeKey: "security.ban:more:" + strconv.FormatUint(d.Seq, 10)})
	}
	var repeat []string
	repeats := 0
	for _, b := range fresh {
		if b.Offence >= warnOffence {
			repeats++
			if len(repeat) < maxRepeatAddresses {
				repeat = append(repeat, BanAddress(b.Key))
			}
		}
	}
	if repeats > 0 {
		m.Events.Publish(events.Event{Type: events.SecurityBanRepeat, Level: events.Warning,
			Params:    map[string]any{"count": repeats, "addresses": strings.Join(repeat, ", ")},
			DedupeKey: "security.ban_repeat:" + strconv.FormatUint(d.Seq, 10)})
	}
	m.keepSeq(ctx, d.Seq)
}

// keepSeq takes note of the last ban reported, in memory and the database.
func (m *Module) keepSeq(ctx context.Context, seq uint64) {
	m.lastSeq = seq
	if err := m.saveSeq(ctx, seq); err != nil {
		m.Log.Warn("keeping the last reported ban failed", "err", err)
	}
}

// BanAddress is a ban's key as people write it: an IPv4 address without
// "/32"; an IPv6 /64 as it is.
func BanAddress(key string) string {
	return strings.TrimSuffix(key, "/32")
}

func joinPorts(ports []int) string {
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = strconv.Itoa(p)
	}
	return strings.Join(s, ", ")
}

// banParams are the parameters of a ban's notification. The user name
// tried is left out: it is the attacker's text.
func banParams(b guard.Ban, st helperapi.GuardStatus) map[string]any {
	p := map[string]any{"address": BanAddress(b.Key), "source": b.Source, "reason": b.Reason, "offence": b.Offence, "set": b.Set,
		// For the texts, which cannot compare values that may be missing.
		"ssh": b.Source == guard.SourceSSH, "probe": b.Source == guard.SourceProbe, "everyPort": b.Set == guard.SetAll}
	switch b.Set {
	case guard.SourceSSH:
		p["ports"] = joinPorts(st.SSHPorts)
	case guard.SourcePanel:
		p["ports"] = joinPorts(st.PanelPorts)
	}
	if time.Duration(b.End-b.Start)*time.Second >= guard.Permanent-24*time.Hour {
		p["permanent"] = true
	} else {
		p["minutes"] = max(1, (b.End-b.Start+59)/60)
	}
	return p
}

// Authenticator wraps the panel's authenticator: every request of a
// signed-in administrator keeps their address able to reach the panel
// (noteAdmin): the daemon lets an exempt address through to the panel's
// ports whatever it is banned in, and does not count its failed panel
// sign-ins; its SSH failures count and ban as anyone's. Requests the page
// makes by itself (polling) count as activity too: the page marks none
// of its requests, and a mark a client could set would only be a way to
// dodge it. The router is the only place every authenticated
// request passes, and api stays unaware of modules.
func (m *Module) Authenticator(next api.Authenticator) api.Authenticator {
	return func(r *http.Request) (*api.Principal, error) {
		p, err := next(r)
		if err == nil && p != nil && exemptable(p) {
			m.noteAdminAddress(r)
			m.exempt(r, p.Username)
		}
		return p, err
	}
}

// exemptable reports whether a principal is an administrator at a
// browser. API tokens are automation, even with an administrator's scopes:
// a token that leaked must not shield its user's attacks.
func exemptable(p *api.Principal) bool {
	return authz.Role(p.Role) == authz.Admin && !p.IsToken() && p.SessionID != ""
}

// SignedIn exempts the address of an administrator who just signed in
// (core.Module.SignedIn). Other roles get nothing: a low account must not
// lift the guard from its own address and then guess other passwords.
func (m *Module) SignedIn(r *http.Request, username, role string) {
	if authz.Role(role) == authz.Admin {
		m.noteAdminAddress(r)
		m.exempt(r, username)
	}
}

// noteAdmin exempts the address of the request's principal, when it is an
// administrator at a browser.
func (m *Module) noteAdmin(r *http.Request) {
	if p, ok := api.PrincipalFrom(r.Context()); ok && exemptable(p) {
		m.exempt(r, p.Username)
	}
}

// exempt has the helper keep the request's address able to reach the
// panel for exemptFor, at most once a minute per address, without
// delaying the request. Only while this module is on and the guard is on
// (as the last check found it); never for loopback and other addresses
// the guard does not ban. A failure means the administrator's protection
// is not in force: it is logged as a warning, at most once every
// exemptWarnEvery, at debug level otherwise.
func (m *Module) exempt(r *http.Request, username string) {
	if !m.on.Load() || !m.enabled() {
		return
	}
	if m.TunnelScope != nil && m.TunnelScope() {
		m.exemptTunnels(username)
		return
	}
	a, err := netip.ParseAddr(api.ClientIP(r))
	if err != nil {
		return
	}
	a = a.WithZone("").Unmap()
	if !guard.Bannable(a) {
		return
	}
	key := guard.KeyOf(a)
	now := m.now()
	m.exemptMu.Lock()
	if m.exempted == nil {
		m.exempted = map[netip.Prefix]time.Time{}
	}
	if last, ok := m.exempted[key]; ok && now.Sub(last) < exemptEvery && !now.Before(last) {
		m.exemptMu.Unlock()
		return
	}
	if _, ok := m.exempted[key]; !ok && len(m.exempted) >= exemptMax {
		var oldest netip.Prefix
		var at time.Time
		for k, t := range m.exempted {
			if at.IsZero() || t.Before(at) {
				oldest, at = k, t
			}
		}
		delete(m.exempted, oldest)
	}
	m.exempted[key] = now
	m.exemptMu.Unlock()

	remote, peer := modutil.Addresses(r)
	caller := helperapi.Caller{Username: username, Remote: remote, Peer: peer, Source: "web"}
	req := helperapi.GuardExemptRequest{Address: a.String(), Seconds: int(m.exemptFor() / time.Second)}
	m.exempting.Add(1)
	go func() {
		defer m.exempting.Done()
		ctx, cancel := context.WithTimeout(context.Background(), exemptTimeout)
		defer cancel()
		if err := m.Helper.Call(ctx, helperapi.ActionGuardExempt, caller, req, nil); err != nil {
			m.exemptFailed(a, err)
		}
	}()
}

// exemptTunnels is the exemption while the panel is reached through SSH
// tunnels. The administrator's address is 127.0.0.1 then, and the panel
// exemption would be useless anyway: nothing outside reaches the panel's
// port. The SSH tunnel is the way to the panel in this mode, so the
// lock-out protection sits on SSH: the helper keeps the clients of the
// SSH connections that carry a tunnel to the panel able to reach the SSH
// ports for exemptFor (the guard's setting). It reads those addresses itself: this process
// names none, so it cannot exempt anyone else. The cost, that such an
// address is not blocked on SSH while an administrator works through a
// tunnel from it, is accepted in this mode only. At most once a minute.
func (m *Module) exemptTunnels(username string) {
	now := m.now()
	m.exemptMu.Lock()
	if last := m.tunnelsExempted; !last.IsZero() && now.Sub(last) < exemptEvery && !now.Before(last) {
		m.exemptMu.Unlock()
		return
	}
	m.tunnelsExempted = now
	m.exemptMu.Unlock()
	caller := helperapi.Caller{Username: username, Source: "web"}
	req := helperapi.GuardExemptTunnelsRequest{Seconds: int(m.exemptFor() / time.Second)}
	m.exempting.Add(1)
	go func() {
		defer m.exempting.Done()
		ctx, cancel := context.WithTimeout(context.Background(), exemptTimeout)
		defer cancel()
		if err := m.Helper.Call(ctx, helperapi.ActionGuardExemptTunnels, caller, req, nil); err != nil {
			m.exemptFailed(netip.IPv4Unspecified(), err)
		}
	}()
}

// exemptFailed logs a failed exemption: a warning at most once every
// exemptWarnEvery, the others at debug level.
func (m *Module) exemptFailed(a netip.Addr, err error) {
	now := m.now()
	m.exemptMu.Lock()
	warn := m.exemptWarned.IsZero() || now.Sub(m.exemptWarned) >= exemptWarnEvery || now.Before(m.exemptWarned)
	if warn {
		m.exemptWarned = now
	}
	m.exemptMu.Unlock()
	msg := "keeping an administrator's address able to reach the panel failed: intrusion prevention may block it"
	if warn {
		m.Log.Warn(msg, "address", a.String(), "err", err)
		return
	}
	m.Log.Debug(msg, "address", a.String(), "err", err)
}
