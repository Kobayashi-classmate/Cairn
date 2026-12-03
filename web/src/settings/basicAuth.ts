// SPDX-License-Identifier: AGPL-3.0-only
//
// HTTP Basic Auth in front of the panel (settings › General): the rules the
// server checks for its user name (internal/config: BasicAuthUserRule).
// The password follows the rules of the panel's own (forms/rules).
import { textLength } from '@/forms/rules'

/** The longest user name, in characters (internal/config: BasicAuthUserMax). */
export const BASIC_AUTH_USER_MAX = 64

/**
 * Why a user name is refused (the server's validation rule), or null when
 * it is fine: up to 64 characters, without ":" (it ends the user name in
 * what the browser sends) and without control characters.
 */
export function basicAuthUserRule(value: string): 'required' | 'max_length' | 'pattern' | null {
  if (value === '') return 'required'
  if (textLength(value) > BASIC_AUTH_USER_MAX) return 'max_length'
  // eslint-disable-next-line no-control-regex
  if (/[:\u0000-\u001f\u007f-\u009f]/.test(value)) return 'pattern'
  return null
}
