// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
)

// ProbeMessage is the message of the log line of a request that got the
// unentered answer (it did not come through the entry path): guesses at
// the entry, for intrusion prevention's probe source (guard.ProbeMessage;
// a test keeps the two in step). The line is exactly
//
//	level=WARN msg="entry probe" remote=<address>
//
// and nothing else: no path (it may be a guess at the entry, or the entry
// itself mistyped), no method, no header.
const ProbeMessage = "entry probe"

// probeSummaryMessage sums up the probe lines left out for volume.
const probeSummaryMessage = "entry probes not logged"

// The volume of probe lines: one per address (an IPv4 address, an IPv6
// /64, as the guard counts) per second, at most probesPerSecond in all a
// second; the lines left out for the latter are summed up at most once a
// minute. A flood of probes from many addresses then costs the journal
// little, and costs the guard a slower count of those addresses.
//
// So that a flood cannot keep a scanner's lines out (review L1), the
// budget has two tiers: an address with no line in the last minute (a
// new one) takes at most probesNewPerSecond of a second's lines, and at
// most probesPerNetwork a second from one network (IPv4 /24, IPv6 /48,
// which an attacker's addresses share cheaply); the rest is left for the
// addresses that had a line in the last minute, those on their way to a
// ban. A flood of new addresses spread over many networks can still keep
// another address's first line out for as long as it lasts.
const (
	probesPerSecond    = 50
	probesNewPerSecond = 40
	probesPerNetwork   = 10
	// probeRecent is how long an address counts as one with a line.
	probeRecent = time.Minute
	// probeTableMax bounds the addresses remembered: probesPerSecond a
	// second for probeRecent stays below it, and a clock that jumps must
	// not make it grow.
	probeTableMax   = 4096
	probeSummaryGap = time.Minute
)

// probeLog writes the probe lines within those limits. Its hot path is one
// short critical section with map lookups; nothing is allocated unless a
// line is written.
type probeLog struct {
	log *slog.Logger
	now func() time.Time

	mu sync.Mutex
	// last is when each key's line was last written, for the last
	// probeRecent or so.
	last map[netip.Prefix]time.Time
	// second is the Unix second the counts are of: lines written, those of
	// new addresses, and those of new addresses per network.
	second   int64
	written  int
	newLines int
	networks map[netip.Prefix]int
	// dropped counts the lines left out for the limits since
	// droppedSince.
	dropped      int
	droppedSince time.Time
}

func newProbeLog(log *slog.Logger, now func() time.Time) *probeLog {
	return &probeLog{log: log, now: now, last: make(map[netip.Prefix]time.Time, probesPerSecond*2),
		networks: make(map[netip.Prefix]int, probesNewPerSecond)}
}

// networkOf is the network a key's address is counted in for
// probesPerNetwork: its IPv4 /24 or IPv6 /48.
func networkOf(key netip.Prefix) netip.Prefix {
	if key.Addr().Is4() {
		return netip.PrefixFrom(key.Addr(), 24).Masked()
	}
	return netip.PrefixFrom(key.Addr(), 48).Masked()
}

// note writes the line for a probe from a, within the limits.
func (p *probeLog) note(a netip.Addr) {
	key := guard.KeyOf(a)
	now := p.now()
	p.mu.Lock()
	summary := 0
	if p.dropped > 0 && now.Sub(p.droppedSince) >= probeSummaryGap {
		summary, p.dropped = p.dropped, 0
	}
	if sec := now.Unix(); sec != p.second {
		p.second, p.written, p.newLines = sec, 0, 0
		clear(p.networks)
		for k, t := range p.last {
			if now.Sub(t) >= probeRecent || t.After(now) {
				delete(p.last, k)
			}
		}
	}
	write := false
	t, seen := p.last[key]
	seen = seen && now.Sub(t) < probeRecent && !t.After(now)
	net := networkOf(key)
	switch {
	case seen && now.Sub(t) < time.Second:
		// This address's line of this second is written already.
	case p.written >= probesPerSecond || len(p.last) >= probeTableMax && !seen,
		!seen && (p.newLines >= probesNewPerSecond || p.networks[net] >= probesPerNetwork):
		if p.dropped == 0 {
			p.droppedSince = now
		}
		p.dropped++
	default:
		if !seen {
			p.newLines++
			p.networks[net]++
		}
		p.last[key] = now
		p.written++
		write = true
	}
	p.mu.Unlock()
	if summary > 0 {
		p.log.Warn(probeSummaryMessage, "count", summary)
	}
	if write {
		p.log.Warn(ProbeMessage, "remote", a.String())
	}
}

