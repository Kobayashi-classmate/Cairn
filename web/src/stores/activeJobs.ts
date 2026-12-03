// SPDX-License-Identifier: AGPL-3.0-only
//
// The tasks queued or running on the server that the user may see, for the
// shell's running-tasks entry: also those started in another browser or by
// another user. The shell (AppLayout) polls them while the page is
// visible, often while some run and rarely while none do; a task started
// or ended in this tab (the job dock) asks again at once.
import { defineStore } from 'pinia'
import { onBeforeUnmount, ref, watch } from 'vue'
import { fetchJobs, type Job } from '@/api/jobs'
import { usePolling } from '@/composables/usePolling'
import { onAccountReset } from './accountReset'
import { useJobDockStore } from './jobDock'

/** Most tasks fetched; the entry says "50+" beyond. */
export const ACTIVE_LIMIT = 50
/** How often the list is asked for while tasks run. */
const BUSY_MS = 5000
/** How often while none run: another browser may start one. */
const IDLE_MS = 30_000

export const useActiveJobsStore = defineStore('activeJobs', () => {
  /** Newest first. */
  const jobs = ref<Job[]>([])
  /** More tasks run than were fetched. */
  const more = ref(false)
  let refresher: (() => void) | null = null

  async function load(signal?: AbortSignal) {
    try {
      const page = await fetchJobs({ state: 'active', limit: ACTIVE_LIMIT }, signal)
      jobs.value = page.jobs
      more.value = page.nextBefore !== null
    } catch {
      // Keep what was shown; the next poll tries again (a lost session
      // leads to the sign-in page on its own).
    }
  }

  /** Asks the server again now, while the shell polls. */
  function refresh() {
    refresher?.()
  }

  function setRefresher(next: (() => void) | null) {
    refresher = next
  }

  function clear() {
    jobs.value = []
    more.value = false
  }

  onAccountReset(clear)

  return { jobs, more, load, refresh, setRefresher, clear }
})

/** Polls the running tasks while the calling component (the shell) is mounted. */
export function useActiveJobsPolling(): void {
  const store = useActiveJobsStore()
  const dock = useJobDockStore()
  const { refresh } = usePolling((signal) => store.load(signal), () => (store.jobs.length > 0 ? BUSY_MS : IDLE_MS))
  store.setRefresher(refresh)
  onBeforeUnmount(() => store.setRefresher(null))
  // A task this tab started, or saw end, shows (or leaves) at once.
  watch(
    () => dock.entries.map((entry) => `${entry.id}:${entry.done}`).join(' '),
    () => refresh(),
  )
}
