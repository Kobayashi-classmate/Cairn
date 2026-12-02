// SPDX-License-Identifier: AGPL-3.0-only
//
// How the panel names what the firewall does with a container's published
// port (the firewall page, and the Docker page's container and Compose
// views through /docker/exposure).
import type { DockerExposure, DockerPort } from '@/api/firewall'
import { i18n } from '@/i18n'
import type { Tone } from '@/lib/tone'

const EXPOSURE_TONE: Record<DockerExposure, Tone> = {
  local: 'neutral',
  off: 'warning',
  unguarded: 'destructive',
  open: 'success',
  limited: 'progress',
  closed: 'neutral',
}

/** The colour of an exposure: open is fine, reachable without the firewall's say is not. */
export function exposureTone(exposure: DockerExposure): Tone {
  return EXPOSURE_TONE[exposure] ?? 'neutral'
}

/** "Open to every host", "Closed", … */
export function exposureLabel(exposure: DockerExposure): string {
  const { t, te } = i18n.global
  const key = `firewall.docker.exposure.${exposure}`
  return te(key) ? t(key) : exposure
}

/** What the exposure means, for a tooltip or a note. */
export function exposureHint(exposure: DockerExposure): string {
  const { t, te } = i18n.global
  const key = `firewall.docker.exposureHint.${exposure}`
  return te(key) ? t(key) : ''
}

/** "0.0.0.0:8080", "[::]:8080". */
export function publishedAddress(port: Pick<DockerPort, 'hostIp' | 'hostPort'>): string {
  const ip = port.hostIp || '0.0.0.0'
  return ip.includes(':') ? `[${ip}]:${port.hostPort}` : `${ip}:${port.hostPort}`
}

/** The port can be opened from the firewall page: published for other hosts, and not open to all of them yet. */
export function canOpen(port: DockerPort): boolean {
  return port.exposure === 'closed' || port.exposure === 'limited'
}

/** The port can be closed from the firewall page: the container's (or its project's) rule opens it. */
export function canClose(port: DockerPort): boolean {
  return !!port.managed && port.exposure !== 'local'
}

/** "web (project shop)" or "web". */
export function containerLabel(port: Pick<DockerPort, 'container' | 'project'>): string {
  return port.project ? i18n.global.t('firewall.docker.inProject', { container: port.container, project: port.project }) : port.container
}
