// SPDX-License-Identifier: AGPL-3.0-only
//
// The checksum a download from a URL must match ("Download from URL"). The
// server takes a hex digest and its algorithm; what people paste is often a
// line of sha256sum output or a digest with an "sha256:" prefix, so those
// are read too.

export type ChecksumAlgorithm = 'sha256' | 'sha1' | 'md5'

/** Hex digits of each digest: all different, so a digest's length tells its algorithm. */
const HEX_LENGTH: Record<ChecksumAlgorithm, number> = { sha256: 64, sha1: 40, md5: 32 }

/** How the algorithms are written, the same in every language. */
export const CHECKSUM_NAMES: Record<ChecksumAlgorithm, string> = { sha256: 'SHA-256', sha1: 'SHA-1', md5: 'MD5' }

const PREFIX = /^(sha-?256|sha-?1|md5)[:=]/i

/**
 * A pasted checksum: a hex digest, optionally after "sha256:", "sha1:" or
 * "md5:", optionally followed by a file name (as sha256sum prints it).
 * null for empty text; 'invalid' for anything else that is no digest of a
 * known length (or of another length than its prefix says).
 */
export function parseChecksum(text: string): { algorithm: ChecksumAlgorithm; digest: string } | 'invalid' | null {
  let value = text.trim().split(/\s+/)[0] ?? ''
  if (!value) return null
  let named: ChecksumAlgorithm | undefined
  const prefix = PREFIX.exec(value)
  if (prefix) {
    named = (prefix[1] ?? '').toLowerCase().replace('-', '') as ChecksumAlgorithm
    value = value.slice(prefix[0].length)
  }
  const digest = value.toLowerCase()
  if (!/^[0-9a-f]+$/.test(digest)) return 'invalid'
  const algorithm = (Object.keys(HEX_LENGTH) as ChecksumAlgorithm[]).find((name) => HEX_LENGTH[name] === digest.length)
  if (!algorithm || (named && named !== algorithm)) return 'invalid'
  return { algorithm, digest }
}
