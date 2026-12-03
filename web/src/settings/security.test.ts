// SPDX-License-Identifier: AGPL-3.0-only
//
// The security settings page's logic (security.ts), run by `npm test`
// with Node's test runner: durations and their units, the page's own
// check, the request body, and the messages for refused values.
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import {
  auditSecurityDetails,
  bestUnit,
  buildChanges,
  canReset,
  checkValue,
  defaultDraft,
  draftFor,
  draftValue,
  fieldErrorMessage,
  formatSettingValue,
  groupSettings,
  groupTitle,
  joinDuration,
  optionLabel,
  rangeHint,
  resetChanges,
  serverFieldErrors,
  settingLabel,
  splitDuration,
  type SecurityDraft,
  type SecuritySetting,
  type SecurityTexts,
} from './security.ts'

const MIN = 60
const HOUR = 3600
const DAY = 86400

function setting(over: Partial<SecuritySetting> & Pick<SecuritySetting, 'name'>): SecuritySetting {
  return {
    key: `security.${over.name}`,
    group: 'sessions',
    kind: 'duration',
    value: 0,
    default: 0,
    min: 0,
    max: 0,
    options: null,
    changed: false,
    ...over,
  }
}

const idle = setting({ name: 'session_idle', value: 2 * HOUR, default: 2 * HOUR, min: 5 * MIN, max: DAY })
const absolute = setting({ name: 'session_absolute', value: 12 * HOUR, default: 12 * HOUR, min: HOUR, max: 7 * DAY })
const stepUp = setting({ name: 'step_up_window', value: 10 * MIN, default: 10 * MIN, min: MIN, max: HOUR })
const attempts = setting({ name: 'login_attempts', group: 'signin', kind: 'int', value: 5, default: 5, min: 3, max: 20 })
const strict = setting({ name: 'require_2fa', group: 'signin', kind: 'bool', value: false, default: false, min: null, max: null })
const answer = setting({
  name: 'unentered_response',
  group: 'entry',
  kind: 'enum',
  value: 'nginx',
  default: 'nginx',
  min: null,
  max: null,
  options: ['nginx', 'plain', 'close'],
})

// English texts of the keys the logic uses, with vue-i18n's {name}
// placeholders.
const MESSAGES: Record<string, string> = {
  'settings.security.items.session_idle.label': 'Idle timeout',
  'settings.security.items.session_idle.conflict': 'Cannot be longer than “{other}”.',
  'settings.security.items.session_absolute.label': 'Longest sign-in',
  'settings.security.items.unentered_response.options.nginx': 'Like nginx',
  'settings.security.groups.sessions': 'Sign-in and sessions',
  'settings.security.range': 'From {min} to {max}.',
  'settings.security.default': 'Default: {value}.',
  'settings.security.invalid.type': 'Enter a whole number.',
  'settings.security.invalid.range': 'Enter a value from {min} to {max}.',
  'settings.security.invalid.outOfRange': 'Out of range.',
  'settings.security.invalid.option': 'Choose one of the listed options.',
  'settings.security.invalid.unknown': 'Unknown setting.',
  'settings.security.invalid.conflict': 'Does not go with “{other}”.',
  'audit.detail.securityChange': '{name}: {from} → {to}',
  'audit.detail.securityReset': '{name}: back to the default ({to})',
  'common.status.on': 'On',
  'common.status.off': 'Off',
}

const UNIT_NAMES: [number, string][] = [
  [DAY, 'day'],
  [HOUR, 'hour'],
  [MIN, 'minute'],
  [1, 'second'],
]

const texts: SecurityTexts = {
  t: (key, params = {}) =>
    (MESSAGES[key] ?? key).replace(/\{(\w+)\}/g, (_, name: string) => String(params[name] ?? `{${name}}`)),
  te: (key) => key in MESSAGES,
  // "2 hours", "1 day 30 minutes": enough to tell the units apart.
  duration: (seconds) => {
    const parts: string[] = []
    let rest = seconds
    for (const [size, unit] of UNIT_NAMES) {
      const amount = Math.floor(rest / size)
      rest -= amount * size
      if (amount > 0) parts.push(`${amount} ${unit}${amount === 1 ? '' : 's'}`)
    }
    return parts.join(' ') || '0 seconds'
  },
  number: (value) => String(value),
}

function drafts(...entries: [SecuritySetting, Partial<SecurityDraft>][]): Record<string, SecurityDraft> {
  return Object.fromEntries(entries.map(([item, change]) => [item.key, { ...draftFor(item), ...change }]))
}

