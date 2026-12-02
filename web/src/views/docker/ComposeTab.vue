<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ArrowDownToLine, Layers, Play, Plus, RotateCw, Rocket, Square, Trash2, Unplug } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchComposeProjects, type ComposeProject, type ComposeProjects } from '@/api/docker-compose'
import DataTable from '@/components/common/DataTable.vue'
import Notice from '@/components/common/Notice.vue'
import RowActions from '@/components/common/RowActions.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import type { RowAction } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { useDrawerRoute } from '@/composables/useDrawerRoute'
import { usePolling } from '@/composables/usePolling'
import { COMPOSE_TONE } from '@/docker/compose'
import { engineState } from '@/docker/engine'
import { errorMessage, errorText } from '@/i18n/errors'
import { useSessionStore } from '@/stores/session'
import ChoiceDialog from './compose/ChoiceDialog.vue'
import NewProjectSheet from './compose/NewProjectSheet.vue'
import ProjectDrawer from './compose/ProjectDrawer.vue'
import { askDelete, askDeploy, askDown, composeBusy, controlProject, pullProject } from './compose/actions'
import type { TabProps } from './tabs'

// Compose projects: the panel's own (in /srv/docker/<name>, made, edited,
// deployed and deleted here) and those the engine runs that the panel did
// not make (started, stopped and restarted only). A project's services,
// files, versions and logs open in a drawer kept in the address.
const props = defineProps<TabProps>()

const { t } = useI18n()
const session = useSessionStore()
const drawer = useDrawerRoute('compose')
const canOperate = computed(() => session.can('docker.operate'))
const canManage = computed(() => session.can('docker.manage'))
const engineReady = computed(() => engineState(props.status) === 'ready')

const list = ref<ComposeProjects | null>(null)
const loadError = ref<unknown>(null)
const search = ref('')

async function load(signal?: AbortSignal): Promise<void> {
  try {
    list.value = await fetchComposeProjects(signal)
    loadError.value = null
  } catch (err) {
    if (!isAbortError(err)) loadError.value = err
  }
}
usePolling(load, 15_000)

/** After a job: the projects, and the engine's counts in the header. */
function reload() {
  void load()
  void props.reload()
}

const projects = computed(() => list.value?.projects ?? [])
const engineText = computed(() => {
  const code = list.value?.engine
  return code ? (errorText(code) ?? code) : ''
})

const columns = computed<ColumnDef<ComposeProject>[]>(() => [
  { id: 'name', header: t('docker.compose.column.project'), accessorFn: (p) => p.name, meta: { class: 'min-w-[220px]' } },
  { id: 'state', header: t('docker.compose.column.state'), accessorFn: (p) => p.running, meta: { class: 'w-[190px]' } },
  { id: 'services', header: t('docker.compose.column.services'), enableSorting: false, meta: { class: 'min-w-[200px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[210px] text-end' } },
])

function searchText(p: ComposeProject): string {
  return [p.name, p.dir ?? '', ...p.services.map((s) => s.name)].join(' ')
}

function stateText(p: ComposeProject): string {
  if (p.state === 'none') return t('docker.compose.state.none')
  return t('docker.compose.count', { running: p.running, total: p.total }, p.total)
}

const showSheet = ref(false)
const sheetUsed = ref(false)
watch(showSheet, (open) => {
  if (open) sheetUsed.value = true
})

function created(name: string) {
  void load()
  drawer.open(name, 'files')
}

function actions(p: ComposeProject): RowAction[] {
  const busy = composeBusy.has(p.name) || !engineReady.value
  const out: RowAction[] = []
  if (canOperate.value && p.total > 0) {
    out.push({ key: 'restart', label: t('docker.compose.action.restart'), icon: RotateCw, disabled: busy, onSelect: () => controlProject(p, 'restart', reload) })
  }
  if (canManage.value && p.panel) {
    out.push({ key: 'pull', label: t('docker.compose.action.pull'), icon: ArrowDownToLine, disabled: busy || p.missing, onSelect: () => pullProject(p, reload) })
    out.push({ key: 'down', label: t('docker.compose.action.down'), icon: Unplug, disabled: busy, destructive: true, onSelect: () => askDown(p, reload) })
    out.push({
      key: 'delete',
      label: t('docker.compose.action.delete'),
      icon: Trash2,
      disabled: composeBusy.has(p.name),
      destructive: true,
      onSelect: () => askDelete(p, reload),
    })
  }
  return out
}
</script>

