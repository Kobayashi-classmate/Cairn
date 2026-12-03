// SPDX-License-Identifier: AGPL-3.0-only
//
// The system journal, read through journalctl on the server: the whole of
// it with `logs.system`, else (`logs.read`) the units `fetchUnits` lists,
// all of them when no unit is asked for. Groups of services (the category
// filter) are defined by the server, which lists those that hold any of
// the units, with the key of their name.
import { api } from './client'

export interface JournalEntry {
  /** Microseconds since the epoch. */
  time: number
  /** 0 (emergency) to 7 (debug). */
  priority: number
  unit?: string
  identifier?: string
  pid?: number
  message: string
}

export interface Journal {
  entries: JournalEntry[]
  /** Continues after the last entry (pass it as `after`). */
  cursor?: string
}

export interface JournalQuery {
  unit?: string
  /** A group of services that `fetchUnits` lists ("sites"). */
  group?: string
  /** 1–7: this level and more severe; absent: all. */
  priority?: number
  /** journalctl forms: "today", "-1h", "2026-11-16 10:00". */
  since?: string
  until?: string
  grep?: string
  /** This boot only. */
  boot?: boolean
  limit?: number
  after?: string
}

/** Most entries one request returns. */
export const JOURNAL_MAX = 1000
/** Times journalctl accepts here. */
export const JOURNAL_TIME = /^[0-9A-Za-z :+-]{1,40}$/

export function fetchJournal(query: JournalQuery, signal?: AbortSignal): Promise<Journal> {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined || value === '' || value === false) continue
    params.set(key, String(value))
  }
  return api.get<Journal>(`/logs/journal?${params.toString()}`, { signal })
}

/** A group of services, with the listed units in it. */
export interface JournalGroup {
  /** Kept in the address (?group=), sent back as `group`. */
  id: string
  /** The i18n key of its name ("logs.group.sites"). */
  labelKey: string
  units: string[]
}

export interface JournalUnits {
  units: string[]
  /** In menu order; groups without any of the units are left out. */
  groups: JournalGroup[]
}

export async function fetchUnits(signal?: AbortSignal): Promise<JournalUnits> {
  const list = await api.get<Partial<JournalUnits>>('/logs/units', { signal })
  return { units: list.units ?? [], groups: list.groups ?? [] }
}
