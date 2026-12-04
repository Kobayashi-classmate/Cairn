// SPDX-License-Identifier: AGPL-3.0-only
//
// The two-step verification requirement on the page (secondFactor.ts), run by `npm test`.
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import { graceDaysLeft, secondFactorRedirect, standingAfterRefusal } from './secondFactor.ts'

const none = { required: false, deadline: 0, blocked: false }
const grace = { required: true, deadline: 1_800_000_000, blocked: false }
const blocked = { required: true, deadline: 1_800_000_000, blocked: true }

describe('where the router sends the account', () => {
  test('after the grace period, everywhere but the enrolment page leads there', () => {
    for (const to of ['overview', 'settings-security', 'users', undefined]) assert.equal(secondFactorRedirect(blocked, to), 'enrol')
    assert.equal(secondFactorRedirect(blocked, 'second-factor'), null)
  })
  test('within the grace period, the account goes where it likes, the enrolment page included', () => {
    assert.equal(secondFactorRedirect(grace, 'users'), null)
    assert.equal(secondFactorRedirect(grace, 'second-factor'), null)
  })
  test('with nothing required, the enrolment page leads home', () => {
    assert.equal(secondFactorRedirect(none, 'second-factor'), 'home')
    assert.equal(secondFactorRedirect(none, 'users'), null)
  })
})

describe('days left', () => {
  const day = 86400
  test('rounded up, 0 once over or when nothing is required', () => {
    assert.equal(graceDaysLeft(grace, grace.deadline - 7 * day), 7)
    assert.equal(graceDaysLeft(grace, grace.deadline - 6 * day - 1), 7)
    assert.equal(graceDaysLeft(grace, grace.deadline - 1), 1)
    assert.equal(graceDaysLeft(grace, grace.deadline), 0)
    assert.equal(graceDaysLeft(none, 0), 0)
  })
})

describe('after a request was refused until two-step verification is set up', () => {
  test('the refreshed standing wins', () => {
    assert.deepEqual(standingAfterRefusal(none, blocked), { standing: blocked, stale: false })
    assert.deepEqual(standingAfterRefusal(blocked, none), { standing: none, stale: false })
  })
  test('without one, the refusal means blocked: one redirect to the enrolment page, which stays', () => {
    const { standing, stale } = standingAfterRefusal(none, null)
    assert.equal(stale, true)
    assert.equal(standing.blocked, true)
    assert.equal(secondFactorRedirect(standing, 'overview'), 'enrol')
    assert.equal(secondFactorRedirect(standing, 'second-factor'), null)
  })
})
