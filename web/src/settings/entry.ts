// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's secret entry path (settings › General): the rules the server
// checks (internal/config: CheckNewEntry, ValidEntryHours), a random path
// like the one a first install gets, and the address it makes.

/** Lower-case letters and digits without the look-alikes 0, 1, i, l and o. */
const ALPHABET = 'abcdefghjkmnpqrstuvwxyz23456789'
const RANDOM_LENGTH = 12

export const ENTRY_MIN = 6
export const ENTRY_MAX = 64

/** How many hours a browser may keep access through the entry path (internal/config: EntryHoursMin, EntryHoursMax). */
export const ENTRY_HOURS_MIN = 1
export const ENTRY_HOURS_MAX = 720

/**
 * First path segments the panel uses itself: the API, the web UI's files
 * and the router's pages (src/router), the page after a port change
 * included. The server refuses them too (internal/config: entryReserved).
 */
const RESERVED = new Set([
  'api', 'assets', 'setup', 'login', 'welcome', 'sites', 'certs', 'databases', 'files', 'terminal',
  'cron', 'backups', 'logs', 'firewall', 'ssh', 'host', 'software', 'jobs', 'users', 'messages', 'audit', 'settings',
  'docker', 'port-moved',
])

/** Why a path is refused (the server's validation rule), or null when it is fine. */
export function entryRule(value: string): 'entry' | 'entry_reserved' | null {
  if (value.length < ENTRY_MIN || value.length > ENTRY_MAX || !/^[A-Za-z0-9_-]+$/.test(value)) return 'entry'
  return RESERVED.has(value.toLowerCase()) ? 'entry_reserved' : null
}

/** A new random path: 12 characters, every one equally likely. */
export function randomEntry(): string {
  // Bytes from 248 up are skipped: 248 is the largest multiple of 31.
  const limit = 256 - (256 % ALPHABET.length)
  let out = ''
  while (out.length < RANDOM_LENGTH) {
    for (const b of crypto.getRandomValues(new Uint8Array(32))) {
      if (b < limit && out.length < RANDOM_LENGTH) out += ALPHABET[b % ALPHABET.length]
    }
  }
  return out
}

/** The address the panel answers at with this entry path, from this page's origin. */
export function entryUrl(entry: string, origin = window.location.origin): string {
  return `${origin}/${entry}`
}

/** The address with the path replaced by bullets, for showing on screen. */
export function maskedEntryUrl(origin = window.location.origin): string {
  return `${origin}/••••••••••••`
}

/**
 * The hours a browser keeps access through the entry path, from what was
 * typed: a whole number within the server's bounds, or null.
 */
export function parseEntryHours(text: string): number | null {
  const value = text.trim()
  if (!/^\d{1,4}$/.test(value)) return null
  const hours = Number(value)
  return hours >= ENTRY_HOURS_MIN && hours <= ENTRY_HOURS_MAX ? hours : null
}
