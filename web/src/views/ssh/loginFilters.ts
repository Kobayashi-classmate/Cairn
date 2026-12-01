// SPDX-License-Identifier: AGPL-3.0-only
//
// The SSH sign-in list's filters, kept in the address so a filtered list
// survives a reload and can be linked to:
// `?result=accepted|failed|invalid_user&method=publickey|password|keyboard-interactive&q=<text>`.
// The server applies them to the whole log, before the page size.
import type { LocationQuery, LocationQueryRaw } from 'vue-router'
import { LOGIN_METHODS, LOGIN_QUERY_MAX_BYTES, LOGIN_RESULTS, type LoginMethod, type LoginResult, type SshLoginQuery } from '@/api/ssh'
import { truncateBytes } from '@/forms/rules'

export type ResultFilter = LoginResult | ''
export type MethodFilter = Exclude<LoginMethod, ''> | ''

export interface LoginFilters {
  result: ResultFilter
  method: MethodFilter
  /** Text in the user name or the address. */
  q: string
}

/** Address parameters of the filters. */
export const FILTER_QUERY = ['result', 'method', 'q'] as const

function text(value: unknown): string {
  return typeof value === 'string' ? value : ''
}

/** The search text as the server takes it: no control characters, trimmed, at most its size. */
export function searchText(value: string): string {
  return truncateBytes(value.replace(/\p{Cc}/gu, '').trim(), LOGIN_QUERY_MAX_BYTES).trim()
}

/** The filters in an address; values the server would refuse are left out. */
export function filtersFrom(query: LocationQuery): LoginFilters {
  const result = text(query.result)
  const method = text(query.method)
  return {
    result: (LOGIN_RESULTS as readonly string[]).includes(result) ? (result as ResultFilter) : '',
    method: (LOGIN_METHODS as readonly string[]).includes(method) ? (method as MethodFilter) : '',
    q: searchText(text(query.q)),
  }
}

/** The address query for `filters` (empty ones left out), keeping the other parameters of `base`. */
export function filtersQuery(filters: LoginFilters, base: LocationQuery): LocationQueryRaw {
  const query: LocationQueryRaw = { ...base }
  for (const name of FILTER_QUERY) {
    const value = name === 'q' ? searchText(filters.q) : filters[name]
    if (value) query[name] = value
    else delete query[name]
  }
  return query
}

/** The request for a page of sign-ins under `filters`. */
export function loginQuery(filters: LoginFilters, limit: number, before?: string): SshLoginQuery {
  return {
    limit,
    before: before || undefined,
    result: filters.result || undefined,
    method: filters.method || undefined,
    query: filters.q || undefined,
  }
}
