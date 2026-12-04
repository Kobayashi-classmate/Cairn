// SPDX-License-Identifier: AGPL-3.0-only
//
// Firewall (`firewall.read` to view, `firewall.manage` to change; every
// change is step-up protected): port rules, trusted and blocked addresses,
// port forwards and ping. While the firewall is on, each change comes back
// with a pending id and is rolled back unless confirmed over a new
// connection within a minute (see useFirewallConfirm), so a change that
// locks the panel out undoes itself.
import { api } from './client'
import type { Job } from './jobs'

export type FirewallBackend = 'nftables' | 'ufw' | 'firewalld' | ''
export type RuleAction = 'allow' | 'deny'
export type RuleProtocol = 'tcp' | 'udp' | 'both'

export const RULE_PROTOCOLS: readonly RuleProtocol[] = ['tcp', 'udp', 'both']

export interface FirewallRule {
  id: string
  action: RuleAction
  protocol: RuleProtocol
  /** Ports and ranges ("80", "8000-8100"). */
  ports: string[]
  /** Addresses or CIDR ranges; empty means anywhere. */
  sources: string[]
  note: string
  /**
   * "" for the user's own rules; "ssh" and "panel" are always allowed;
   * "stream:<code>", "db:<engine>", "docker:container:<name>" and
   * "docker:compose:<project>" were opened by another feature.
   */
  owner: string
}

export type RuleRequest = Omit<FirewallRule, 'id' | 'owner'>

/**
 * Who may connect to SSH from other hosts: every host (the default), only
 * the listed sources, or no other host. This server itself and trusted
 * addresses always can, and connections already open stay up. It is set
 * only while the firewall is on and follows SSH to another port.
 */
export type SshAccessMode = 'open' | 'sources' | 'closed'
export const SSH_ACCESS_MODES: readonly SshAccessMode[] = ['open', 'sources', 'closed']

export interface SshAccess {
  mode: SshAccessMode
  /** Addresses or CIDR ranges, with mode "sources" only. */
  sources?: string[]
}

/**
 * Who may reach the panel's port from other hosts, with the same modes as
 * SSH access: every host, only the listed sources, or no other host (the
 * panel is then reached through an SSH tunnel). This server itself and
 * trusted addresses always can. It follows the panel to another port.
 */
export type PanelAccess = SshAccess

export interface FirewallAddress {
  id: string
  /** An address or a CIDR range. */
  address: string
  /** allow: trusted on every port; deny: blocked on every port. */
  action: RuleAction
  note: string
}

export type AddressRequest = Omit<FirewallAddress, 'id'>

/**
 * Connections arriving on `port` go on to `toPort` of this host (no
 * `toAddress`) or of another IPv4 host. Forwards to another host need the
 * kernel to forward IPv4, which the server switches on while one exists, and
 * are masqueraded so that replies come back through this server.
 */
export interface FirewallForward {
  id: string
  protocol: RuleProtocol
  port: number
  /** An IPv4 address of another host; absent for this host. */
  toAddress?: string
  toPort: number
  note?: string
}

export type ForwardRequest = Omit<FirewallForward, 'id'>

/** A change waiting to be confirmed. */
export interface FirewallPending {
  id: string
  /** Unix seconds; the change is rolled back after this. */
  expires: number
  kind: string
  /**
   * Set once the server failed to undo the change: its time is up and its
   * rules are still in force. It stays pending until a rollback works.
   */
  rollbackFailed?: { at: number; attempts: number; detail: string }
}

export interface FirewallRollback {
  id: string
  at: number
  kind: string
}

export interface FirewallView {
  /** The backend in use, or the one enabling would use ("": none possible). */
  backend: FirewallBackend
  /** The backend's tool is installed (enabling installs it otherwise). */
  installed: boolean
  enabled: boolean
  /** The rules are really in effect. */
  loaded: boolean
  /** Two firewalls are active at once ("ufw_and_firewalld", …); changes are refused. */
  conflict: string
  /**
   * The panel's record of the firewall was lost (an empty state file): it
   * counts as off and the panel does not change the running firewall
   * until it is switched on again.
   */
  stateLost?: boolean
  /** Without systemd the firewall cannot be managed. */
  systemd: boolean
  blockPing: boolean
  sshPorts: number[]
  /**
   * The SSH server's configuration could not be read: `sshPorts` are the
   * ports it listens on now, the ones known before and 22.
   */
  sshUnread: boolean
  /**
   * SSH ports (among `sshPorts`) that the rules in force do not let through
   * yet: SSH was moved outside the panel. The panel lets them through
   * within a minute.
   */
  sshMissing?: number[]
  /** Who may connect to SSH from other hosts; the SSH page changes it. */
  sshAccess: SshAccess
  /** Who may reach the panel from other hosts; the panel settings change it. */
  panelAccess: PanelAccess
  /** The port the panel listens on. */
  panelPort: number
  /** The ports the panel's rule covers: two while a move of the panel waits for confirmation. */
  panelPorts: number[]
  /**
   * The panel listens on this machine only: no rule lets its port in, and
   * panelAccess does not apply (it is kept for when it listens outside again).
   */
  panelLocal?: boolean
  rules: FirewallRule[]
  addresses: FirewallAddress[]
  forwards: FirewallForward[]
  /** The kernel forwards IPv4 packets now (forwards to other hosts need it). */
  ipForward: boolean
  /** Rules not made by the panel, as the backend lists them. */
  external: string[]
  pending: FirewallPending | null
  lastRollback: FirewallRollback | null
  /** The guard of the ports containers publish (absent from older servers). */
  dockerGuard?: DockerGuard
  /** The address the panel sees for this browser. */
  clientIp: string
}

