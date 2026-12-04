// SPDX-License-Identifier: AGPL-3.0-only
//
// What the API client lets out, kept free of imports so that `npm test`
// runs it with Node's test runner. A page left open whose access through
// the panel's secret entry address ran out keeps getting the server's
// answer for strangers; it must neither keep asking for ever nor queue
// changes the user made minutes earlier:
//
// - Once the entry gate's answer was seen (nginx's 404 page or Go's 404
//   text), no further request leaves the page: each fails at once, as the
//   gate would have answered it. The page shows "entry access ran out";
//   only opening the entry address again (a new page load) brings it back.
// - The gate's third style ("close") answers nothing, which the page
//   cannot tell from an outage. After SPACE_AFTER network failures in a
//   row, reads are spaced out (one gap after another, all of them
//   together), and a change (POST, PUT, PATCH, DELETE) fails at once with
//   the network error rather than leave minutes later without the user.
//   As soon as any request gets an answer, every waiting read leaves.
// - After STOP_AFTER failures in a row the page stops for good and says
//   that its entry access ran out or the panel cannot be reached, with a
//   button that reloads it. STOP_AFTER is 10: with the gaps that is about
//   three minutes without any answer, longer than the panel takes to
//   restart (an update, a port move), and ten requests at most, half of
//   the entry-probe threshold, should the server count them at all (it
//   does not count a page's own requests in browsers that say where a
//   request comes from).

/** Network failures in a row before reads are spaced out. */
export const SPACE_AFTER = 3
/** Network failures in a row after which the page stops asking. */
export const STOP_AFTER = 10
/** The first gap, doubled with each further failure, and the longest. */
export const FIRST_GAP_MS = 2000
export const MAX_GAP_MS = 60_000

/** Why the page asks no more: the entry gate answered, or nothing did. */
export type GateStop = 'entry' | 'unreachable'

export type GateDecision =
  | { action: 'refuse'; stop: GateStop }
  /** A change while the server does not answer: fail it as a network error. */
  | { action: 'fail' }
  | { action: 'go'; waitMs: number }

export interface RequestGate {
  /** Before a request (its method): refuse it, fail it, or wait this long first. */
  before(method?: string): GateDecision
  /** The request got an answer, any answer. */
  answered(): void
  /** The request failed without an answer (not aborted). */
  failed(): void
  /** The answer was the entry gate's: refuse every request from now on. */
  entryGate(): void
  /** Why the page stopped asking, or null. */
  stopped(): GateStop | null
  /** Calls f whenever waiting reads should look again (an answer came, or the page stopped). */
  onRelease(f: () => void): () => void
}

/** The gap before the next request after `streak` network failures in a row. */
export function gapAfter(streak: number): number {
  if (streak < SPACE_AFTER) return 0
  return Math.min(MAX_GAP_MS, FIRST_GAP_MS * 2 ** Math.min(streak - SPACE_AFTER, 16))
}

const READS = new Set(['GET', 'HEAD'])

export function createRequestGate(now: () => number = Date.now): RequestGate {
  let stop: GateStop | null = null
  let streak = 0
  /** The earliest time the next read may leave, while spaced out. */
  let next = 0
  const listeners = new Set<() => void>()
  const release = () => {
    for (const f of [...listeners]) f()
  }
  return {
    before(method = 'GET') {
      if (stop) return { action: 'refuse', stop }
      const gap = gapAfter(streak)
      if (gap === 0) return { action: 'go', waitMs: 0 }
      if (!READS.has(method.toUpperCase())) return { action: 'fail' }
      // Reads waiting together leave one gap apart.
      const at = Math.max(now(), next)
      next = at + gap
      return { action: 'go', waitMs: at - now() }
    },
    answered() {
      if (stop === 'unreachable') return
      streak = 0
      next = 0
      release()
    },
    failed() {
      streak++
      if (streak >= STOP_AFTER && !stop) {
        stop = 'unreachable'
        release()
      }
    },
    entryGate() {
      stop = 'entry'
      release()
    },
    stopped: () => stop,
    onRelease(f) {
      listeners.add(f)
      return () => listeners.delete(f)
    },
  }
}
