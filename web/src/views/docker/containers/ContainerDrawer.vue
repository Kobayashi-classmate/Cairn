<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Activity, Box, FileText, LayoutDashboard, ListTree, Pause, Pencil, Play, RotateCw, Square, SquareTerminal, Trash2 } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchContainer, type ContainerAction, type DockerContainer, type DockerContainerDetail } from '@/api/docker-containers'
import EmptyState from '@/components/common/EmptyState.vue'
import SettingsDrawer from '@/components/common/SettingsDrawer.vue'
import type { DrawerItem } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { useDrawerRoute } from '@/composables/useDrawerRoute'
import { containerActions, containerTone, isRunning } from '@/docker/containers'
import { askRemoveContainer, canManage, canOperate, containerAction, containerBusy } from './actions'
import ContainerLogsPane from './ContainerLogsPane.vue'
import ContainerOverviewPane from './ContainerOverviewPane.vue'
import ContainerProcessesPane from './ContainerProcessesPane.vue'
import ContainerStatsPane from './ContainerStatsPane.vue'
import ContainerTerminalPane from './ContainerTerminalPane.vue'

// A container's drawer: ?open=container:<id or name>&section=overview|logs|
// stats|processes|terminal (the list opens it by ID; other pages, Compose
// projects for one, link to it by name). Start, stop and restart sit in
// the header for operators; the terminal and Remove are for
// administrators.
type Section = 'overview' | 'logs' | 'stats' | 'processes' | 'terminal'

const props = defineProps<{
  containers: readonly DockerContainer[] | null
  loadError: unknown
}>()
const emit = defineEmits<{ changed: []; rename: [container: DockerContainer]; retry: [] }>()

const { t, te } = useI18n()
const drawer = useDrawerRoute('container')

const row = computed(() => {
  const ref = drawer.id.value
  return ref ? (props.containers?.find((c) => c.id === ref) ?? props.containers?.find((c) => c.name === ref) ?? null) : null
})
const detail = ref<DockerContainerDetail | null>(null)
const detailError = ref<unknown>(null)
let seq = 0

async function loadDetail(): Promise<void> {
  const id = drawer.id.value
  if (!id) return
  const mine = ++seq
  try {
    const next = await fetchContainer(id)
    if (mine !== seq) return
    detail.value = next
    detailError.value = null
  } catch (err) {
    if (mine === seq && !isAbortError(err)) detailError.value = err
  }
}

watch(
  () => drawer.id.value,
  (id) => {
    detail.value = null
    detailError.value = null
    if (id) void loadDetail()
  },
  { immediate: true },
)
// The list noticed a change of state: the details follow.
watch(
  () => row.value?.state,
  (now, before) => {
    if (before !== undefined && now !== before) void loadDetail()
  },
)

const state = computed(() => row.value?.state ?? detail.value?.state.status ?? '')
const running = computed(() => isRunning(state.value))
const name = computed(() => row.value?.name ?? detail.value?.name ?? drawer.id.value ?? '')
/** The container's ID once known (the address may name it). */
const containerId = computed(() => row.value?.id ?? detail.value?.id ?? drawer.id.value ?? '')

const items = computed<DrawerItem<Section>[]>(() => {
  const list: DrawerItem<Section>[] = [
    { value: 'overview', label: t('docker.containers.drawer.overview'), icon: LayoutDashboard },
    { value: 'logs', label: t('docker.containers.drawer.logs'), icon: FileText },
    { value: 'stats', label: t('docker.containers.drawer.stats'), icon: Activity },
    { value: 'processes', label: t('docker.containers.drawer.processes'), icon: ListTree },
  ]
  if (canManage()) list.push({ value: 'terminal', label: t('docker.containers.drawer.terminal'), icon: SquareTerminal })
  return list
})
const dangerItems = computed(() => (canManage() && (row.value || detail.value) ? [{ value: 'remove', label: t('docker.containers.remove.confirm'), icon: Trash2 }] : []))
const section = computed<Section>(() => items.value.find((item) => item.value === drawer.section.value)?.value ?? 'overview')

const statusPill = computed(() => {
  if (!state.value) return null
  const key = `docker.containers.state.${state.value}`
  return { tone: containerTone(state.value, row.value?.health ?? detail.value?.state.health?.status), label: te(key) ? t(key) : state.value }
})
const meta = computed(() => {
  const image = row.value?.image ?? detail.value?.image ?? ''
  const project = row.value?.project ?? detail.value?.project
  return [image, project ? t('docker.containers.drawer.project', { project }) : ''].filter(Boolean).join(' · ')
})

const loading = computed(() => drawer.id.value !== null && !row.value && !detail.value && !detailError.value && !props.loadError)
const error = computed(() => (row.value || detail.value ? null : (detailError.value ?? props.loadError)))

const ACTION_ICON = { start: Play, stop: Square, restart: RotateCw, pause: Pause, unpause: Play } as const
const headerActions = computed(() =>
  canOperate() ? containerActions(state.value).filter((a): a is keyof typeof ACTION_ICON => a !== 'kill') : [],
)

async function changed(): Promise<void> {
  emit('changed')
  await loadDetail()
}

function act(action: ContainerAction) {
  const id = containerId.value
  if (!id) return
  containerAction({ id, name: name.value, state: state.value }, action, changed)
}

async function onDanger() {
  const id = containerId.value
  if (!id) return
  if (await askRemoveContainer({ id, name: name.value, state: state.value }, () => emit('changed'))) drawer.close()
}

function rename() {
  if (row.value) emit('rename', row.value)
}
</script>

<template>
  <SettingsDrawer
    :open="drawer.id.value !== null"
    :title="name"
    :icon="Box"
    :status="statusPill"
    :meta="meta"
    :items="items"
    :danger-items="dangerItems"
    :section="section"
    :loading="loading"
    :error="error"
    @close="drawer.close()"
    @update:section="drawer.setSection"
    @danger="onDanger"
    @retry="emit('retry')"
  >
    <template v-if="row || detail" #actions>
      <Button v-if="canManage() && row" variant="outline" size="sm" class="max-md:h-11" @click="rename">
        <Pencil aria-hidden="true" />
        {{ t('docker.containers.rename.action') }}
      </Button>
      <Button
        v-for="action in headerActions"
        :key="action"
        :variant="action === 'start' ? 'default' : 'outline'"
        size="sm"
        class="max-md:h-11"
        :disabled="containerBusy(containerId)"
        @click="act(action)"
      >
        <component :is="ACTION_ICON[action]" aria-hidden="true" />
        {{ t(`docker.containers.action.${action}`) }}
      </Button>
    </template>

    <template v-if="containerId && (row || detail)">
      <ContainerOverviewPane v-if="section === 'overview'" :detail="detail" :error="detailError" :row="row" @retry="loadDetail" />
      <ContainerLogsPane v-else-if="section === 'logs'" :key="`logs-${containerId}`" :id="containerId" :running="running" />
      <ContainerStatsPane v-else-if="section === 'stats'" :key="`stats-${containerId}`" :id="containerId" :running="running" />
      <ContainerProcessesPane v-else-if="section === 'processes'" :key="`top-${containerId}`" :id="containerId" :running="running" />
      <ContainerTerminalPane v-else :key="`term-${containerId}`" :id="containerId" :name="name" :running="running" />
    </template>
    <EmptyState v-else-if="containers" :title="t('docker.containers.drawer.unknown')" :text="t('docker.containers.drawer.unknownText')" />
  </SettingsDrawer>
</template>