/**
 * The guard of the ports containers publish. Docker translates their
 * connections before the firewall's own rules see them; while the firewall
 * is on and Docker is on the server, the guard lets other hosts reach a
 * published port only when the firewall's rules let that port in.
 */
export interface DockerGuard {
  /** Docker is on this server. */
  docker: boolean
  /** The guard is in force. */
  active: boolean
  /** Why it is not in force while it should be: "nft_missing", "failed". */
  reason?: string
  /** It is being brought up to date (Docker came or went). */
  stale?: boolean
  /** Rules on record that belong to containers or Compose projects. */
  owned?: number
}

/**
 * What the firewall does with a published port: published on a loopback
 * address only; the firewall is off (every host reaches it); the guard is
 * not in force; open to every host; open to some sources; closed (trusted
 * addresses only).
 */
export type DockerExposure = 'local' | 'off' | 'unguarded' | 'open' | 'limited' | 'closed'

/** A port a running container publishes. */
export interface DockerPort {
  container: string
  /** Its Compose project, if any. */
  project?: string
  /** The address it is published on ("0.0.0.0", "::", "127.0.0.1"). */
  hostIp: string
  hostPort: number
  containerPort: number
  protocol: 'tcp' | 'udp'
  exposure: DockerExposure
  /** Who the panel's rules for it belong to: "docker:compose:<project>" or "docker:container:<name>". */
  owner: string
  /** A rule of the owner lets every host in: closing takes it away. */
  managed?: boolean
  /** The rule that lets it in, if any. */
  rule?: string
}

/** The engine as the firewall sees it. */
export type DockerEngineState = 'absent' | 'stopped' | 'unreachable' | 'running'

export interface DockerPorts {
  /** The firewall is on. */
  firewall: boolean
  guard: DockerGuard
  engine: DockerEngineState
  ports: DockerPort[]
}

/** A published port to open or close. */
export interface DockerPortRequest {
  container: string
  port: number
  protocol: 'tcp' | 'udp'
}

/** A port a process listens on for other hosts. */
export interface FirewallListener {
  port: number
  protocol: 'tcp' | 'udp'
  /** The process's name, when known. */
  process?: string
}

/**
 * What switching the firewall on would do now, worked out by the server the
 * way switching on does it (the first-run wizard shows it first).
 */
export interface FirewallPlan {
  /** The firewall that would be used. */
  backend: FirewallBackend
  /** It runs already: nothing more closes. */
  active: boolean
  /** Packages installed first (the firewall's tool is missing). */
  install: string[]
  /**
   * Rules that let every host through: SSH (unless limited), the panel,
   * 80 and 443 when asked for (note "web"), and the rules on record.
   */
  open: FirewallRule[]
  sshPorts: number[]
  /** The SSH server's configuration could not be read: the SSH ports are partly a guess. */
  sshUnread?: boolean
  /** Ports processes listen on for other hosts now that would be closed to them. */
  closing: FirewallListener[]
}

/** What a change answers; no pending change while the firewall is off. */
export interface ChangeResult {
  pending: FirewallPending | null
}

/** Most ports and sources per rule, longest note, most forwards. */
export const PORTS_MAX = 15
export const SOURCES_MAX = 20
export const NOTE_MAX = 64
export const FORWARDS_MAX = 100
/** Seconds a change waits for its confirmation. */
export const CONFIRM_SECONDS = 60

function jobOf(request: Promise<{ job: Job }>): Promise<Job> {
  return request.then((body) => body.job)
}

export async function fetchFirewall(signal?: AbortSignal): Promise<FirewallView> {
  const view = await api.get<FirewallView>('/firewall', { signal })
  // The server leaves out what is empty: the sources of a rule that applies
  // to every address, a missing note, and the owner of the user's own rules.
  for (const rule of view.rules ?? []) {
    rule.sources ??= []
    rule.note ??= ''
    rule.owner ??= ''
  }
  for (const entry of view.addresses ?? []) entry.note ??= ''
  view.forwards ??= []
  // Older servers did not tell.
  view.panelAccess ??= { mode: 'open' }
  if (!view.panelPorts?.length) view.panelPorts = [view.panelPort]
  return view
}

export function addRule(body: RuleRequest): Promise<ChangeResult & { rule: FirewallRule }> {
  return api.post('/firewall/rules', body)
}

