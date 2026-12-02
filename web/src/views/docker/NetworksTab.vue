<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Link2, Plus, RefreshCw, Trash2, Unlink } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchDockerNetworks, removeDockerNetwork, type DockerNetwork } from '@/api/docker-storage'
import DataTable from '@/components/common/DataTable.vue'
import RowActions from '@/components/common/RowActions.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import type { RowAction } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { confirmAction } from '@/composables/useConfirmDialog'
import { engineState } from '@/docker/engine'
import { notifySuccess } from '@/lib/notify'
import { useSessionStore } from '@/stores/session'
import EngineDown from './EngineDown.vue'
import NetworkCreateSheet from './NetworkCreateSheet.vue'
import NetworkMemberSheet from './NetworkMemberSheet.vue'
import type { TabProps } from './tabs'

// The networks with their subnets and the containers on them (running or
// stopped); administrators create bridge networks, connect and disconnect
// containers, and remove networks no container is on. The engine's own
// networks (bridge, host, none) stay.
const props = defineProps<TabProps>()

const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('docker.manage'))
const state = computed(() => engineState(props.status))
const ready = computed(() => state.value === 'ready')

const networks = ref<DockerNetwork[]>([])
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
    networks.value = await fetchDockerNetworks(current.signal)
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

/** Every container the networks know of, for the connect sheet. */
const containerNames = computed(() => [...new Set(networks.value.flatMap((n) => n.containers.map((c) => c.name)))].sort())

const showCreate = ref(false)
const member = ref<{ mode: 'connect' | 'disconnect'; network: DockerNetwork } | null>(null)
const memberOpen = computed({
  get: () => member.value !== null,
  set: (open: boolean) => {
    if (!open) member.value = null
  },
})

/** host and none take no containers in or out. */
function movable(network: DockerNetwork): boolean {
  return network.name !== 'host' && network.name !== 'none'
}

function askRemove(network: DockerNetwork) {
  void confirmAction({
    title: t('docker.networks.removeTitle', { name: network.name }),
    description: t('docker.networks.removeText'),
    confirmLabel: t('docker.networks.remove'),
    destructive: true,
    run: async () => {
      await removeDockerNetwork(network.name)
      notifySuccess(t('docker.networks.removed', { name: network.name }))
      void load()
    },
  })
}

function actionsOf(network: DockerNetwork): RowAction[] {
  if (!canManage.value || !movable(network)) return []
  const list: RowAction[] = [
    { key: 'connect', label: t('docker.networks.connect'), icon: Link2, onSelect: () => (member.value = { mode: 'connect', network }) },
  ]
  if (network.containers.length > 0) {
    list.push({ key: 'disconnect', label: t('docker.networks.disconnect'), icon: Unlink, onSelect: () => (member.value = { mode: 'disconnect', network }) })
  }
  if (!network.builtin) {
    list.push({
      key: 'remove',
      label: network.containers.length > 0 ? t('docker.networks.removeInUse', { count: network.containers.length }, network.containers.length) : t('docker.networks.remove'),
      icon: Trash2,
      destructive: true,
      disabled: network.containers.length > 0,
      onSelect: () => askRemove(network),
    })
  }
  return list
}

/** Containers shown in a row; the rest are counted. */
const SHOWN = 3

const columns = computed<ColumnDef<DockerNetwork>[]>(() => [
  { id: 'name', header: t('common.field.name'), accessorFn: (n) => n.name.toLowerCase(), meta: { class: 'min-w-[200px]' } },
  { id: 'driver', header: t('docker.networks.driver'), accessorFn: (n) => n.driver, meta: { class: 'w-[110px]' } },
  { id: 'subnet', header: t('common.field.subnet'), accessorFn: (n) => n.ipam[0]?.subnet ?? '', meta: { class: 'min-w-[180px]' } },
  { id: 'containers', header: t('docker.networks.containers'), accessorFn: (n) => n.containers.length, meta: { class: 'min-w-[220px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[64px] text-end' } },
])
</script>

