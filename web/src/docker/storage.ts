// SPDX-License-Identifier: AGPL-3.0-only
//
// Networks, volumes and the cleanup as the Docker page checks and sums
// them: the client-side mirrors of the server's rules
// (internal/helperapi/docker_networks.go, docker_volumes.go,
// docker_cleanup.go; the server checks again) and the space a cleanup
// would free.
import type { DockerDiskUsage, DockerNetwork, DockerPruneRequest } from '@/api/docker-storage'

/** Limits, as the server has them. */
export const OBJECT_NAME_MAX = 128
export const LABELS_MAX = 32
export const LABEL_KEY_MAX = 128
export const LABEL_VALUE_MAX = 512
export const SUBNET_BITS_MIN = 8
export const SUBNET_BITS_MAX = 30

/**
 * A network or volume name the panel creates: 2 to 128 letters, digits,
 * ".", "_" and "-", starting with a letter or a digit, without "..".
 */
export function isObjectName(value: string): boolean {
  return /^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,127}$/.test(value) && !value.includes('..')
}

/** An IPv4 address as a number; null when it is not one written plainly ("10.0.0.1", no leading zeros). */
export function ipv4(value: string): number | null {
  const parts = value.split('.')
  if (parts.length !== 4) return null
  let n = 0
  for (const part of parts) {
    if (!/^(0|[1-9]\d{0,2})$/.test(part)) return null
    const octet = Number(part)
    if (octet > 255) return null
    n = n * 256 + octet
  }
  return n
}

export interface Subnet {
  /** Its network address, as a number. */
  base: number
  bits: number
}

function size(bits: number): number {
  return 2 ** (32 - bits)
}

function overlaps(a: Subnet, b: Subnet): boolean {
  return a.base < b.base + size(b.bits) && b.base < a.base + size(a.bits)
}

/** Ranges a container network must not take: this network, loopback, link-local, multicast, reserved. */
const SPECIAL: readonly Subnet[] = [
  { base: 0, bits: 8 },
  { base: 127 * 2 ** 24, bits: 8 },
  { base: (169 * 256 + 254) * 2 ** 16, bits: 16 },
  { base: 224 * 2 ** 24, bits: 4 },
  { base: 240 * 2 ** 24, bits: 4 },
]

/** Any IPv4 range in CIDR form ("172.17.0.0/16", or an IPv6 one: null). */
export function parseCidr(value: string): Subnet | null {
  const match = /^([0-9.]+)\/(\d{1,2})$/.exec(value)
  if (!match) return null
  const addr = ipv4(match[1] ?? '')
  const bits = Number(match[2])
  if (addr === null || bits > 32) return null
  return { base: addr - (addr % size(bits)), bits }
}

/**
 * The IPv4 subnet of a new network: its network address in CIDR form
 * ("172.30.0.0/24"), 8 to 30 bits, outside the special ranges.
 */
export function parseSubnet(value: string): Subnet | null {
  const match = /^([0-9.]+)\/([1-9]\d?)$/.exec(value)
  if (!match) return null
  const base = ipv4(match[1] ?? '')
  const bits = Number(match[2])
  if (base === null || bits < SUBNET_BITS_MIN || bits > SUBNET_BITS_MAX || base % size(bits) !== 0) return null
  const subnet = { base, bits }
  return SPECIAL.some((special) => overlaps(special, subnet)) ? null : subnet
}

/** A gateway inside the subnet: neither its network address nor its broadcast address. */
export function isGateway(subnet: Subnet, value: string): boolean {
  const addr = ipv4(value)
  return addr !== null && addr > subnet.base && addr < subnet.base + size(subnet.bits) - 1
}

/** The first network whose IPv4 subnets overlap this one, with that subnet. */
export function overlappingNetwork(subnet: Subnet, networks: readonly DockerNetwork[]): { network: string; subnet: string } | null {
  for (const network of networks) {
    for (const range of network.ipam) {
      const other = parseCidr(range.subnet)
      if (other && overlaps(subnet, other)) return { network: network.name, subnet: range.subnet }
    }
  }
  return null
}

/** An alias of a container on a network: a DNS name. */
export function isAlias(value: string): boolean {
  if (value.length === 0 || value.length > 253) return false
  return value.split('.').every((label) => /^[A-Za-z0-9](?:[A-Za-z0-9_-]{0,61}[A-Za-z0-9])?$/.test(label))
}

export type LabelError = 'pattern' | 'reserved' | 'printable' | 'count' | 'duplicate'

const LABEL_KEY = /^[A-Za-z0-9](?:[A-Za-z0-9._/-]*[A-Za-z0-9])?$/
const RESERVED_PREFIXES = ['com.docker.', 'io.docker.', 'org.dockerproject.']

/**
 * Labels written one "key=value" per line (blank lines ignored). The
 * error says what is wrong and on which line (1-based).
 */
export function parseLabels(text: string): { labels: Record<string, string>; error: LabelError | null; line: number } {
  const labels: Record<string, string> = {}
  const lines = text.split('\n')
  let count = 0
  for (const [index, raw] of lines.entries()) {
    const line = raw.trim()
    if (line === '') continue
    const at = index + 1
    const eq = line.indexOf('=')
    const key = (eq < 0 ? line : line.slice(0, eq)).trim()
    const value = eq < 0 ? '' : line.slice(eq + 1).trim()
    if (key.length > LABEL_KEY_MAX || !LABEL_KEY.test(key)) return { labels, error: 'pattern', line: at }
    if (RESERVED_PREFIXES.some((prefix) => key.toLowerCase().startsWith(prefix))) return { labels, error: 'reserved', line: at }
    if (value.length > LABEL_VALUE_MAX || /\p{Cc}/u.test(value)) return { labels, error: 'printable', line: at }
    if (Object.prototype.hasOwnProperty.call(labels, key)) return { labels, error: 'duplicate', line: at }
    labels[key] = value
    count++
    if (count > LABELS_MAX) return { labels, error: 'count', line: at }
  }
  return { labels, error: null, line: 0 }
}

/** Whether a cleanup request asks for anything. */
export function pruneChosen(request: DockerPruneRequest): boolean {
  return request.containers || request.networks || request.images !== '' || request.buildCache || request.volumes !== ''
}

/** About how much space the chosen cleanups would free, by the preview (bytes). */
export function pruneSpace(usage: DockerDiskUsage, request: DockerPruneRequest): number {
  const p = usage.prune
  let total = 0
  if (request.containers) total += p.containers.size
  if (request.images === 'dangling') total += p.danglingImages.size
  if (request.images === 'all') total += p.unusedImages.size
  if (request.buildCache) total += p.buildCache.size
  if (request.volumes === 'anonymous') total += p.anonymousVolumes.size
  if (request.volumes === 'all') total += p.unusedVolumes.size
  return total
}

/** The engine's "not known" (-1) as null. */
export function knownSize(value: number): number | null {
  return value >= 0 ? value : null
}
