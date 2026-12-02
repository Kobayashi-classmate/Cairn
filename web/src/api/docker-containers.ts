// SPDX-License-Identifier: AGPL-3.0-only
//
// Docker containers (`docker.read` to view, `docker.operate` to start and
// stop them, `docker.manage` to create, rename and remove them and to open
// terminals in them). Creating is a job (the image may be pulled first);
// terminals are joined over a WebSocket like the web terminal's.
import { API_BASE, api } from './client'
import type { Job } from './jobs'
import { withTicket } from './session'

export interface DockerPort {
  /** Host address it is published on; absent when only exposed. */
  ip?: string
  privatePort: number
  publicPort?: number
  type: string
}

export type ContainerState = 'created' | 'running' | 'paused' | 'restarting' | 'removing' | 'exited' | 'dead'

export interface DockerContainer {
  id: string
  name: string
  image: string
  imageId: string
  command: string
  /** Unix seconds. */
  created: number
  state: ContainerState | string
  /** The engine's words ("Up 2 hours"). */
  status: string
  health?: 'healthy' | 'unhealthy' | 'starting'
  ports: DockerPort[]
  labels: Record<string, string>
  /** Compose project and service (from its labels). */
  project?: string
  service?: string
  networks: string[]
}

export interface DockerContainerDetail {
  id: string
  name: string
  image: string
  imageId: string
  /** RFC 3339. */
  created: string
  platform?: string
  state: {
    status: string
    running: boolean
    paused: boolean
    restarting: boolean
    oomKilled: boolean
    dead: boolean
    pid: number
    exitCode: number
    error?: string
    startedAt?: string
    finishedAt?: string
    health?: { status: string; failingStreak: number; output?: string }
  }
  restartCount: number
  entrypoint: string[]
  cmd: string[]
  /** KEY=VALUE, or names only when `envHidden`. */
  env: string[]
  envHidden?: boolean
  workingDir?: string
  user?: string
  hostname?: string
  tty: boolean
  labels: Record<string, string>
  project?: string
  service?: string
  mounts: { type: string; name?: string; source: string; destination: string; mode?: string; rw: boolean }[]
  networkMode: string
  networks: { name: string; ipAddress?: string; ipv6Address?: string; gateway?: string; macAddress?: string; aliases?: string[] }[]
  ports: DockerPort[]
  restartPolicy: string
  restartRetries?: number
  /** Bytes; 0 for no limit. */
  memory: number
  /** Billionths of a CPU; 0 for no limit. */
  nanoCpus: number
  privileged: boolean
  logDriver?: string
}

export interface DockerLogLine {
  /** RFC 3339 with nanoseconds, UTC. */
  time: string
  stream: 'stdout' | 'stderr'
  text: string
}

export interface DockerLogs {
  lines: DockerLogLine[]
  /** Older lines asked for were left out (too much at once). */
  truncated: boolean
}

export interface DockerContainerStats {
  running: boolean
  /** Of one CPU: up to onlineCpus × 100. */
  cpuPercent: number
  onlineCpus: number
  memoryUsage: number
  memoryLimit: number
  memoryPercent: number
  netRx: number
  netTx: number
  blockRead: number
  blockWrite: number
  pids: number
}

export interface DockerContainerTop {
  titles: string[]
  processes: string[][]
}

export type ContainerAction = 'start' | 'stop' | 'restart' | 'kill' | 'pause' | 'unpause'

export interface DockerPortSpec {
  /** "127.0.0.1" for this server only, "" for all addresses. */
  hostIp: string
  hostPort: number
  containerPort: number
  protocol: 'tcp' | 'udp'
  /** Let the port in through the panel's firewall (all addresses only). */
  open?: boolean
}

export interface DockerMountSpec {
  type: 'volume' | 'bind'
  /** A volume's name, or a host directory. */
  source: string
  target: string
  readOnly?: boolean
}

export type RestartPolicy = 'no' | 'always' | 'unless-stopped' | 'on-failure'

