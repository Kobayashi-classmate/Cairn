// SPDX-License-Identifier: AGPL-3.0-only
//
// The server's addresses are masked where they show on every page (the
// sidebar's server card), so that a screenshot or a shared screen does not
// give them away. Whether this browser shows them is remembered in its
// storage; without storage they stay masked after a reload.
import { ref, watch } from 'vue'

const STORAGE_KEY = 'cairn.shell.addresses'
const MASK = '•••'

function readShown(): boolean {
  try {
    return window.localStorage.getItem(STORAGE_KEY) === 'shown'
  } catch {
    return false
  }
}

/** Shared by every server card (the sidebar and the narrow-screen menu). */
const shown = ref(readShown())

watch(shown, (value) => {
  try {
    if (value) window.localStorage.setItem(STORAGE_KEY, 'shown')
    else window.localStorage.removeItem(STORAGE_KEY)
  } catch {
    // Not remembered; the choice holds until the page is reloaded.
  }
})

/**
 * An address with most of it masked: the first two parts of an IPv4
 * address ("203.0.•••.•••"), the first two groups of an IPv6 one
 * ("2001:db8:•••"). Anything else is masked whole.
 */
export function maskAddress(address: string): string {
  const v4 = /^(\d{1,3})\.(\d{1,3})\.\d{1,3}\.\d{1,3}$/.exec(address)
  if (v4) return `${v4[1]}.${v4[2]}.${MASK}.${MASK}`
  if (address.includes(':')) {
    // The groups before "::" are written out; any missing ones are zeros.
    const head = address.split('::')[0] ?? ''
    const groups = head === '' ? [] : head.split(':')
    return `${[...groups, '0', '0'].slice(0, 2).join(':')}:${MASK}`
  }
  return MASK
}

export function useAddressMask() {
  return { shown }
}
