// SPDX-License-Identifier: AGPL-3.0-only
//
// Where the task drawer lives in the address: `?job=<id>&jobSection=log`
// on top of whatever page is open. A task's details and output open where
// the user is, over the page and over a page's own drawer (`?open=`); a
// reload opens them again and Back closes them.
import type { LocationQuery, LocationQueryValue } from 'vue-router'

/** Query parameter of the task whose drawer is open. */
export const JOB_QUERY = 'job'
/** Query parameter of the task drawer's sub-item. */
export const JOB_SECTION_QUERY = 'jobSection'

export const JOB_SECTIONS = ['overview', 'log'] as const
export type JobSection = (typeof JOB_SECTIONS)[number]

/** Task ids are random hex; anything else in the address opens nothing. */
const JOB_ID = /^[A-Za-z0-9_-]{1,64}$/

function text(query: LocationQuery, name: string): string {
  const value = query[name]
  return typeof value === 'string' ? value : ''
}

/** The task whose drawer the address opens, or null. */
export function jobFromQuery(query: LocationQuery): string | null {
  const id = text(query, JOB_QUERY)
  return JOB_ID.test(id) ? id : null
}

/** The task drawer's sub-item asked for; "" lets the drawer pick its first one. */
export function jobSectionFromQuery(query: LocationQuery): JobSection | '' {
  const value = text(query, JOB_SECTION_QUERY)
  return (JOB_SECTIONS as readonly string[]).includes(value) ? (value as JobSection) : ''
}

/** The query with a task's drawer open on top, on a sub-item or the first one. */
export function withJobLog(query: LocationQuery, id: string, section?: JobSection | ''): LocationQuery {
  const next: LocationQuery = { ...withoutJobLog(query), [JOB_QUERY]: id }
  if (section) next[JOB_SECTION_QUERY] = section
  return next
}

/** The query without the task drawer. */
export function withoutJobLog(query: LocationQuery): LocationQuery {
  const rest = { ...query }
  delete rest[JOB_QUERY]
  delete rest[JOB_SECTION_QUERY]
  return rest
}

function values(value: LocationQueryValue | LocationQueryValue[] | undefined): string {
  return JSON.stringify(Array.isArray(value) ? value : [value ?? null])
}

/** Whether two queries hold the same parameters, in whatever order. */
export function sameQuery(a: LocationQuery, b: LocationQuery): boolean {
  const keys = new Set([...Object.keys(a), ...Object.keys(b)])
  for (const key of keys) {
    if (values(a[key]) !== values(b[key])) return false
  }
  return true
}

/**
 * The address of a task drawer as the tasks page used to open it
 * (`?open=job:<id>&section=log`), with the drawer as it opens now; null
 * when the address has none.
 */
export function legacyJobQuery(query: LocationQuery): LocationQuery | null {
  const open = text(query, 'open')
  if (!open.startsWith('job:')) return null
  const { open: _open, section, ...rest } = query
  const id = open.slice('job:'.length)
  if (!JOB_ID.test(id)) return rest
  const sub = typeof section === 'string' && (JOB_SECTIONS as readonly string[]).includes(section) ? (section as JobSection) : ''
  return withJobLog(rest, id, sub)
}
