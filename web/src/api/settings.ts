// SPDX-License-Identifier: AGPL-3.0-only
//
// Panel-wide settings: `settings.read` to view, `settings.manage` to change.
import type { CheckupFinding } from '@/settings/checkup'
import type { SecurityChanges, SecuritySettingsView } from '@/settings/security'
import type { ListenPending, ListenScope, ListenStatus } from '@/settings/panelListen'
import { useSessionStore } from '@/stores/session'
import { api } from './client'
import type { ServerCardFields } from './session'

export interface PanelSettings {
  defaultLocale: string
  /** Whether sensitive actions ask for the password again; missing from older servers, which always ask. */
  stepUpRequired?: boolean
}

export async function fetchSettings(): Promise<PanelSettings> {
  const settings = await api.get<PanelSettings>('/settings')
  if (typeof settings.stepUpRequired === 'boolean') useSessionStore().setStepUpRequired(settings.stepUpRequired)
  return settings
}

export function updateDefaultLocale(locale: string): Promise<void> {
  return api.put<void>('/settings/default-locale', { locale })
}

/**
 * Turns re-authentication for sensitive actions on or off for the whole
 * panel (`settings.manage`; turning it off is itself a sensitive action).
 * API tokens stay refused on those actions either way. The session store
 * follows the answer, so whoever calls this needs nothing more.
 */
export async function setStepUp(enabled: boolean): Promise<{ enabled: boolean }> {
  const answer = await api.put<{ enabled: boolean }>('/settings/step-up', { enabled })
  useSessionStore().setStepUpRequired(answer.enabled)
  return answer
}

/** The uploaded logo, as the settings page describes it. */
export interface BrandingLogo {
  /** Where it is served, with its version. */
  url: string
  /** image/png or image/jpeg. */
  type: string
  /** Bytes. */
  size: number
  width: number
  height: number
  sha256: string
}

/** The branding as set (`settings.read`): empty titles stand for the defaults. */
export interface BrandingSettings {
  /** The sidebar title; "" shows defaultTitle. */
  title: string
  /** The browser tab's title; "" follows the sidebar title. */
  tabTitle: string
  defaultTitle: string
  card: ServerCardFields
  /** null while the panel shows its default logo. */
  logo: BrandingLogo | null
}

/** A change of the branding; what is left out stays as it is. */
export interface BrandingChange {
  title?: string
  tabTitle?: string
  card?: ServerCardFields
}

export function fetchBranding(): Promise<BrandingSettings> {
  return api.get<BrandingSettings>('/settings/branding')
}

/** Changes the titles or the server card (`settings.manage`); answers with the branding as stored. */
export function saveBranding(change: BrandingChange): Promise<BrandingSettings> {
  return api.put<BrandingSettings>('/settings/branding', change)
}

/**
 * Uploads the panel's logo (`settings.manage`). The server decides what it
 * takes by decoding the file: a PNG or JPEG image within its limits.
 */
export function uploadLogo(file: Blob): Promise<BrandingSettings> {
  return api.put<BrandingSettings>('/settings/branding/logo', file)
}

/** Goes back to the default logo (`settings.manage`). */
export function resetLogo(): Promise<BrandingSettings> {
  return api.delete<BrandingSettings>('/settings/branding/logo')
}

/**
 * The update channel as chosen. `auto` (the default) follows the installed
 * version: beta while it is a pre-release, stable otherwise.
 */
export type CloudChannel = 'auto' | 'stable' | 'beta'
export const CLOUD_CHANNELS: readonly CloudChannel[] = ['auto', 'stable', 'beta']
/** A channel releases come from: what `auto` stands for is one of these. */
export type EffectiveChannel = 'stable' | 'beta'

/** Where the panel downloads signed public data (messages, release information). */
export interface CloudSettings {
  enabled: boolean
  /** https:// address of the official service or a self-hosted mirror. */
  baseUrl: string
  channel: CloudChannel
}

/** The cloud settings as read, with the address of the official service. */
export interface CloudSettingsView extends CloudSettings {
  defaultBaseUrl: string
  /** The channel updates come from now. */
  effectiveChannel: EffectiveChannel
  /** What `auto` stands for on the installed version. */
  autoChannel: EffectiveChannel
}

export function fetchCloudSettings(): Promise<CloudSettingsView> {
  return api.get<CloudSettingsView>('/settings/cloud')
}

/** Saves the cloud settings (`settings.manage`, step-up). */
export function saveCloudSettings(settings: CloudSettings): Promise<void> {
  return api.put<void>('/settings/cloud', settings)
}

/** A move of the panel to another port, waiting to be confirmed from the new address. */
export interface PanelPortPending {
  id: string
  oldPort: number
  newPort: number
  /** Unix seconds; the panel goes back to the old port after this. */
  expires: number
  /** Who asked for the move. */
  user?: string
}

/** The last move that was not confirmed in time and was rolled back. */
export interface PanelPortRollback {
  id: string
  at: number
  oldPort: number
  newPort: number
  user?: string
}

/** Where the panel listens. */
export interface PanelPortStatus {
  /** The port the panel listens on (the new one while a move waits). */
  port: number
  pending: PanelPortPending | null
  lastRollback: PanelPortRollback | null
}

/** What a move answers: the move, and the token that confirms it from the new address. */
export interface PanelMove {
  pending: PanelPortPending
  token: string
}

