// SPDX-License-Identifier: AGPL-3.0-only
//
// The centred dialogs that hold a form (FormSheet) or a search (the file
// search): their sizes, and the room they leave for the job dock.
//
// On phones (below 640px) they fill the screen. From 640px up they are
// centred, as wide as their size allows and at most the screen less 2rem on
// each side, and as tall as their content up to the screen less 2rem above
// and below; header and footer stay put and the body scrolls. Dialogs whose
// content changes height while they are open (tabs, search results) keep one
// fixed height, so switching tabs does not move them.
import { computed, type ComputedRef, type CSSProperties } from 'vue'
import { createSharedComposable, useWindowSize } from '@vueuse/core'
import { cn } from '@/lib/utils'
import { useJobDockStore } from '@/stores/jobDock'

/** sm: short forms; md: the usual form; lg: forms in tabs; xl: search with results. */
export type DialogSize = 'sm' | 'md' | 'lg' | 'xl'

/** Widths in pixels from 640px up. */
export const DIALOG_WIDTHS: Readonly<Record<DialogSize, number>> = { sm: 480, md: 560, lg: 720, xl: 880 }

// Spelled out in full so that Tailwind finds the class names.
const WIDTH_CLASSES: Readonly<Record<DialogSize, string>> = {
  sm: 'sm:w-[480px]',
  md: 'sm:w-[560px]',
  lg: 'sm:w-[720px]',
  xl: 'sm:w-[880px]',
}

const BASE_CLASS =
  'flex h-dvh w-full max-w-none flex-col gap-0 overflow-hidden rounded-none border-0 p-0 max-sm:top-0 max-sm:left-0 max-sm:translate-x-0 max-sm:translate-y-0 sm:h-auto sm:max-h-[calc(100dvh-4rem)] sm:max-w-[calc(100%-2rem)] sm:rounded-lg sm:border'
const FIXED_HEIGHT_CLASS = 'sm:h-[min(48rem,calc(100dvh-4rem))]'

/** Classes for the dialog's DialogContent (they override the shadcn defaults). */
export function dialogClass(size: DialogSize, fixedHeight: boolean): string {
  return cn(BASE_CLASS, WIDTH_CLASSES[size], fixedHeight && FIXED_HEIGHT_CLASS)
}

/**
 * While a dialog is open the job dock moves to the bottom left corner from
 * 640px up (components/jobs/JobDock.vue: 16px from the edges, 360px wide;
 * the bottom right corner in right-to-left languages, which is the same for
 * a centred dialog). Phones keep it above the full-screen dialog's footer.
 */
const DOCK_MARGIN = 16
const DOCK_WIDTH = 360
/** Space kept between the dialog and the dock. */
const DOCK_GAP = 12
/** Below this height the dialog would be too cramped: it keeps its size and may sit under the dock. */
const MIN_DIALOG_HEIGHT = 360

/** One window size for all the dialogs mounted (most of them closed). */
const useViewport = createSharedComposable(() => useWindowSize())

/**
 * How many pixels at the bottom of the screen a dialog of `dialogWidth`
 * leaves free so that the job dock (`dockHeight` pixels tall, 0 when it is
 * empty) does not cover its footer: 0 when they do not meet.
 */
export function dockClearance(viewport: { width: number; height: number }, dialogWidth: number, dockHeight: number): number {
  if (dockHeight <= 0 || viewport.width < 640) return 0
  const width = Math.min(dialogWidth, viewport.width - 32)
  if ((viewport.width - width) / 2 >= DOCK_MARGIN + DOCK_WIDTH + DOCK_GAP) return 0
  const clearance = DOCK_MARGIN + dockHeight + DOCK_GAP
  if (viewport.height - 64 - clearance < MIN_DIALOG_HEIGHT) return 0
  return clearance
}

/**
 * Inline style that centres the dialog in the space above the job dock when
 * the dock would otherwise cover the dialog's lower corner (and its footer's
 * buttons); undefined when no room is needed.
 */
export function useDockClearance(size: () => DialogSize, fixedHeight: () => boolean): ComputedRef<CSSProperties | undefined> {
  const dock = useJobDockStore()
  const viewport = useViewport()
  return computed(() => {
    const clearance = dockClearance(
      { width: viewport.width.value, height: viewport.height.value },
      DIALOG_WIDTHS[size()],
      dock.height,
    )
    if (clearance === 0) return undefined
    const room = `calc(100dvh - 4rem - ${clearance}px)`
    return {
      top: `calc((100dvh - ${clearance}px) / 2)`,
      maxHeight: room,
      ...(fixedHeight() ? { height: `min(48rem, ${room})` } : {}),
    }
  })
}
