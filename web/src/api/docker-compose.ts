// SPDX-License-Identifier: AGPL-3.0-only
//
// Compose projects (internal/modules/docker/compose.go): the panel's own in
// /srv/docker/<name> (files, kept versions, deployments) and those the
// engine runs that the panel did not make (start, stop and restart only).
// .env comes only to those with docker.manage: it holds the secrets.
import { api } from './client'
import type { Job } from './jobs'

export type ComposeState = 'running' | 'partial' | 'stopped' | 'none'

export interface ComposePort {
  /** "" for all addresses, "127.0.0.1" and the like. */
  hostIp: string
  hostPort: number
  containerPort: number
  protocol: string
}

export interface ComposeContainer {
  id: string
  name: string
  image: string
  /** The engine's state ("running", "exited", "paused" ...); status its words. */
  state: string
  status: string
  created: number
  ports: ComposePort[]
}

export interface ComposeService {
  name: string
  containers: ComposeContainer[]
}

export interface ComposeProject {
  name: string
  /** Made by the panel; the others were found on the engine's containers. */
  panel: boolean
  dir?: string
  /** Projects the panel did not make: the files Compose labelled the containers with. */
  configFiles?: string[]
  services: ComposeService[]
  running: number
  total: number
  state: ComposeState
  created?: number
  deployedAt?: number
  /** The files changed since the last deployment. */
  changed?: boolean
  /** compose.yaml is gone. */
  missing?: boolean
  openPorts?: boolean
}

export interface ComposeProjects {
  projects: ComposeProject[]
  /** Why the engine's side is missing (an error code), "" when it answered. */
  engine?: string
  locked: boolean
}

export interface ComposeVersion {
  id: string
  savedAt: number
  composeSize: number
  envSize: number
}

export interface ComposeFiles {
  project: ComposeProject
  compose: string
  /** Only for those with docker.manage. */
  env?: string
  envSize: number
  /** Identifies the files as read: the base of a save. */
  hash: string
  versions: ComposeVersion[]
}

export interface ComposeVersionFiles extends ComposeVersion {
  compose: string
  env?: string
}

export interface ComposeSaveResult {
  hash: string
  changed: boolean
  services: string[]
}

export interface ComposeLogLine {
  service: string
  container: string
  /** RFC 3339 with nanoseconds. */
  time: string
  stream?: string
  text: string
}

export interface ComposeLogs {
  lines: ComposeLogLine[]
  truncated?: boolean
}

export type ComposeControl = 'start' | 'stop' | 'restart'

export interface DeployOptions {
  pull: boolean
  recreate: boolean
  openPorts: boolean
}

function jobOf(request: Promise<{ job: Job }>): Promise<Job> {
  return request.then((body) => body.job)
}

function path(name: string): string {
  return `/docker/compose/${encodeURIComponent(name)}`
}

export function fetchComposeProjects(signal?: AbortSignal): Promise<ComposeProjects> {
  return api.get<ComposeProjects>('/docker/compose', { signal })
}

export function fetchComposeProject(name: string, signal?: AbortSignal): Promise<ComposeFiles> {
  return api.get<ComposeFiles>(path(name), { signal })
}

/** Step-up protected; checked with docker compose config first. */
export function createComposeProject(name: string, compose: string, env: string): Promise<ComposeSaveResult> {
  return api.post<ComposeSaveResult>('/docker/compose', { name, compose, env })
}

/** Step-up protected; `base` is the hash the files were read with. */
export function saveComposeProject(name: string, compose: string, env: string, base: string): Promise<ComposeSaveResult> {
  return api.put<ComposeSaveResult>(path(name), { compose, env, base })
}

export function fetchComposeVersion(name: string, version: string, signal?: AbortSignal): Promise<ComposeVersionFiles> {
  return api.get<ComposeVersionFiles>(`${path(name)}/versions/${encodeURIComponent(version)}`, { signal })
}

/** Step-up protected; a restore is a save, checked the same way. */
export function restoreComposeVersion(name: string, version: string, base: string): Promise<ComposeSaveResult> {
  return api.post<ComposeSaveResult>(`${path(name)}/versions/${encodeURIComponent(version)}/restore`, { base })
}

export function fetchComposeLogs(
  name: string,
  options: { tail?: number; service?: string; since?: string },
  signal?: AbortSignal,
): Promise<ComposeLogs> {
  const query = new URLSearchParams()
  if (options.tail) query.set('tail', String(options.tail))
  if (options.service) query.set('service', options.service)
  if (options.since) query.set('since', options.since)
  const text = query.toString()
  const suffix = text ? `?${text}` : ''
  return api.get<ComposeLogs>(`${path(name)}/logs${suffix}`, { signal })
}

/** Step-up protected. */
export function deployComposeProject(name: string, options: DeployOptions): Promise<Job> {
  return jobOf(api.post(`${path(name)}/deploy`, options))
}

/** Step-up protected. */
export function pullComposeProject(name: string): Promise<Job> {
  return jobOf(api.post(`${path(name)}/pull`))
}

export function controlComposeProject(name: string, action: ComposeControl): Promise<Job> {
  return jobOf(api.post(`${path(name)}/control`, { action }))
}

export function downComposeProject(name: string, volumes: boolean): Promise<Job> {
  return jobOf(api.post(`${path(name)}/down`, { volumes }))
}

export function deleteComposeProject(name: string, volumes: boolean, keepFiles: boolean): Promise<Job> {
  const query = new URLSearchParams({ volumes: String(volumes), keepFiles: String(keepFiles) })
  return jobOf(api.delete(`${path(name)}?${query.toString()}`))
}
