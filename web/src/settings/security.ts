// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's security settings (settings › Security): the shapes the
// server's registry sends (internal/secset), and the logic of the page
// that shows and changes any of them by its kind, so that a new setting
// needs locale strings only. Kept free of imports with effects so that
// `npm test` runs it with Node alone (security.test.ts).

/** What a setting's value is. */
export type SecurityKind = 'int' | 'duration' | 'bool' | 'enum' | 'list'

/** A value: a number (int, duration in seconds), a switch, an option or a list's entries. */
export type SecurityValue = number | boolean | string | string[]

/** One setting as the server describes it (GET /settings/security). */
export interface SecuritySetting {
  /** "security.session_idle". */
  key: string
  /** The key without "security.": names its texts (settings.security.items.<name>). */
  name: string
  /** Where the page shows it (settings.security.groups.<group>). */
  group: string
  kind: SecurityKind
  value: SecurityValue
  default: SecurityValue
  /** Bounds of an int (the number) or a duration (seconds), both included; null otherwise. */
  min: number | null
  max: number | null
  /** The values of an enum; null otherwise. */
  options: string[] | null
  /** The most entries of a list; null otherwise (absent from older servers). */
  maxItems?: number | null
  /** The administrator set it, even if to the default. */
  changed: boolean
  /**
   * 0 means something of its own for this int (no limit, off), said by
   * settings.security.items.<name>.zero; absent from older servers.
   */
  zero?: boolean
  /**
   * The direction in which an int or a duration protects more; absent when
   * neither does (and from older servers). With `zero` and "lower", 0 (no
   * limit, off) is the weakest value of all.
   */
  stricter?: 'higher' | 'lower'
}

/**
 * Where the request for the settings came from, under the trusted-proxy
 * settings as they are after it: the address the panel uses for the
 * caller, the connection's peer, whether a trusted proxy named the
 * address, and whether the request carries forwarding headers the panel
 * did not use (a proxy in front that is not on the list).
 */
export interface SecurityClient {
  address: string
  peer: string
  viaProxy: boolean
  forwarded: boolean
  /** The TLS version of the request's connection ("1.2", "1.3"; absent from older servers). */
  tls?: string
}

/** The settings, in the order the page shows them. */
export interface SecuritySettingsView {
  items: SecuritySetting[]
  client?: SecurityClient
}

/** A change: new values by key, null for "back to the default". */
export type SecurityChanges = Record<string, SecurityValue | null>

/** Why a value is refused (the server's error `settings.security_invalid`). */
export type SecurityRule = 'unknown' | 'type' | 'range' | 'option' | 'conflict' | 'item' | 'too_wide' | 'count'

/** A refused value, from the server or the page's own check. */
export interface SecurityFieldError {
  rule: SecurityRule
  min?: number
  /** The upper bound of a range, or the most entries of a list (count). */
  max?: number
  /** The key of the setting a conflicting value does not go with. */
  other?: string
  /** The refused entry of a list (item, too_wide). */
  item?: string
}

/** The server's error code for a refused value. */
export const SECURITY_INVALID = 'settings.security_invalid'

// Durations ------------------------------------------------------------

export type DurationUnit = 'second' | 'minute' | 'hour' | 'day'

/** The units a duration is entered in, largest first. */
export const DURATION_UNITS: readonly { unit: DurationUnit; seconds: number }[] = [
  { unit: 'day', seconds: 86400 },
  { unit: 'hour', seconds: 3600 },
  { unit: 'minute', seconds: 60 },
  { unit: 'second', seconds: 1 },
]

export function unitSeconds(unit: DurationUnit): number {
  return DURATION_UNITS.find((u) => u.unit === unit)?.seconds ?? 1
}

/** The largest unit that divides the duration evenly (seconds for 0). */
export function bestUnit(seconds: number): DurationUnit {
  if (!Number.isInteger(seconds) || seconds <= 0) return 'second'
  return DURATION_UNITS.find((u) => seconds % u.seconds === 0)?.unit ?? 'second'
}

/** A duration as an amount of its best unit: 7200 → 2 hours. */
export function splitDuration(seconds: number): { amount: number; unit: DurationUnit } {
  const unit = bestUnit(seconds)
  return { amount: seconds / unitSeconds(unit), unit }
}

/**
 * The whole number typed into a field, or null when it is not one ("",
 * "1.5", "2e3", "abc"). Leading and trailing spaces are allowed.
 */
export function parseWhole(text: string): number | null {
  const trimmed = text.trim()
  if (!/^-?\d{1,15}$/.test(trimmed)) return null
  return Number(trimmed)
}

