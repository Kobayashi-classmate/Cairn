// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestProbes() (*probeLog, *bytes.Buffer, *fakeClock) {
	var buf bytes.Buffer
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	return newProbeLog(slog.New(slog.NewTextHandler(&buf, nil)), clock.now), &buf, clock
}

func probeLines(buf *bytes.Buffer) (probes []string, summaries []string) {
	for line := range strings.SplitSeq(buf.String(), "\n") {
		switch {
		case strings.Contains(line, `msg="`+ProbeMessage+`"`):
			probes = append(probes, line)
		case strings.Contains(line, probeSummaryMessage):
			summaries = append(summaries, line)
		}
	}
	return probes, summaries
}

// The panel's probe line is what the guard reads, from the same message.
func TestProbeLineIsTheGuards(t *testing.T) {
	if ProbeMessage != guard.ProbeMessage {
		t.Fatalf("the panel logs %q, the guard looks for %q", ProbeMessage, guard.ProbeMessage)
	}
	p, buf, _ := newTestProbes()
	for _, a := range []string{"203.0.113.7", "2001:db8:1:2::5"} {
		p.note(netip.MustParseAddr(a))
	}
	lines, _ := probeLines(buf)
	if len(lines) != 2 {
		t.Fatalf("lines %q", lines)
	}
	at := time.Unix(1_800_000_000, 0)
	for i, want := range []string{"203.0.113.7", "2001:db8:1:2::5"} {
		ev, ok := guard.Rules{}.Match(guard.Entry{Unit: guard.PanelUnit, UID: "998", Message: lines[i], Time: at})
		if !ok || ev.Source != guard.SourceProbe || ev.Addr.String() != want {
			t.Errorf("%q read as %+v %v", lines[i], ev, ok)
		}
	}
	// The summary line is no probe.
	if _, ok := (guard.Rules{}).Match(guard.Entry{Unit: guard.PanelUnit, UID: "998",
		Message: `time=x level=WARN msg="` + probeSummaryMessage + `" count=3`}); ok {
		t.Fatal("the summary line reads as a probe")
	}
}

// One line per address (an IPv6 /64 counts as one) per second.
func TestProbeOncePerSecond(t *testing.T) {
	p, buf, clock := newTestProbes()
	for range 10 {
		p.note(netip.MustParseAddr("203.0.113.7"))
		p.note(netip.MustParseAddr("2001:db8:1:2::5"))
		p.note(netip.MustParseAddr("2001:db8:1:2::6"))
		clock.add(50 * time.Millisecond)
	}
	if lines, _ := probeLines(buf); len(lines) != 2 {
		t.Fatalf("lines %q", lines)
	}
	// A second after the first line, the next.
	clock.add(500 * time.Millisecond)
	p.note(netip.MustParseAddr("203.0.113.7"))
	if lines, _ := probeLines(buf); len(lines) != 3 {
		t.Fatalf("lines %q", lines)
	}
	// Across the turn of a second, still no more than one a second.
	p2, buf2, clock2 := newTestProbes()
	clock2.add(900 * time.Millisecond)
	p2.note(netip.MustParseAddr("203.0.113.7"))
	clock2.add(200 * time.Millisecond)
	p2.note(netip.MustParseAddr("203.0.113.7"))
	if lines, _ := probeLines(buf2); len(lines) != 1 {
		t.Fatalf("lines %q", lines)
	}
}

