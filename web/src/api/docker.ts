// SPDX-License-Identifier: AGPL-3.0-only
//
// Docker (`docker.read` to view, `docker.operate` to start and stop
// containers and projects, `docker.manage` for everything else). The
// engine: its state, its settings in daemon.json, its service and the
// registry logins. The later parts of the page (containers, images,
// Compose projects, networks, volumes) add their calls in files of their
// own next to this one (api/docker-*.ts).
import { api } from './client'
import type { Job } from './jobs'
import type { InstalledPackage } from './software'

/** The managed settings of daemon.json. */
export interface DockerSettings {
  /** Docker Hub mirrors (https), tried in order. */
  registryMirrors: string[]
  /** Rotation of containers' log files: "10m" and 3; "" and 0 for none. */
  logMaxSize: string
  logMaxFiles: number
  liveRestore: boolean
}

export type DockerService = 'running' | 'stopped' | 'failed' | 'none'

export interface DockerStatus {
  /** The packages of a catalog line are there (whoever installed them). */
  installed: boolean
  software?: string
  line?: string
  packages?: InstalledPackage[]
  /** The catalog origin the panel installed it from, "external", or "" without an engine. */
  origin: string
  service: DockerService
  /** docker.socket's systemd state. */
  socket?: string
  /** The engine answered (a stopped one is not asked). */
  reachable: boolean
  error?: string
  version?: string
  apiVersion?: string
  minApiVersion: string
  supported: boolean
  storageDriver?: string
  rootDir?: string
  cgroupDriver?: string
  cgroupVersion?: string
  logDriver?: string
  os?: string
  containers: { total: number; running: number; paused: number; stopped: number }
  images: number
  warnings: string[]
  /** As in effect: the engine's mirrors and live restore, daemon.json's rotation. */
  settings: DockerSettings
  daemonJson: { path: string; exists: boolean; managed: boolean; invalid?: boolean }
  /** The service can be started and stopped from the panel. */
  systemd: boolean
  /** The server is locked (root access "never"). */
  locked: boolean
}

export type DockerServiceAction = 'start' | 'stop' | 'restart'

export interface DockerRegistry {
  /** "docker.io" or host[:port]. */
  server: string
  username: string
}

/** The engine the panel installed from no source: installed another way. */
export const ORIGIN_EXTERNAL = 'external'

function jobOf(request: Promise<{ job: Job }>): Promise<Job> {
  return request.then((body) => body.job)
}

export function fetchDockerStatus(signal?: AbortSignal): Promise<DockerStatus> {
  return api.get<DockerStatus>('/docker/status', { signal })
}

/** Step-up protected; restarts the engine. */
export function saveDockerSettings(settings: DockerSettings): Promise<Job> {
  return jobOf(api.put('/docker/settings', settings))
}

export function controlDocker(action: DockerServiceAction): Promise<Job> {
  return jobOf(api.post('/docker/service', { action }))
}

export async function fetchDockerRegistries(signal?: AbortSignal): Promise<DockerRegistry[]> {
  return (await api.get<{ registries: DockerRegistry[] }>('/docker/registries', { signal })).registries
}

/** Step-up protected; the engine checks the credentials with the registry first. */
export function loginDockerRegistry(server: string, username: string, password: string): Promise<DockerRegistry> {
  return api.post<DockerRegistry>('/docker/registries', { server, username, password })
}

export function logoutDockerRegistry(server: string): Promise<void> {
  return api.delete<void>(`/docker/registries/${encodeURIComponent(server)}`)
}
