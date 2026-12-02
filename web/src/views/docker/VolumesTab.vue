<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Plus, RefreshCw, Trash2 } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchDockerVolumes, removeDockerVolume, type DockerVolume } from '@/api/docker-storage'
import DataTable from '@/components/common/DataTable.vue'
import Notice from '@/components/common/Notice.vue'
import SegmentedControl from '@/components/common/SegmentedControl.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import { Button } from '@/components/ui/button'
import { confirmAction } from '@/composables/useConfirmDialog'
import { engineState } from '@/docker/engine'
import { knownSize } from '@/docker/storage'
import { formatBytes } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import { useSessionStore } from '@/stores/session'
import EngineDown from './EngineDown.vue'
import VolumeCreateSheet from './VolumeCreateSheet.vue'
import type { TabProps } from './tabs'

// The volumes with their size (the engine's disk usage) and the containers
// that mount them; administrators create local volumes and remove those no
// container uses, data and all.
const props = defineProps<TabProps>()

const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('docker.manage'))
const state = computed(() => engineState(props.status))
const ready = computed(() => state.value === 'ready')

const volumes = ref<DockerVolume[]>([])
const sizesKnown = ref(true)
const loaded = ref(false)
const loading = ref(false)
const loadError = ref<unknown>(null)
const search = ref('')
let controller: AbortController | null = null

async function load() {
  controller?.abort()
  const current = new AbortController()
  controller = current
  loading.value = true
  try {
    const list = await fetchDockerVolumes(current.signal)
    volumes.value = list.volumes
    sizesKnown.value = list.sizesKnown
    loadError.value = null
    loaded.value = true
  } catch (err) {
    if (isAbortError(err)) return
    loadError.value = err
  } finally {
    if (controller === current) loading.value = false
  }
}
watch(
  ready,
  (now) => {
    if (now) void load()
  },
  { immediate: true },
)
onBeforeUnmount(() => controller?.abort())

type Show = 'all' | 'named' | 'anonymous'
const show = ref<Show>('all')
const showOptions = computed(() => (['all', 'named', 'anonymous'] as const).map((value) => ({ value, label: t(`docker.volumes.show.${value}`) })))
const shown = computed(() =>
  volumes.value.filter((v) => show.value === 'all' || (show.value === 'anonymous') === v.anonymous),
)

const showCreate = ref(false)

function askRemove(volume: DockerVolume) {
  const size = knownSize(volume.size)
  void confirmAction({
    title: t('docker.volumes.removeTitle', { name: volume.anonymous ? volume.name.slice(0, 12) : volume.name }),
    description: size !== null && size > 0 ? t('docker.volumes.removeTextSize', { size: formatBytes(size) }) : t('docker.volumes.removeText'),
    detail: volume.mountpoint || undefined,
    confirmLabel: t('docker.volumes.remove'),
    destructive: true,
    // Named volumes are typed out: their data is gone for good.
    typeToConfirm: volume.anonymous ? undefined : volume.name,
    run: async () => {
      await removeDockerVolume(volume.name)
      notifySuccess(t('docker.volumes.removed', { name: volume.anonymous ? volume.name.slice(0, 12) : volume.name }))
      void load()
    },
  })
}

const SHOWN = 3

const columns = computed<ColumnDef<DockerVolume>[]>(() => [
  { id: 'name', header: t('common.field.name'), accessorFn: (v) => v.name.toLowerCase(), meta: { class: 'min-w-[220px]' } },
  { id: 'size', header: t('common.field.size'), accessorFn: (v) => v.size, meta: { class: 'w-[110px] text-end' } },
  { id: 'users', header: t('docker.volumes.users'), accessorFn: (v) => v.users.length, meta: { class: 'min-w-[220px]' } },
  { id: 'driver', header: t('docker.volumes.driver'), accessorFn: (v) => v.driver, meta: { class: 'w-[90px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[64px] text-end' } },
])
</script>