// At most probesPerSecond lines a second in all, probesNewPerSecond of
// them for new addresses; what is left out is summed up once a minute,
// and the table stays bounded.
func TestProbeGlobalLimit(t *testing.T) {
	p, buf, clock := newTestProbes()
	addr := func(i int) netip.Addr {
		// Each in a /24 of its own: the per-network cap is another test's.
		return netip.MustParseAddr(fmt.Sprintf("%d.%d.%d.1", 10+(i>>16&127), i>>8&255, i&255))
	}
	n := 0
	// Two minutes of 500 addresses a second, each once.
	for sec := range 120 {
		for range 500 {
			p.note(addr(n))
			n++
		}
		if len(p.last) > probesPerSecond*61 || len(p.last) > probeTableMax {
			t.Fatalf("second %d: %d addresses remembered", sec, len(p.last))
		}
		clock.add(time.Second)
	}
	lines, summaries := probeLines(buf)
	if len(lines) != 120*probesNewPerSecond {
		t.Fatalf("%d lines", len(lines))
	}
	if len(summaries) != 1 && len(summaries) != 2 {
		t.Fatalf("summaries %q", summaries)
	}
	if !strings.Contains(summaries[0], fmt.Sprintf("count=%d", 60*(500-probesNewPerSecond))) {
		t.Errorf("summary %q", summaries[0])
	}
	// Quiet: no summary without a drop.
	buf.Reset()
	clock.add(time.Hour)
	p.note(addr(1))
	clock.add(2 * time.Minute)
	p.note(addr(2))
	if _, summaries := probeLines(buf); len(summaries) > 1 {
		t.Fatalf("summaries %q", summaries)
	}
	buf.Reset()
	clock.add(2 * time.Minute)
	p.note(addr(3))
	if _, summaries := probeLines(buf); len(summaries) != 0 {
		t.Fatalf("summaries %q", summaries)
	}
}

// A clock set back does not keep an address from its line for long, nor
// grow the table.
func TestProbeClockBack(t *testing.T) {
	p, buf, clock := newTestProbes()
	p.note(netip.MustParseAddr("203.0.113.7"))
	clock.add(-time.Hour)
	p.note(netip.MustParseAddr("203.0.113.7"))
	if lines, _ := probeLines(buf); len(lines) != 2 {
		t.Fatalf("lines %q", lines)
	}
}

// The request path: one address over and over (the usual case of a
// scanner), and many addresses in parallel.
func BenchmarkProbeSameAddress(b *testing.B) {
	p := newProbeLog(slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	a := netip.MustParseAddr("203.0.113.7")
	b.ReportAllocs()
	for b.Loop() {
		p.note(a)
	}
}

func BenchmarkProbeManyAddressesParallel(b *testing.B) {
	p := newProbeLog(slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	addrs := make([]netip.Addr, 4096)
	for i := range addrs {
		addrs[i] = netip.MustParseAddr(fmt.Sprintf("10.0.%d.%d", i>>8, i&255))
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			p.note(addrs[i&4095])
			i++
		}
	})
}

// The review's scenario (L1): 50 new addresses of one /48 at the start of
// every second, and a scanner each second after them. The scanner's lines
// are written every second, enough to be banned; the flood gets
// probesPerNetwork a second.
func TestProbeFloodDoesNotStarveAScanner(t *testing.T) {
	p, buf, clock := newTestProbes()
	scanner := netip.MustParseAddr("203.0.113.50")
	base := netip.MustParseAddr("2001:db8::")
	n := 0
	for range 600 {
		for range 50 {
			b := base.As16()
			n++
			b[6], b[7] = byte(n>>8), byte(n)
			p.note(netip.AddrFrom16(b))
		}
		clock.add(500 * time.Millisecond)
		p.note(scanner)
		clock.add(500 * time.Millisecond)
	}
	if got := strings.Count(buf.String(), "remote=203.0.113.50\n"); got != 600 {
		t.Fatalf("scanner lines: %d", got)
	}
	if got := strings.Count(buf.String(), "remote=2001:db8:"); got != 600*probesPerNetwork {
		t.Fatalf("flood lines: %d", got)
	}

	// Spread over many networks, the flood takes the new addresses' share;
	// a scanner that already had a line keeps getting its own.
	p, buf, clock = newTestProbes()
	p.note(scanner)
	clock.add(time.Second)
	for range 120 {
		for range 100 {
			b := base.As16()
			n++
			b[4], b[5] = byte(n>>8), byte(n)
			p.note(netip.AddrFrom16(b))
		}
		p.note(scanner)
		clock.add(time.Second)
	}
	if got := strings.Count(buf.String(), "remote=203.0.113.50\n"); got != 121 {
		t.Fatalf("scanner lines among a spread flood: %d", got)
	}
}
