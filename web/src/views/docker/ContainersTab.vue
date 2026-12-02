<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { FileText, Pause, Pencil, Play, Plus, RotateCw, Square, SquareTerminal, Trash2, Zap } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchContainers, renameContainer, type ContainerAction, type DockerContainer } from '@/api/docker-containers'
import DataTable from '@/components/common/DataTable.vue'
import Notice from '@/components/common/Notice.vue'
import RelativeTime from '@/components/common/RelativeTime.vue'
import RowActions from '@/components/common/RowActions.vue'
import SelectField from '@/components/common/SelectField.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import type { RowAction, SelectOption } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { useDrawerRoute } from '@/composables/useDrawerRoute'
import { usePolling } from '@/composables/usePolling'
import {
  NO_PROJECT,
  containerActions,
  containerTone,
  isObjectName,
  isRunning,
  matchesProject,
  matchesState,
  portLabels,
  projectsOf,
  type StateFilter,
} from '@/docker/containers'
import { engineState } from '@/docker/engine'
import { validationMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'
import ContainerCreateSheet from './containers/ContainerCreateSheet.vue'
import ContainerDrawer from './containers/ContainerDrawer.vue'
import { askRemoveContainer, canManage, canOperate, containerAction, containerBusy, type ContainerRef } from './containers/actions'
import InputDialog from './InputDialog.vue'
import type { TabProps } from './tabs'

// The containers: every one the engine has, running or not, with its
// state, image, ports and Compose project; filters by state and project;
// start and stop for operators, the rest for administrators. A
// container's details open in a drawer kept in the address; creating one
// uses a form sheet.
const props = defineProps<TabProps>()

const POLL_MS = 10_000
const { t, te } = useI18n()
const drawer = useDrawerRoute('container')
const stateText = (state: string) => (te(`docker.containers.state.${state}`) ? t(`docker.containers.state.${state}`) : state)
const ready = computed(() => engineState(props.status) === 'ready')

const containers = ref<DockerContainer[] | null>(null)
const loadError = ref<unknown>(null)
const loading = ref(false)

async function load(signal?: AbortSignal): Promise<void> {
  if (!ready.value) return
  loading.value = true
  try {
    containers.value = await fetchContainers(signal)
    loadError.value = null
  } catch (err) {
    if (!isAbortError(err)) loadError.value = err
  } finally {
    loading.value = false
  }
}
usePolling(load, POLL_MS)

async function reload(): Promise<void> {
  await load()
  void props.reload()
}

// ---- Filters ---------------------------------------------------------------

const search = ref('')
const stateFilter = ref<StateFilter>('')
const projectFilter = ref('')
const stateOptions = computed<SelectOption[]>(() => [
  { value: '', label: t('docker.containers.filter.allStates') },
  { value: 'running', label: t('docker.containers.filter.running') },
  { value: 'stopped', label: t('docker.containers.filter.stopped') },
  { value: 'paused', label: t('docker.containers.filter.paused') },
])
const projects = computed(() => projectsOf(containers.value ?? []))
const projectOptions = computed<SelectOption[]>(() => [
  { value: '', label: t('docker.containers.filter.allProjects') },
  { value: NO_PROJECT, label: t('docker.containers.filter.noProject') },
  ...projects.value.map((p) => ({ value: p, label: p })),
])
watch(projects, (list) => {
  if (projectFilter.value && projectFilter.value !== NO_PROJECT && !list.includes(projectFilter.value)) projectFilter.value = ''
})
const rows = computed(() =>
  (containers.value ?? []).filter((c) => matchesState(c, stateFilter.value) && matchesProject(c, projectFilter.value)),
)

const columns = computed<ColumnDef<DockerContainer>[]>(() => [
  { id: 'name', header: t('common.field.name'), accessorFn: (c) => c.name.toLowerCase(), meta: { class: 'min-w-[220px]' } },
  { id: 'state', header: t('docker.containers.column.state'), accessorFn: (c) => c.state, meta: { class: 'w-[170px]' } },
  { id: 'ports', header: t('docker.containers.column.ports'), enableSorting: false, meta: { class: 'w-[190px]' } },
  { id: 'project', header: t('docker.containers.column.project'), accessorFn: (c) => c.project ?? '', meta: { class: 'w-[140px]' } },
  { id: 'created', header: t('docker.containers.column.created'), accessorFn: (c) => c.created, meta: { class: 'w-[130px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[150px] text-end' } },
])

function searchText(c: DockerContainer): string {
  return [c.name, c.image, c.project ?? '', c.service ?? '', c.status, ...portLabels(c.ports)].join(' ')
}

// ---- Actions ---------------------------------------------------------------

const ACTION_ICON = { start: Play, stop: Square, restart: RotateCw, kill: Zap, pause: Pause, unpause: Play } as const

function act(c: ContainerRef, action: ContainerAction) {
  containerAction(c, action, reload)
}

const renaming = ref<DockerContainer | null>(null)
const renameOpen = ref(false)
function askRename(c: DockerContainer) {
  renaming.value = c
  renameOpen.value = true
}
function checkName(value: string): string | null {
  if (!value) return validationMessage('name', 'required')
  return isObjectName(value) ? null : t('docker.containers.create.error.name')
}
async function rename(name: string) {
  const c = renaming.value
  if (!c) return
  await renameContainer(c.id, name)
  notifySuccess(t('docker.containers.rename.done', { name }))
  await reload()
}

function rowActions(c: DockerContainer): RowAction[] {
  const list: RowAction[] = [{ key: 'logs', label: t('docker.containers.drawer.logs'), icon: FileText, onSelect: () => drawer.open(c.id, 'logs') }]
  if (canOperate()) {
    for (const action of containerActions(c.state).slice(1)) {
      list.push({ key: action, label: t(`docker.containers.action.${action}`), icon: ACTION_ICON[action], disabled: containerBusy(c.id), onSelect: () => act(c, action) })
    }
  }
  if (canManage()) {
    if (isRunning(c.state)) {
      list.push({ key: 'terminal', label: t('docker.containers.drawer.terminal'), icon: SquareTerminal, onSelect: () => drawer.open(c.id, 'terminal') })
    }
    list.push({ key: 'rename', label: t('docker.containers.rename.action'), icon: Pencil, onSelect: () => askRename(c) })
    list.push({ key: 'remove', label: t('docker.containers.remove.confirm'), icon: Trash2, destructive: true, onSelect: () => void askRemoveContainer(c, reload) })
  }
  return list
}

/** The main action of a row: the first its state allows. */
function mainAction(c: DockerContainer): ContainerAction | null {
  return containerActions(c.state)[0] ?? null
}

// ---- Create ----------------------------------------------------------------

const createOpen = ref(false)
const createUsed = ref(false)
watch(createOpen, (open) => {
  if (open) createUsed.value = true
})
</script>

<template>
  <div class="flex flex-col gap-4">
    <Notice v-if="!ready" tone="warning">{{ t('docker.containers.notReady') }}</Notice>
    <template v-else>
      <Notice v-if="status.locked" tone="info">{{ t('docker.containers.locked') }}</Notice>
      <DataTable
        v-model:search="search"
        :data="rows"
        :columns="columns"
        :row-key="(c) => c.id"
        :label="t('docker.tabs.containers')"
        :loading="loading && !containers"
        :error="loadError"
        :search-placeholder="t('docker.containers.search')"
        :search-text="searchText"
        :empty-title="t('docker.containers.empty.title')"
        :empty-text="t('docker.containers.empty.text')"
        :min-width="980"
        :initial-sort="[{ id: 'name', desc: false }]"
        @retry="load()"
      >
        <template #toolbar>
          <SelectField v-model="stateFilter" :options="stateOptions" :aria-label="t('docker.containers.filter.state')" class="w-40 max-md:h-11" />
          <SelectField
            v-if="projects.length > 0"
            v-model="projectFilter"
            :options="projectOptions"
            :aria-label="t('docker.containers.filter.project')"
            class="w-44 max-md:h-11"
          />
          <Button v-if="canManage()" class="max-md:h-11" @click="createOpen = true">
            <Plus aria-hidden="true" />
            {{ t('docker.containers.create.title') }}
          </Button>
        </template>
        <template #cell-name="{ row }">
          <div class="flex min-w-0 flex-col">
            <button
              type="button"
              class="self-start truncate rounded-sm text-start font-semibold text-foreground underline decoration-border underline-offset-[3px] tap-y outline-none hover:decoration-current focus-visible:ring-2 focus-visible:ring-ring/50"
              dir="ltr"
              @click="drawer.open(row.id)"
            >
              {{ row.name }}
            </button>
            <span class="truncate font-mono text-xs text-muted-foreground" dir="ltr" :title="row.image">{{ row.image }}</span>
          </div>
        </template>
        <template #cell-state="{ row }">
          <span class="flex flex-col items-start gap-0.5">
            <StatusPill :tone="containerTone(row.state, row.health)" dot>{{ stateText(row.state) }}</StatusPill>
            <span class="truncate text-xs text-muted-foreground" :title="row.status">{{ row.status }}</span>
          </span>
        </template>
        <template #cell-ports="{ row }">
          <span v-if="row.ports.length === 0" class="text-muted-foreground">—</span>
          <span v-else class="flex flex-col font-mono text-xs" dir="ltr">
            <span v-for="port in portLabels(row.ports)" :key="port" class="truncate">{{ port }}</span>
          </span>
        </template>
        <template #cell-project="{ row }">
          <span v-if="row.project" class="flex min-w-0 flex-col">
            <span class="truncate" dir="ltr">{{ row.project }}</span>
            <span v-if="row.service" class="truncate text-xs text-muted-foreground" dir="ltr">{{ row.service }}</span>
          </span>
          <span v-else class="text-muted-foreground">—</span>
        </template>
        <template #cell-created="{ row }"><RelativeTime :value="row.created" class="text-muted-foreground" /></template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-2">
            <Button
              v-if="canOperate() && mainAction(row)"
              variant="outline"
              size="sm"
              class="max-md:h-11"
              :disabled="containerBusy(row.id)"
              @click="act(row, mainAction(row)!)"
            >
              <component :is="ACTION_ICON[mainAction(row)!]" aria-hidden="true" />
              {{ t(`docker.containers.action.${mainAction(row)}`) }}
            </Button>
            <RowActions :actions="rowActions(row)" :label="t('docker.containers.more', { name: row.name })" />
          </div>
        </template>
        <template v-if="canManage()" #empty>
          <Button @click="createOpen = true">
            <Plus aria-hidden="true" />
            {{ t('docker.containers.create.title') }}
          </Button>
        </template>
      </DataTable>
    </template>

    <ContainerDrawer :containers="containers" :load-error="loadError" @changed="reload" @rename="askRename" @retry="load()" />
    <ContainerCreateSheet v-if="createUsed" v-model:open="createOpen" :containers="containers ?? []" :status="status" @created="reload" />
    <InputDialog
      v-model:open="renameOpen"
      :title="t('docker.containers.rename.title', { name: renaming?.name ?? '' })"
      :description="t('docker.containers.rename.text')"
      :label="t('common.field.name')"
      :initial="renaming?.name"
      :submit-label="t('docker.containers.rename.action')"
      :check="checkName"
      :action="rename"
    />
  </div>
</template>
