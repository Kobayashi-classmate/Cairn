// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's secret entry address, from the page's side. A browser keeps
// access through it for a set number of hours; once that has run out (or
// the address was changed), the server answers every request of this page
// with a plain 404, the API's included. The API client recognizes that
// answer (isEntryGateAnswer); this module turns it into one full-page
// message (App.vue) instead of errors all over the page. The address itself
// is never kept in the browser: the user opens it from where they saved it.
//
// Behind the entry address, the panel's Basic Auth answers a browser whose
// access through it ran out (or whose user name or password changed) with
// a plain 401 (isBasicGateAnswer). That is no session that ended: the page
// reloads, and the browser asks for the user name and password, then
// shows the page again.
import { ref } from 'vue'
import { setBasicAuthHandler, setEntryExpiredHandler } from '@/api/client'

/** Set once the entry gate turned a request away; the page then shows only the message. */
export const entryExpired = ref(false)

/** Set once Basic Auth turned a request away; the page is reloading. */
let reloading = false

export function installEntryGate(): void {
  setEntryExpiredHandler(() => {
    entryExpired.value = true
  })
  setBasicAuthHandler(() => {
    // Once: the requests still in flight meet the same answer.
    if (reloading) return
    reloading = true
    window.location.reload()
  })
}
