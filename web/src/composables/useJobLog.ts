// SPDX-License-Identifier: AGPL-3.0-only
import { computed, shallowRef } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { Job } from '@/api/jobs'
import { jobFromQuery, jobSectionFromQuery, sameQuery, withJobLog, withoutJobLog, type JobSection } from '@/jobs/logRoute'

/**
 * The task the task drawer shows, as last loaded (null while it is
 * closed). The tasks page keeps its row of the same task current with it.
 */
export const shownJob = shallowRef<Job | null>(null)

/**
 * The task drawer, mounted once for every signed-in page (App.vue) and
 * opened over whatever page is open: `?job=<id>&jobSection=overview|log`
 * (jobs/logRoute.ts). Opening pushes a history entry, so Back closes it;
 * opening another task or switching sub-items replaces it. Links use
 * JobLogLink, which does the same.
 */
export function useJobLog() {
  const route = useRoute()
  const router = useRouter()

  /** Id of the task whose drawer is open, or null. */
  const id = computed(() => jobFromQuery(route.query))
  /** The sub-item asked for; "" lets the drawer pick its first one. */
  const section = computed(() => (id.value === null ? '' : jobSectionFromQuery(route.query)))

  /** Opens a task's drawer over the current page, on a sub-item or the first one. */
  function open(target: string, sub?: JobSection) {
    const query = withJobLog(route.query, target, sub)
    void (id.value === null ? router.push({ query }) : router.replace({ query }))
  }

  /** Shows another sub-item of the open drawer. */
  function setSection(sub: JobSection) {
    if (id.value === null || sub === section.value) return
    void router.replace({ query: withJobLog(route.query, id.value, sub) })
  }

  /** Closes the drawer: back to the page under it, or the page without it. */
  function close() {
    if (id.value === null) return
    const under = withoutJobLog(route.query)
    const back = (window.history.state as { back?: unknown } | null)?.back
    if (typeof back === 'string') {
      const previous = router.resolve(back)
      if (previous.path === route.path && sameQuery(previous.query, under)) {
        router.back()
        return
      }
    }
    void router.replace({ query: under })
  }

  return { id, section, open, setSection, close }
}
