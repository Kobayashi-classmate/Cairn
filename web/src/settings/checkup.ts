// SPDX-License-Identifier: AGPL-3.0-only
//
// The outward security check-up (GET /security/checkup) as the top of
// settings › Security shows it: the findings in the order of their
// urgency, the sentence for each (settings.checkup.items.<id>.<variant>),
// and the summary. Kept free of imports with effects so that `npm test`
// runs it with Node alone (checkup.test.ts).

export type CheckupStatus = 'ok' | 'warn' | 'bad' | 'unknown'

/** Where a finding is dealt with: a route of the page, by name. */
export interface CheckupAction {
  kind: 'route'
  to: string
}

export interface CheckupFinding {
  id: string
  status: CheckupStatus
  params?: Record<string, unknown>
  action: CheckupAction | null
}

const ORDER: readonly CheckupStatus[] = ['bad', 'warn', 'unknown', 'ok']

/** The findings, the most urgent first; the server's order within a status. */
export function sortFindings(findings: readonly CheckupFinding[]): CheckupFinding[] {
  const rank = (f: CheckupFinding) => {
    const i = ORDER.indexOf(f.status)
    return i < 0 ? ORDER.length : i
  }
  return findings.map((f, i) => ({ f, i })).sort((a, b) => rank(a.f) - rank(b.f) || a.i - b.i).map(({ f }) => f)
}

/** How many findings need attention (warn or bad), and how many are in order. */
export function summarize(findings: readonly CheckupFinding[]): { attention: number; ok: number; unknown: number } {
  let attention = 0
  let ok = 0
  let unknown = 0
  for (const f of findings) {
    if (f.status === 'warn' || f.status === 'bad') attention++
    else if (f.status === 'ok') ok++
    else unknown++
  }
  return { attention, ok, unknown }
}

const num = (v: unknown) => (typeof v === 'number' ? v : 0)

/**
 * The variant of a finding's sentence: settings.checkup.items.<id>.<variant>.
 * Most are the status; some items say more (why the port is open, what is
 * wrong with the certificate, which tokens).
 */
export function findingVariant(f: CheckupFinding): string {
  const p = f.params ?? {}
  if (f.status === 'unknown') return 'unknown'
  switch (f.id) {
    case 'panel_exposure':
      if (f.status === 'bad') return 'restart'
      if (f.status === 'ok') return p.mode === 'closed' ? 'closed' : p.mode === 'local' ? 'local' : 'ok'
      return p.firewall === false ? 'firewallOff' : 'open'
    case 'panel_certificate':
      if (f.status === 'bad') return p.expired === true ? 'expired' : 'soon'
      return f.status === 'warn' ? 'selfSigned' : 'ok'
    case 'tokens':
      if (f.status === 'ok') return 'ok'
      if (num(p.never) > 0 && num(p.unused) > 0) return 'both'
      return num(p.never) > 0 ? 'never' : 'unused'
    case 'guard':
      return f.status === 'ok' ? 'ok' : f.status === 'bad' ? 'stopped' : 'off'
    case 'ssh':
      if (f.status === 'ok') return p.installed === false ? 'none' : 'ok'
      return p.rootPassword === true ? 'rootPassword' : 'password'
    case 'basic_auth':
      return p.on === true ? 'on' : 'off'
  }
  return f.status
}

/** vue-i18n's t and te, or a stand-in in tests. */
export interface CheckupTexts {
  t: (key: string, params?: Record<string, string | number>, plural?: number) => string
  te: (key: string) => boolean
}

/**
 * A finding in one sentence, with its numbers; a finding this build has no
 * words for (newer than the page) is said generically by its status.
 */
export function findingText(texts: CheckupTexts, f: CheckupFinding): string {
  const key = `settings.checkup.items.${f.id}.${findingVariant(f)}`
  const values: Record<string, string | number> = {}
  for (const [name, value] of Object.entries(f.params ?? {})) {
    if (typeof value === 'number' || typeof value === 'string') values[name] = value
    // A list of names (the accounts a finding is about) is said in one line.
    else if (Array.isArray(value) && value.every((v) => typeof v === 'string')) values[name] = value.join(', ')
  }
  if (!texts.te(key)) return texts.t(`settings.checkup.generic.${f.status}`, { id: f.id })
  // The plural follows the count, the days a certificate has left, or the
  // accounts the tokens belong to.
  const plural: Record<string, string> = { panel_certificate: 'days', tokens: 'accounts' }
  const by = plural[f.id]
  const count =
    typeof values.count === 'number' ? values.count : by !== undefined && typeof values[by] === 'number' ? (values[by] as number) : undefined
  return count === undefined ? texts.t(key, values) : texts.t(key, values, count)
}

/** The title of a finding (what it is about). */
export function findingTitle(texts: CheckupTexts, f: CheckupFinding): string {
  const key = `settings.checkup.items.${f.id}.title`
  return texts.te(key) ? texts.t(key) : f.id
}