// requestNote is what the handlers of a request leave for Chain to log
// once its answer is done.
type requestNote struct {
	// tokenFailed is why an API token was refused ("" when none was):
	// signInToken, or signInLocked when its address was throttled.
	tokenFailed string
	// tokenIdle: the request carried a real API token, refused for going
	// unused too long; it writes no line at all.
	tokenIdle bool
}

type noteKey struct{}

// noteTokenFailure records that the request's API token was refused.
func noteTokenFailure(r *http.Request, reason string) {
	if n, ok := r.Context().Value(noteKey{}).(*requestNote); ok {
		n.tokenFailed = reason
	}
}

// probeWorthy reports whether a request that got the unentered answer is
// someone asking for a page on their own, the only kind written as a
// probe (review H1). A browser says where a request comes from in
// Sec-Fetch-Site, which no page can set or change:
//
//   - cross-site, same-site: a request another web page made the browser
//     send (an image, a script, a frame): any page the administrator opens
//     could get their address banned with them;
//   - same-origin: a page of the panel itself, which an unentered browser
//     only has as a tab left open whose entry access ran out;
//   - none: a URL typed, bookmarked or opened from outside a browser, which
//     counts; so does a request without the header (scanners, curl, older
//     browsers).
//
// Of those, a prefetch (Sec-Purpose or Purpose) and, with "none", what is
// not a page (Sec-Fetch-Dest other than document or empty: the favicon a
// browser asks for by itself) do not count either: one visit to a wrong
// address is one line. A scanner that sends the header only spares
// itself, which costs it nothing against a random entry path but gains it
// nothing either. A request with forwarding headers from a peer that is
// not a trusted proxy (review M2) does not count: the peer is a proxy or
// a load balancer, and banning it would cut off everyone behind it (the
// security check-up names the unlisted proxy).
func probeWorthy(r *http.Request) bool {
	h := r.Header
	if strings.Contains(strings.ToLower(h.Get("Sec-Purpose")+" "+h.Get("Purpose")), "prefetch") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("Sec-Fetch-Site"))) {
	case "":
	case "none":
		switch strings.ToLower(strings.TrimSpace(h.Get("Sec-Fetch-Dest"))) {
		case "", "document", "empty":
		default:
			return false
		}
	default:
		return false
	}
	return !api.ClientOf(r).Forwarded
}

// ChainOption adds to what Chain does.
type ChainOption func(*chainOptions)

type chainOptions struct {
	quiet func(netip.Addr) bool
}

// QuietProbes skips the probe lines of the addresses quiet reports, which
// must be quick: those an administrator signed in or worked from lately
// (guard.Module.QuietProbe), for the browsers that do not say where a
// request comes from.
func QuietProbes(quiet func(netip.Addr) bool) ChainOption {
	return func(o *chainOptions) { o.quiet = quiet }
}

// noteTokenIdle records that the request's API token is a real one,
// refused for going unused too long (auth.ErrTokenIdle).
func noteTokenIdle(r *http.Request) {
	if n, ok := r.Context().Value(noteKey{}).(*requestNote); ok {
		n.tokenIdle = true
	}
}

// watchFailures puts what lets Chain see what became of a request into
// its context, and writes the request's line for intrusion prevention
// once the answer is done: a probe line for a request that got the
// unentered answer (Outcome.Unentered) and looks like someone asking for a
// page (probeWorthy), else the failed sign-in line for a refused API
// token. One request writes one line at most: an invalid token on a
// request that did not come through the entry is a probe. A request
// intrusion prevention's ban refused (Outcome.Refused) writes none: a
// banned client cannot make new failures at the network level either, and
// must not keep its own ban going.
func watchFailures(log *slog.Logger, probes *probeLog, opts chainOptions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, out := entry.WithOutcome(r)
		note := &requestNote{}
		r = r.WithContext(context.WithValue(r.Context(), noteKey{}, note))
		// Deferred: an answer that drops an HTTP/2 stream ends the handler
		// with a panic (http.ErrAbortHandler).
		defer func() {
			switch {
			case out.Refused, note.tokenIdle:
			case out.Unentered:
				// Only for an address the guard could ban: not for the
				// helper's health check and other programs on this
				// machine (in tunnel mode every request), nor for a proxy
				// on it that is not trusted.
				a, err := netip.ParseAddr(api.ClientIP(r))
				if err != nil || !guard.Bannable(a) || !probeWorthy(r) {
					return
				}
				a = a.Unmap()
				if opts.quiet != nil && opts.quiet(a) {
					return
				}
				probes.note(a)
			case note.tokenFailed != "":
				writeFailedSignIn(log, r, "", note.tokenFailed)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
