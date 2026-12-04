// SPDX-License-Identifier: AGPL-3.0-only
//
// The logic of the "Intrusion prevention" tab: where a ban blocks, which
// bans are permanent or exempt, the sentence that says what switching the
// guard on means (from the actual settings), the source dialog's request
// and the manual ban's durations. Kept free of imports with effects so
// that `npm test` runs it with Node alone (guard.test.ts).
import type {
  GuardAllowed,
  GuardBan,
  GuardScope,
  GuardService,
  GuardSettings,
  GuardSource,
  GuardSourceName,
  GuardTuning,
  GuardView,
} from '../../api/guardTypes.ts'
import { joinDuration, parseWhole, splitDuration, type DurationUnit, type SecurityTexts } from '../../settings/security.ts'

/** vue-i18n's t and te with a duration and a number formatter, or stand-ins in tests. */
export type GuardTexts = SecurityTexts

const DAY = 86400

/** The ban time that stands for "until lifted" (internal/guard.Permanent: ten years). */
export const PERMANENT_SECONDS = 10 * 365 * DAY

/** A ban that ends this far ahead or more is shown as permanent. */
export const PERMANENT_AHEAD_SECONDS = 5 * 365 * DAY

/** The limits of a source's settings (internal/guard, checked again by the server). */
export const GUARD_LIMITS = {
  failures: { min: 2, max: 100 },
  window: { min: 60, max: DAY },
  ban: { min: 60, max: PERMANENT_SECONDS },
} as const

/** The durations the manual ban dialog offers; the last one is "permanent". */
export const BAN_CHOICES: readonly number[] = [3600, 6 * 3600, DAY, 7 * DAY, 30 * DAY, PERMANENT_SECONDS]

/** The reasons a ban can have (the last failure's kind); others show as they are. */
export const BAN_REASONS = [
  'password',
  'invalid_user',
  'not_allowed',
  'max_attempts',
  'credentials',
  'code',
  'locked',
  'basic',
  'token',
  'probe',
  'manual',
] as const

export const GUARD_SOURCES: readonly GuardSourceName[] = ['ssh', 'panel', 'probe']

/** The sources of failed sign-ins (the probe source is told apart). */
const SIGN_IN_SOURCES: readonly GuardSourceName[] = ['ssh', 'panel']

/** The limits of the tuning (internal/guard; seconds, days for history), checked again by the server. */
export const TUNING_LIMITS = {
  escalated: { min: 3600, max: PERMANENT_SECONDS },
  forget: { min: 3600, max: 90 * DAY },
  history: { min: 1, max: 365 },
  // Twice the panel's renewal interval (a minute).
  exempt: { min: 120, max: DAY },
  adminDays: { min: 0, max: 90 },
} as const

/** The tuning of a new install: what the guard did before it could be set. */
export const DEFAULT_TUNING: GuardTuning = {
  max_escalated_seconds: 7 * DAY,
  forget_seconds: 7 * DAY,
  history_days: 30,
  exempt_seconds: 1800,
  admin_probe_days: 7,
}

// Bans ---------------------------------------------------------------------

/** A ban's key as people write it: an IPv4 address without "/32", an IPv6 /64 as it is. */
export function banAddress(key: string): string {
  return key.endsWith('/32') ? key.slice(0, -3) : key
}

/** Whether a ban lasts until it is lifted (it ends five years from now or later). */
export function banIsPermanent(ban: Pick<GuardBan, 'end'>, nowSeconds: number): boolean {
  return ban.end - nowSeconds >= PERMANENT_AHEAD_SECONDS
}

/** Whether a ban time setting is "permanent". */
export function isPermanentSeconds(seconds: number): boolean {
  return seconds >= PERMANENT_SECONDS
}

function portList(ports: readonly number[]): string {
  return ports.join(', ')
}

/** Where a ban blocks the address: "every port", "SSH ports 22, 2222", "panel port 8443". */
export function whereBlocked(texts: GuardTexts, ban: Pick<GuardBan, 'set'>, view: Pick<GuardView, 'sshPorts' | 'panelPorts'>): string {
  switch (ban.set) {
    case 'ssh':
      return texts.t('guard.where.ssh', { ports: portList(view.sshPorts) })
    case 'panel':
      return texts.t('guard.where.panel', { ports: portList(view.panelPorts) })
    default:
      return texts.t('guard.where.all')
  }
}