/** A whole amount of a unit in seconds, or null when the amount is not a whole number. */
export function joinDuration(text: string, unit: DurationUnit): number | null {
  const amount = parseWhole(text)
  return amount === null ? null : amount * unitSeconds(unit)
}

// Editing --------------------------------------------------------------

/**
 * What a form field holds for one setting. Only the part for its kind is
 * used: `text` (and `unit`) for int and duration, `flag` for bool,
 * `option` for enum, `entries` for list. `reset` asks for the default as
 * such (the setting then follows the default, also a later one).
 */
export interface SecurityDraft {
  text: string
  unit: DurationUnit
  flag: boolean
  option: string
  entries: string[]
  reset: boolean
}

/**
 * A list's entries as typed: trimmed, empty ones dropped, duplicates
 * dropped with the first kept, the order kept. The server checks each
 * entry and writes it in its canonical form.
 */
export function cleanEntries(entries: readonly string[]): string[] {
  const out: string[] = []
  for (const raw of entries) {
    const entry = raw.trim()
    if (entry !== '' && !out.includes(entry)) out.push(entry)
  }
  return out
}

/** Whether two values are the same (lists entry by entry, in order). */
export function sameValue(a: SecurityValue | null | undefined, b: SecurityValue | null | undefined): boolean {
  if (Array.isArray(a) || Array.isArray(b)) {
    return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((entry, i) => entry === b[i])
  }
  return a === b
}

/** The field's content for a value of the setting. */
export function draftFor(item: SecuritySetting, value: SecurityValue = item.value, reset = false): SecurityDraft {
  const draft: SecurityDraft = { text: '', unit: 'second', flag: false, option: '', entries: [], reset }
  switch (item.kind) {
    case 'duration': {
      const { amount, unit } = splitDuration(Number(value))
      draft.text = String(amount)
      draft.unit = unit
      break
    }
    case 'int':
      draft.text = String(value)
      break
    case 'bool':
      draft.flag = value === true
      break
    case 'enum':
      draft.option = String(value)
      break
    case 'list':
      draft.entries = Array.isArray(value) ? [...value] : []
      break
  }
  return draft
}

/** The field's content set back to the default. */
export function defaultDraft(item: SecuritySetting): SecurityDraft {
  return draftFor(item, item.default, true)
}

/** Why a value does not fit the setting's own definition, or null. */
export function checkValue(item: SecuritySetting, value: SecurityValue): SecurityFieldError | null {
  switch (item.kind) {
    case 'int':
    case 'duration':
      if (typeof value !== 'number' || !Number.isInteger(value)) return { rule: 'type' }
      if ((item.min !== null && value < item.min) || (item.max !== null && value > item.max)) {
        return { rule: 'range', min: item.min ?? undefined, max: item.max ?? undefined }
      }
      return null
    case 'bool':
      return typeof value === 'boolean' ? null : { rule: 'type' }
    case 'enum':
      return typeof value === 'string' && (item.options ?? []).includes(value) ? null : { rule: 'option' }
    case 'list': {
      if (!Array.isArray(value) || !value.every((entry) => typeof entry === 'string')) return { rule: 'type' }
      const max = item.maxItems ?? null
      return max !== null && value.length > max ? { rule: 'count', max } : null
    }
  }
  return { rule: 'unknown' }
}

/** The value a field holds, checked against the setting's range or options. */
export function draftValue(
  item: SecuritySetting,
  draft: SecurityDraft,
): { value: SecurityValue; error: null } | { value: null; error: SecurityFieldError } {
  let value: SecurityValue | null
  switch (item.kind) {
    case 'duration':
      value = joinDuration(draft.text, draft.unit)
      break
    case 'int':
      value = parseWhole(draft.text)
      break
    case 'bool':
      value = draft.flag
      break
    case 'enum':
      value = draft.option
      break
    case 'list':
      value = cleanEntries(draft.entries)
      break
    default:
      return { value: null, error: { rule: 'unknown' } }
  }
  if (value === null) return { value: null, error: { rule: 'type' } }
  const error = checkValue(item, value)
  return error ? { value: null, error } : { value, error: null }
}

/** Whether the setting holds something else than its default. */
export function differsFromDefault(item: SecuritySetting): boolean {
  return !sameValue(item.value, item.default)
}

/** Whether the page offers "Reset to default" for the setting. */
export function canReset(item: SecuritySetting): boolean {
  return item.changed && differsFromDefault(item)
}

