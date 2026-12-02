// SPDX-License-Identifier: AGPL-3.0-only
//
// How software, its lines and their services are shown: page tabs, line
// states with their tones, sources and the drawer address of a line.
import type { Component } from 'vue'
import { Boxes, Code, Container, Database, Globe, Wrench, Zap } from '@lucide/vue'
import {
  isAvailable,
  isEndOfLifeInstalled,
  providerName,
  type Offer,
  type OfferSource,
  type Repository,
  type SoftwareEntry,
  type UnitState,
} from '@/api/software'
import { i18n } from '@/i18n'
import { formatIsoDate } from '@/i18n/format'
import type { Tone } from '@/lib/tone'
import { upstreamVersion } from '@/software/version'

export const SOFTWARE_TABS = ['all', 'installed', 'web', 'runtime', 'database'] as const
export type SoftwareTab = (typeof SOFTWARE_TABS)[number]

/** Whether an entry is listed under a page tab; tools only show under "All". */
export function inTab(entry: SoftwareEntry, tab: SoftwareTab): boolean {
  switch (tab) {
    case 'all':
      return true
    case 'installed':
      return entry.offers.some((offer) => offer.installed)
    case 'database':
      return entry.category === 'database' || entry.category === 'cache'
    default:
      return entry.category === tab
  }
}

const CATEGORY_ICON: Record<string, Component> = { web: Globe, runtime: Code, database: Database, cache: Zap, container: Container, tool: Wrench }

export function categoryIcon(category: string): Component {
  return CATEGORY_ICON[category] ?? Boxes
}

export function categoryText(category: string): string {
  const { t, te } = i18n.global
  return te(`software.category.${category}`) ? t(`software.category.${category}`) : category
}

export const UNIT_TONE: Record<UnitState, Tone> = {
  running: 'success',
  stopped: 'neutral',
  failed: 'destructive',
  unknown: 'neutral',
}

export function unitStateText(state: UnitState): string {
  return i18n.global.t(`software.unitState.${state}`)
}

/** An installed line as a whole: its services' states, or just installed when it has none. */
export type LineState = 'running' | 'partial' | 'stopped' | 'failed' | 'installed'

export const LINE_STATE_TONE: Record<LineState, Tone> = {
  running: 'success',
  partial: 'warning',
  stopped: 'neutral',
  failed: 'destructive',
  installed: 'success',
}

export function lineState(offer: Offer): LineState {
  const units = offer.units ?? []
  if (units.length === 0 || units.every((unit) => unit.state === 'unknown')) return 'installed'
  if (units.some((unit) => unit.state === 'failed')) return 'failed'
  if (units.every((unit) => unit.state === 'running')) return 'running'
  if (units.some((unit) => unit.state === 'running')) return 'partial'
  return 'stopped'
}

export function lineStateText(state: LineState): string {
  return i18n.global.t(`software.lineState.${state}`)
}

export function installedOffers(entry: SoftwareEntry): Offer[] {
  return entry.offers.filter((offer) => offer.installed)
}

/** Lines that can be installed here and are not installed yet, ended ones included. */
export function installableOffers(entry: SoftwareEntry): Offer[] {
  return entry.offers.filter((offer) => isAvailable(offer) && !offer.installed)
}

/** The capability of the time sync services in the catalog (systemd-timesyncd, chrony). */
export const TIME_SYNC = 'time-sync'

/**
 * The time sync service this system can install, for the host page: the
 * entry providing one and its line (the recommended one, else the first
 * that can be installed). Null when one is installed already (another
 * would not help) or none can be installed here.
 */
export function timeSyncInstall(entries: readonly SoftwareEntry[]): { entry: SoftwareEntry; line: string } | null {
  const providers = entries.filter((entry) => entry.provides.includes(TIME_SYNC))
  if (providers.some((entry) => entry.offers.some((offer) => offer.installed))) return null
  for (const entry of providers) {
    const offers = installableOffers(entry)
    const offer = offers.find((o) => o.recommended) ?? offers[0]
    if (offer) return { entry, line: offer.line }
  }
  return null
}

/**
 * The exact installed version of a line's main package, which the catalog
 * lists first ("8.4.27-1~deb13u1"; a runtime's own version, "24.11.1").
 */
export function installedVersion(offer: Offer): string {
  return offer.installedPackages?.[0]?.version ?? ''
}

/**
 * The installed release of a line as its project numbers it: "1.30.8" of
 * the package version "1.30.8-1~bookworm". A prebuilt runtime's version is
 * that already. "" when the line is not installed.
 */
export function installedRelease(offer: Offer): string {
  const version = installedVersion(offer)
  return offer.method === 'standalone' ? version : upstreamVersion(version)
}

