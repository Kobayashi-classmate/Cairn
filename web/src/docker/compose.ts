// SPDX-License-Identifier: AGPL-3.0-only
//
// Compose projects as the page shows them: the client-side mirror of the
// name rule (internal/helperapi/docker_names.go; the server checks again),
// a project's state as a tone, the starter files of a new project, and the
// line comparison of a kept version with the current files.
import type { ComposeState } from '@/api/docker-compose'
import type { Tone } from '@/lib/tone'

/** Compose's project names: lower-case letters, digits, "-" and "_", starting with a letter or digit; at most 63. */
export function isComposeName(value: string): boolean {
  return /^[a-z0-9][a-z0-9_-]{0,62}$/.test(value)
}

/** Limits of the files, as the server has them. */
export const COMPOSE_MAX = 512 * 1024
export const ENV_MAX = 64 * 1024

export const COMPOSE_TONE: Record<ComposeState, Tone> = {
  running: 'success',
  partial: 'warning',
  stopped: 'neutral',
  none: 'neutral',
}

/** Where a project's files are, as the panel makes them. */
export function projectDir(name: string): string {
  return `/srv/docker/${name}`
}

export type StarterId = 'blank' | 'web' | 'database'
export const STARTERS: readonly StarterId[] = ['web', 'database', 'blank']

/** A random password for a starter's .env: letters and digits, no character a .env would need quoted. */
export function randomSecret(length = 24): string {
  const alphabet = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789'
  const bytes = crypto.getRandomValues(new Uint8Array(length))
  let out = ''
  for (const b of bytes) out += alphabet[b % alphabet.length]
  return out
}

/**
 * The files a new project starts from. Ports are published on 127.0.0.1
 * only (the panel's default); a reverse proxy site can point at them.
 */
export function starterFiles(id: StarterId, secret: () => string = randomSecret): { compose: string; env: string } {
  switch (id) {
    case 'web':
      return {
        compose: [
          'services:',
          '  web:',
          '    image: nginx:alpine',
          '    restart: unless-stopped',
          '    ports:',
          '      - "127.0.0.1:${WEB_PORT}:80"',
          '    volumes:',
          '      - ./html:/usr/share/nginx/html:ro',
          '',
        ].join('\n'),
        env: 'WEB_PORT=8080\n',
      }
    case 'database':
      return {
        compose: [
          'services:',
          '  db:',
          '    image: mariadb:11',
          '    restart: unless-stopped',
          '    environment:',
          '      MARIADB_DATABASE: app',
          '      MARIADB_USER: app',
          '      MARIADB_PASSWORD: ${DB_PASSWORD}',
          '      MARIADB_ROOT_PASSWORD: ${DB_ROOT_PASSWORD}',
          '    ports:',
          '      - "127.0.0.1:3307:3306"',
          '    volumes:',
          '      - db:/var/lib/mysql',
          '',
          'volumes:',
          '  db:',
          '',
        ].join('\n'),
        env: `DB_PASSWORD=${secret()}\nDB_ROOT_PASSWORD=${secret()}\n`,
      }
    default:
      return { compose: 'services:\n  app:\n    image: busybox:stable\n    command: ["sleep", "infinity"]\n', env: '' }
  }
}

export type DiffKind = 'same' | 'add' | 'del'
export interface DiffLine {
  kind: DiffKind
  text: string
  /** Line numbers in the old and the new text (0 where the line is not in it). */
  old: number
  new: number
}

/** Above this many line pairs the comparison is not made (it would freeze the page). */
export const DIFF_LIMIT = 4_000_000

function splitLines(text: string): string[] {
  if (text === '') return []
  const lines = text.split('\n')
  if (lines[lines.length - 1] === '') lines.pop()
  return lines
}

/**
 * The lines of `before` and `after` with what was removed and added, by the
 * longest common sequence of lines; null when the texts are too large to
 * compare here.
 */
export function lineDiff(before: string, after: string): DiffLine[] | null {
  const a = splitLines(before)
  const b = splitLines(after)
  // The common start and end need no table.
  let start = 0
  while (start < a.length && start < b.length && a[start] === b[start]) start++
  let endA = a.length
  let endB = b.length
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA--
    endB--
  }
  const n = endA - start
  const m = endB - start
  if (n * m > DIFF_LIMIT) return null
  // lcs[i][j]: the longest common sequence of a[start+i..endA) and b[start+j..endB).
  const width = m + 1
  const lcs = new Uint32Array((n + 1) * width)
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i * width + j] =
        a[start + i] === b[start + j] ? lcs[(i + 1) * width + j + 1]! + 1 : Math.max(lcs[(i + 1) * width + j]!, lcs[i * width + j + 1]!)
    }
  }
  const out: DiffLine[] = []
  let oldNo = 0
  let newNo = 0
  const same = (text: string) => out.push({ kind: 'same', text, old: ++oldNo, new: ++newNo })
  for (let k = 0; k < start; k++) same(a[k]!)
  let i = 0
  let j = 0
  while (i < n || j < m) {
    if (i < n && j < m && a[start + i] === b[start + j]) {
      same(a[start + i]!)
      i++
      j++
    } else if (i < n && (j >= m || lcs[(i + 1) * width + j]! >= lcs[i * width + j + 1]!)) {
      // Removed lines come before the lines that replace them.
      out.push({ kind: 'del', text: a[start + i]!, old: ++oldNo, new: 0 })
      i++
    } else {
      out.push({ kind: 'add', text: b[start + j]!, old: 0, new: ++newNo })
      j++
    }
  }
  for (let k = endA; k < a.length; k++) same(a[k]!)
  return out
}

/** How many lines a comparison adds and removes. */
export function diffStats(lines: readonly DiffLine[]): { added: number; removed: number } {
  let added = 0
  let removed = 0
  for (const line of lines) {
    if (line.kind === 'add') added++
    else if (line.kind === 'del') removed++
  }
  return { added, removed }
}

/** The address of a container's drawer on the containers tab. */
export function containerLocation(name: string): { query: Record<string, string> } {
  return { query: { tab: 'containers', open: `container:${name}` } }
}

/** The time of a log line in milliseconds (0 when it has none). */
export function logLineTime(time: string): number {
  const ms = Date.parse(time)
  return Number.isNaN(ms) ? 0 : ms
}
