// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's secret entry address, from the page's side. A browser keeps
// access through it for a set number of hours; once that has run out (or
// the address was changed), the server answers every request of this page
// with a plain 404, the API's included. The API client recognizes that
// answer (isEntryGateAnswer); this module turns it into one full-page
// message (App.vue) instead of errors all over the page. The address itself
// is never kept in the browser: the user opens it from where they saved it.
import { ref } from 'vue'
import { setEntryExpiredHandler } from '@/api/client'

/** Set once the entry gate turned a request away; the page then shows only the message. */
export const entryExpired = ref(false)

export function installEntryGate(): void {
  setEntryExpiredHandler(() => {
    entryExpired.value = true
  })
}