<template>
  <div class="flex flex-col gap-4">
    <EngineDown v-if="!ready" :state="state" />

    <template v-else>
      <DataTable
        v-model:search="search"
        :data="networks"
        :columns="columns"
        :row-key="(n) => n.id"
        :label="t('docker.networks.label')"
        :loading="loading && !loaded"
        :error="loadError"
        :search-placeholder="t('docker.networks.search')"
        :search-text="(n) => [n.name, n.driver, n.project ?? '', ...n.ipam.map((r) => r.subnet), ...n.containers.map((c) => c.name)].join(' ')"
        :empty-title="t('docker.networks.empty')"
        :min-width="780"
        @retry="load"
      >
        <template #toolbar>
          <Button variant="outline" size="icon" class="max-md:size-11" :aria-label="t('common.action.refresh')" :title="t('common.action.refresh')" :disabled="loading" @click="load">
            <RefreshCw :class="loading ? 'animate-spin' : ''" aria-hidden="true" />
          </Button>
          <Button v-if="canManage" class="max-md:h-11" @click="showCreate = true">
            <Plus aria-hidden="true" />
            {{ t('docker.networks.create') }}
          </Button>
        </template>
        <template #cell-name="{ row }">
          <span class="flex min-w-0 flex-col gap-1">
            <span class="font-mono text-[12.5px] [overflow-wrap:anywhere]" dir="ltr">{{ row.name }}</span>
            <span v-if="row.builtin || row.project || row.internal || row.ipv6" class="flex flex-wrap gap-1">
              <StatusPill v-if="row.builtin">{{ t('docker.networks.builtin') }}</StatusPill>
              <StatusPill v-if="row.project" tone="progress">{{ t('docker.common.project', { project: row.project }) }}</StatusPill>
              <StatusPill v-if="row.internal" tone="warning">{{ t('docker.networks.internal') }}</StatusPill>
              <StatusPill v-if="row.ipv6">IPv6</StatusPill>
            </span>
          </span>
        </template>
        <template #cell-driver="{ row }">
          <span class="font-mono text-[12.5px]">{{ row.driver }}</span>
        </template>
        <template #cell-subnet="{ row }">
          <span v-if="row.ipam.length === 0" class="text-muted-foreground">—</span>
          <span v-else class="flex flex-col gap-0.5">
            <span v-for="range in row.ipam" :key="range.subnet" class="font-mono text-[12.5px] [overflow-wrap:anywhere]" dir="ltr">
              {{ range.subnet }}<span v-if="range.gateway" class="text-muted-foreground"> · {{ t('docker.networks.gatewayValue', { gateway: range.gateway }) }}</span>
            </span>
          </span>
        </template>
        <template #cell-containers="{ row }">
          <span v-if="row.containers.length === 0" class="text-muted-foreground">{{ t('docker.networks.noContainers') }}</span>
          <ul v-else class="m-0 flex list-none flex-col gap-0.5 p-0">
            <li v-for="c in row.containers.slice(0, SHOWN)" :key="c.id" class="flex flex-wrap items-baseline gap-x-1.5 text-detail">
              <span class="font-mono text-[12.5px]" dir="ltr">{{ c.name }}</span>
              <span v-if="c.ipv4" class="font-mono text-xs text-muted-foreground" dir="ltr">{{ c.ipv4 }}</span>
              <span v-else-if="c.state !== 'running'" class="text-xs text-muted-foreground">{{ t('docker.networks.notRunning') }}</span>
            </li>
            <li v-if="row.containers.length > SHOWN" class="text-xs text-muted-foreground">
              {{ t('docker.networks.moreContainers', { count: row.containers.length - SHOWN }, row.containers.length - SHOWN) }}
            </li>
          </ul>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end">
            <RowActions :actions="actionsOf(row)" :label="t('docker.networks.actionsFor', { name: row.name })" />
          </div>
        </template>
      </DataTable>
    </template>

    <NetworkCreateSheet v-if="canManage" v-model:open="showCreate" :networks="networks" @created="load" />
    <NetworkMemberSheet
      v-if="canManage && member"
      v-model:open="memberOpen"
      :mode="member.mode"
      :network="member.network"
      :containers="containerNames"
      @done="load"
    />
  </div>
</template>
