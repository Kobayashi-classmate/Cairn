// SPDX-License-Identifier: AGPL-3.0-only
//
// Where the panel listens (settings › Panel): on all its addresses, or on
// this machine only, reached through an SSH tunnel. The shapes the server
// sends (GET /settings/panel-listen) and the page's logic: the tunnel's
// command, the address to open through it, what the page shows while a
// switch waits, and whether this page may confirm it. Kept free of
// imports with effects so that `npm test` runs it with Node alone
// (panelListen.test.ts).

export type ListenScope = 'all' | 'local'

/** A switch waiting for its confirmation. */
export interface ListenPending {
  id: string
  from: ListenScope
  to: ListenScope
  /** Unix seconds; the switch goes back after this. */
  expires: number
  user?: string
}

/** The last switch that was not confirmed in time and went back. */
export interface ListenRollback {
  id: string
  at: number
  from: ListenScope
  to: ListenScope
  user?: string
}

/** How this page's request reached the panel. */
export interface ListenConnection {
  peer: string
  /** From this machine without forwarding headers: it confirms a switch to local. */
  tunnel: boolean
  /** From another host: it confirms a switch to all. */
  outside: boolean
  /** A trusted proxy forwarded the request (absent from older servers). */
  viaProxy?: boolean
}

/** What the panel's process really listens on. */
export interface ListenEffective {
  addresses: string[]
  /** Every listener is on a loopback address. */
  localOnly: boolean
  /** 127.0.0.1 is served now: a tunnel to it works. */
  loopback: boolean
}

/** GET /settings/panel-listen. */
export interface ListenStatus {
  scope: ListenScope
  port: number
  pending: ListenPending | null
  lastRollback: ListenRollback | null
  /** A move of the panel's port waits: no switch until it is done. */
  portPending: boolean
  /** The SSH server's ports (the first one goes into the command). */
  sshPorts: number[]
  connection: ListenConnection
  /** What the process listens on; null when not known (older servers: absent). */
  effective?: ListenEffective | null
  /** The process does not listen as the scope in force says (a restart is owed). */
  restartNeeded?: boolean
  /** Client addresses of the SSH tunnels to the panel now. */
  tunnels?: string[]
  /** Never-block entries intrusion prevention keeps for a tunnel's client. */
  neverBlocked?: string[]
}

/** A host name as ssh takes it: an IPv6 address without its brackets. */
export function sshHost(hostname: string): string {
  return hostname.replace(/^\[(.*)\]$/, '$1')
}

/** The placeholder for the server's address when the page cannot tell it. */
export const SERVER_PLACEHOLDER = 'SERVER'

/**
 * The server's address for the tunnel's command: the host this browser
 * uses, unless that is no address of the server's own (localhost or a
 * loopback address: the page came through a tunnel; a trusted proxy's
 * host name) — then null, and the command says SERVER.
 */
export function commandServer(hostname: string, viaProxy = false): string | null {
  const host = sshHost(hostname).toLowerCase()
  if (viaProxy || host === 'localhost' || host === '::1' || /^127(\.\d{1,3}){3}$/.test(host)) return null
  return host
}

/**
 * The command that opens the tunnel on the administrator's computer: the
 * panel's port forwarded to the server's 127.0.0.1, through the server
 * (SERVER when null), on the SSH port when it is not 22. USER is left for
 * the administrator.
 */
export function tunnelCommand(port: number, server: string | null, sshPorts: readonly number[] = []): string {
  const ssh = sshPorts[0]
  const portFlag = ssh !== undefined && ssh !== 22 ? ` -p ${ssh}` : ''
  return `ssh -N -L ${port}:127.0.0.1:${port}${portFlag} USER@${server === null ? SERVER_PLACEHOLDER : sshHost(server)}`
}

/**
 * Whether the card asks for the status again every few seconds: while a
 * switch waits, for a while after this page asked for one (the panel
 * restarts), and while nothing waits on a page that could confirm a
 * switch to the other scope (a tab opened through the tunnel before the
 * switch, which must show the Confirm button without a reload). Not on a
 * page that can confirm nothing.
 */
export function shouldPoll(
  status: Pick<ListenStatus, 'scope' | 'pending' | 'connection'> | null,
  nowSeconds: number,
  requestedAt: number | null,
  settleSeconds = 60,
): boolean {
  if (requestedAt !== null && nowSeconds - requestedAt < settleSeconds) return true
  if (!status) return false
  if (status.pending) return true
  return canConfirm(status.scope === 'local' ? 'all' : 'local', status.connection)
}

/** Whether a switch to local must fit in the window: 127.0.0.1 is not served before it. */
export function loopbackLater(status: Pick<ListenStatus, 'scope' | 'effective'>): boolean {
  return status.scope === 'all' && status.effective?.loopback === false
}

/** The address to open through the tunnel, with the entry path when there is one. */
export function tunnelAddress(port: number, entry = ''): string {
  return `https://localhost:${port}/${entry}`
}

/** What the listen card shows. */
export type ListenPhase =
  /** Nothing waits. */
  | 'idle'
  /** A switch waits, and this page can confirm it. */
  | 'confirm'
  /** A switch waits for a confirmation from elsewhere (the tunnel, or another host). */
  | 'waiting'

export function listenPhase(status: Pick<ListenStatus, 'pending' | 'connection'>, nowSeconds: number): ListenPhase {
  const pending = status.pending
  if (!pending || pending.expires <= nowSeconds) return pending ? 'waiting' : 'idle'
  return canConfirm(pending.to, status.connection) ? 'confirm' : 'waiting'
}

/** Whether a request over this connection counts as the confirmation of a switch to `to`. */
export function canConfirm(to: ListenScope, connection: ListenConnection): boolean {
  return to === 'local' ? connection.tunnel : connection.outside
}

/** Seconds left of a switch, never below 0. */
export function secondsLeft(pending: ListenPending, nowSeconds: number): number {
  return Math.max(0, Math.round(pending.expires - nowSeconds))
}

/** Share of the time left, 0–100, for the pending banner's bar. */
export function timeLeftShare(pending: ListenPending, nowSeconds: number, windowSeconds: number): number {
  if (windowSeconds <= 0) return 0
  return Math.max(0, Math.min(100, (secondsLeft(pending, nowSeconds) / windowSeconds) * 100))
}
