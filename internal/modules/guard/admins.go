// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
)

// The addresses administrators work from (review H1, second layer). A
// browser that does not say where a request comes from (no Sec-Fetch-Site:
// older Safari) cannot be told apart from a scanner, and a web page it
// opens could have its requests to the panel written as entry probes. So
// the panel writes no probe line for an address (as the guard keys it) an
// administrator signed in from, or held a session from, within the
// guard's setting AdminProbeDays (7 days unless changed; 0: off).
const (
	// adminsMax bounds the addresses remembered; the one seen longest ago
	// goes first.
	adminsMax = 1024
	// adminsEvery is the least time between two notes of one address: an
	// administrator's every request passes here.
	adminsEvery = time.Minute
)

// noteAdminAddress remembers that an administrator worked from the
// request's address now.
func (m *Module) noteAdminAddress(r *http.Request) {
	a, err := netip.ParseAddr(api.ClientIP(r))
	if err != nil || !guard.Bannable(a.Unmap()) {
		return
	}
	m.noteAdminKey(guard.KeyOf(a), m.now())
}

func (m *Module) noteAdminKey(key netip.Prefix, at time.Time) {
	m.adminsMu.Lock()
	defer m.adminsMu.Unlock()
	if m.admins == nil {
		m.admins = map[netip.Prefix]time.Time{}
	}
	last, ok := m.admins[key]
	if ok && !at.After(last.Add(adminsEvery)) {
		return
	}
	if !ok && len(m.admins) >= adminsMax {
		var oldest netip.Prefix
		var when time.Time
		for k, t := range m.admins {
			if when.IsZero() || t.Before(when) {
				oldest, when = k, t
			}
		}
		delete(m.admins, oldest)
	}
	m.admins[key] = at
}

// adminDays is the guard's AdminProbeDays as the last status gave it.
func (m *Module) adminDays() int {
	// Kept plus one: zero is "not known yet".
	if d := m.adminProbeDays.Load(); d > 0 {
		return int(d - 1)
	}
	return guard.DefaultAdminProbeDays
}

// QuietProbe reports whether a probe from a is not to be written: an
// administrator signed in or worked from its address lately. It is asked
// only for requests that got the unentered answer (core.QuietProbes).
func (m *Module) QuietProbe(a netip.Addr) bool {
	days := m.adminDays()
	if days <= 0 {
		return false
	}
	key := guard.KeyOf(a)
	m.adminsMu.Lock()
	at, ok := m.admins[key]
	m.adminsMu.Unlock()
	return ok && m.now().Sub(at) < time.Duration(days)*24*time.Hour
}

// seedAdmins fills the addresses from what the database records of the
// last MaxAdminProbeDays: administrators' successful sign-ins (the audit
// log, by its time index) and their sessions. A failure leaves the list
// empty: it fills again as administrators sign in.
func (m *Module) seedAdmins(ctx context.Context) {
	if m.DB == nil {
		return
	}
	since := m.now().Add(-time.Duration(guard.MaxAdminProbeDays) * 24 * time.Hour).Unix()
	rows, err := m.DB.QueryContext(ctx, `
		SELECT a.remote_addr, MAX(a.ts) FROM audit_log a JOIN users u ON u.id = a.user_id
		WHERE a.ts >= ? AND a.action IN ('auth.login', 'auth.login_mfa') AND a.result = 'ok' AND u.role = 'admin'
		GROUP BY a.remote_addr
		UNION ALL
		SELECT s.remote_addr, MAX(s.last_seen_at) FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.last_seen_at >= ? AND u.role = 'admin'
		GROUP BY s.remote_addr`, since, since)
	if err != nil {
		m.Log.Warn("reading administrators' recent addresses failed", "err", err)
		return
	}
	defer rows.Close()
	n := 0
	for rows.Next() && n < adminsMax {
		var addr string
		var at int64
		if rows.Scan(&addr, &at) != nil {
			continue
		}
		a, err := netip.ParseAddr(addr)
		if err != nil || !guard.Bannable(a.Unmap()) {
			continue
		}
		m.noteAdminKey(guard.KeyOf(a), time.Unix(at, 0))
		n++
	}
}
