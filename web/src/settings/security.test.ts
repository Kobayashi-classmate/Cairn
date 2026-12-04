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
  cleanEntries,
  defaultDraft,
  draftFor,
  draftValue,
  fieldErrorMessage,
  formatList,
  formatSettingValue,
  optionWarning,
  groupSettings,
  groupTitle,
  joinDuration,
  optionLabel,
  rangeHint,
  resetChanges,
  sameValue,
  serverFieldErrors,
  settingLabel,
  splitDuration,
  type SecurityDraft,
  type SecuritySetting,
  type SecurityTexts,
  standingWarning,
  weakerThanDefault,
  weakerWarning,
  zeroHint,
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
  'settings.security.items.trusted_proxies.label': 'Trusted proxies',
  'settings.security.items.unentered_response.optionWarnings.close': 'Closing may confuse monitors.',
  'settings.security.invalid.item': '“{item}” is not an address or a network.',
  'settings.security.invalid.tooWide': '“{item}” is too wide.',
  'settings.security.invalid.count': 'At most {max} entries.',
  'settings.security.invalid.list': 'Enter a list of entries.',
  'settings.security.list.none': 'None',
  'settings.security.list.one': '1 entry: {entries}',
  'settings.security.list.many': '{count} entries: {entries}',
  'settings.security.list.more': '{entries} and {more} more',
  'audit.detail.securityChange': '{name}: {from} → {to}',
  'audit.detail.securityReset': '{name}: back to the default ({to})',
  'common.status.on': 'On',
  'common.status.off': 'Off',
  'settings.security.zero': '0: {meaning}.',
  'settings.security.weaker': '{name} is weaker than the default ({value}).',
  'settings.security.items.tls_min_version.optionWarnings.1.3': 'old clients cannot connect',
  'settings.security.items.token_max_days.zero': 'no limit',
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
    assert.deepEqual(draftFor(idle), { text: '2', unit: 'hour', flag: false, option: '', entries: [], reset: false })
    assert.deepEqual(draftFor(stepUp, 90), { text: '90', unit: 'second', flag: false, option: '', entries: [], reset: false })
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

const proxies = setting({
  name: 'trusted_proxies',
  group: 'proxy',
  kind: 'list',
  value: ['127.0.0.1'],
  default: [],
  min: null,
  max: null,
  maxItems: 3,
})

