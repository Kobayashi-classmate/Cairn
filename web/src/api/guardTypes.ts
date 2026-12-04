// SPDX-License-Identifier: AGPL-3.0-only
//
// The shapes of intrusion prevention's API (api/guard.ts), without imports,
// so that the tab's logic and its tests (views/firewall/guard.ts) can use
// them under Node alone.

export type GuardSourceName = 'ssh' | 'panel'
export type GuardScope = 'ports' | 'all'

/** A source's settings: maxFailures failures within the window ban for banSeconds. */
export interface GuardSource {
  enabled: boolean
  max_failures: number
  window_seconds: number
  ban_seconds: number
  scope: GuardScope
}

export interface GuardSettings {
  enabled: boolean
  ssh: GuardSource
  panel: GuardSource
}

/** Where a ban blocks: every port ("all") or a service's ports ("ssh", "panel"). */
export type GuardSet = 'all' | 'ssh' | 'panel'

export interface GuardBan {
  seq: number
  /** The address, or the IPv6 /64, in CIDR form ("203.0.113.9/32"). */
  key: string
  set: GuardSet
  /** "ssh", "panel" or "manual". */
  source: string
  /** Unix seconds. */
  start: number
  end: number
  offence: number
  reason?: string
  /** The user name tried, cleaned by the engine; text only, never HTML. */
  user?: string
}

/** Why a ban ended. */
export type GuardEndReason = 'expired' | 'unbanned' | 'allowed'

export interface GuardRecord extends GuardBan {
  ended: number
  end_reason: GuardEndReason
}

export interface GuardDaemon {
  enabled: boolean
  /** The nftables table is loaded. */
  table: boolean
  seq: number
  /** Without guard.manage, the bans carry no user names. */
  bans: GuardBan[]
  /**
   * Keys that reach the panel's ports whatever they are banned in
   * (administrators at work in the panel); only for callers with
   * guard.manage, left out otherwise.
   */
  exempt?: string[]
  tracked: number
}

/** Where an entry of the guard's own list came from. */
export type GuardOrigin = 'install' | 'panel' | 'cli'

export interface GuardAllowEntry {
  address: string
  note?: string
  origin: GuardOrigin
  added: number
}

export interface GuardAllowed {
  address: string
  /** "guard": the guard's own list; "firewall": a trusted address of the firewall. */
  from: 'guard' | 'firewall'
  note?: string
}

export interface GuardView extends GuardSettings {
  /** The settings were ever saved (false on installs upgraded from before the guard). */
  configured: boolean
  own: GuardAllowEntry[]
  allow: GuardAllowed[]
  sshPorts: number[]
  panelPorts: number[]
  systemd: boolean
  /** cairn-guard.service is active. */
  active: boolean
  /** The daemon answered. */
  running: boolean
  daemon?: GuardDaemon
  /** This browser's address as the server sees it. */
  clientIp: string
  /**
   * The trusted proxy this browser's requests come through, for callers
   * with guard.manage; absent when none. Neither it nor clientIp can be
   * banned by hand.
   */
  peer?: string
  /** Bans made since midnight (the server's time). */
  today: number
  /**
   * The panel is reached through SSH tunnels (it listens on this machine
   * only): SSH is the only way in (absent from older servers).
   */
  tunnelScope?: boolean
}

export interface GuardUnbanRequest {
  /** "" or absent for every set. */
  set?: GuardSet | ''
  address?: string
  all?: boolean
}

export interface GuardBanRequest {
  address: string
  seconds: number
}

export interface GuardAllowRequest {
  address: string
  note?: string
}
