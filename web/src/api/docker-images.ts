// SPDX-License-Identifier: AGPL-3.0-only
//
// Docker images (`docker.read` to view, `docker.manage` to pull, remove
// and prune). Pulls and prunes are jobs.
import { api } from './client'
import type { Job } from './jobs'

export interface DockerImage {
  id: string
  /** "nginx:1.30"; none for a dangling image. */
  tags: string[]
  /** "nginx@sha256:…". */
  digests: string[]
  size: number
  /** Unix seconds. */
  created: number
  /** Containers made from it, running or not. */
  containers: number
  dangling: boolean
}

export interface DockerImageLayer {
  /** Empty for a layer that is not an image of its own. */
  id: string
  created: number
  createdBy: string
  size: number
  comment?: string
  tags?: string[]
}

export interface DockerImageDetail {
  id: string
  tags: string[]
  digests: string[]
  /** RFC 3339. */
  created: string
  size: number
  architecture: string
  os: string
  author?: string
  entrypoint: string[]
  cmd: string[]
  /** KEY=VALUE, or names only when `envHidden`. */
  env: string[]
  envHidden?: boolean
  workingDir?: string
  user?: string
  exposedPorts: string[]
  volumes: string[]
  labels: Record<string, string>
  history: DockerImageLayer[]
  /** Names of the containers made from it. */
  containers: string[]
}

function jobOf(request: Promise<{ job: Job }>): Promise<Job> {
  return request.then((body) => body.job)
}

/** An image in a path: its ID or a reference (slashes encoded). */
const path = (ref: string) => `/docker/images/${encodeURIComponent(ref)}`

export async function fetchImages(signal?: AbortSignal): Promise<DockerImage[]> {
  return (await api.get<{ images: DockerImage[] }>('/docker/images', { signal })).images
}

export function fetchImage(ref: string, signal?: AbortSignal): Promise<DockerImageDetail> {
  return api.get<DockerImageDetail>(path(ref), { signal })
}

/** A job; "latest" when the reference has neither tag nor digest. */
export function pullImage(image: string): Promise<Job> {
  return jobOf(api.post('/docker/images/pull', { image }))
}

/** By ID: every tag of it; by reference: that tag. */
export function removeImage(ref: string, force: boolean): Promise<{ untagged: string[]; deleted: string[] }> {
  return api.delete<{ untagged: string[]; deleted: string[] }>(`${path(ref)}${force ? '?force=1' : ''}`)
}

/** A job: the dangling images, or with `all` every image no container uses. */
export function pruneImages(all: boolean): Promise<Job> {
  return jobOf(api.post('/docker/images/prune', { all }))
}