/**
 * The request body for a form over some settings: only what changed, null
 * for a setting asked back to its default (when the administrator had set
 * it; one that follows the default already is left out), and the fields
 * that do not pass the page's check, by key. Nothing is to be sent while
 * `errors` has entries.
 */
export function buildChanges(
  items: readonly SecuritySetting[],
  drafts: Readonly<Record<string, SecurityDraft>>,
): { changes: SecurityChanges; errors: Record<string, SecurityFieldError> } {
  const changes: SecurityChanges = {}
  const errors: Record<string, SecurityFieldError> = {}
  for (const item of items) {
    const draft = drafts[item.key]
    if (!draft) continue
    if (draft.reset) {
      if (item.changed) changes[item.key] = null
      continue
    }
    const checked = draftValue(item, draft)
    if (checked.error) {
      errors[item.key] = checked.error
      continue
    }
    if (!sameValue(checked.value, item.value)) changes[item.key] = checked.value
  }
  return { changes, errors }
}

/** The body that puts every setting of a list back to its default. */
export function resetChanges(items: readonly SecuritySetting[]): SecurityChanges {
  const changes: SecurityChanges = {}
  for (const item of items) if (item.changed) changes[item.key] = null
  return changes
}

/**
 * The fields a `settings.security_invalid` error belongs to, with what was
 * wrong; empty for any other error (or one without a key). A conflict
 * marks both settings, each naming the other, so that the message is
 * never only under a field the user did not touch.
 */
export function serverFieldErrors(
  code: string | undefined,
  params: Readonly<Record<string, unknown>> | undefined,
): { key: string; error: SecurityFieldError }[] {
  if (code !== SECURITY_INVALID || !params) return []
  const key = typeof params.key === 'string' ? params.key : ''
  if (key === '') return []
  const rules: readonly SecurityRule[] = ['unknown', 'type', 'range', 'option', 'conflict', 'item', 'too_wide', 'count']
  const rule = rules.find((r) => r === params.rule) ?? 'type'
  const error: SecurityFieldError = { rule }
  if (rule === 'range') {
    if (typeof params.min === 'number' && Number.isFinite(params.min)) error.min = params.min
    if (typeof params.max === 'number' && Number.isFinite(params.max)) error.max = params.max
  }
  if (rule === 'count' && typeof params.max === 'number' && Number.isFinite(params.max)) error.max = params.max
  if ((rule === 'item' || rule === 'too_wide') && typeof params.item === 'string') error.item = params.item
  const other = rule === 'conflict' && typeof params.other === 'string' && params.other !== key ? params.other : ''
  if (other === '') return [{ key, error }]
  return [
    { key, error: { rule, other } },
    { key: other, error: { rule, other: key } },
  ]
}

/** The settings of one group, in their order. */
export interface SecurityGroup {
  group: string
  items: SecuritySetting[]
}

/** The settings by group, groups in the order of their first setting. */
export function groupSettings(items: readonly SecuritySetting[]): SecurityGroup[] {
  const groups: SecurityGroup[] = []
  for (const item of items) {
    let entry = groups.find((g) => g.group === item.group)
    if (!entry) {
      entry = { group: item.group, items: [] }
      groups.push(entry)
    }
    entry.items.push(item)
  }
  return groups
}

// Texts ----------------------------------------------------------------

/** vue-i18n's t and te, or a stand-in in tests. */
export interface SecurityTexts {
  t: (key: string, params?: Record<string, string | number>) => string
  te: (key: string) => boolean
  /** A duration in words ("2 hours"). */
  duration: (seconds: number) => string
  /** A number as the language writes it. */
  number: (value: number) => string
}

const ITEMS = 'settings.security.items'

/** A text of the setting, or `fallback` when this build has none (a setting newer than the page). */
function itemText(texts: SecurityTexts, name: string, part: string, fallback: string): string {
  const key = `${ITEMS}.${name}.${part}`
  return texts.te(key) ? texts.t(key) : fallback
}

/** The setting's name on the page; its raw name when the page has no text for it. */
export function settingLabel(texts: SecurityTexts, name: string): string {
  return itemText(texts, name, 'label', name)
}

/** The sentence explaining the setting, or "" when the page has none. */
export function settingHint(texts: SecurityTexts, name: string): string {
  return itemText(texts, name, 'hint', '')
}

/** The title of a group; its raw name when the page has no text for it. */
export function groupTitle(texts: SecurityTexts, group: string): string {
  const key = `settings.security.groups.${group}`
  return texts.te(key) ? texts.t(key) : group
}

