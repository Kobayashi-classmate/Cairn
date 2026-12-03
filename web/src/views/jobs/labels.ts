// SPDX-License-Identifier: AGPL-3.0-only
import type { Job, JobState } from '@/api/jobs'
import { SOURCE_LOCALE, i18n, type MessageTree } from '@/i18n'
import { formatDuration } from '@/i18n/format'
import type { Tone } from '@/lib/tone'
import { AUDIT_CATEGORIES } from '@/views/audit/describe'

/** Status colour of a job state (interface spec, section 3.3). */
export const JOB_TONE: Record<JobState, Tone> = {
  queued: 'neutral',
  running: 'progress',
  succeeded: 'success',
  failed: 'destructive',
  canceled: 'neutral',
  interrupted: 'warning',
}

export function jobTone(state: string): Tone {
  return JOB_TONE[state as JobState] ?? 'neutral'
}

/** How long a job ran (or runs so far); null before it started. */
export function jobDuration(job: Job, now: number): string | null {
  if (job.startedAt === 0) return null
  const end = job.finishedAt > 0 ? job.finishedAt : now
  return formatDuration(Math.max(0, end - job.startedAt))
}

/** Technical details of a failure (`reason`, program `output`), shown as they are. */
export function jobErrorDetails(job: Job): string[] {
  const params = job.error?.params ?? {}
  return ['reason', 'output', 'detail']
    .map((key) => params[key])
    .filter((value): value is string => typeof value === 'string' && value !== '')
}

/** Filters of the jobs list: one state, or "active" for queued and running. */
export const STATE_FILTERS = ['active', 'succeeded', 'failed', 'canceled', 'interrupted'] as const
export type StateFilter = (typeof STATE_FILTERS)[number]

export function stateFilterLabel(filter: StateFilter): string {
  const { t } = i18n.global
  return filter === 'active' ? t('jobs.filter.active') : t(`jobs.state.${filter}`)
}

/** The task types this build names (`jobs.kind.*` of the source locale), such as "software.install". */
export function jobKindCatalog(): string[] {
  const kinds: string[] = []
  const walk = (tree: MessageTree, prefix: string) => {
    for (const [key, value] of Object.entries(tree)) {
      if (typeof value === 'string') kinds.push(prefix + key)
      else walk(value, `${prefix}${key}.`)
    }
  }
  const jobs = (i18n.global.getLocaleMessage(SOURCE_LOCALE) as unknown as MessageTree).jobs
  const catalog = typeof jobs === 'object' ? jobs.kind : undefined
  if (typeof catalog === 'object') walk(catalog, '')
  return kinds
}

/** The category of a task type: its first part ("software" of "software.install"). */
export function jobCategoryOf(kind: string): string {
  return kind.split('.')[0] ?? ''
}

/**
 * Task categories: the first parts of the task types, in the order the
 * audit log lists its categories (the same names), then any it lacks.
 */
export function jobCategories(): string[] {
  const order = AUDIT_CATEGORIES as readonly string[]
  const rank = (category: string) => (order.includes(category) ? order.indexOf(category) : order.length)
  return [...new Set(jobKindCatalog().map(jobCategoryOf))].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b))
}

/** A task category's name, as the audit log names it. */
export function jobCategoryLabel(category: string): string {
  const { t, te } = i18n.global
  const key = `audit.category.${category}`
  return te(key) ? t(key) : category
}

/** The task types of a category: those this build names and those seen in the list. */
export function jobKindsOf(category: string, seen: readonly string[] = []): string[] {
  const kinds = new Set([...jobKindCatalog(), ...seen].filter((kind) => jobCategoryOf(kind) === category && kind.includes('.')))
  return [...kinds]
}