/** A ban's reason in words; an unknown one as it is. */
export function reasonLabel(texts: GuardTexts, reason: string | undefined): string {
  if (!reason) return ''
  const key = `guard.reason.${reason}`
  return texts.te(key) ? texts.t(key) : reason
}

/** A ban's source in words: SSH, panel, by hand; an unknown one as it is. */
export function sourceLabel(texts: GuardTexts, source: string): string {
  const key = `guard.source.${source}`
  return texts.te(key) ? texts.t(key) : source
}

// Addresses -----------------------------------------------------------------

/** An address as a number with its bit length, or null when it is not one. */
function parseAddress(text: string): { value: bigint; bits: 32 | 128 } | null {
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(text)
  if (v4) {
    const parts = v4.slice(1).map(Number)
    if (parts.some((p) => p > 255)) return null
    return { value: parts.reduce((acc, p) => (acc << 8n) | BigInt(p), 0n), bits: 32 }
  }
  if (!text.includes(':') || !/^[0-9a-f:.]+$/i.test(text)) return null
  let head = text
  let tail4: bigint | null = null
  // An IPv4 address at the end (::ffff:192.0.2.1).
  const dotted = /^(.*:)(\d{1,3}(?:\.\d{1,3}){3})$/.exec(text)
  if (dotted) {
    const v4tail = parseAddress(dotted[2]!)
    if (!v4tail) return null
    tail4 = v4tail.value
    head = `${dotted[1]}0:0`
  }
  const halves = head.split('::')
  if (halves.length > 2) return null
  const groups = (part: string) => (part === '' ? [] : part.split(':'))
  const left = groups(halves[0]!)
  const right = halves.length === 2 ? groups(halves[1]!) : []
  const missing = 8 - left.length - right.length
  if ((halves.length === 1 && missing !== 0) || missing < 0) return null
  const all = [...left, ...Array<string>(halves.length === 2 ? missing : 0).fill('0'), ...right]
  if (all.length !== 8 || all.some((g) => !/^[0-9a-f]{1,4}$/i.test(g))) return null
  let value = all.reduce((acc, g) => (acc << 16n) | BigInt(parseInt(g, 16)), 0n)
  if (tail4 !== null) value = (value & ~0xffffffffn) | tail4
  // An IPv4 address mapped into IPv6 is the IPv4 address.
  if (value >> 32n === 0xffffn) return { value: value & 0xffffffffn, bits: 32 }
  return { value, bits: 128 }
}

/** An address or network ("10.0.0.0/8") as its first address and prefix length. */
export function parsePrefix(text: string): { value: bigint; bits: 32 | 128; length: number } | null {
  const [address = '', prefix, extra] = text.trim().split('/')
  if (extra !== undefined) return null
  const parsed = parseAddress(address)
  if (!parsed) return null
  let length: number = parsed.bits
  if (prefix !== undefined) {
    if (!/^\d{1,3}$/.test(prefix)) return null
    length = Number(prefix)
    // A mapped address's prefix counts the IPv6 bits.
    if (parsed.bits === 32 && address.includes(':')) length -= 96
    if (length < 0 || length > parsed.bits) return null
  }
  const shift = BigInt(parsed.bits - length)
  return { value: (parsed.value >> shift) << shift, bits: parsed.bits, length }
}

/** Whether the network `inner` lies within the network `outer`. */
export function prefixWithin(inner: string, outer: string): boolean {
  const a = parsePrefix(inner)
  const b = parsePrefix(outer)
  if (!a || !b || a.bits !== b.bits || a.length < b.length) return false
  const shift = BigInt(b.bits - b.length)
  return a.value >> shift === b.value >> shift
}

/** The key the guard bans an address under: an IPv4 address, an IPv6 /64; null for no address. */
export function banKeyOf(address: string): string | null {
  const parsed = parsePrefix(address)
  if (!parsed || parsed.length !== parsed.bits) return null
  if (parsed.bits === 32) {
    const v = parsed.value
    return `${[24n, 16n, 8n, 0n].map((s) => Number((v >> s) & 255n)).join('.')}/32`
  }
  const v = (parsed.value >> 64n) << 64n
  const groups: string[] = []
  for (let i = 7; i >= 0; i--) groups.push(((v >> BigInt(i * 16)) & 0xffffn).toString(16))
  return `${compressV6(groups)}/64`
}