describe('lists', () => {
  test('take the entries as typed: trimmed, without empty ones and duplicates, in order', () => {
    assert.deepEqual(cleanEntries([' 10.0.0.0/8 ', '', '127.0.0.1', '10.0.0.0/8', '  ']), ['10.0.0.0/8', '127.0.0.1'])
    const draft = draftFor(proxies)
    assert.deepEqual(draft.entries, ['127.0.0.1'])
    assert.notEqual(draft.entries, proxies.value, 'the draft has its own copy')
    assert.deepEqual(draftValue(proxies, { ...draft, entries: ['::1', ' ::1 ', '127.0.0.1'] }), { value: ['::1', '127.0.0.1'], error: null })
    assert.deepEqual(defaultDraft(proxies).entries, [])
  })

  test('are checked for their length only; the server checks each entry', () => {
    assert.equal(checkValue(proxies, ['a', 'b', 'c']), null)
    assert.deepEqual(checkValue(proxies, ['a', 'b', 'c', 'd']), { rule: 'count', max: 3 })
    assert.deepEqual(checkValue(proxies, 'a'), { rule: 'type' })
    assert.equal(checkValue({ ...proxies, maxItems: undefined }, ['a', 'b', 'c', 'd']), null)
  })

  test('compare entry by entry', () => {
    assert.equal(sameValue(['a', 'b'], ['a', 'b']), true)
    assert.equal(sameValue(['a', 'b'], ['b', 'a']), false)
    assert.equal(sameValue([], []), true)
    assert.equal(sameValue([], ''), false)
    assert.equal(canReset({ ...proxies, changed: true }), true)
    assert.equal(canReset({ ...proxies, value: [], changed: true }), false)
    // Unchanged entries send nothing; another order is a change.
    assert.deepEqual(buildChanges([proxies], drafts([proxies, { entries: [' 127.0.0.1', '127.0.0.1'] }])).changes, {})
    assert.deepEqual(buildChanges([proxies], drafts([proxies, { entries: ['::1', '127.0.0.1'] }])).changes, {
      [proxies.key]: ['::1', '127.0.0.1'],
    })
    assert.deepEqual(buildChanges([proxies], drafts([proxies, { entries: [] }])).changes, { [proxies.key]: [] })
    assert.deepEqual(buildChanges([proxies], drafts([proxies, { entries: ['a', 'b', 'c', 'd'] }])).errors, {
      [proxies.key]: { rule: 'count', max: 3 },
    })
  })

  test('show the count and the first entries', () => {
    assert.equal(formatList(texts, []), 'None')
    assert.equal(formatList(texts, ['10.0.0.0/8']), '1 entry: 10.0.0.0/8')
    assert.equal(formatList(texts, ['a', 'b', 'c']), '3 entries: a, b, c')
    assert.equal(formatList(texts, ['a', 'b', 'c', 'd', 'e']), '5 entries: a, b, c and 2 more')
    assert.equal(formatSettingValue(texts, proxies, ['127.0.0.1', '::1']), '2 entries: 127.0.0.1, ::1')
    assert.equal(formatSettingValue(texts, proxies, 'not a list'), 'None')
  })

  test('name the refused entry of the server', () => {
    const item = serverFieldErrors('settings.security_invalid', { key: proxies.key, rule: 'item', item: 'proxy.example' })
    assert.deepEqual(item, [{ key: proxies.key, error: { rule: 'item', item: 'proxy.example' } }])
    assert.equal(fieldErrorMessage(texts, proxies, item[0]!.error), '“proxy.example” is not an address or a network.')
    const wide = serverFieldErrors('settings.security_invalid', { key: proxies.key, rule: 'too_wide', item: '0.0.0.0/0', max: 0 })
    assert.equal(fieldErrorMessage(texts, proxies, wide[0]!.error), '“0.0.0.0/0” is too wide.')
    const count = serverFieldErrors('settings.security_invalid', { key: proxies.key, rule: 'count', max: 64, item: '' })
    assert.deepEqual(count[0]!.error, { rule: 'count', max: 64 })
    assert.equal(fieldErrorMessage(texts, proxies, count[0]!.error), 'At most 64 entries.')
    assert.equal(fieldErrorMessage(texts, proxies, { rule: 'type' }), 'Enter a list of entries.')
    assert.equal(fieldErrorMessage(texts, idle, { rule: 'type' }), 'Enter a whole number.')
  })

  test('read in the audit log', () => {
    const params = {
      changes: [
        { key: proxies.key, kind: 'list', old: [], new: ['127.0.0.1', '10.0.0.0/8'], reset: false },
        { key: proxies.key, kind: 'list', old: ['a', 'b', 'c', 'd'], new: [], reset: true },
      ],
    }
    assert.deepEqual(auditSecurityDetails(texts, params), [
      'Trusted proxies: None → 2 entries: 127.0.0.1, 10.0.0.0/8',
      'Trusted proxies: back to the default (None)',
    ])
  })
})

describe('option warnings', () => {
  test('go with the chosen option only, when the page has one', () => {
    assert.equal(optionWarning(texts, answer, 'close'), 'Closing may confuse monitors.')
    assert.equal(optionWarning(texts, answer, 'nginx'), '')
    assert.equal(optionWarning(texts, idle, 7200), '')
  })
})

