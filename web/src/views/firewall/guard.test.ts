// SPDX-License-Identifier: AGPL-3.0-only
//
// The intrusion prevention tab's logic (guard.ts), run by `npm test` with
// Node's test runner: where a ban blocks, permanent bans, exemptions, the
// address keys, the "what turning it on means" sentence and the source
// dialog's request.
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import type { GuardSource } from '../../api/guardTypes.ts'
import type { SecurityTexts } from '../../settings/security.ts'
import {
  PERMANENT_SECONDS,
  banAddress,
  banExemption,
  banIsPermanent,
  banKeyOf,
  banOf,
  buildSource,
  guardHealth,
  harshSource,
  meansSentences,
  ownAddress,
  prefixWithin,
  reasonLabel,
  sameBanKey,
  settingsWith,
  sourceDraft,
  sourceOrDefault,
  sourceSummary,
  buildTuning,
  DEFAULT_TUNING,
  tuningDraft,
  tuningOrDefault,
  whereBlocked,
} from './guard.ts'

const MIN = 60
const HOUR = 3600
const DAY = 86400

/** Texts that show the key and its parameters, so that tests see what was asked. */
const texts: SecurityTexts = {
  t: (key, params) => (params ? `${key}(${Object.entries(params).map(([k, v]) => `${k}=${v}`).join(',')})` : key),
  te: (key) => key === 'guard.reason.password',
  duration: (seconds) => `${seconds}s`,
  number: (value) => String(value),
}

const source = (over: Partial<GuardSource> = {}): GuardSource => ({
  enabled: true,
  max_failures: 5,
  window_seconds: 10 * MIN,
  ban_seconds: HOUR,
  scope: 'ports',
  ...over,
})

describe('bans', () => {
  test('addresses and permanence', () => {
    assert.equal(banAddress('203.0.113.9/32'), '203.0.113.9')
    assert.equal(banAddress('2001:db8:1:2::/64'), '2001:db8:1:2::/64')
    const now = 1_800_000_000
    assert.equal(banIsPermanent({ end: now + PERMANENT_SECONDS - 60 }, now), true)
    assert.equal(banIsPermanent({ end: now + 5 * 365 * DAY }, now), true)
    assert.equal(banIsPermanent({ end: now + 30 * DAY }, now), false)
  })

  test('where a ban blocks', () => {
    const view = { sshPorts: [22, 2222], panelPorts: [8443] }
    assert.equal(whereBlocked(texts, { set: 'ssh' }, view), 'guard.where.ssh(ports=22, 2222)')
    assert.equal(whereBlocked(texts, { set: 'panel' }, view), 'guard.where.panel(ports=8443)')
    assert.equal(whereBlocked(texts, { set: 'all' }, view), 'guard.where.all')
  })

  test('reasons', () => {
    assert.equal(reasonLabel(texts, 'password'), 'guard.reason.password')
    assert.equal(reasonLabel(texts, 'something_new'), 'something_new')
    assert.equal(reasonLabel(texts, undefined), '')
  })

  test('exempt and allowed bans', () => {
    const allow = [
      { address: '10.0.2.2', from: 'guard' as const },
      { address: '192.0.2.0/24', from: 'firewall' as const },
      { address: '2001:db8::/32', from: 'guard' as const },
    ]
    assert.equal(banExemption({ key: '198.51.100.4/32' }, ['198.51.100.4/32'], allow), 'exempt')
    assert.equal(banExemption({ key: '10.0.2.2/32' }, [], allow), 'allowed')
    assert.equal(banExemption({ key: '192.0.2.77/32' }, [], allow), 'allowed')
    assert.equal(banExemption({ key: '2001:db8:5:6::/64' }, [], allow), 'allowed')
    assert.equal(banExemption({ key: '203.0.113.9/32' }, [], allow), null)
    assert.equal(banExemption({ key: '2001:db9::/64' }, [], allow), null)
  })
})

