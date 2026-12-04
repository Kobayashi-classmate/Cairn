// SPDX-License-Identifier: AGPL-3.0-only
//
// The shapes of intrusion prevention's API (api/guard.ts), without imports,
// so that the tab's logic and its tests (views/firewall/guard.ts) can use
// them under Node alone.

/** The sources: failed SSH and panel sign-ins, and requests that did not come through the panel's entry address. */
export type GuardSourceName = 'ssh' | 'panel' | 'probe'
/** The services a ban blocks: SSH's ports or the panel's (a probe's ban blocks the panel's). */
export type GuardService = 'ssh' | 'panel'
export type GuardScope = 'ports' | 'all'

/** A source's settings: maxFailures failures within the window ban for banSeconds. */
export interface GuardSource {
  enabled: boolean
  max_failures: number
  window_seconds: number
  ban_seconds: number
  scope: GuardScope
}

/** The guard's settings beyond the sources' (internal/guard Tuning); seconds, days for history_days. */
export interface GuardTuning {
  max_escalated_seconds: number
  forget_seconds: number
  history_days: number
  exempt_seconds: number
  /** Days an administrator's address is not counted for entry probes; 0: off. */
  admin_probe_days: number
}

export interface GuardSettings {
  enabled: boolean
  ssh: GuardSource
  panel: GuardSource
  /** Always in a status; a change without it keeps what is stored. */
  probe?: GuardSource
  tuning?: GuardTuning
}

/** Where a ban blocks: every port ("all") or a service's ports ("ssh", "panel"). */
export type GuardSet = 'all' | 'ssh' | 'panel'

export interface GuardBan {
  seq: number
  /** The address, or the IPv6 /64, in CIDR form ("203.0.113.9/32"). */
  key: string
  set: GuardSet
  /** "ssh", "panel", "probe" or "manual". */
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
  /** "guard": the guard's own list; "firewall": a trusted address of the firewall; "proxy": a trusted proxy of the panel. */
  from: 'guard' | 'firewall' | 'proxy'
  note?: string
}

export interface GuardView extends GuardSettings {
  /** The settings were ever saved (false on installs upgraded from before the guard). */
  configured: boolean
  own: GuardAllowEntry[]
  allow: GuardAllowed[]
  sshPorts: number[]
  panelPorts: number[]
  /** The panel's trusted proxies as the helper knows them (never banned). */
  proxies: string[]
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
  /** Bans made in the last 24 hours (whole hours), by the daemon's own count. */
  last24h: number
  /** Bans made per day (UTC, "2006-01-02"), the last 30 days that had any. */
  daily: { day: string; count: number }[]
  /** Trusted proxies are set: the panel itself keeps banned clients behind them out of the panel. */
  proxyEnforced: boolean
  /** Requests through trusted proxies the panel refused for a ban, last 24 hours (since cairn-web started). */
  refusedLast24h?: number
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