/** The shortest form of eight groups (RFC 5952: the longest run of zeros becomes "::"). */
function compressV6(groups: string[]): string {
  let best = -1
  let bestLen = 1
  for (let i = 0; i < 8; ) {
    if (groups[i] !== '0') {
      i++
      continue
    }
    let j = i
    while (j < 8 && groups[j] === '0') j++
    if (j - i > bestLen) {
      best = i
      bestLen = j - i
    }
    i = j
  }
  if (best < 0) return groups.join(':')
  return `${groups.slice(0, best).join(':')}::${groups.slice(best + bestLen).join(':')}`
}

/** Whether two addresses are the same for the guard (the same IPv4 address, the same IPv6 /64). */
export function sameBanKey(a: string, b: string): boolean {
  const ka = banKeyOf(a)
  return ka !== null && ka === banKeyOf(b)
}

/**
 * Why a ban does not keep its address out: the address is exempt now (an
 * administrator at work in the panel) or on a list of those never banned.
 * Such a ban stays in the records but blocks nothing.
 */
export function banExemption(
  ban: Pick<GuardBan, 'key'>,
  exempt: readonly string[],
  allow: readonly GuardAllowed[],
): 'exempt' | 'allowed' | null {
  if (exempt.includes(ban.key)) return 'exempt'
  if (allow.some((entry) => prefixWithin(ban.key, entry.address))) return 'allowed'
  return null
}

/**
 * The current ban of an address that blocks a service (for the badges of
 * sign-in records): one in the service's own set or on every port.
 */
export function banOf(address: string, bans: readonly GuardBan[], service: GuardService): GuardBan | null {
  const key = banKeyOf(address)
  return key ? (bans.find((ban) => ban.key === key && (ban.set === service || ban.set === 'all')) ?? null) : null
}

/**
 * Which of the caller's own addresses (this browser's, and the trusted
 * proxy its requests come through) an address is, the way the guard bans;
 * "" when neither. Banning either would lock the panel out.
 */
export function ownAddress(address: string, own: readonly (string | undefined)[]): string {
  return own.find((a): a is string => !!a && sameBanKey(address, a)) ?? ''
}

/**
 * Whether a source's settings are harsh enough that a few mistyped
 * passwords lock someone out for long: three failures or fewer, a
 * permanent ban, or every port blocked.
 */
export function harshSource(s: Pick<GuardSource, 'max_failures' | 'ban_seconds' | 'scope'>): boolean {
  return s.max_failures <= 3 || isPermanentSeconds(s.ban_seconds) || s.scope === 'all'
}

// What switching it on means ------------------------------------------------------

function sameSettings(a: GuardSource, b: GuardSource): boolean {
  return (
    a.max_failures === b.max_failures &&
    a.window_seconds === b.window_seconds &&
    a.ban_seconds === b.ban_seconds &&
    a.scope === b.scope
  )
}

/** "5 failed sign-ins in 10 minutes block the address from that service's port for 1 hour, …" for one source or both. */
function ruleSentence(texts: GuardTexts, s: GuardSource, subject: string): string {
  const permanent = isPermanentSeconds(s.ban_seconds)
  const key = `guard.means.${permanent ? 'permanent' : 'timed'}.${s.scope}`
  return texts.t(key, {
    subject,
    failures: texts.number(s.max_failures),
    window: texts.duration(s.window_seconds),
    ban: texts.duration(s.ban_seconds),
  })
}

/**
 * What switching the guard on means, from the settings: one sentence when
 * both sources are on with the same settings, else one per source that is
 * on; a note when neither is.
 */
export function meansSentences(texts: GuardTexts, settings: GuardSettings): string[] {
  const probe = sourceOrDefault(settings.probe, 'probe')
  const on = SIGN_IN_SOURCES.filter((name) => sourceOrDefault(settings[name], name).enabled)
  const out: string[] = []
  if (on.length === 2 && sameSettings(settings.ssh, settings.panel)) {
    out.push(ruleSentence(texts, settings.ssh, texts.t('guard.means.subject.both')))
  } else {
    for (const name of on) out.push(ruleSentence(texts, sourceOrDefault(settings[name], name), texts.t(`guard.means.subject.${name}`)))
  }
  if (probe.enabled) out.push(ruleSentence(texts, probe, texts.t('guard.means.subject.probe')))
  return out.length === 0 ? [texts.t('guard.means.none')] : out
}

