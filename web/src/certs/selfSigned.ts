// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's self-signed certificate (settings › General): the rules the
// server checks for its name (internal/tlsutil: CheckName) and its
// fingerprint written the way browsers show it.

/** The longest name, in characters: the X.509 limit for a common name. */
export const SELF_SIGNED_NAME_MAX = 64

/**
 * Letters, marks, numbers, punctuation, symbols and the plain space: what
 * Go's unicode.IsPrint takes. No line breaks, tabs, other control or format
 * characters (bidirectional overrides among them) or other spaces.
 */
const PRINTABLE = /^[\p{L}\p{M}\p{N}\p{P}\p{S} ]*$/u

/** A label of a host name (RFC 1123), as internal/tlsutil checks it. */
const HOST_LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/
const IPV4 = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/

/**
 * Whether a certificate can cover name: an IPv4 address, a host name, or
 * anything with a colon, which the server checks as an IPv6 address.
 */
function coverable(name: string): boolean {
  if (name.includes(':') || IPV4.test(name)) return true
  const labels = name.toLowerCase().split('.')
  if (name.length > 253 || !labels.every((l) => HOST_LABEL.test(l))) return false
  return !/^\d+$/.test(labels[labels.length - 1] ?? '')
}

/**
 * Why a text is refused by the server's CleanName (too long, or not
 * printable), or null: for titles too.
 */
export function cleanNameRule(value: string): 'max_length' | 'printable' | null {
  const name = value.trim()
  if ([...name].length > SELF_SIGNED_NAME_MAX) return 'max_length'
  return PRINTABLE.test(name) ? null : 'printable'
}

/** Why a name is refused (the server's validation rule, CheckName), or null when it is fine. */
export function selfSignedNameRule(value: string): 'max_length' | 'printable' | 'cert_name' | null {
  const rule = cleanNameRule(value)
  if (rule) return rule
  const name = value.trim()
  return name === '' || coverable(name) ? null : 'cert_name'
}

/** A lower-case hex fingerprint as browsers and openssl show it: "AB:CD:…". */
export function colonFingerprint(hex: string): string {
  return (hex.toUpperCase().match(/.{1,2}/g) ?? []).join(':')
}