/**
 * The warning that goes with an enum's option while it is chosen
 * (settings.security.items.<name>.optionWarnings.<option>), or with a
 * switch's position (.optionWarnings.on or .off), or "" for one without.
 */
export function optionWarning(texts: SecurityTexts, item: SecuritySetting, value: SecurityValue): string {
  if (item.kind === 'bool' && typeof value === 'boolean') {
    return itemText(texts, item.name, `optionWarnings.${value ? 'on' : 'off'}`, '')
  }
  if (item.kind !== 'enum' || typeof value !== 'string') return ''
  return itemText(texts, item.name, `optionWarnings.${value}`, '')
}

/**
 * Whether a value of an int or a duration protects less than the
 * setting's default, by its direction (the server's secset.Def.Weaker).
 */
export function weakerThanDefault(item: SecuritySetting, value: SecurityValue): boolean {
  if ((item.kind !== 'int' && item.kind !== 'duration') || !item.stricter) return false
  if (typeof value !== 'number' || typeof item.default !== 'number') return false
  const def = item.default
  if (item.stricter === 'higher') return value < def
  if (item.zero === true) {
    if (value === def) return false
    if (value === 0) return true
    if (def === 0) return false
  }
  return value > def
}

/** "Free attempts is weaker than the default (5)." while it is; "" otherwise. */
export function weakerWarning(texts: SecurityTexts, item: SecuritySetting, value: SecurityValue): string {
  if (!weakerThanDefault(item, value)) return ''
  return texts.t('settings.security.weaker', {
    name: settingLabel(texts, item.name),
    value: formatSettingValue(texts, item, item.default),
  })
}

/**
 * The standing warning of a setting holding value: its option's (or
 * switch position's), else that it is weaker than the default; "" for none.
 */
export function standingWarning(texts: SecurityTexts, item: SecuritySetting, value: SecurityValue): string {
  return optionWarning(texts, item, value) || weakerWarning(texts, item, value)
}

/** The key of the step-up switch, which the session store keeps too. */
export const STEP_UP_KEY = 'security.step_up'

/** The label of an enum's option; the option itself when the page has no text for it. */
export function optionLabel(texts: SecurityTexts, name: string, option: string): string {
  return itemText(texts, name, `options.${option}`, option)
}

/** How many entries of a list the page writes out before "and N more". */
export const LIST_SHOWN = 3

/**
 * A list in words: "None", "1 entry: 10.0.0.0/8", "5 entries: a, b, c and
 * 2 more".
 */
export function formatList(texts: SecurityTexts, entries: readonly unknown[]): string {
  const base = 'settings.security.list'
  const all = entries.map((entry) => (typeof entry === 'string' ? entry : JSON.stringify(entry)))
  if (all.length === 0) return texts.t(`${base}.none`)
  let shown = all.slice(0, LIST_SHOWN).join(', ')
  if (all.length > LIST_SHOWN) shown = texts.t(`${base}.more`, { entries: shown, more: all.length - LIST_SHOWN })
  return all.length === 1 ? texts.t(`${base}.one`, { entries: shown }) : texts.t(`${base}.many`, { count: all.length, entries: shown })
}

/** What 0 means for the setting in words ("no limit"), or "" when it is just a number. */
export function zeroMeaning(texts: SecurityTexts, name: string): string {
  return itemText(texts, name, 'zero', '')
}

/** A value of the setting as the page shows it ("2 hours", "On", an option's label, a list). */
export function formatSettingValue(texts: SecurityTexts, item: SecuritySetting, value: SecurityValue): string {
  switch (item.kind) {
    case 'duration':
      return texts.duration(Number(value))
    case 'int':
      if (item.zero === true && Number(value) === 0) return zeroMeaning(texts, item.name) || texts.number(0)
      return texts.number(Number(value))
    case 'bool':
      return texts.t(value === true ? 'common.status.on' : 'common.status.off')
    case 'enum':
      return optionLabel(texts, item.name, String(value))
    case 'list':
      return formatList(texts, Array.isArray(value) ? value : [])
  }
  return String(value)
}

/**
 * "From 5 minutes to 24 hours." for an int or a duration; "" otherwise.
 * The bounds are numbers even where 0 has a meaning of its own (zeroHint
 * says that).
 */
export function rangeHint(texts: SecurityTexts, item: SecuritySetting): string {
  if ((item.kind !== 'int' && item.kind !== 'duration') || item.min === null || item.max === null) return ''
  const bound = (n: number) => (item.kind === 'int' ? texts.number(n) : formatSettingValue(texts, item, n))
  return texts.t('settings.security.range', { min: bound(item.min), max: bound(item.max) })
}

