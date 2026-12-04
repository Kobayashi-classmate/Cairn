// SPDX-License-Identifier: AGPL-3.0-only
//
// The security check-up's logic (checkup.ts), run by `npm test`.
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import { findingText, findingVariant, sortFindings, summarize, type CheckupFinding, type CheckupTexts } from './checkup.ts'

const f = (id: string, status: CheckupFinding['status'], params?: Record<string, unknown>): CheckupFinding => ({ id, status, params, action: null })

describe('order and summary', () => {
  test('bad first, then warn, unknown, ok; the server order within', () => {
    const list = [f('a', 'ok'), f('b', 'warn'), f('c', 'unknown'), f('d', 'bad'), f('e', 'warn')]
    assert.deepEqual(sortFindings(list).map((x) => x.id), ['d', 'b', 'e', 'c', 'a'])
    assert.deepEqual(summarize(list), { attention: 3, ok: 1, unknown: 1 })
  })
})

describe('variants', () => {
  test('each item says what it found', () => {
    const cases: [CheckupFinding, string][] = [
      [f('panel_exposure', 'warn', { firewall: false }), 'firewallOff'],
      [f('panel_exposure', 'warn', { firewall: true }), 'open'],
      [f('panel_exposure', 'ok', { mode: 'sources' }), 'ok'],
      [f('panel_exposure', 'ok', { mode: 'closed' }), 'closed'],
      [f('panel_exposure', 'ok', { mode: 'local' }), 'local'],
      [f('panel_exposure', 'unknown'), 'unknown'],
      [f('panel_exposure', 'bad', { restart: true }), 'restart'],
      [f('panel_certificate', 'bad', { expired: true, days: 0 }), 'expired'],
      [f('panel_certificate', 'bad', { days: 3 }), 'soon'],
      [f('panel_certificate', 'warn', { selfSigned: true }), 'selfSigned'],
      [f('tokens', 'warn', { never: 1, unused: 2 }), 'both'],
      [f('tokens', 'warn', { never: 1, unused: 0 }), 'never'],
      [f('tokens', 'warn', { never: 0, unused: 2 }), 'unused'],
      [f('guard', 'warn'), 'off'],
      [f('guard', 'bad'), 'stopped'],
      [f('ssh', 'ok', { installed: false }), 'none'],
      [f('ssh', 'warn', { password: true, rootPassword: true }), 'rootPassword'],
      [f('ssh', 'warn', { password: true, rootPassword: false }), 'password'],
      [f('basic_auth', 'ok', { on: true }), 'on'],
      [f('basic_auth', 'ok', { on: false }), 'off'],
      [f('admins_without_2fa', 'bad', { count: 2, blocked: 1 }), 'bad'],
      [f('step_up', 'warn'), 'warn'],
    ]
    for (const [finding, want] of cases) assert.equal(findingVariant(finding), want, `${finding.id} ${finding.status}`)
  })
})

describe('texts', () => {
  const MESSAGES: Record<string, string> = {
    'settings.checkup.items.admins_without_2fa.warn': '{count} admin | {count} admins',
    'settings.checkup.items.panel_certificate.soon': 'ends in {days} day | ends in {days} days',
    'settings.checkup.generic.warn': '{id} needs a look',
    'settings.checkup.items.tokens.never': '{never} endless tokens of {accounts} accounts: {names}',
  }
  const texts: CheckupTexts = {
    t: (key, params = {}, plural) => {
      const forms = (MESSAGES[key] ?? key).split(' | ')
      const text = plural !== undefined && forms.length > 1 ? forms[plural === 1 ? 0 : 1]! : forms[0]!
      return text.replace(/\{(\w+)\}/g, (_, name: string) => String(params[name] ?? `{${name}}`))
    },
    te: (key) => key in MESSAGES,
  }
  test('numbers and plurals', () => {
    assert.equal(findingText(texts, f('admins_without_2fa', 'warn', { count: 1 })), '1 admin')
    assert.equal(findingText(texts, f('admins_without_2fa', 'warn', { count: 3 })), '3 admins')
    assert.equal(findingText(texts, f('panel_certificate', 'bad', { days: 5 })), 'ends in 5 days')
  })
  test('the accounts a finding names, in one line', () => {
    assert.equal(findingText(texts, f('tokens', 'warn', { never: 3, unused: 0, accounts: 2, names: ['admin', 'ops'] })), '3 endless tokens of 2 accounts: admin, ops')
  })
  test('a finding newer than the page is said by its status', () => {
    assert.equal(findingText(texts, f('newer', 'warn')), 'newer needs a look')
  })
})