describe('counts whose 0 means something', () => {
  const maxDays = setting({ name: 'token_max_days', group: 'tokens', kind: 'int', value: 0, default: 0, min: 0, max: 3650, zero: true })
  const grace = setting({ name: 'require_2fa_grace_days', group: 'accounts', kind: 'int', value: 0, default: 7, min: 0, max: 30 })

  test('0 is said in words, other numbers as numbers', () => {
    assert.equal(formatSettingValue(texts, maxDays, 0), 'no limit')
    assert.equal(formatSettingValue(texts, maxDays, 90), '90')
    // Without the flag, 0 is a number.
    assert.equal(formatSettingValue(texts, grace, 0), '0')
  })

  test('the range keeps numbers; the meaning of 0 is a hint of its own', () => {
    assert.equal(rangeHint(texts, maxDays), 'From 0 to 3650.')
    assert.equal(zeroHint(texts, maxDays), '0: no limit.')
    assert.equal(zeroHint(texts, grace), '')
    // A setting newer than the page's texts: no hint, the number.
    const unknown = { ...maxDays, name: 'newer' }
    assert.equal(zeroHint(texts, unknown), '')
    assert.equal(formatSettingValue(texts, unknown, 0), '0')
  })

  test('audit entries say it too', () => {
    const tags = auditSecurityDetails(texts, {
      changes: [{ key: 'security.token_max_days', kind: 'int', old: 0, new: 90, reset: false }],
    })
    assert.deepEqual(tags, ['token_max_days: no limit → 90'])
  })
})

describe('values weaker than the default', () => {
  const free = setting({ name: 'signin_free_failures', group: 'signin', kind: 'int', value: 5, default: 5, min: 3, max: 10, stricter: 'lower' })
  const wait = setting({ name: 'signin_lock_max_user', group: 'signin', value: 900, default: 900, min: 300, max: DAY, stricter: 'higher' })
  const offered = setting({ name: 'token_default_days', group: 'tokens', kind: 'int', value: 30, default: 30, min: 0, max: 3650, zero: true, stricter: 'lower' })
  const idleDays = setting({ name: 'token_idle_days', group: 'tokens', kind: 'int', value: 0, default: 0, min: 0, max: 3650, zero: true, stricter: 'lower' })
  const plain = setting({ name: 'other', kind: 'int', value: 1, default: 1, min: 0, max: 9 })

  test('by the direction; 0 of a zero setting that is stricter lower is the weakest', () => {
    assert.equal(weakerThanDefault(free, 6), true)
    assert.equal(weakerThanDefault(free, 4), false)
    assert.equal(weakerThanDefault(free, 5), false)
    assert.equal(weakerThanDefault(wait, 300), true)
    assert.equal(weakerThanDefault(wait, 3600), false)
    assert.equal(weakerThanDefault(offered, 0), true)
    assert.equal(weakerThanDefault(offered, 90), true)
    assert.equal(weakerThanDefault(offered, 7), false)
    assert.equal(weakerThanDefault(idleDays, 30), false)
    assert.equal(weakerThanDefault(plain, 9), false)
  })

  test('a standing notice names the setting and its default', () => {
    assert.equal(weakerWarning(texts, free, 10), 'signin_free_failures is weaker than the default (5).')
    assert.equal(weakerWarning(texts, free, 3), '')
    assert.equal(standingWarning(texts, wait, 300), 'signin_lock_max_user is weaker than the default (15 minutes).')
    assert.equal(standingWarning(texts, wait, 900), '')
  })
})

describe('an option warning and a weaker number in one group', () => {
  test('neither hides the other', () => {
    const tls = setting({ name: 'tls_min_version', group: 'access', kind: 'enum', value: '1.3', default: '1.2', min: null, max: null, options: ['1.2', '1.3'] })
    const free = setting({ name: 'signin_free_failures', group: 'access', kind: 'int', value: 8, default: 5, min: 3, max: 10, stricter: 'lower' })
    const shown = [tls, free].map((item) => standingWarning(texts, item, item.value)).filter((text) => text !== '')
    assert.deepEqual(shown, ['old clients cannot connect', 'signin_free_failures is weaker than the default (5).'])
    assert.equal(weakerThanDefault(tls, '1.3'), false)
  })
})
