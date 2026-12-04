// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's two-step verification requirement (security.require_2fa) as
// the page follows it: where the router sends an account that has to set
// it up, and the days left of its grace period. Kept free of imports with
// effects so that `npm test` runs it with Node alone (secondFactor.test.ts).

/** Where the account stands (the server's auth.SecondFactorState). */
export interface SecondFactorStanding {
  required: boolean
  /** Unix seconds when the grace period ends; 0 when not required. */
  deadline: number
  blocked: boolean
}

/** The route name of the enrolment page. */
export const SECOND_FACTOR_ROUTE = 'second-factor'

/**
 * Where the router sends a signed-in account going to `to` (a route name):
 * to the enrolment page once its grace period is over (nothing else is
 * open to it), away from that page when nothing is required, or nowhere
 * else (null).
 */
export function secondFactorRedirect(standing: SecondFactorStanding, to: string | null | undefined): 'enrol' | 'home' | null {
  if (standing.blocked) return to === SECOND_FACTOR_ROUTE ? null : 'enrol'
  if (to === SECOND_FACTOR_ROUTE && !standing.required) return 'home'
  return null
}

/**
 * The account's standing after the server refused a request with
 * auth.second_factor_required: what /auth/me says when it answered
 * (`refreshed`), else the server's refusal itself, which means the account
 * is blocked now (`stale`: the page could not read the details and offers
 * to try again). So the router sends the account to the enrolment page
 * once and keeps it there, instead of bouncing between pages whose
 * requests are refused.
 */
export function standingAfterRefusal(
  current: SecondFactorStanding,
  refreshed: SecondFactorStanding | null,
): { standing: SecondFactorStanding; stale: boolean } {
  if (refreshed) return { standing: refreshed, stale: false }
  return { standing: { ...current, required: true, blocked: true }, stale: true }
}

/** Whole days left of the grace period at `now` (Unix seconds), rounded up; 0 once over. */
export function graceDaysLeft(standing: SecondFactorStanding, now: number): number {
  if (!standing.required || standing.deadline <= now) return 0
  return Math.ceil((standing.deadline - now) / 86400)
}
