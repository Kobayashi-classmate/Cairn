// SPDX-License-Identifier: AGPL-3.0-only
//
// The bans intrusion prevention holds now, for pages that list addresses
// (SSH sign-ins, the audit log) to mark those that are blocked. Read once
// when the page opens, and only with guard.read: without it (or with the
// module off, or the guard unreadable) nothing is marked.
import { onMounted, shallowRef } from 'vue'
import { fetchGuard, type GuardBan, type GuardSourceName } from '@/api/guard'
import { useSessionStore } from '@/stores/session'
import { banOf } from '@/views/firewall/guard'

export function useGuardBans() {
  const session = useSessionStore()
  const bans = shallowRef<readonly GuardBan[]>([])

  onMounted(async () => {
    if (!session.can('guard.read')) return
    try {
      const view = await fetchGuard()
      bans.value = view.enabled ? (view.daemon?.bans ?? []) : []
    } catch {
      // Marks are extra: a page without them is still right.
    }
  })

  /** The current ban of an address that blocks a service (its own set or every port), if any. */
  function banned(address: string | null | undefined, service: GuardSourceName): GuardBan | null {
    return address ? banOf(address, bans.value, service) : null
  }

  return { banned }
}
