// SPDX-License-Identifier: AGPL-3.0-only
//
// The Docker engine as the page shows it: its state in one word, and the
// client-side mirrors of the settings' rules (internal/helperapi/docker.go;
// the server checks again). Shared by the engine tab and the later tabs,
// which need to know whether the engine can be asked at all.
import type { DockerSettings, DockerStatus } from '@/api/docker'
import type { Tone } from '@/lib/tone'

/**
 * The engine in one word: none (not installed), stopped, failed, old (too
 * old for the panel), silent (runs but does not answer) or ready.
 */
export type EngineState = 'none' | 'stopped' | 'failed' | 'old' | 'silent' | 'ready'

export function engineState(st: DockerStatus): EngineState {
  if (!st.installed && st.origin === '' && !st.reachable) return 'none'
  if (st.service === 'failed') return 'failed'
  if (st.reachable) return st.supported ? 'ready' : 'old'
  if (st.service === 'stopped') return 'stopped'
  return 'silent'
}

export const ENGINE_TONE: Record<EngineState, Tone> = {
  none: 'neutral',
  stopped: 'neutral',
  failed: 'destructive',
  old: 'warning',
  silent: 'warning',
  ready: 'success',
}

/** Limits of the settings, as the server has them. */
export const MIRRORS_MAX = 10
export const MIRROR_MAX = 255
export const LOG_FILES_MAX = 100

/** An https URL with a host, without credentials, a query or a fragment. */
export function isMirrorUrl(value: string): boolean {
  if (value.length === 0 || value.length > MIRROR_MAX || /[\s\p{Cc}]/u.test(value)) return false
  let url: URL
  try {
    url = new URL(value)
  } catch {
    return false
  }
  return (
    url.protocol === 'https:' &&
    url.hostname !== '' &&
    !url.hostname.startsWith('[') &&
    url.username === '' &&
    url.password === '' &&
    url.search === '' &&
    url.hash === '' &&
    !value.includes('?') &&
    !value.includes('#')
  )
}

export type LogUnit = 'k' | 'm' | 'g'
export const LOG_UNITS: readonly LogUnit[] = ['k', 'm', 'g']

/** "10m" as an amount and its unit; null when it is not one. */
export function parseLogSize(value: string): { amount: number; unit: LogUnit } | null {
  const match = /^([1-9]\d{0,4})([kmg])$/.exec(value)
  return match ? { amount: Number(match[1]), unit: match[2] as LogUnit } : null
}

/** An amount and unit as the server takes them ("10m"); "" when the amount is not 1 to 99999. */
export function formatLogSize(amount: string, unit: LogUnit): string {
  const text = amount.trim()
  return /^[1-9]\d{0,4}$/.test(text) ? `${text}${unit}` : ''
}

/** Whether two sets of settings are the same (mirrors in their order). */
export function sameSettings(a: DockerSettings, b: DockerSettings): boolean {
  return (
    a.liveRestore === b.liveRestore &&
    a.logMaxSize === b.logMaxSize &&
    a.logMaxFiles === b.logMaxFiles &&
    a.registryMirrors.length === b.registryMirrors.length &&
    a.registryMirrors.every((mirror, i) => mirror === b.registryMirrors[i])
  )
}

/** A registry to log in to: "docker.io" or a lower-case host name or IPv4 address, with a port perhaps. */
export function isRegistry(value: string): boolean {
  if (value === 'docker.io') return true
  const match = /^([a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*)(?::([1-9]\d{0,4}))?$/.exec(value)
  if (!match || (match[1]?.length ?? 0) > 253) return false
  return match[2] === undefined || Number(match[2]) <= 65535
}

/** A user name the server accepts: printable, without ":". */
export function isRegistryUser(value: string): boolean {
  return value.length > 0 && value.length <= 255 && !value.includes(':') && !/\p{Cc}/u.test(value)
}

/** A password or token the server accepts: one line, at most 8 KiB. */
export function isRegistryPassword(value: string): boolean {
  return value.length > 0 && value.length <= 8192 && !/\p{Cc}/u.test(value)
}