describe('durations', () => {
  test('are shown in the largest unit that divides them evenly', () => {
    assert.equal(bestUnit(2 * HOUR), 'hour')
    assert.equal(bestUnit(12 * HOUR), 'hour')
    assert.equal(bestUnit(10 * MIN), 'minute')
    assert.equal(bestUnit(7 * DAY), 'day')
    assert.equal(bestUnit(90 * MIN), 'minute')
    assert.equal(bestUnit(90), 'second')
    assert.equal(bestUnit(0), 'second')
    assert.deepEqual(splitDuration(2 * HOUR), { amount: 2, unit: 'hour' })
    assert.deepEqual(splitDuration(DAY), { amount: 1, unit: 'day' })
    assert.deepEqual(splitDuration(5 * MIN), { amount: 5, unit: 'minute' })
  })

  test('are entered as a whole amount of a unit', () => {
    assert.equal(joinDuration('30', 'minute'), 30 * MIN)
    assert.equal(joinDuration(' 2 ', 'hour'), 2 * HOUR)
    assert.equal(joinDuration('7', 'day'), 7 * DAY)
    assert.equal(joinDuration('45', 'second'), 45)
    for (const text of ['', ' ', '1.5', '2e3', 'abc', '0x10', '1 000']) {
      assert.equal(joinDuration(text, 'minute'), null, text)
    }
  })

  test('make a field that holds the value in its best unit', () => {
    assert.deepEqual(draftFor(idle), { text: '2', unit: 'hour', flag: false, option: '', reset: false })
    assert.deepEqual(draftFor(stepUp, 90), { text: '90', unit: 'second', flag: false, option: '', reset: false })
    assert.equal(defaultDraft(absolute).reset, true)
    assert.equal(defaultDraft(absolute).text, '12')
  })
})

describe('the page checks a field', () => {
  test('against the bounds of a duration', () => {
    assert.deepEqual(draftValue(idle, { ...draftFor(idle), text: '30', unit: 'minute' }), { value: 30 * MIN, error: null })
    assert.deepEqual(draftValue(idle, { ...draftFor(idle), text: '4', unit: 'minute' }), {
      value: null,
      error: { rule: 'range', min: 5 * MIN, max: DAY },
    })
    assert.deepEqual(draftValue(idle, { ...draftFor(idle), text: '2', unit: 'day' }).error, { rule: 'range', min: 5 * MIN, max: DAY })
    assert.deepEqual(draftValue(idle, { ...draftFor(idle), text: '1', unit: 'day' }).value, DAY)
    assert.deepEqual(draftValue(idle, { ...draftFor(idle), text: 'half' }).error, { rule: 'type' })
    assert.deepEqual(draftValue(idle, { ...draftFor(idle), text: '-5', unit: 'minute' }).error?.rule, 'range')
  })

  test('for the other kinds', () => {
    assert.equal(draftValue(attempts, { ...draftFor(attempts), text: '10' }).value, 10)
    assert.deepEqual(draftValue(attempts, { ...draftFor(attempts), text: '2' }).error, { rule: 'range', min: 3, max: 20 })
    assert.deepEqual(draftValue(attempts, { ...draftFor(attempts), text: '' }).error, { rule: 'type' })
    assert.equal(draftValue(strict, { ...draftFor(strict), flag: true }).value, true)
    assert.equal(draftValue(answer, { ...draftFor(answer), option: 'close' }).value, 'close')
    assert.deepEqual(draftValue(answer, { ...draftFor(answer), option: 'teapot' }).error, { rule: 'option' })
    assert.deepEqual(checkValue(strict, 'on'), { rule: 'type' })
  })
})

