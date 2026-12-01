// SPDX-License-Identifier: AGPL-3.0-only
//
// Moving the panel to another port, as the browser sees it. The server
// restarts on the new port right after it answers the move; this page then
// opens the new address, where the move is confirmed with its token. The
// token travels in the address's fragment, which the browser never sends
// to a server, and the page there takes it out of the address at once.
import { API_BASE } from '@/api/client'

/** The path of the page that confirms a move (a public route). */
export const MOVED_PATH = 'port-moved'

/** What the page at the new address needs to confirm the move. */
export interface MoveTicket {
  id: string
  token: string
  /** Where the panel was: the way back if the move is gone. */
  oldPort: number
}

/** The panel's address as this browser reaches it, on another port and path. */
export function addressOn(port: number, path = '', hash = ''): string {
  const url = new URL(import.meta.env.BASE_URL + path, window.location.href)
  url.port = String(port)
  url.hash = hash
  return url.toString()
}

/** The fragment that carries a move to the page at the new address. */
export function moveFragment(ticket: MoveTicket): string {
  return `${ticket.id}.${ticket.token}.${ticket.oldPort}`
}

/** Reads moveFragment's output ("#" allowed in front); null when it is not one. */
export function parseMoveFragment(fragment: string): MoveTicket | null {
  const match = /^#?(p[0-9a-f]{15})\.([A-Za-z0-9_-]{43})\.(\d{1,5})$/.exec(fragment)
  if (!match) return null
  const oldPort = Number(match[3])
  if (oldPort < 1 || oldPort > 65535) return null
  return { id: match[1] as string, token: match[2] as string, oldPort }
}

/** A port the panel may move to: a whole number from `min` to 65535. */
export function parsePort(value: string, min: number): number | null {
  const text = value.trim()
  if (!/^\d{1,5}$/.test(text)) return null
  const port = Number(text)
  return port >= min && port <= 65535 ? port : null
}

/** This page reaches the panel through a tunnel to the server itself (localhost). */
export function throughTunnel(hostname = window.location.hostname): boolean {
  return hostname === 'localhost' || hostname === '[::1]' || /^127(\.\d{1,3}){3}$/.test(hostname)
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

/**
 * Waits until the server this page came from stops answering (it restarts
 * on the new port), at most `limitMs`, then `settleMs` more for the new
 * one to start. The new address cannot be asked from here: the page may
 * only connect to its own origin, which includes the port.
 */
export async function awaitRestart(limitMs = 20_000, settleMs = 2_500): Promise<void> {
  const until = Date.now() + limitMs
  while (Date.now() < until) {
    try {
      await fetch(`${API_BASE}/meta`, { cache: 'no-store', credentials: 'omit' })
    } catch {
      break
    }
    await sleep(500)
  }
  await sleep(settleMs)
}