describe('address keys', () => {
  test('the key the guard bans under', () => {
    assert.equal(banKeyOf('203.0.113.9'), '203.0.113.9/32')
    assert.equal(banKeyOf('::ffff:203.0.113.9'), '203.0.113.9/32')
    assert.equal(banKeyOf('2001:db8:1:2:3:4:5:6'), '2001:db8:1:2::/64')
    assert.equal(banKeyOf('2001:0db8:0000:0002::1'), '2001:db8:0:2::/64')
    assert.equal(banKeyOf('fe80::1'), 'fe80::/64')
    assert.equal(banKeyOf('10.0.0.0/8'), null)
    assert.equal(banKeyOf('not an address'), null)
    assert.equal(banKeyOf('256.1.1.1'), null)
    assert.equal(banKeyOf('1:2:3'), null)
  })

  test('same address for the guard', () => {
    assert.equal(sameBanKey('2001:db8:1:2::5', '2001:db8:1:2::99'), true)
    assert.equal(sameBanKey('198.51.100.4', '::ffff:198.51.100.4'), true)
    assert.equal(sameBanKey('198.51.100.4', '198.51.100.5'), false)
    assert.equal(sameBanKey('x', 'x'), false)
  })

  test('networks within networks', () => {
    assert.equal(prefixWithin('10.1.2.3/32', '10.0.0.0/8'), true)
    assert.equal(prefixWithin('10.0.0.0/8', '10.1.2.3/32'), false)
    assert.equal(prefixWithin('10.1.2.3/32', '0.0.0.0/0'), true)
    assert.equal(prefixWithin('2001:db8::/64', '0.0.0.0/0'), false)
    assert.equal(prefixWithin('203.0.113.9/32', '::ffff:203.0.113.0/120'), true)
  })

  test('the ban of an address in sign-in records, where it blocks that service', () => {
    const bans = [
      { seq: 1, key: '2001:db8:1:2::/64', set: 'ssh' as const, source: 'ssh', start: 0, end: 1, offence: 1 },
      { seq: 2, key: '198.51.100.9/32', set: 'all' as const, source: 'manual', start: 0, end: 1, offence: 1 },
      { seq: 3, key: '198.51.100.10/32', set: 'panel' as const, source: 'panel', start: 0, end: 1, offence: 1 },
    ]
    assert.equal(banOf('2001:db8:1:2::abcd', bans, 'ssh')?.seq, 1)
    assert.equal(banOf('2001:db8:1:2::abcd', bans, 'panel'), null)
    assert.equal(banOf('198.51.100.9', bans, 'ssh')?.seq, 2)
    assert.equal(banOf('198.51.100.9', bans, 'panel')?.seq, 2)
    assert.equal(banOf('198.51.100.10', bans, 'ssh'), null)
    assert.equal(banOf('198.51.100.10', bans, 'panel')?.seq, 3)
    assert.equal(banOf('2001:db8:1:3::abcd', bans, 'ssh'), null)
    assert.equal(banOf('', bans, 'ssh'), null)
  })

  test("the caller's own addresses, the client's and the proxy's", () => {
    assert.equal(ownAddress('198.51.100.20', ['198.51.100.20', '10.0.0.5']), '198.51.100.20')
    assert.equal(ownAddress('10.0.0.5', ['198.51.100.20', '10.0.0.5']), '10.0.0.5')
    assert.equal(ownAddress('2001:db8:1:2::9', ['2001:db8:1:2::1', undefined]), '2001:db8:1:2::1')
    assert.equal(ownAddress('203.0.113.50', ['198.51.100.20', '10.0.0.5']), '')
    assert.equal(ownAddress('203.0.113.50', ['198.51.100.20', undefined]), '')
  })
})