/** A source's rule in short ("5 in 10 minutes · 1 hour · its ports"). */
export function sourceSummary(texts: GuardTexts, s: GuardSource): string {
  return texts.t('guard.sourceSummary', {
    failures: texts.number(s.max_failures),
    window: texts.duration(s.window_seconds),
    ban: isPermanentSeconds(s.ban_seconds) ? texts.t('guard.permanent') : texts.duration(s.ban_seconds),
    scope: texts.t(`guard.scope.${s.scope}`),
  })
}

// The source dialog -----------------------------------------------------------

/** What the source dialog's fields hold. */
export interface SourceDraft {
  enabled: boolean
  failures: string
  window: string
  windowUnit: DurationUnit
  ban: string
  banUnit: DurationUnit
  permanent: boolean
  scope: GuardScope
}

export type SourceField = 'failures' | 'window' | 'ban'

/** A refused field with the bounds (seconds for durations). */
export interface SourceFieldError {
  min: number
  max: number
}

export function sourceDraft(s: GuardSource): SourceDraft {
  const window = splitDuration(s.window_seconds)
  const permanent = isPermanentSeconds(s.ban_seconds)
  const ban = splitDuration(permanent ? 3600 : s.ban_seconds)
  return {
    enabled: s.enabled,
    failures: String(s.max_failures),
    window: String(window.amount),
    windowUnit: window.unit,
    ban: String(ban.amount),
    banUnit: ban.unit,
    permanent,
    scope: s.scope,
  }
}

/** The source's settings from the dialog, or the fields that do not fit the limits. */
export function buildSource(
  draft: SourceDraft,
): { source: GuardSource; errors: null } | { source: null; errors: Partial<Record<SourceField, SourceFieldError>> } {
  const errors: Partial<Record<SourceField, SourceFieldError>> = {}
  const within = (value: number | null, limit: { min: number; max: number }) =>
    value !== null && value >= limit.min && value <= limit.max
  const failures = parseWhole(draft.failures)
  if (!within(failures, GUARD_LIMITS.failures)) errors.failures = { ...GUARD_LIMITS.failures }
  const window = joinDuration(draft.window, draft.windowUnit)
  if (!within(window, GUARD_LIMITS.window)) errors.window = { ...GUARD_LIMITS.window }
  const ban = draft.permanent ? PERMANENT_SECONDS : joinDuration(draft.ban, draft.banUnit)
  if (!within(ban, GUARD_LIMITS.ban)) errors.ban = { ...GUARD_LIMITS.ban }
  if (Object.keys(errors).length > 0) return { source: null, errors }
  return {
    source: { enabled: draft.enabled, max_failures: failures!, window_seconds: window!, ban_seconds: ban!, scope: draft.scope },
    errors: null,
  }
}

/**
 * The settings with one source or the tuning replaced (or the switch
 * turned), for PUT /guard/settings: everything else as it is, the probe
 * source and the tuning included.
 */
export function settingsWith(view: GuardSettings, change: Partial<GuardSettings>): GuardSettings {
  const out: GuardSettings = {
    enabled: change.enabled ?? view.enabled,
    ssh: { ...(change.ssh ?? view.ssh) },
    panel: { ...(change.panel ?? view.panel) },
  }
  const probe = change.probe ?? view.probe
  if (probe) out.probe = { ...probe }
  const tuning = change.tuning ?? view.tuning
  if (tuning) out.tuning = { ...tuning }
  return out
}

/**
 * A source that was never set (the helper sends zeros, or nothing for the
 * probe source of an older status): the defaults of a new install, twenty
 * requests in ten minutes for the probe source.
 */
export function sourceOrDefault(s: GuardSource | undefined, name: GuardSourceName = 'ssh'): GuardSource {
  if (!s || s.max_failures === 0 || !s.scope) {
    return { enabled: true, max_failures: name === 'probe' ? 20 : 5, window_seconds: 600, ban_seconds: 3600, scope: 'ports' }
  }
  return s
}

/** The tuning, the defaults for what the status left out. */
export function tuningOrDefault(t: GuardTuning | undefined): GuardTuning {
  return {
    max_escalated_seconds: t?.max_escalated_seconds || DEFAULT_TUNING.max_escalated_seconds,
    forget_seconds: t?.forget_seconds || DEFAULT_TUNING.forget_seconds,
    history_days: t?.history_days || DEFAULT_TUNING.history_days,
    exempt_seconds: t?.exempt_seconds || DEFAULT_TUNING.exempt_seconds,
    // 0 is a value here: off.
    admin_probe_days: typeof t?.admin_probe_days === 'number' ? t.admin_probe_days : DEFAULT_TUNING.admin_probe_days,
  }
}