/** "0: no limit." for an int whose 0 means something of its own; "" otherwise. */
export function zeroHint(texts: SecurityTexts, item: SecuritySetting): string {
  if (item.kind !== 'int' || item.zero !== true) return ''
  const meaning = zeroMeaning(texts, item.name)
  return meaning ? texts.t('settings.security.zero', { meaning }) : ''
}

/** "Default: 2 hours." */
export function defaultHint(texts: SecurityTexts, item: SecuritySetting): string {
  return texts.t('settings.security.default', { value: formatSettingValue(texts, item, item.default) })
}

/**
 * The message for a refused value, the same whether the page or the server
 * found it. `items` are the settings known to the page, for the bounds'
 * units and the name of the other setting in a conflict.
 */
export function fieldErrorMessage(
  texts: SecurityTexts,
  item: SecuritySetting | undefined,
  error: SecurityFieldError,
  items: readonly SecuritySetting[] = [],
): string {
  const base = 'settings.security.invalid'
  switch (error.rule) {
    case 'range': {
      if (error.min === undefined || error.max === undefined) return texts.t(`${base}.outOfRange`)
      const show = (n: number) => (item ? formatSettingValue(texts, item, n) : texts.number(n))
      return texts.t(`${base}.range`, { min: show(error.min), max: show(error.max) })
    }
    case 'conflict': {
      const other = items.find((i) => i.key === error.other)
      const otherLabel = other ? settingLabel(texts, other.name) : (error.other ?? '').replace(/^security\./, '')
      // A setting may say how it depends on the other one.
      const own = item ? `${ITEMS}.${item.name}.conflict` : ''
      return texts.t(own && texts.te(own) ? own : `${base}.conflict`, { other: otherLabel })
    }
    case 'option':
      return texts.t(`${base}.option`)
    case 'unknown':
      return texts.t(`${base}.unknown`)
    case 'item':
      return texts.t(`${base}.item`, { item: error.item ?? '' })
    case 'too_wide':
      return texts.t(`${base}.tooWide`, { item: error.item ?? '' })
    case 'count':
      return error.max === undefined ? texts.t(`${base}.outOfRange`) : texts.t(`${base}.count`, { max: texts.number(error.max) })
    default:
      return texts.t(item?.kind === 'list' ? `${base}.list` : `${base}.type`)
  }
}

// The audit log ----------------------------------------------------------

/** The short name of a key ("security.session_idle" → "session_idle"). */
export function settingName(key: string): string {
  return key.replace(/^security\./, '')
}

/**
 * A value of an audit record in words, by the kind the record names; a
 * record without a kind (or with one this page does not know) shows the
 * value as it is.
 */
function auditValue(texts: SecurityTexts, name: string, kind: unknown, value: unknown): string {
  if (kind === 'duration' && typeof value === 'number') return texts.duration(value)
  if (kind === 'int' && typeof value === 'number') return (value === 0 && zeroMeaning(texts, name)) || texts.number(value)
  if (kind === 'enum' && typeof value === 'string') return optionLabel(texts, name, value)
  if (kind === 'bool' && typeof value === 'boolean') return texts.t(value ? 'common.status.on' : 'common.status.off')
  if (kind === 'list' && Array.isArray(value)) return formatList(texts, value)
  return typeof value === 'string' ? value : JSON.stringify(value)
}

/**
 * The tags of a `settings.security` audit entry: one per change
 * ("Idle timeout: 2 hours → 30 minutes", or back to the default), from
 * the params {changes: [{key, kind, old, new, reset}]}; for a refused change
 * ({key, rule}) the setting's name.
 */
export function auditSecurityDetails(texts: SecurityTexts, params: Readonly<Record<string, unknown>>): string[] {
  if (typeof params.key === 'string') return [settingLabel(texts, settingName(params.key))]
  if (!Array.isArray(params.changes)) return []
  const out: string[] = []
  for (const change of params.changes as unknown[]) {
    if (change === null || typeof change !== 'object') continue
    const c = change as Record<string, unknown>
    if (typeof c.key !== 'string') continue
    const name = settingName(c.key)
    const label = settingLabel(texts, name)
    const to = auditValue(texts, name, c.kind, c.new)
    out.push(
      c.reset === true
        ? texts.t('audit.detail.securityReset', { name: label, to })
        : texts.t('audit.detail.securityChange', { name: label, from: auditValue(texts, name, c.kind, c.old), to }),
    )
  }
  return out
}