/** For rules opened by another feature only the sources change. */
export function updateRule(id: string, body: RuleRequest): Promise<ChangeResult> {
  return api.put(`/firewall/rules/${encodeURIComponent(id)}`, body)
}

export function deleteRule(id: string): Promise<ChangeResult> {
  return api.delete(`/firewall/rules/${encodeURIComponent(id)}`)
}

export function addAddress(body: AddressRequest): Promise<ChangeResult & { address: FirewallAddress }> {
  return api.post('/firewall/addresses', body)
}

export function deleteAddress(id: string): Promise<ChangeResult> {
  return api.delete(`/firewall/addresses/${encodeURIComponent(id)}`)
}

export function addForward(body: ForwardRequest): Promise<ChangeResult & { forward: FirewallForward }> {
  return api.post('/firewall/forwards', body)
}

export function updateForward(id: string, body: ForwardRequest): Promise<ChangeResult & { forward: FirewallForward }> {
  return api.put(`/firewall/forwards/${encodeURIComponent(id)}`, body)
}

export function deleteForward(id: string): Promise<ChangeResult> {
  return api.delete(`/firewall/forwards/${encodeURIComponent(id)}`)
}

/** The ports running containers publish, with what the firewall does with each. */
export async function fetchDockerPorts(signal?: AbortSignal): Promise<DockerPorts> {
  const out = await api.get<DockerPorts>('/firewall/docker', { signal })
  out.ports ??= []
  return out
}

/** Lets every host reach a published port, with a rule of the container's (or its project's). */
export function openDockerPort(body: DockerPortRequest): Promise<ChangeResult> {
  return api.post('/firewall/docker/open', body)
}

/** Takes the container's (or its project's) rule for a published port away. */
export function closeDockerPort(body: DockerPortRequest): Promise<ChangeResult> {
  return api.post('/firewall/docker/close', body)
}

export function setPingBlocked(block: boolean): Promise<ChangeResult> {
  return api.put('/firewall/ping', { block })
}

/** Limits who may connect to SSH, or lifts the limit; only while the firewall is on. */
export function setSshAccess(body: SshAccess): Promise<ChangeResult> {
  return api.put('/firewall/ssh-access', body)
}

/** Limits who may reach the panel, or lifts the limit; only while the firewall is on. */
export function setPanelAccess(body: PanelAccess): Promise<ChangeResult> {
  return api.put('/firewall/panel-access', body)
}

/**
 * What switching the firewall on would do; with `web`, 80 and 443 are
 * opened as well when there are no rules yet (see enableFirewall).
 */
export async function fetchFirewallPlan(web: boolean, signal?: AbortSignal): Promise<FirewallPlan> {
  const plan = await api.get<FirewallPlan>(`/firewall/plan${web ? '?web=true' : ''}`, { signal })
  for (const rule of plan.open ?? []) {
    rule.sources ??= []
    rule.note ??= ''
    rule.owner ??= ''
  }
  plan.open ??= []
  plan.install ??= []
  plan.closing ??= []
  return plan
}

/**
 * Installs the backend if needed; the job's result names the change to
 * confirm. `web` opens 80 and 443 to everyone as well when there are no
 * rules yet (the first-run wizard, when web software is chosen or sites
 * exist).
 */
export function enableFirewall(options: { web?: boolean } = {}): Promise<Job> {
  return jobOf(api.post('/firewall/enable', options.web ? { web: true } : undefined))
}

export function disableFirewall(): Promise<Job> {
  return jobOf(api.post('/firewall/disable'))
}

/** Confirms a change; must go over a new connection (the server closed the old one). */
export function confirmChange(id: string): Promise<void> {
  return api.post<void>('/firewall/confirm', { id })
}

/** Undoes a pending change now instead of waiting for its rollback. */
export function rollbackChange(id: string): Promise<void> {
  return api.post<void>('/firewall/rollback', { id })
}

/** A port ("22") or a range ("8000-8100") the backend accepts. */
export function isPortSpec(value: string): boolean {
  const match = /^(\d{1,5})(?:-(\d{1,5}))?$/.exec(value.trim())
  if (!match) return false
  const low = Number(match[1])
  const high = match[2] === undefined ? low : Number(match[2])
  return low >= 1 && high <= 65535 && low <= high && (match[2] === undefined || low < high)
}

/** A port forwards may use: 1–65535. */
export function isPort(value: number): boolean {
  return Number.isInteger(value) && value >= 1 && value <= 65535
}

/**
 * An IPv4 address a forward may lead to: another host, so not loopback,
 * unspecified, multicast or the broadcast address (as the server checks).
 */
export function isForwardTarget(value: string): boolean {
  const match = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(value)
  if (!match) return false
  const parts = match.slice(1).map(Number)
  if (parts.some((part, i) => part > 255 || (match[i + 1]!.length > 1 && match[i + 1]!.startsWith('0')))) return false
  const [a, b, c, d] = parts as [number, number, number, number]
  if (a === 127 || (a === 0 && b === 0 && c === 0 && d === 0)) return false
  if (a >= 224 && a <= 239) return false
  return !(a === 255 && b === 255 && c === 255 && d === 255)
}