// The advanced dialog --------------------------------------------------------

export type TuningField = keyof typeof TUNING_LIMITS

/** What the advanced dialog's fields hold. */
export interface TuningDraft {
  escalated: string
  escalatedUnit: DurationUnit
  escalatedPermanent: boolean
  forget: string
  forgetUnit: DurationUnit
  history: string
  exempt: string
  exemptUnit: DurationUnit
  adminDays: string
}

export function tuningDraft(t: GuardTuning): TuningDraft {
  const permanent = isPermanentSeconds(t.max_escalated_seconds)
  const escalated = splitDuration(permanent ? DEFAULT_TUNING.max_escalated_seconds : t.max_escalated_seconds)
  const forget = splitDuration(t.forget_seconds)
  const exempt = splitDuration(t.exempt_seconds)
  return {
    escalated: String(escalated.amount),
    escalatedUnit: escalated.unit,
    escalatedPermanent: permanent,
    forget: String(forget.amount),
    forgetUnit: forget.unit,
    history: String(t.history_days),
    exempt: String(exempt.amount),
    exemptUnit: exempt.unit,
    adminDays: String(t.admin_probe_days),
  }
}

/** The tuning from the dialog, or the fields that do not fit the limits. */
export function buildTuning(
  draft: TuningDraft,
): { tuning: GuardTuning; errors: null } | { tuning: null; errors: Partial<Record<TuningField, SourceFieldError>> } {
  const errors: Partial<Record<TuningField, SourceFieldError>> = {}
  const within = (value: number | null, limit: { min: number; max: number }) =>
    value !== null && value >= limit.min && value <= limit.max
  const escalated = draft.escalatedPermanent ? PERMANENT_SECONDS : joinDuration(draft.escalated, draft.escalatedUnit)
  if (!within(escalated, TUNING_LIMITS.escalated)) errors.escalated = { ...TUNING_LIMITS.escalated }
  const forget = joinDuration(draft.forget, draft.forgetUnit)
  if (!within(forget, TUNING_LIMITS.forget)) errors.forget = { ...TUNING_LIMITS.forget }
  const history = parseWhole(draft.history)
  if (!within(history, TUNING_LIMITS.history)) errors.history = { ...TUNING_LIMITS.history }
  const exempt = joinDuration(draft.exempt, draft.exemptUnit)
  if (!within(exempt, TUNING_LIMITS.exempt)) errors.exempt = { ...TUNING_LIMITS.exempt }
  const adminDays = parseWhole(draft.adminDays)
  if (!within(adminDays, TUNING_LIMITS.adminDays)) errors.adminDays = { ...TUNING_LIMITS.adminDays }
  if (Object.keys(errors).length > 0) return { tuning: null, errors }
  return {
    tuning: {
      max_escalated_seconds: escalated!,
      forget_seconds: forget!,
      history_days: history!,
      exempt_seconds: exempt!,
      admin_probe_days: adminDays!,
    },
    errors: null,
  }
}

/** The tuning in short, for the tab ("up to 7 days · forgotten after 7 days · 30 days · 30 minutes"). */
export function tuningSummary(texts: GuardTexts, t: GuardTuning): string {
  return texts.t('guard.tuning.summary', {
    escalated: isPermanentSeconds(t.max_escalated_seconds) ? texts.t('guard.permanent') : texts.duration(t.max_escalated_seconds),
    forget: texts.duration(t.forget_seconds),
    history: texts.number(t.history_days),
    exempt: texts.duration(t.exempt_seconds),
    adminDays: texts.number(t.admin_probe_days),
  })
}

// The guard's state ------------------------------------------------------------

export type GuardHealth = 'off' | 'unconfigured' | 'running' | 'down'

/** How the guard stands: off, never set up, on and working, or on but down. */
export function guardHealth(view: Pick<GuardView, 'configured' | 'enabled' | 'running' | 'daemon' | 'systemd' | 'active'>): GuardHealth {
  if (!view.configured) return 'unconfigured'
  if (!view.enabled) return 'off'
  if (!view.running || !view.daemon || !view.daemon.table || (view.systemd && !view.active)) return 'down'
  return 'running'
}
