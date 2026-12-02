<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Download, Eraser, Trash2 } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchImages, type DockerImage } from '@/api/docker-images'
import DataTable from '@/components/common/DataTable.vue'
import Notice from '@/components/common/Notice.vue'
import RelativeTime from '@/components/common/RelativeTime.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import { Button } from '@/components/ui/button'
import { useDrawerRoute } from '@/composables/useDrawerRoute'
import { usePolling } from '@/composables/usePolling'
import { isImageRef, shortId } from '@/docker/containers'
import { engineState } from '@/docker/engine'
import { imageName } from '@/docker/images'
import { validationMessage } from '@/i18n/errors'
import { formatBytes } from '@/i18n/format'
import { useSessionStore } from '@/stores/session'
import ImageDrawer from './images/ImageDrawer.vue'
import { askPrune, askRemoveImage, startPull } from './images/actions'
import InputDialog from './InputDialog.vue'
import type { TabProps } from './tabs'

// The images: tags, size, age and how many containers use each; pulling
// (a job in the dock), removing and pruning for administrators. An
// image's details and history open in a drawer kept in the address.
const props = defineProps<TabProps>()

const POLL_MS = 30_000
const { t } = useI18n()
const session = useSessionStore()
const drawer = useDrawerRoute('image')
const canManage = computed(() => session.can('docker.manage'))
const ready = computed(() => engineState(props.status) === 'ready')

const images = ref<DockerImage[] | null>(null)
const loadError = ref<unknown>(null)
const loading = ref(false)

async function load(signal?: AbortSignal): Promise<void> {
  if (!ready.value) return
  loading.value = true
  try {
    images.value = await fetchImages(signal)
    loadError.value = null
  } catch (err) {
    if (!isAbortError(err)) loadError.value = err
  } finally {
    loading.value = false
  }
}
usePolling(load, POLL_MS)

function reload() {
  void load()
  void props.reload()
}

const search = ref('')
const columns = computed<ColumnDef<DockerImage>[]>(() => [
  { id: 'name', header: t('docker.images.column.name'), accessorFn: (i) => imageName(i).toLowerCase(), meta: { class: 'min-w-[240px]' } },
  { id: 'id', header: t('docker.images.column.id'), accessorFn: (i) => i.id, meta: { class: 'w-[140px]' } },
  { id: 'size', header: t('docker.images.column.size'), accessorFn: (i) => i.size, meta: { class: 'w-[110px]' } },
  { id: 'created', header: t('docker.images.column.created'), accessorFn: (i) => i.created, meta: { class: 'w-[130px]' } },
  { id: 'containers', header: t('docker.images.column.containers'), accessorFn: (i) => i.containers, meta: { class: 'w-[130px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[70px] text-end' } },
])

function searchText(i: DockerImage): string {
  return [...i.tags, ...i.digests, i.id].join(' ')
}

const pullOpen = ref(false)
function checkRef(value: string): string | null {
  if (!value) return validationMessage('image', 'required')
  return isImageRef(value) ? null : t('docker.containers.create.error.image')
}
async function pull(image: string) {
  await startPull(image, reload)
}

function prune() {
  void askPrune(images.value ?? [], reload)
}

const totalSize = computed(() => (images.value ?? []).reduce((sum, i) => sum + i.size, 0))
</script>

<template>
  <div class="flex flex-col gap-4">
    <Notice v-if="!ready" tone="warning">{{ t('docker.containers.notReady') }}</Notice>
    <DataTable
      v-else
      v-model:search="search"
      :data="images ?? []"
      :columns="columns"
      :row-key="(i) => i.id"
      :label="t('docker.tabs.images')"
      :loading="loading && !images"
      :error="loadError"
      :search-placeholder="t('docker.images.search')"
      :search-text="searchText"
      :empty-title="t('docker.images.empty.title')"
      :empty-text="t('docker.images.empty.text')"
      :min-width="860"
      :initial-sort="[{ id: 'name', desc: false }]"
      @retry="load()"
    >
      <template #toolbar>
        <span v-if="images" class="text-detail text-muted-foreground tabular-nums max-sm:hidden">
          {{ t('docker.images.count', { count: images.length, size: formatBytes(totalSize) }, images.length) }}
        </span>
        <template v-if="canManage">
          <Button variant="outline" class="max-md:h-11" :disabled="!images" @click="prune">
            <Eraser aria-hidden="true" />
            {{ t('docker.images.prune.action') }}
          </Button>
          <Button class="max-md:h-11" @click="pullOpen = true">
            <Download aria-hidden="true" />
            {{ t('docker.images.pull.action') }}
          </Button>
        </template>
      </template>
      <template #cell-name="{ row }">
        <div class="flex min-w-0 flex-col">
          <span class="flex min-w-0 flex-wrap items-center gap-1.5">
            <button
              type="button"
              class="truncate rounded-sm text-start font-mono font-semibold text-foreground underline decoration-border underline-offset-[3px] tap-y outline-none hover:decoration-current focus-visible:ring-2 focus-visible:ring-ring/50"
              dir="ltr"
              @click="drawer.open(row.id)"
            >
              {{ imageName(row) }}
            </button>
            <StatusPill v-if="row.dangling" tone="warning">{{ t('docker.images.dangling') }}</StatusPill>
          </span>
          <span v-if="row.tags.length > 1" class="truncate font-mono text-xs text-muted-foreground" dir="ltr" :title="row.tags.join(', ')">
            {{ row.tags.slice(1).join(', ') }}
          </span>
        </div>
      </template>
      <template #cell-id="{ row }"><span class="font-mono text-xs text-muted-foreground" dir="ltr">{{ shortId(row.id) }}</span></template>
      <template #cell-size="{ row }"><span class="tabular-nums">{{ formatBytes(row.size) }}</span></template>
      <template #cell-created="{ row }"><RelativeTime :value="row.created" class="text-muted-foreground" /></template>
      <template #cell-containers="{ row }">
        <span v-if="row.containers > 0">{{ t('docker.images.used', { count: row.containers }, row.containers) }}</span>
        <span v-else class="text-muted-foreground">{{ t('docker.images.unused') }}</span>
      </template>
      <template #cell-actions="{ row }">
        <div class="flex justify-end">
          <Button
            v-if="canManage"
            variant="ghost"
            size="icon"
            class="text-muted-foreground max-md:size-11"
            :aria-label="t('docker.images.remove.titleShort', { name: imageName(row) })"
            :title="t('docker.images.remove.titleShort', { name: imageName(row) })"
            @click="askRemoveImage(row, reload)"
          >
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
      </template>
    </DataTable>

    <ImageDrawer :images="images" :load-error="loadError" @changed="reload" @retry="load()" />
    <InputDialog
      v-model:open="pullOpen"
      :title="t('docker.images.pull.title')"
      :description="t('docker.images.pull.text')"
      :label="t('docker.images.pull.image')"
      :hint="t('docker.images.pull.hint')"
      placeholder="nginx:1.30"
      :submit-label="t('docker.images.pull.submit')"
      :check="checkRef"
      :action="pull"
    />
  </div>
</template>
