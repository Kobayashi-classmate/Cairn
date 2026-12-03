// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"net/netip"
	"slices"
	"time"
)

// trackerMax bounds the addresses counted at once; an attack from more
// addresses than this pushes out the ones seen longest ago.
const trackerMax = 100000

type trackKey struct {
	source string
	key    netip.Prefix
}

// tracker counts the failures of each address within a sliding window. It
// lives in memory only: after a restart the daemon reads the journal of
// the last window again.
type tracker struct {
	max  int
	hits map[trackKey][]time.Time
}

func newTracker(limit int) *tracker {
	return &tracker{max: limit, hits: map[trackKey][]time.Time{}}
}

// add records a failure at t and returns how many the key has within
// window up to t. At most keep times are kept, which is all the caller
// asks about.
func (t *tracker) add(k trackKey, at time.Time, window time.Duration, keep int) int {
	times := t.hits[k]
	if times == nil && len(t.hits) >= t.max {
		t.evict(at, window)
	}
	cut := at.Add(-window)
	times = slices.DeleteFunc(times, func(h time.Time) bool { return !h.After(cut) })
	times = append(times, at)
	if len(times) > keep {
		times = times[len(times)-keep:]
	}
	t.hits[k] = times
	return len(times)
}

func (t *tracker) reset(k trackKey) { delete(t.hits, k) }

// sweep forgets the keys whose last failure is older than window.
func (t *tracker) sweep(now time.Time, window time.Duration) {
	cut := now.Add(-window)
	for k, times := range t.hits {
		if len(times) == 0 || !times[len(times)-1].After(cut) {
			delete(t.hits, k)
		}
	}
}

// evict makes room: the keys outside the window go, and if that is not
// enough, the tenth seen longest ago.
func (t *tracker) evict(now time.Time, window time.Duration) {
	t.sweep(now, window)
	if len(t.hits) < t.max {
		return
	}
	type last struct {
		k  trackKey
		at time.Time
	}
	all := make([]last, 0, len(t.hits))
	for k, times := range t.hits {
		all = append(all, last{k, times[len(times)-1]})
	}
	slices.SortFunc(all, func(a, b last) int { return a.at.Compare(b.at) })
	for _, l := range all[:max(1, len(all)/10)] {
		delete(t.hits, l.k)
	}
}