describe('the request body', () => {
  test('carries only what changed', () => {
    const items = [idle, absolute, stepUp]
    assert.deepEqual(buildChanges(items, drafts([idle, {}], [absolute, {}], [stepUp, {}])), { changes: {}, errors: {} })
    assert.deepEqual(buildChanges(items, drafts([idle, { text: '30', unit: 'minute' }], [absolute, {}], [stepUp, {}])), {
      changes: { 'security.session_idle': 30 * MIN },
      errors: {},
    })
    // The same value in another unit is no change.
    assert.deepEqual(buildChanges(items, drafts([idle, { text: '120', unit: 'minute' }])).changes, {})
  })

  test('carries settings that must change together in one request', () => {
    const body = buildChanges(
      [idle, absolute],
      drafts([idle, { text: '20', unit: 'hour' }], [absolute, { text: '1', unit: 'day' }]),
    )
    assert.deepEqual(body.changes, { 'security.session_idle': 20 * HOUR, 'security.session_absolute': DAY })
  })

  test('asks for the default with null, only for a setting an administrator set', () => {
    const set = { ...absolute, value: 2 * DAY, changed: true }
    const items = [idle, set]
    assert.deepEqual(buildChanges(items, { [idle.key]: defaultDraft(idle), [set.key]: defaultDraft(set) }).changes, {
      'security.session_absolute': null,
    })
    // Set to the default by hand: "use the default" makes it follow the default again.
    const pinned = { ...stepUp, changed: true }
    assert.deepEqual(buildChanges([pinned], { [pinned.key]: defaultDraft(pinned) }).changes, { 'security.step_up_window': null })
    assert.deepEqual(resetChanges([idle, set, pinned]), { 'security.session_absolute': null, 'security.step_up_window': null })
  })

  test('is not sent while a field is refused', () => {
    const body = buildChanges([idle, stepUp], drafts([idle, { text: '1', unit: 'minute' }], [stepUp, { text: '20', unit: 'minute' }]))
    assert.deepEqual(body.errors, { 'security.session_idle': { rule: 'range', min: 5 * MIN, max: DAY } })
    assert.deepEqual(body.changes, { 'security.step_up_window': 20 * MIN })
  })

  test('offers a reset only for a setting set to something else than its default', () => {
    assert.equal(canReset(idle), false)
    assert.equal(canReset({ ...idle, changed: true }), false)
    assert.equal(canReset({ ...idle, changed: true, value: 30 * MIN }), true)
  })
})

describe('server errors', () => {
  // The server's params: the full key, the short name, the rule, min and
  // max (seconds; 0 outside a range error), other (the full key, "" outside
  // a conflict).
  const invalid = (over: Record<string, unknown>) => ({ name: 'session_idle', min: 0, max: 0, other: '', ...over })

  test('are mapped to the field they name', () => {
    assert.deepEqual(serverFieldErrors('settings.security_invalid', invalid({ key: idle.key, rule: 'range', min: 300, max: 86400 })), [
      { key: idle.key, error: { rule: 'range', min: 300, max: 86400 } },
    ])
    assert.deepEqual(serverFieldErrors('settings.security_invalid', invalid({ key: 'security.x', rule: 'surprise' })), [
      { key: 'security.x', error: { rule: 'type' } },
    ])
    assert.deepEqual(serverFieldErrors('settings.security_invalid', invalid({ key: idle.key, rule: 'type', min: null, max: null })), [
      { key: idle.key, error: { rule: 'type' } },
    ])
    assert.deepEqual(serverFieldErrors('settings.security_invalid', { rule: 'range' }), [])
    assert.deepEqual(serverFieldErrors('validation.invalid', { field: 'values' }), [])
    assert.deepEqual(serverFieldErrors('settings.security_invalid', undefined), [])
  })

  test('of a conflict mark both settings, each naming the other', () => {
    const fields = serverFieldErrors('settings.security_invalid', invalid({ key: idle.key, rule: 'conflict', other: absolute.key }))
    assert.deepEqual(fields, [
      { key: idle.key, error: { rule: 'conflict', other: absolute.key } },
      { key: absolute.key, error: { rule: 'conflict', other: idle.key } },
    ])
    const items = [idle, absolute]
    assert.deepEqual(
      fields.map((f) => fieldErrorMessage(texts, items.find((i) => i.key === f.key), f.error, items)),
      ['Cannot be longer than “Longest sign-in”.', 'Does not go with “Idle timeout”.'],
    )
    // Without the other key: only the one named.
    assert.deepEqual(serverFieldErrors('settings.security_invalid', invalid({ key: idle.key, rule: 'conflict' })), [
      { key: idle.key, error: { rule: 'conflict' } },
    ])
  })

  test('read the same as the page’s own messages', () => {
    const items = [idle, absolute, stepUp, attempts]
    const own = draftValue(idle, { ...draftFor(idle), text: '1', unit: 'minute' }).error!
    const server = serverFieldErrors('settings.security_invalid', invalid({ key: idle.key, rule: 'range', min: 300, max: 86400 }))[0]!.error
    assert.equal(fieldErrorMessage(texts, idle, own, items), 'Enter a value from 5 minutes to 1 day.')
    assert.equal(fieldErrorMessage(texts, idle, server, items), fieldErrorMessage(texts, idle, own, items))
    assert.equal(fieldErrorMessage(texts, attempts, { rule: 'range', min: 3, max: 20 }, items), 'Enter a value from 3 to 20.')
    assert.equal(fieldErrorMessage(texts, idle, { rule: 'range' }, items), 'Out of range.')
    assert.equal(fieldErrorMessage(texts, idle, { rule: 'type' }, items), 'Enter a whole number.')
    assert.equal(fieldErrorMessage(texts, answer, { rule: 'option' }, items), 'Choose one of the listed options.')
    assert.equal(fieldErrorMessage(texts, undefined, { rule: 'unknown' }, items), 'Unknown setting.')
  })

  test('of a conflict name the other setting', () => {
    const items = [idle, absolute, stepUp]
    // A setting with a sentence of its own for the conflict uses it.
    assert.equal(
      fieldErrorMessage(texts, idle, { rule: 'conflict', other: absolute.key }, items),
      'Cannot be longer than “Longest sign-in”.',
    )
    assert.equal(
      fieldErrorMessage(texts, absolute, { rule: 'conflict', other: idle.key }, items),
      'Does not go with “Idle timeout”.',
    )
    // The other one unknown to the page: its raw name.
    assert.equal(
      fieldErrorMessage(texts, stepUp, { rule: 'conflict', other: 'security.newer_one' }, items),
      'Does not go with “newer_one”.',
    )
  })
})