<template>
  <div class="flex flex-col gap-4">
    <EngineDown v-if="!ready" :state="state" />

    <template v-else>
      <Notice v-if="loaded && !sizesKnown" tone="warning">{{ t('docker.volumes.sizesUnknown') }}</Notice>
      <DataTable
        v-model:search="search"
        :data="shown"
        :columns="columns"
        :row-key="(v) => v.name"
        :label="t('docker.volumes.label')"
        :loading="loading && !loaded"
        :error="loadError"
        :search-placeholder="t('docker.volumes.search')"
        :search-text="(v) => [v.name, v.project ?? '', v.driver, ...v.users.map((u) => u.name), ...Object.keys(v.labels)].join(' ')"
        :empty-title="volumes.length === 0 ? t('docker.volumes.empty') : t('docker.volumes.emptyFiltered')"
        :empty-text="volumes.length === 0 ? t('docker.volumes.emptyText') : undefined"
        :min-width="760"
        :initial-sort="[{ id: 'name', desc: false }]"
        @retry="load"
      >
        <template #toolbar>
          <SegmentedControl v-model="show" :options="showOptions" :label="t('docker.volumes.show.label')" />
          <Button variant="outline" size="icon" class="max-md:size-11" :aria-label="t('common.action.refresh')" :title="t('common.action.refresh')" :disabled="loading" @click="load">
            <RefreshCw :class="loading ? 'animate-spin' : ''" aria-hidden="true" />
          </Button>
          <Button v-if="canManage" class="max-md:h-11" @click="showCreate = true">
            <Plus aria-hidden="true" />
            {{ t('docker.volumes.create') }}
          </Button>
        </template>
        <template #cell-name="{ row }">
          <span class="flex min-w-0 flex-col gap-1">
            <span class="font-mono text-[12.5px] [overflow-wrap:anywhere]" dir="ltr" :title="row.mountpoint">
              {{ row.anonymous ? `${row.name.slice(0, 12)}…` : row.name }}
            </span>
            <span v-if="row.anonymous || row.project" class="flex flex-wrap gap-1">
              <StatusPill v-if="row.anonymous">{{ t('docker.volumes.anonymous') }}</StatusPill>
              <StatusPill v-if="row.project" tone="progress">{{ t('docker.common.project', { project: row.project }) }}</StatusPill>
            </span>
          </span>
        </template>
        <template #cell-size="{ row }">
          <span class="block text-end tabular-nums">
            {{ knownSize(row.size) === null ? '—' : formatBytes(row.size) }}
          </span>
        </template>
        <template #cell-users="{ row }">
          <span v-if="row.users.length === 0" class="text-muted-foreground">{{ t('docker.volumes.unused') }}</span>
          <ul v-else class="m-0 flex list-none flex-col gap-0.5 p-0">
            <li v-for="u in row.users.slice(0, SHOWN)" :key="`${u.id}:${u.destination}`" class="flex flex-wrap items-baseline gap-x-1.5 text-detail">
              <span class="font-mono text-[12.5px]" dir="ltr">{{ u.name }}</span>
              <span class="font-mono text-xs text-muted-foreground" dir="ltr">{{ u.destination }}{{ u.readOnly ? ' (ro)' : '' }}</span>
              <span v-if="u.state !== 'running'" class="text-xs text-muted-foreground">{{ t('docker.volumes.notRunning') }}</span>
            </li>
            <li v-if="row.users.length > SHOWN" class="text-xs text-muted-foreground">
              {{ t('docker.volumes.moreUsers', { count: row.users.length - SHOWN }, row.users.length - SHOWN) }}
            </li>
          </ul>
        </template>
        <template #cell-driver="{ row }">
          <span class="font-mono text-[12.5px]">{{ row.driver }}</span>
        </template>
        <template #cell-actions="{ row }">
          <div v-if="canManage" class="flex justify-end">
            <Button
              variant="ghost"
              size="icon"
              class="text-destructive hover:bg-destructive-soft hover:text-destructive max-md:size-11"
              :disabled="row.users.length > 0"
              :aria-label="t('docker.volumes.removeOne', { name: row.name })"
              :title="row.users.length > 0 ? t('docker.volumes.inUse') : t('docker.volumes.remove')"
              @click="askRemove(row)"
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
        </template>
      </DataTable>
    </template>

    <VolumeCreateSheet v-if="canManage" v-model:open="showCreate" :taken="volumes.map((v) => v.name)" @created="load" />
  </div>
</template>