/** How a line is (or would be) installed, in full: "Additional repository: nginx.org". */
export function methodText(offer: Offer, repos: ReadonlyMap<string, Repository>): string {
  const { t } = i18n.global
  switch (offer.method) {
    case 'system':
      return t('software.method.system')
    case 'vendor':
      return t('software.method.vendor', { repo: repos.get(offer.repo ?? '')?.name ?? offer.repo ?? '' })
    case 'standalone':
      // Not "official": a provider is not necessarily the upstream project.
      return offer.provider
        ? t('software.method.standaloneFrom', { provider: providerName(offer.provider) })
        : t('software.method.standalone')
    default:
      return ''
  }
}

/** Where a line comes from, in a few words for the table: "System", "nginx.org", "nodejs.org". */
export function sourceText(offer: Offer, repos: ReadonlyMap<string, Repository>): string {
  const { t } = i18n.global
  switch (offer.method) {
    case 'system':
      return t('software.source.system')
    case 'vendor':
      return repos.get(offer.repo ?? '')?.name ?? offer.repo ?? ''
    case 'standalone':
      return offer.provider ? providerName(offer.provider) : t('software.source.standalone')
    default:
      return ''
  }
}

/** A source of a line in a few words: "System", "MariaDB repository", "nodejs.org". */
export function originText(source: Pick<OfferSource, 'method' | 'repo' | 'provider'>, repos: ReadonlyMap<string, Repository>): string {
  return sourceText({ ...source, line: '', recommended: false, lts: false, endOfLife: false, installable: true, installed: false }, repos)
}

/**
 * Why no further line of an entry can be installed now, "" when one can:
 * it has one line at a time and one is installed, or software it conflicts
 * with is installed.
 */
export function blockedText(entry: SoftwareEntry, all: readonly SoftwareEntry[]): string {
  const { t } = i18n.global
  const installed = entry.offers.find((offer) => offer.installed)
  if (entry.single && installed) return t('software.install.blockedLine', { name: entry.name, line: installed.line })
  for (const id of entry.conflicts ?? []) {
    const other = all.find((e) => e.id === id)
    if (other?.offers.some((offer) => offer.installed)) return t('software.install.blockedConflict', { name: entry.name, other: other.name })
  }
  return ''
}

/** Why a line cannot be installed here. */
export function reasonText(offer: Offer): string {
  const { t, te } = i18n.global
  return offer.reason && te(`software.reason.${offer.reason}`) ? t(`software.reason.${offer.reason}`) : t('software.reason.unknown')
}

/**
 * What to tell about a line past its upstream support: when that ended,
 * that it gets no more security updates, and what to do. Installed, that is
 * to move away from it; not installed yet, to prefer a supported line.
 */
export function endOfLifeNotice(name: string, offer: Offer): string {
  const key = offer.installed ? 'software.endOfLife.installed' : 'software.endOfLife.notInstalled'
  return i18n.global.t(key, { name, line: offer.line, date: offer.eol ? formatIsoDate(offer.eol) : '' })
}

/** Today in the browser's time zone as YYYY-MM-DD, comparable with catalog dates as text. */
function today(): string {
  const now = new Date()
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`
}

/**
 * Where a line stands with its upstream support (null without a date):
 * - "until": supported until its date;
 * - "ended": support has ended (installable with a warning);
 * - "distribution": a line from the system repositories past the upstream
 *   date, which the distribution keeps maintaining (never "ended").
 */
export type SupportState = 'until' | 'ended' | 'distribution'

export function supportState(offer: Offer): SupportState | null {
  if (!offer.eol) return null
  if (offer.endOfLife) return 'ended'
  if (offer.method === 'system' && offer.eol < today()) return 'distribution'
  return 'until'
}

/** The support facts of a line: "Supported until …", "Support ended on …", or that the distribution maintains it. */
export function supportText(offer: Offer): string {
  const { t } = i18n.global
  const state = supportState(offer)
  if (!state || !offer.eol) return ''
  return t(`software.eol.${state}`, { date: formatIsoDate(offer.eol) })
}

/** Facts about a line for choosing it: "Recommended · LTS · Supported until 2028-12-31". */
export function lineFacts(offer: Offer): string {
  const { t } = i18n.global
  const parts: string[] = []
  if (offer.installed) parts.push(t('software.installed'))
  // An installed line past its upstream support says when that ended (below)
  // rather than why it cannot be installed: it is installed.
  if (!isAvailable(offer) && !isEndOfLifeInstalled(offer)) {
    parts.push(reasonText(offer))
    return parts.join(' · ')
  }
  if (offer.recommended) parts.push(t('software.recommended'))
  if (offer.lts) parts.push(t('software.lts'))
  if (offer.mainline) parts.push(t('software.mainline'))
  const support = supportText(offer)
  if (support) parts.push(support)
  return parts.join(' · ')
}

/** The drawer address of a line: "php@8.4". */
export function lineKey(software: string, line: string): string {
  return `${software}@${line}`
}

/** Splits a drawer address; line is "" when the address names the software only. */
export function parseLineKey(value: string): { software: string; line: string } {
  const at = value.lastIndexOf('@')
  return at < 0 ? { software: value, line: '' } : { software: value.slice(0, at), line: value.slice(at + 1) }
}
