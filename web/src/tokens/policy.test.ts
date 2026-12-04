// SPDX-License-Identifier: AGPL-3.0-only
//
// The token policy on the tokens page (policy.ts), run by `npm test`.
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import { expiryChoices, preselectedExpiry, unusedDays } from './policy.ts'

describe('lifetimes offered for a new token', () => {
  test('no policy: what the form offered before, 30 days preselected', () => {
    const p = { maxDays: 0, defaultDays: 30, idleDays: 0 }
    assert.deepEqual(expiryChoices(p), [7, 30, 90, 365, 0])
    assert.equal(preselectedExpiry(p), 30)
  })

  test('another default is offered and preselected; "never" may be the default', () => {
    assert.deepEqual(expiryChoices({ maxDays: 0, defaultDays: 45, idleDays: 0 }), [7, 30, 45, 90, 365, 0])
    assert.equal(preselectedExpiry({ maxDays: 0, defaultDays: 45, idleDays: 0 }), 45)
    assert.equal(preselectedExpiry({ maxDays: 0, defaultDays: 0, idleDays: 0 }), 0)
  })

  test('a longest lifetime takes away "never" and everything above it, and offers itself', () => {
    const p = { maxDays: 60, defaultDays: 30, idleDays: 0 }
    assert.deepEqual(expiryChoices(p), [7, 30, 60])
    assert.equal(preselectedExpiry(p), 30)
    assert.deepEqual(expiryChoices({ maxDays: 5, defaultDays: 5, idleDays: 0 }), [5])
  })

  test('a default the policy does not allow (an older page) falls back to the longest allowed', () => {
    assert.equal(preselectedExpiry({ maxDays: 60, defaultDays: 0, idleDays: 0 }), 60)
  })
})

describe('unused days', () => {
  const day = 86400
  const now = 1_800_000_000
  test('from the last use, the creation, or the re-enabling, whichever came last', () => {
    assert.equal(unusedDays({ createdAt: now - 40 * day, lastUsedAt: 0 }, now), 40)
    assert.equal(unusedDays({ createdAt: now - 40 * day, lastUsedAt: now - 3 * day - 10 }, now), 3)
    assert.equal(unusedDays({ createdAt: now - 40 * day, lastUsedAt: now - 35 * day, reenabledAt: now - day }, now), 1)
    assert.equal(unusedDays({ createdAt: now + 10, lastUsedAt: 0 }, now), 0)
  })
})