<template>
  <div class="flex flex-col gap-4">
    <div class="flex flex-wrap items-center gap-3">
      <p class="m-0 min-w-0 flex-1 text-muted-foreground">{{ t('docker.compose.intro') }}</p>
      <Button v-if="canManage" class="max-md:h-11" @click="showSheet = true">
        <Plus aria-hidden="true" />
        {{ t('docker.compose.create') }}
      </Button>
    </div>

    <Notice v-if="engineText" tone="warning">{{ t('docker.compose.engineDown', { reason: engineText }) }}</Notice>
    <Notice v-if="list?.locked" tone="info">{{ t('docker.compose.locked') }}</Notice>
    <Notice v-if="loadError && list" tone="destructive">{{ errorMessage(loadError) }}</Notice>

    <DataTable
      v-model:search="search"
      :data="projects"
      :columns="columns"
      :row-key="(p) => p.name"
      :label="t('docker.tabs.compose')"
      :loading="!list && !loadError"
      :error="list ? null : loadError"
      :search-placeholder="t('docker.compose.search')"
      :search-text="searchText"
      :empty-title="t('docker.compose.empty.title')"
      :empty-text="t('docker.compose.empty.text')"
      :min-width="820"
      :initial-sort="[{ id: 'name', desc: false }]"
      @retry="load()"
    >
      <template #cell-name="{ row }">
        <div class="flex min-w-0 flex-col">
          <span class="flex flex-wrap items-center gap-1.5">
            <button
              type="button"
              class="truncate rounded-sm text-start font-semibold text-foreground underline decoration-border underline-offset-[3px] tap-y outline-none hover:decoration-current focus-visible:ring-2 focus-visible:ring-ring/50"
              @click="drawer.open(row.name)"
            >
              {{ row.name }}
            </button>
            <StatusPill v-if="!row.panel">{{ t('docker.compose.external') }}</StatusPill>
            <StatusPill v-if="row.missing" tone="destructive">{{ t('docker.compose.missing') }}</StatusPill>
            <StatusPill v-else-if="row.changed" tone="warning">{{ t('docker.compose.changed') }}</StatusPill>
          </span>
          <span v-if="row.dir" class="truncate font-mono text-xs text-muted-foreground" dir="ltr" :title="row.dir">{{ row.dir }}</span>
        </div>
      </template>
      <template #cell-state="{ row }">
        <StatusPill :tone="COMPOSE_TONE[row.state]" dot>{{ stateText(row) }}</StatusPill>
      </template>
      <template #cell-services="{ row }">
        <span v-if="row.services.length === 0" class="text-muted-foreground">-</span>
        <span v-else class="flex flex-wrap gap-1">
          <StatusPill v-for="service in row.services" :key="service.name" class="font-mono">{{ service.name }}</StatusPill>
        </span>
      </template>
      <template #cell-actions="{ row }">
        <div class="flex justify-end gap-2">
          <Button
            v-if="canManage && row.panel"
            variant="outline"
            size="sm"
            class="max-md:h-11"
            :disabled="composeBusy.has(row.name) || !engineReady || row.missing"
            @click="askDeploy(row, reload)"
          >
            <Rocket aria-hidden="true" />
            {{ t('docker.compose.action.deploy') }}
          </Button>
          <template v-if="canOperate && row.total > 0">
            <Button
              v-if="row.running > 0"
              variant="outline"
              size="icon"
              class="max-md:size-11"
              :aria-label="t('docker.compose.action.stopName', { name: row.name })"
              :title="t('docker.compose.action.stopName', { name: row.name })"
              :disabled="composeBusy.has(row.name) || !engineReady"
              @click="controlProject(row, 'stop', reload)"
            >
              <Square aria-hidden="true" />
            </Button>
            <Button
              v-else
              variant="outline"
              size="icon"
              class="max-md:size-11"
              :aria-label="t('docker.compose.action.startName', { name: row.name })"
              :title="t('docker.compose.action.startName', { name: row.name })"
              :disabled="composeBusy.has(row.name) || !engineReady"
              @click="controlProject(row, 'start', reload)"
            >
              <Play aria-hidden="true" />
            </Button>
          </template>
          <RowActions :actions="actions(row)" :label="t('docker.compose.action.more', { name: row.name })" />
        </div>
      </template>
      <template v-if="canManage" #empty>
        <Button @click="showSheet = true">
          <Layers aria-hidden="true" />
          {{ t('docker.compose.create') }}
        </Button>
      </template>
    </DataTable>

    <ProjectDrawer :list="list" :engine-ready="engineReady" @changed="reload" />
    <NewProjectSheet v-if="sheetUsed" v-model:open="showSheet" :taken="projects.map((p) => p.name)" @created="created" />
    <ChoiceDialog />
  </div>
</template>