describe('what turning it on means', () => {
  test('one sentence for both sources alike', () => {
    const probe = source({ enabled: false })
    assert.deepEqual(meansSentences(texts, { enabled: false, ssh: source(), panel: source(), probe }), [
      'guard.means.timed.ports(subject=guard.means.subject.both,failures=5,window=600s,ban=3600s)',
    ])
    // The probe source has a sentence of its own, its defaults when a
    // status leaves it out.
    assert.deepEqual(meansSentences(texts, { enabled: false, ssh: source(), panel: source() }), [
      'guard.means.timed.ports(subject=guard.means.subject.both,failures=5,window=600s,ban=3600s)',
      'guard.means.timed.ports(subject=guard.means.subject.probe,failures=20,window=600s,ban=3600s)',
    ])
  })

  test('one per source when they differ, only those on', () => {
    const settings = {
      enabled: true,
      ssh: source({ scope: 'all', ban_seconds: PERMANENT_SECONDS }),
      panel: source({ max_failures: 10 }),
      probe: source({ enabled: false }),
    }
    assert.deepEqual(meansSentences(texts, settings), [
      `guard.means.permanent.all(subject=guard.means.subject.ssh,failures=5,window=600s,ban=${PERMANENT_SECONDS}s)`,
      'guard.means.timed.ports(subject=guard.means.subject.panel,failures=10,window=600s,ban=3600s)',
    ])
    assert.deepEqual(meansSentences(texts, { ...settings, ssh: source({ enabled: false }) }), [
      'guard.means.timed.ports(subject=guard.means.subject.panel,failures=10,window=600s,ban=3600s)',
    ])
    const off = source({ enabled: false })
    assert.deepEqual(meansSentences(texts, { enabled: true, ssh: off, panel: off, probe: off }), ['guard.means.none'])
    assert.deepEqual(meansSentences(texts, { enabled: true, ssh: off, panel: off, probe: source({ max_failures: 30 }) }), [
      'guard.means.timed.ports(subject=guard.means.subject.probe,failures=30,window=600s,ban=3600s)',
    ])
  })

  test('a source in short', () => {
    assert.equal(
      sourceSummary(texts, source({ ban_seconds: PERMANENT_SECONDS, scope: 'all' })),
      'guard.sourceSummary(failures=5,window=600s,ban=guard.permanent,scope=guard.scope.all)',
    )
  })
})

describe('the source dialog', () => {
  test('round trip', () => {
    const draft = sourceDraft(source({ window_seconds: 2 * HOUR, ban_seconds: DAY }))
    assert.deepEqual(
      { window: draft.window, windowUnit: draft.windowUnit, ban: draft.ban, banUnit: draft.banUnit, permanent: draft.permanent },
      { window: '2', windowUnit: 'hour', ban: '1', banUnit: 'day', permanent: false },
    )
    assert.deepEqual(buildSource(draft), { source: source({ window_seconds: 2 * HOUR, ban_seconds: DAY }), errors: null })
  })

  test('permanent', () => {
    const draft = sourceDraft(source({ ban_seconds: PERMANENT_SECONDS }))
    assert.equal(draft.permanent, true)
    // The time field holds a sensible value should "permanent" be unticked.
    assert.equal(draft.ban, '1')
    assert.equal(buildSource(draft).source?.ban_seconds, PERMANENT_SECONDS)
    assert.equal(buildSource({ ...draft, ban: 'junk' }).source?.ban_seconds, PERMANENT_SECONDS)
  })

  test('limits', () => {
    const draft = sourceDraft(source())
    const refused = buildSource({ ...draft, failures: '1', window: '25', windowUnit: 'hour', ban: '30', banUnit: 'second' })
    assert.equal(refused.source, null)
    assert.deepEqual(refused.errors, {
      failures: { min: 2, max: 100 },
      window: { min: 60, max: DAY },
      ban: { min: 60, max: PERMANENT_SECONDS },
    })
    assert.deepEqual(Object.keys(buildSource({ ...draft, failures: '2.5' }).errors ?? {}), ['failures'])
    assert.equal(buildSource({ ...draft, failures: '100', window: '1', windowUnit: 'day' }).errors, null)
  })

  test('the request keeps the other source and the switch', () => {
    const view = { enabled: true, ssh: source(), panel: source({ max_failures: 7 }) }
    const next = settingsWith(view, { ssh: source({ scope: 'all' }) })
    assert.deepEqual(next, { enabled: true, ssh: source({ scope: 'all' }), panel: source({ max_failures: 7 }) })
    assert.deepEqual(settingsWith(view, { enabled: false }).panel, source({ max_failures: 7 }))
    // A copy: changing it leaves the view alone.
    next.panel.max_failures = 9
    assert.equal(view.panel.max_failures, 7)
  })

  test('a source never set gets the defaults', () => {
    assert.deepEqual(sourceOrDefault({ enabled: false, max_failures: 0, window_seconds: 0, ban_seconds: 0, scope: '' as never }), source())
    assert.deepEqual(sourceOrDefault(source({ max_failures: 9 })), source({ max_failures: 9 }))
  })
})

