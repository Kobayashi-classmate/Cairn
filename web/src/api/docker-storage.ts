// SPDX-License-Identifier: AGPL-3.0-only
//
// Docker networks, volumes and the cleanup (`docker.read` to view,
// `docker.manage` to change). Networks and volumes change at once; the
// cleanup is a job, whose log lists what went and the space freed.
import { api } from './client'
import type { Job } from './jobs'

export interface DockerIpam {
  subnet: string
  gateway?: string
}

/** A container on a network: running ones have their addresses. */
export interface DockerNetworkMember {
  id: string
  name: string
  state: string
  ipv4?: string
  ipv6?: string
  aliases: string[]
}

export interface DockerNetwork {
  id: string
  name: string
  driver: string
  scope: string
  created?: string
  ipam: DockerIpam[]
  /** No route out of the host. */
  internal: boolean
  ipv6: boolean
  /** One of the engine's own networks (bridge, host, none). */
  builtin: boolean
  /** The Compose project it belongs to. */
  project?: string
  labels: Record<string, string>
  containers: DockerNetworkMember[]
}

export interface NewDockerNetwork {
  name: string
  /** An IPv4 subnet in CIDR form; the engine picks one when empty. */
  subnet?: string
  gateway?: string
  internal: boolean
  labels?: Record<string, string>
}

/** A container that mounts a volume. */
export interface DockerVolumeUser {
  id: string
  name: string
  state: string
  destination: string
  readOnly: boolean
}

export interface DockerVolume {
  name: string
  driver: string
  mountpoint: string
  scope: string
  created?: string
  project?: string
  labels: Record<string, string>
  /** Made by the engine for a container's anonymous mount. */
  anonymous: boolean
  /** Bytes; -1 when unknown. */
  size: number
  /** Containers referencing it; -1 when unknown. */
  refCount: number
  users: DockerVolumeUser[]
}

export interface NewDockerVolume {
  name: string
  labels?: Record<string, string>
}

export interface DiskUsageKind {
  count: number
  active: number
  size: number
  reclaimable: number
}

export interface Prunable {
  count: number
  size: number
}

export interface DockerDiskUsage {
  containers: DiskUsageKind
  images: DiskUsageKind
  volumes: DiskUsageKind
  buildCache: DiskUsageKind
  /** What each cleanup would remove now. */
  prune: {
    containers: Prunable
    networks: Prunable
    danglingImages: Prunable
    unusedImages: Prunable
    buildCache: Prunable
    anonymousVolumes: Prunable
    unusedVolumes: Prunable
  }
}

export type ImagePrune = '' | 'dangling' | 'all'
export type VolumePrune = '' | 'anonymous' | 'all'

export interface DockerPruneRequest {
  containers: boolean
  networks: boolean
  images: ImagePrune
  buildCache: boolean
  volumes: VolumePrune
}

const path = (name: string) => encodeURIComponent(name)

export async function fetchDockerNetworks(signal?: AbortSignal): Promise<DockerNetwork[]> {
  return (await api.get<{ networks: DockerNetwork[] }>('/docker/networks', { signal })).networks
}

export function createDockerNetwork(network: NewDockerNetwork): Promise<DockerNetwork> {
  return api.post<DockerNetwork>('/docker/networks', network)
}

export function removeDockerNetwork(name: string): Promise<void> {
  return api.delete<void>(`/docker/networks/${path(name)}`)
}

export function connectDockerNetwork(network: string, container: string, alias?: string): Promise<void> {
  return api.post<void>(`/docker/networks/${path(network)}/connect`, alias ? { container, alias } : { container })
}

export function disconnectDockerNetwork(network: string, container: string): Promise<void> {
  return api.post<void>(`/docker/networks/${path(network)}/disconnect`, { container })
}

export async function fetchDockerVolumes(signal?: AbortSignal): Promise<{ volumes: DockerVolume[]; sizesKnown: boolean }> {
  return api.get<{ volumes: DockerVolume[]; sizesKnown: boolean }>('/docker/volumes', { signal })
}

export function createDockerVolume(volume: NewDockerVolume): Promise<DockerVolume> {
  return api.post<DockerVolume>('/docker/volumes', volume)
}

export function removeDockerVolume(name: string): Promise<void> {
  return api.delete<void>(`/docker/volumes/${path(name)}`)
}

export function fetchDockerDiskUsage(signal?: AbortSignal): Promise<DockerDiskUsage> {
  return api.get<DockerDiskUsage>('/docker/cleanup', { signal })
}

export async function pruneDocker(request: DockerPruneRequest): Promise<Job> {
  return (await api.post<{ job: Job }>('/docker/cleanup', request)).job
}