export interface DockerContainerCreate {
  image: string
  name?: string
  command?: string[]
  /** KEY=VALUE. */
  env?: string[]
  ports?: DockerPortSpec[]
  mounts?: DockerMountSpec[]
  network?: string
  restart?: RestartPolicy
  restartRetries?: number
  /** Bytes. */
  memory?: number
  cpus?: number
  labels?: Record<string, string>
  start: boolean
}

/** An open container terminal. */
export interface ContainerTerminal {
  id: string
  /** The container's ID. */
  container: string
  name: string
  shell: string
  user?: string
  createdAt: number
  attached: boolean
}

function jobOf(request: Promise<{ job: Job }>): Promise<Job> {
  return request.then((body) => body.job)
}

const path = (id: string) => `/docker/containers/${encodeURIComponent(id)}`

export async function fetchContainers(signal?: AbortSignal): Promise<DockerContainer[]> {
  return (await api.get<{ containers: DockerContainer[] }>('/docker/containers', { signal })).containers
}

export function fetchContainer(id: string, signal?: AbortSignal): Promise<DockerContainerDetail> {
  return api.get<DockerContainerDetail>(path(id), { signal })
}

/** The last `tail` lines, or with `since` (a line's time) the lines after it. */
export function fetchContainerLogs(id: string, options: { tail?: number; since?: string }, signal?: AbortSignal): Promise<DockerLogs> {
  const query = new URLSearchParams()
  if (options.tail) query.set('tail', String(options.tail))
  if (options.since) query.set('since', options.since)
  const q = query.toString()
  return api.get<DockerLogs>(`${path(id)}/logs${q ? `?${q}` : ''}`, { signal })
}

export function fetchContainerStats(id: string, signal?: AbortSignal): Promise<DockerContainerStats> {
  return api.get<DockerContainerStats>(`${path(id)}/stats`, { signal })
}

export function fetchContainerProcesses(id: string, signal?: AbortSignal): Promise<DockerContainerTop> {
  return api.get<DockerContainerTop>(`${path(id)}/processes`, { signal })
}

/** `timeout` (seconds) is for stop and restart. */
export function runContainerAction(id: string, action: ContainerAction, timeout?: number): Promise<void> {
  return api.post<void>(`${path(id)}/action`, timeout === undefined ? { action } : { action, timeout })
}

export function renameContainer(id: string, name: string): Promise<void> {
  return api.post<void>(`${path(id)}/rename`, { name })
}

export function removeContainer(id: string, options: { force?: boolean; volumes?: boolean }): Promise<void> {
  const query = new URLSearchParams()
  if (options.force) query.set('force', '1')
  if (options.volumes) query.set('volumes', '1')
  const q = query.toString()
  return api.delete<void>(`${path(id)}${q ? `?${q}` : ''}`)
}

/** Step-up protected; a job (the image is pulled first when missing). */
export function createContainer(spec: DockerContainerCreate): Promise<Job> {
  return jobOf(api.post('/docker/containers', spec))
}

/** Step-up protected. */
export function openContainerTerminal(id: string, options: { shell?: string; user?: string; cols: number; rows: number }): Promise<ContainerTerminal> {
  return api.post<ContainerTerminal>(`${path(id)}/terminals`, options)
}

export async function fetchContainerTerminals(signal?: AbortSignal): Promise<ContainerTerminal[]> {
  return (await api.get<{ sessions: ContainerTerminal[] }>('/docker/terminals', { signal })).sessions
}

export function closeContainerTerminal(id: string): Promise<void> {
  return api.delete<void>(`/docker/terminals/${encodeURIComponent(id)}`)
}

/** WebSocket address of a container terminal, with a new one-time ticket. */
export async function containerTerminalSocketUrl(id: string): Promise<string> {
  const scheme = window.location.protocol === 'https:' ? 'wss' : 'ws'
  const ws = await withTicket(`${API_BASE}/docker/terminals/${encodeURIComponent(id)}/ws`)
  return `${scheme}://${window.location.host}${ws}`
}
