// SPDX-License-Identifier: AGPL-3.0-only
//
// What the API client lets out (requestGate.ts), run by `npm test` with
// Node's test runner.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { MAX_GAP_MS, STOP_AFTER, createRequestGate, gapAfter } from './requestGate.ts'

test('after the entry gate answered, nothing leaves', () => {
  const gate = createRequestGate(() => 0)
  assert.deepEqual(gate.before(), { action: 'go', waitMs: 0 })
  let released = 0
  gate.onRelease(() => released++)
  gate.entryGate()
  assert.equal(gate.stopped(), 'entry')
  assert.equal(released, 1)
  for (let i = 0; i < 100; i++) assert.deepEqual(gate.before('GET'), { action: 'refuse', stop: 'entry' })
  // An answer later (a request already on its way) changes nothing.
  gate.answered()
  assert.deepEqual(gate.before('POST'), { action: 'refuse', stop: 'entry' })
})

test('network failures in a row space reads out and fail changes at once', () => {
  assert.deepEqual([0, 1, 2, 3, 4, 5, 7, 8, 50].map(gapAfter), [0, 0, 0, 2000, 4000, 8000, 32000, 60000, 60000])
  let t = 0
  const gate = createRequestGate(() => t)
  for (let i = 0; i < 3; i++) {
    assert.deepEqual(gate.before('POST'), { action: 'go', waitMs: 0 })
    gate.failed()
  }
  // Two reads at once leave one gap apart; a change does not wait.
  assert.deepEqual(gate.before('GET'), { action: 'go', waitMs: 0 })
  assert.deepEqual(gate.before('GET'), { action: 'go', waitMs: 2000 })
  for (const m of ['POST', 'PUT', 'PATCH', 'DELETE']) assert.deepEqual(gate.before(m), { action: 'fail' })
  // An answer ends it, and wakes the reads that wait (review M3).
  let released = 0
  const off = gate.onRelease(() => released++)
  gate.answered()
  assert.equal(released, 1)
  off()
  assert.deepEqual(gate.before('GET'), { action: 'go', waitMs: 0 })
  assert.deepEqual(gate.before('POST'), { action: 'go', waitMs: 0 })
  t = 1000
  assert.deepEqual(gate.before(), { action: 'go', waitMs: 0 })
})

test('no answer for long: the page stops for good (review M1)', () => {
  const gate = createRequestGate(() => 0)
  let released = 0
  gate.onRelease(() => released++)
  for (let i = 0; i < STOP_AFTER - 1; i++) gate.failed()
  assert.equal(gate.stopped(), null)
  gate.failed()
  assert.equal(gate.stopped(), 'unreachable')
  assert.equal(released, 1)
  assert.deepEqual(gate.before('GET'), { action: 'refuse', stop: 'unreachable' })
  // An answer still on its way does not bring it back: only a reload.
  gate.answered()
  assert.deepEqual(gate.before('GET'), { action: 'refuse', stop: 'unreachable' })
})

// A page that gets no answer at all: however many pollers it has, it
// stops after STOP_AFTER requests, about three minutes in, and never sends
// more than ten in ten minutes.
test('a page that gets no answer stops after a bounded number of requests', () => {
  let t = 0
  const gate = createRequestGate(() => t)
  const sent: number[] = []
  const due = [0, 1000, 2000, 3000, 4000]
  while (t < 60 * 60_000) {
    const i = due.indexOf(Math.min(...due))
    t = due[i]!
    const b = gate.before('GET')
    if (b.action === 'refuse') break
    assert.equal(b.action, 'go')
    if (b.action === 'go') t += b.waitMs
    sent.push(t)
    gate.failed()
    due[i] = t + 5000
  }
  assert.equal(sent.length, STOP_AFTER)
  assert.ok(sent[sent.length - 1]! < 5 * 60_000, `stopped at ${sent[sent.length - 1]} ms`)
  assert.ok(sent[sent.length - 1]! > 60_000, `stopped too soon, at ${sent[sent.length - 1]} ms`)
  assert.ok(MAX_GAP_MS === 60_000)
})