describe('texts', () => {
  test('fall back to the raw name for a setting newer than the page', () => {
    assert.equal(settingLabel(texts, 'session_idle'), 'Idle timeout')
    assert.equal(settingLabel(texts, 'newer_one'), 'newer_one')
    assert.equal(groupTitle(texts, 'sessions'), 'Sign-in and sessions')
    assert.equal(groupTitle(texts, 'later'), 'later')
    assert.equal(optionLabel(texts, 'unentered_response', 'nginx'), 'Like nginx')
    assert.equal(optionLabel(texts, 'unentered_response', 'close'), 'close')
  })

  test('show values and bounds in friendly units', () => {
    assert.equal(rangeHint(texts, idle), 'From 5 minutes to 1 day.')
    assert.equal(rangeHint(texts, absolute), 'From 1 hour to 7 days.')
    assert.equal(rangeHint(texts, attempts), 'From 3 to 20.')
    assert.equal(rangeHint(texts, strict), '')
    assert.equal(formatSettingValue(texts, idle, idle.default), '2 hours')
    assert.equal(formatSettingValue(texts, strict, true), 'On')
    assert.equal(formatSettingValue(texts, answer, 'nginx'), 'Like nginx')
  })
})

describe('groups', () => {
  test('keep the order of the settings', () => {
    const groups = groupSettings([idle, attempts, absolute, answer, strict])
    assert.deepEqual(
      groups.map((g) => [g.group, g.items.map((i) => i.name)]),
      [
        ['sessions', ['session_idle', 'session_absolute']],
        ['signin', ['login_attempts', 'require_2fa']],
        ['entry', ['unentered_response']],
      ],
    )
  })
})

describe('audit entries', () => {
  test('list each change with its values in words', () => {
    const params = {
      changes: [
        { key: idle.key, kind: 'duration', old: 7200, new: 1800, reset: false },
        { key: absolute.key, kind: 'duration', old: 86400, new: 43200, reset: true },
        { key: 'security.newer_one', kind: 'bool', old: false, new: true, reset: false },
        { key: 'security.login_attempts', kind: 'int', old: 5, new: 8, reset: false },
        { key: 'security.unentered_response', kind: 'enum', old: 'plain', new: 'nginx', reset: false },
        // Without a kind: the values as they are.
        { key: stepUp.key, old: 600, new: 900, reset: false },
      ],
    }
    assert.deepEqual(auditSecurityDetails(texts, params), [
      'Idle timeout: 2 hours → 30 minutes',
      'Longest sign-in: back to the default (12 hours)',
      'newer_one: Off → On',
      'login_attempts: 5 → 8',
      'unentered_response: plain → Like nginx',
      'step_up_window: 600 → 900',
    ])
  })

  test('name the setting of a refused change, and skip what they cannot read', () => {
    assert.deepEqual(auditSecurityDetails(texts, { key: idle.key, rule: 'range' }), ['Idle timeout'])
    assert.deepEqual(auditSecurityDetails(texts, {}), [])
    assert.deepEqual(auditSecurityDetails(texts, { changes: [null, 3, { old: 1 }] }), [])
  })
})