/** The lowest port the panel may listen on (it runs without the privilege for lower ones). */
export const PANEL_PORT_MIN = 1024
/** Where random ports are drawn from. */
export const PANEL_RANDOM_MIN = 30000
export const PANEL_RANDOM_MAX = 39999
/** How long a move waits for its confirmation from the new address. */
export const PANEL_MOVE_SECONDS = 120

export function fetchPanelPort(): Promise<PanelPortStatus> {
  return api.get<PanelPortStatus>('/settings/panel-port')
}

/** A free port to suggest; nothing changes. */
export async function randomPanelPort(): Promise<number> {
  return (await api.get<{ port: number }>('/settings/panel-port/random')).port
}

/**
 * Moves the panel (`settings.manage`, step-up). It restarts on the new port
 * right after answering; the move is rolled back unless confirmed from the
 * new address in time (confirmPanelMove).
 */
export function movePanel(port: number): Promise<PanelMove> {
  return api.put<PanelMove>('/settings/panel-port', { port })
}

/** Confirms a move from the new address; needs no session, only the move's token. */
export function confirmPanelMove(id: string, token: string): Promise<void> {
  return api.post<void>('/settings/panel-port/confirm', { id, token })
}

/** Where the panel listens, a switch that waits, and how this page reached it (`settings.read`). */
export function fetchPanelListen(): Promise<ListenStatus> {
  return api.get<ListenStatus>('/settings/panel-listen')
}

/**
 * Switches where the panel listens (`settings.manage`, step-up, browser
 * sessions). It listens per both until the switch is confirmed over the new
 * way in (confirmPanelListen), or goes back after PANEL_MOVE_SECONDS.
 */
export function switchPanelListen(scope: ListenScope): Promise<ListenPending> {
  return api.put<ListenPending>('/settings/panel-listen', { scope })
}

/** Confirms a switch: through the tunnel for local, from another host for all. */
export function confirmPanelListen(id: string): Promise<void> {
  return api.post<void>('/settings/panel-listen/confirm', { id })
}

/** The panel's secret entry path and how long a browser keeps access through it. */
export interface EntrySettings {
  /** "" when the panel has none. */
  entry: string
  /** Hours from opening the entry path (or signing in) until it has to be opened again. */
  hours: number
}

/** The panel's secret entry path and its hours (`settings.manage`, browser sessions). */
export function fetchEntry(): Promise<EntrySettings> {
  return api.get<EntrySettings>('/settings/entry')
}

/**
 * Sets the entry path ("" removes it; `settings.manage`, step-up). The old
 * path and every browser's entry cookie stop working at once; this browser
 * gets a cookie for the new path with the answer.
 */
export async function saveEntry(entry: string): Promise<string> {
  return (await api.put<{ entry: string }>('/settings/entry', { entry })).entry
}

/**
 * Sets how many hours a browser keeps access once it opened the entry path
 * (`settings.manage`, step-up). It applies at once to browsers that opened
 * it before; this browser gets a new cookie for the new time with the
 * answer.
 */
export async function saveEntryHours(hours: number): Promise<number> {
  return (await api.put<{ hours: number }>('/settings/entry-hours', { hours })).hours
}

/** HTTP Basic Auth in front of the panel, behind the entry path. */
export interface BasicAuthSettings {
  enabled: boolean
  /** "" while it is off. */
  username: string
}

/** Whether Basic Auth is on, and its user name (`settings.manage`, browser sessions). */
export function fetchBasicAuth(): Promise<BasicAuthSettings> {
  return api.get<BasicAuthSettings>('/settings/basic-auth')
}

/**
 * Turns Basic Auth on, or gives it a new user name and password
 * (`settings.manage`, step-up). Every other browser's Basic Auth cookie
 * stops working at once; this browser gets one for the new credentials
 * with the answer.
 */
export function saveBasicAuth(username: string, password: string): Promise<BasicAuthSettings> {
  return api.put<BasicAuthSettings>('/settings/basic-auth', { username, password })
}

/** Turns Basic Auth off (`settings.manage`, step-up). */
export function deleteBasicAuth(): Promise<BasicAuthSettings> {
  return api.delete<BasicAuthSettings>('/settings/basic-auth')
}

/**
 * The panel's security settings (`settings.read`): every setting of the
 * server's registry with its kind, value, default and bounds, in the order
 * the page shows them.
 */
export function fetchSecuritySettings(): Promise<SecuritySettingsView> {
  return api.get<SecuritySettingsView>('/settings/security')
}

/**
 * The outward security check-up (`settings.read`): one finding per item,
 * nothing changed. The server reuses what it learnt in the last 30 seconds
 * unless `fresh` asks it to look again.
 */
export async function fetchCheckup(fresh = false): Promise<CheckupFinding[]> {
  return (await api.get<{ findings: CheckupFinding[] }>(fresh ? '/security/checkup?fresh=1' : '/security/checkup')).findings
}

/**
 * Changes security settings in one request (`settings.manage`, step-up):
 * the values by key, null for back to the default. The server checks them
 * as a whole (each against its bounds, then the rules between them) and
 * answers with every setting as stored, or with `settings.security_invalid`
 * naming the refused key. They apply at once to every signed-in session.
 */
export function saveSecuritySettings(values: SecurityChanges): Promise<SecuritySettingsView> {
  return api.put<SecuritySettingsView>('/settings/security', { values })
}
