<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { LockOpen, Lock } from '@lucide/vue'
import { closeDockerPort, fetchDockerPorts, openDockerPort, type ChangeResult, type DockerPort, type DockerPorts } from '@/api/firewall'
import DataTable from '@/components/common/DataTable.vue'
import Notice from '@/components/common/Notice.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import { Button } from '@/components/ui/button'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { confirmAction } from '@/composables/useConfirmDialog'
import type { ChangeInfo } from '@/composables/useFirewallConfirm'
import { canClose, canOpen, containerLabel, exposureHint, exposureLabel, exposureTone, publishedAddress } from '@/docker/exposure'
import { ownerLabel } from './owners'

// The ports running containers publish, and what the firewall does with
// each: Docker translates their connections before the firewall's own rules
// see them, so while the firewall is on a guard lets other hosts reach a
// port published on every address only when a rule lets that port in.
// Opening a port adds a rule of the container (or its Compose project);
// both are changes like any other here and wait for their confirmation.
const props = defineProps<{
  canManage: boolean
  /** Changes are possible right now (firewall on, nothing pending). */
  writable: boolean
  /** Bumped after every load of the page: the ports are read again. */
  refresh: number
}>()

const emit = defineEmits<{
  changed: [result: ChangeResult, info: ChangeInfo]
}>()

const { t } = useI18n()
const search = ref('')
const data = ref<DockerPorts | null>(null)
const loadError = ref<unknown>(null)

let seq = 0
async function load() {
  const mine = ++seq
  try {
    const next = await fetchDockerPorts()
    if (mine !== seq) return
    data.value = next
    loadError.value = null
  } catch (err) {
    if (mine === seq) loadError.value = err
  }
}

onMounted(load)
watch(
  () => props.refresh,
  () => void load(),
)

const ports = computed(() => data.value?.ports ?? [])

const columns = computed<ColumnDef<DockerPort>[]>(() => [
  { id: 'container', header: t('firewall.docker.container'), accessorFn: (port) => containerLabel(port).toLowerCase(), meta: { class: 'min-w-[180px]' } },
  { id: 'address', header: t('firewall.docker.address'), accessorFn: (port) => port.hostPort, meta: { class: 'min-w-[160px]' } },
  { id: 'target', header: t('firewall.docker.target'), accessorFn: (port) => port.containerPort, meta: { class: 'w-[140px]' } },
  { id: 'exposure', header: t('firewall.docker.exposureTitle'), accessorFn: (port) => port.exposure, meta: { class: 'min-w-[200px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[120px] text-end' } },
])

function searchText(port: DockerPort): string {
  return [containerLabel(port), publishedAddress(port), `${port.containerPort}/${port.protocol}`, exposureLabel(port.exposure)].join(' ')
}

function request(port: DockerPort) {
  return { container: port.container, port: port.hostPort, protocol: port.protocol }
}

function describe(port: DockerPort): string {
  return t('firewall.docker.describe', { port: port.hostPort, protocol: port.protocol.toUpperCase(), container: containerLabel(port) })
}

function askOpen(port: DockerPort) {
  void confirmAction({
    title: t('firewall.docker.openTitle', { port: port.hostPort, protocol: port.protocol.toUpperCase() }),
    description: t('firewall.docker.openText', { container: containerLabel(port), owner: ownerLabel(port.owner) }),
    confirmLabel: t('firewall.docker.open'),
    run: async () => {
      // Step-up protected: the client asks for the password and retries.
      const result = await openDockerPort(request(port))
      emit('changed', result, {
        summary: t('firewall.summary.dockerOpen', { port: describe(port) }),
        undo: () => closeDockerPort(request(port)),
      })
    },
  })
}

function askClose(port: DockerPort) {
  void confirmAction({
    title: t('firewall.docker.closeTitle', { port: port.hostPort, protocol: port.protocol.toUpperCase() }),
    description: t('firewall.docker.closeText', { container: containerLabel(port) }),
    confirmLabel: t('firewall.docker.close'),
    destructive: true,
    run: async () => {
      const result = await closeDockerPort(request(port))
      emit('changed', result, {
        summary: t('firewall.summary.dockerClose', { port: describe(port) }),
        undo: () => openDockerPort(request(port)),
      })
    },
  })
}
</script>