test('harsh source settings', () => {
  assert.equal(harshSource(source()), false)
  assert.equal(harshSource(source({ max_failures: 3 })), true)
  assert.equal(harshSource(source({ ban_seconds: PERMANENT_SECONDS })), true)
  assert.equal(harshSource(source({ scope: 'all' })), true)
  assert.equal(harshSource(source({ max_failures: 4, ban_seconds: 7 * DAY })), false)
})

test('the guard state', () => {
  const base = { configured: true, enabled: true, running: true, systemd: true, active: true, daemon: { table: true } as never }
  assert.equal(guardHealth(base), 'running')
  assert.equal(guardHealth({ ...base, configured: false }), 'unconfigured')
  assert.equal(guardHealth({ ...base, enabled: false }), 'off')
  assert.equal(guardHealth({ ...base, active: false }), 'down')
  assert.equal(guardHealth({ ...base, systemd: false, active: false }), 'running')
  assert.equal(guardHealth({ ...base, daemon: { table: false } as never }), 'down')
  assert.equal(guardHealth({ ...base, running: false, daemon: undefined }), 'down')
})

describe('the probe source and the tuning', () => {
  test('defaults', () => {
    assert.equal(sourceOrDefault(undefined, 'probe').max_failures, 20)
    assert.equal(sourceOrDefault(undefined).max_failures, 5)
    assert.deepEqual(tuningOrDefault(undefined), DEFAULT_TUNING)
    assert.deepEqual(DEFAULT_TUNING, { max_escalated_seconds: 7 * DAY, forget_seconds: 7 * DAY, history_days: 30, exempt_seconds: 30 * MIN, admin_probe_days: 7 })
    // 0 days is off, not the default.
    assert.equal(tuningOrDefault({ ...DEFAULT_TUNING, admin_probe_days: 0 }).admin_probe_days, 0)
  })

  test('settingsWith keeps the probe source and the tuning', () => {
    const view = { enabled: true, ssh: source(), panel: source(), probe: source({ max_failures: 30 }), tuning: { ...DEFAULT_TUNING, history_days: 7 } }
    const out = settingsWith(view, { enabled: false })
    assert.equal(out.probe?.max_failures, 30)
    assert.equal(out.tuning?.history_days, 7)
    assert.equal(settingsWith(view, { tuning: DEFAULT_TUNING }).tuning?.history_days, 30)
    assert.equal(settingsWith({ enabled: true, ssh: source(), panel: source() }, {}).probe, undefined)
  })

  test('the advanced dialog round trip and limits', () => {
    const draft = tuningDraft(DEFAULT_TUNING)
    assert.deepEqual(draft, {
      escalated: '7', escalatedUnit: 'day', escalatedPermanent: false,
      forget: '7', forgetUnit: 'day', history: '30', exempt: '30', exemptUnit: 'minute', adminDays: '7',
    })
    assert.deepEqual(buildTuning(draft).tuning, DEFAULT_TUNING)
    const permanent = buildTuning({ ...draft, escalatedPermanent: true })
    assert.equal(permanent.tuning?.max_escalated_seconds, PERMANENT_SECONDS)
    assert.equal(tuningDraft(permanent.tuning!).escalatedPermanent, true)
    const bad = buildTuning({ ...draft, escalated: '30', escalatedUnit: 'minute', forget: '91', history: '0', exempt: '25', exemptUnit: 'hour', adminDays: '91' })
    assert.equal(bad.tuning, null)
    assert.deepEqual(Object.keys(bad.errors ?? {}).sort(), ['adminDays', 'escalated', 'exempt', 'forget', 'history'])
    // The exemption is at least two minutes; 0 days of administrators' addresses is off.
    assert.equal(buildTuning({ ...draft, exempt: '1', exemptUnit: 'minute' }).tuning, null)
    assert.equal(buildTuning({ ...draft, adminDays: '0' }).tuning?.admin_probe_days, 0)
  })
})
