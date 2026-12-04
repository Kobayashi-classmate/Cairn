// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"net/http"
	"net/netip"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Bans of the panel enforced by the panel itself (plan P2 4.4). A client
// that comes through a trusted proxy reaches the panel's port from the
// proxy's address, which is never banned: the guard's network-level ban of
// the client's own address keeps it from nothing there. So the panel keeps
// the bans that block its ports (the sets "panel", where the probe source's
// go too, and "all") as the last status showed them, and the gate answers
// such a client as it answers a stranger who did not come through the
// entry (Refuses, entry.Gate.SetRefuse), before anything else. Direct
// connections are left to the network: that is where the guard's table
// enforces them, at once, and lifts them at once when the console unbans
// (cairn guard unban), which this copy would only learn with the next
// check.
const (
	// bansFresh is how long a reading of the bans is used: past it (the
	// helper or the daemon did not answer for several checks) nothing is
	// refused, as the network-level bans may have ended meanwhile.
	bansFresh = 2 * time.Minute
	// bansMax bounds the bans kept: more than the daemon's own limit
	// (50000) would be a bug, and the rest are not enforced here.
	bansMax = 65536
)

// banSet is the bans of the panel one status showed.
type banSet struct {
	// at is when the status was read.
	at time.Time
	// bans maps a key (an IPv4 address, an IPv6 /64) to when its ban
	// ends (Unix seconds).
	bans map[netip.Prefix]int64
	// exempt holds the keys the daemon lets through to the panel's ports
	// whatever they are banned in.
	exempt map[netip.Prefix]bool
}

// keepBans keeps the bans of the panel a status shows, while the guard is
// on and its daemon answers; otherwise none.
func (m *Module) keepBans(st helperapi.GuardStatus) {
	if !st.Configured || !st.Enabled || !st.Running || st.Daemon == nil {
		m.banned.Store(nil)
		return
	}
	now := m.now()
	set := &banSet{at: now, bans: map[netip.Prefix]int64{}, exempt: map[netip.Prefix]bool{}}
	lifted := m.liftedSince(now.Add(-liftedHold))
	for _, b := range st.Daemon.Bans {
		if b.Set != guard.SetAll && b.Set != guard.SourcePanel {
			continue
		}
		key, err := netip.ParsePrefix(b.Key)
		if err != nil || len(set.bans) >= bansMax {
			continue
		}
		// A status read while an unban was under way still shows the ban
		// lifted (review L4); one that began after the unban is new.
		if at, ok := lifted[key]; ok && b.Start <= at {
			continue
		}
		set.bans[key] = max(set.bans[key], b.End)
	}
	for _, k := range st.Daemon.Exempt {
		if key, err := netip.ParsePrefix(k); err == nil {
			set.exempt[key] = true
		}
	}
	m.banned.Store(set)
}

// forget stops enforcing bans that were just lifted, without waiting for
// the next check.
func (m *Module) forget(lifted []guard.Ban) {
	now := m.now().Unix()
	m.refusedMu.Lock()
	if m.lifted == nil {
		m.lifted = map[netip.Prefix]int64{}
	}
	for _, b := range lifted {
		if key, err := netip.ParsePrefix(b.Key); err == nil && len(m.lifted) < bansMax {
			m.lifted[key] = now
		}
	}
	m.refusedMu.Unlock()
	old := m.banned.Load()
	if old == nil || len(lifted) == 0 {
		return
	}
	set := &banSet{at: old.at, bans: make(map[netip.Prefix]int64, len(old.bans)), exempt: old.exempt}
	for k, v := range old.bans {
		set.bans[k] = v
	}
	for _, b := range lifted {
		if key, err := netip.ParsePrefix(b.Key); err == nil {
			delete(set.bans, key)
		}
	}
	m.banned.CompareAndSwap(old, set)
}

// Refuses reports whether a request comes through a trusted proxy from a
// client the guard banned from the panel: the gate then answers it as it
// answers those who did not come through the entry, on every path, an API
// token or not (a ban is a ban). An administrator the panel exempted in
// the last exemption time gets through, as the network lets an exempt
// address through to the panel's ports. It fails open: nothing is refused
// while this module or the guard is off, or the bans were not read
// lately. It runs for every request: the common case (no proxy, no ban)
// is a lookup or two without a lock.
func (m *Module) Refuses(r *http.Request) bool {
	c := api.ClientOf(r)
	if !c.ViaProxy {
		return false
	}
	set := m.banned.Load()
	if set == nil {
		return false
	}
	a, err := netip.ParseAddr(c.Address)
	if err != nil {
		return false
	}
	key := guard.KeyOf(a)
	end, ok := set.bans[key]
	if !ok {
		return false
	}
	now := m.now()
	if end <= now.Unix() || now.Sub(set.at) > bansFresh || set.exempt[key] {
		return false
	}
	if !m.on.Load() || !m.enabled() {
		return false
	}
	if m.exemptedSince(key, now.Add(-m.exemptFor())) {
		return false
	}
	m.countRefused(now)
	return true
}

// liftedHold is how long a lifted ban is kept out of the statuses read
// meanwhile: longer than one status read can take.
const liftedHold = 2 * time.Minute

// liftedSince returns the bans lifted after since, and forgets older ones.
func (m *Module) liftedSince(since time.Time) map[netip.Prefix]int64 {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	out := map[netip.Prefix]int64{}
	for k, at := range m.lifted {
		if at < since.Unix() {
			delete(m.lifted, k)
			continue
		}
		out[k] = at
	}
	return out
}

// countRefused counts a request refused for a ban, per hour, for the last
// 24 hours (review L5): no line is written for it.
func (m *Module) countRefused(now time.Time) {
	h := now.Unix() / 3600
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	if m.refused == nil {
		m.refused = map[int64]int{}
	}
	m.refused[h]++
	for k := range m.refused {
		if k <= h-24 {
			delete(m.refused, k)
		}
	}
}

// refusedLast24h is how many requests were refused for a ban in the last
// 24 hours (whole hours), since this process started.
func (m *Module) refusedLast24h() int {
	h := m.now().Unix() / 3600
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	n := 0
	for k, c := range m.refused {
		if k > h-24 && k <= h {
			n += c
		}
	}
	return n
}

// exemptedSince reports whether the panel exempted key after since.
func (m *Module) exemptedSince(key netip.Prefix, since time.Time) bool {
	m.exemptMu.Lock()
	defer m.exemptMu.Unlock()
	at, ok := m.exempted[key]
	return ok && at.After(since)
}
