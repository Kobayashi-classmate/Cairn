<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ArrowUp, ChevronRight, Folder } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { listDir } from '@/api/files'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { absolutePath, joinPath, parentPath, pathSegments, rootLabel } from '@/files/paths'
import { errorMessage } from '@/i18n/errors'
import type { DirBase, DirListing } from './types'

// Picks a folder by browsing: the folder shown is the one chosen. By default
// it browses a file manager root (backup folders, restore destinations);
// with `list` and `base` it browses whatever `list` lists below `base`, a
// folder it cannot leave (a site's app/ folder). `path` is relative to the
// root or the base, "" being the root or base itself.
const path = defineModel<string>('path', { required: true })
const props = defineProps<{
  root?: string
  label?: string
  /** Lists the folders in a folder instead of the file manager. */
  list?: (path: string, signal: AbortSignal) => Promise<DirListing>
  /** The top folder, shown instead of the root's name and path. */
  base?: DirBase
}>()

const { t } = useI18n()
const dirs = ref<{ name: string; path: string }[]>([])
const note = ref('')
const loading = ref(false)
const error = ref<unknown>(null)
let controller: AbortController | null = null

const segments = computed(() => pathSegments(path.value))
const topLabel = computed(() => props.base?.label ?? rootLabel(props.root ?? ''))
const shownPath = computed(() => {
  const base = props.base
  if (!base) return absolutePath(props.root ?? '', path.value)
  return path.value ? `${base.path.replace(/\/$/, '')}/${path.value}` : base.path
})

async function fetchDirs(at: string, signal: AbortSignal): Promise<DirListing> {
  if (props.list) return props.list(at, signal)
  const listing = await listDir(props.root ?? '', at, false, signal)
  return { dirs: listing.entries.filter((entry) => entry.type === 'dir').map((entry) => entry.name) }
}

async function load() {
  controller?.abort()
  const request = new AbortController()
  controller = request
  loading.value = true
  error.value = null
  const at = path.value
  try {
    const listing = await fetchDirs(at, request.signal)
    dirs.value = listing.dirs.map((name) => ({ name, path: joinPath(at, name) }))
    note.value = listing.note ?? ''
  } catch (err) {
    if (isAbortError(err)) return
    dirs.value = []
    note.value = ''
    error.value = err
  } finally {
    if (controller === request) {
      controller = null
      loading.value = false
    }
  }
}

// `list` is read at each load: a function made anew at each render of the
// parent must not reload the folder.
watch([() => props.root, path], () => void load(), { immediate: true })
onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <div class="flex min-w-0 flex-col gap-1.5" role="group" :aria-label="label">
    <div class="flex min-w-0 items-center gap-1">
      <Button type="button" variant="ghost" size="icon-sm" class="max-md:size-11" :disabled="!path" :aria-label="t('files.action.up')" @click="path = parentPath(path)">
        <ArrowUp aria-hidden="true" />
      </Button>
      <nav class="flex min-w-0 flex-wrap items-center gap-0.5 text-detail" :aria-label="t('common.dirBrowser.path')">
        <button type="button" class="rounded-sm px-1 font-medium outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/50" @click="path = ''">
          {{ topLabel }}
        </button>
        <template v-for="segment in segments" :key="segment.path">
          <ChevronRight class="size-3.5 text-muted-foreground rtl:rotate-180" aria-hidden="true" />
          <button
            type="button"
            class="rounded-sm px-1 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/50"
            :aria-current="segment.path === path ? 'location' : undefined"
            @click="path = segment.path"
          >
            {{ segment.name }}
          </button>
        </template>
      </nav>
    </div>
    <span class="font-mono text-xs text-muted-foreground [overflow-wrap:anywhere]" dir="ltr">{{ shownPath }}</span>
    <div class="max-h-56 min-h-20 overflow-y-auto rounded-md border bg-card" :aria-busy="loading || undefined">
      <p v-if="error" role="alert" class="m-0 px-3 py-3 text-detail text-destructive">{{ errorMessage(error) }}</p>
      <div v-else-if="loading && dirs.length === 0" class="flex flex-col gap-2 px-3 py-3" aria-hidden="true">
        <Skeleton v-for="row in 3" :key="row" class="h-4" :style="{ width: `${70 - row * 12}%` }" />
      </div>
      <p v-else-if="dirs.length === 0" class="m-0 px-3 py-3 text-detail text-muted-foreground">{{ note || t('files.picker.empty') }}</p>
      <ul v-else class="m-0 list-none p-1">
        <li v-for="dir in dirs" :key="dir.path">
          <button
            type="button"
            class="flex w-full items-center gap-2 rounded-sm px-2 py-1.5 text-start text-detail outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/50 max-md:min-h-11"
            @click="path = dir.path"
          >
            <Folder class="size-4 shrink-0 text-primary" aria-hidden="true" />
            <span class="truncate">{{ dir.name }}</span>
          </button>
        </li>
      </ul>
      <p v-if="note && dirs.length > 0" class="m-0 border-t px-3 py-2 text-xs text-muted-foreground">{{ note }}</p>
    </div>
  </div>
</template>
