// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's self-signed certificate (settings › General): the rules the
// server checks for its name (internal/tlsutil: CleanName) and its
// fingerprint written the way browsers show it.

/** The longest name, in characters: the X.509 limit for a common name. */
export const SELF_SIGNED_NAME_MAX = 64

/**
 * Letters, marks, numbers, punctuation, symbols and the plain space: what
 * Go's unicode.IsPrint takes. No line breaks, tabs, other control or format
 * characters (bidirectional overrides among them) or other spaces.
 */
const PRINTABLE = /^[\p{L}\p{M}\p{N}\p{P}\p{S} ]*$/u

/** Why a name is refused (the server's validation rule), or null when it is fine. */
export function selfSignedNameRule(value: string): 'max_length' | 'printable' | null {
  const name = value.trim()
  if ([...name].length > SELF_SIGNED_NAME_MAX) return 'max_length'
  return PRINTABLE.test(name) ? null : 'printable'
}

/** A lower-case hex fingerprint as browsers and openssl show it: "AB:CD:…". */
export function colonFingerprint(hex: string): string {
  return (hex.toUpperCase().match(/.{1,2}/g) ?? []).join(':')
}
