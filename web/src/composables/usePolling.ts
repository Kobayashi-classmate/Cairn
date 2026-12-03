// SPDX-License-Identifier: AGPL-3.0-only
import { onBeforeUnmount, onMounted, toValue, type MaybeRefOrGetter } from 'vue'

/**
 * Runs `task` now and then every `intervalMs` while the component is mounted
 * and the browser tab is visible. Runs never overlap: the next one is
 * scheduled after the previous one settles. Hiding the tab aborts the run in
 * flight and pauses polling; showing it again runs `task` immediately.
 * `intervalMs` may change (a getter): each pause reads it anew. `refresh`
 * runs `task` now (or right after the run in flight) instead of waiting.
 *
 * `task` should handle its own errors; a rejection only ends that run.
 */
export function usePolling(
  task: (signal: AbortSignal) => Promise<void>,
  intervalMs: MaybeRefOrGetter<number>,
): { refresh: () => void } {
  let mounted = false
  let timer: ReturnType<typeof setTimeout> | undefined
  let inFlight: AbortController | null = null
  /** A refresh was asked for while a run was in flight. */
  let again = false

  const visible = () => document.visibilityState === 'visible'

  function clearTimer() {
    if (timer !== undefined) {
      clearTimeout(timer)
      timer = undefined
    }
  }

  async function run() {
    if (inFlight) return
    clearTimer()
    if (!mounted || !visible()) return
    const controller = new AbortController()
    inFlight = controller
    again = false
    try {
      await task(controller.signal)
    } catch {
      // Errors are the task's concern; aborts are expected.
    } finally {
      inFlight = null
    }
    if (mounted && visible()) {
      // An aborted run means the tab was hidden and is visible again: catch up now.
      timer = setTimeout(run, controller.signal.aborted || again ? 0 : toValue(intervalMs))
    }
  }

  function refresh() {
    if (inFlight) again = true
    else void run()
  }

  function onVisibilityChange() {
    if (visible()) {
      void run()
    } else {
      clearTimer()
      inFlight?.abort()
    }
  }

  onMounted(() => {
    mounted = true
    document.addEventListener('visibilitychange', onVisibilityChange)
    void run()
  })

  onBeforeUnmount(() => {
    mounted = false
    document.removeEventListener('visibilitychange', onVisibilityChange)
    clearTimer()
    inFlight?.abort()
  })

  return { refresh }
}