<template>
  <div class="flex flex-col gap-4">
    <p class="m-0 text-detail text-muted-foreground">{{ t('firewall.docker.intro') }}</p>
    <template v-if="data">
      <Notice v-if="!data.firewall && data.guard.docker" tone="warning">{{ t('firewall.docker.firewallOff') }}</Notice>
      <Notice v-if="data.firewall && data.guard.reason" tone="destructive">
        {{ t(`firewall.docker.guardReason.${data.guard.reason === 'nft_missing' ? 'nft_missing' : 'failed'}`) }}
      </Notice>
      <Notice v-if="data.engine === 'stopped' || data.engine === 'unreachable'" tone="info">
        {{ t(`firewall.docker.engine.${data.engine}`) }}
      </Notice>
    </template>
    <DataTable
      v-model:search="search"
      :data="ports"
      :columns="columns"
      :row-key="(port) => `${port.container} ${port.hostIp} ${port.hostPort}/${port.protocol}`"
      :label="t('firewall.tabs.docker')"
      :loading="!data && !loadError"
      :error="loadError"
      :search-placeholder="t('firewall.docker.search')"
      :search-text="searchText"
      :empty-title="t('firewall.docker.empty')"
      :empty-text="data?.engine === 'absent' ? t('firewall.docker.emptyNoDocker') : t('firewall.docker.emptyText')"
      :min-width="820"
      :initial-sort="[{ id: 'address', desc: false }]"
      @retry="load"
    >
      <template #cell-container="{ row }">
        <span class="[overflow-wrap:anywhere]">{{ row.container }}</span>
        <span v-if="row.project" class="ms-1.5 text-muted-foreground">{{ t('firewall.docker.project', { project: row.project }) }}</span>
      </template>
      <template #cell-address="{ row }">
        <span class="font-mono text-[12.5px]" dir="ltr">{{ publishedAddress(row) }}</span>
      </template>
      <template #cell-target="{ row }">
        <span class="font-mono text-[12.5px]" dir="ltr">{{ row.containerPort }}/{{ row.protocol }}</span>
      </template>
      <template #cell-exposure="{ row }">
        <Tooltip>
          <TooltipTrigger as-child>
            <span class="inline-flex flex-wrap items-center gap-1.5" tabindex="0">
              <StatusPill :tone="exposureTone(row.exposure)">{{ exposureLabel(row.exposure) }}</StatusPill>
              <span v-if="row.managed" class="text-detail text-muted-foreground">{{ t('firewall.docker.managed') }}</span>
            </span>
          </TooltipTrigger>
          <TooltipContent>{{ exposureHint(row.exposure) }}</TooltipContent>
        </Tooltip>
      </template>
      <template #cell-actions="{ row }">
        <div v-if="canManage" class="flex justify-end gap-2">
          <Button
            v-if="canOpen(row)"
            variant="outline"
            size="sm"
            class="max-md:h-11"
            :disabled="!writable"
            :aria-label="t('firewall.docker.openLabel', { port: row.hostPort, protocol: row.protocol.toUpperCase(), container: row.container })"
            @click="askOpen(row)"
          >
            <LockOpen aria-hidden="true" />
            {{ t('firewall.docker.open') }}
          </Button>
          <Button
            v-else-if="canClose(row)"
            variant="outline"
            size="sm"
            class="max-md:h-11"
            :disabled="!writable"
            :aria-label="t('firewall.docker.closeLabel', { port: row.hostPort, protocol: row.protocol.toUpperCase(), container: row.container })"
            @click="askClose(row)"
          >
            <Lock aria-hidden="true" />
            {{ t('firewall.docker.close') }}
          </Button>
        </div>
      </template>
    </DataTable>
  </div>
</template>
