// SPDX-License-Identifier: AGPL-3.0-only
//
// The API token policy of the panel's security settings, as the tokens
// page applies it: which lifetimes the form for a new token offers, which
// it preselects, and how long a token has gone unused. Kept free of
// imports with effects so that `npm test` runs it with Node alone
// (policy.test.ts).

/** The policy (api/tokens.ts TokenPolicy); 0 means no limit, or off. */
export interface TokenPolicyLike {
  maxDays: number
  defaultDays: number
  idleDays: number
}

/** The lifetimes in days the form offers by default; 0 means the token never expires. */
export const EXPIRY_DAYS: readonly number[] = [7, 30, 90, 365, 0]

/**
 * The lifetimes the form offers under the policy, shortest first and
 * "never" last: the usual ones, the offered default and the longest
 * allowed among them; with a longest lifetime, none above it and not
 * "never".
 */
export function expiryChoices(policy: TokenPolicyLike): number[] {
  const days = new Set<number>(EXPIRY_DAYS)
  days.add(policy.defaultDays)
  if (policy.maxDays > 0) days.add(policy.maxDays)
  const allowed = [...days].filter((d) => Number.isInteger(d) && d >= 0 && (policy.maxDays <= 0 || (d > 0 && d <= policy.maxDays)))
  return allowed.sort((a, b) => (a === 0 ? 1 : b === 0 ? -1 : a - b))
}

/** The lifetime the form preselects: the policy's default when offered, else the longest offered. */
export function preselectedExpiry(policy: TokenPolicyLike): number {
  const choices = expiryChoices(policy)
  if (choices.includes(policy.defaultDays)) return policy.defaultDays
  const finite = choices.filter((d) => d > 0)
  return finite.at(-1) ?? choices[0] ?? 0
}

/** The parts of a token the idle time is counted from. */
export interface TokenTimes {
  createdAt: number
  lastUsedAt: number
  reenabledAt?: number
}

/**
 * Whole days a token has gone unused at `now` (Unix seconds): since its
 * last use, its creation, or it was last taken back into use, whichever
 * came last.
 */
export function unusedDays(token: TokenTimes, now: number): number {
  const since = Math.max(token.createdAt, token.lastUsedAt, token.reenabledAt ?? 0)
  return Math.max(0, Math.floor((now - since) / 86400))
}
