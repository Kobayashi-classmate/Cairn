<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ArrowDownToLine, FileCode, History, Layers, LayoutDashboard, Play, RotateCw, Rocket, ScrollText, Square, Trash2, Unplug } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchComposeProject, type ComposeFiles, type ComposeProject, type ComposeProjects } from '@/api/docker-compose'
import RowActions from '@/components/common/RowActions.vue'
import SettingsDrawer from '@/components/common/SettingsDrawer.vue'
import type { DrawerItem, RowAction } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { useDrawerRoute } from '@/composables/useDrawerRoute'
import { COMPOSE_TONE } from '@/docker/compose'
import { useSessionStore } from '@/stores/session'
import FilesPane from './FilesPane.vue'
import LogsPane from './LogsPane.vue'
import OverviewPane from './OverviewPane.vue'
import VersionsPane from './VersionsPane.vue'
import { askDelete, askDeploy, askDown, composeBusy, controlProject, pullProject } from './actions'

// A project's drawer: ?open=compose:<name>&section=overview|files|versions|logs.
// The panel's projects have their files and versions; the others only
// their services and logs. Deploy, start, stop and restart sit in the
// header; Delete is apart at the bottom.
type Section = 'overview' | 'files' | 'versions' | 'logs'

const props = defineProps<{ list: ComposeProjects | null; engineReady: boolean }>()
const emit = defineEmits<{ changed: [] }>()

const { t } = useI18n()
const session = useSessionStore()
const drawer = useDrawerRoute('compose')
const canOperate = computed(() => session.can('docker.operate'))
const canManage = computed(() => session.can('docker.manage'))

const files = ref<ComposeFiles | null>(null)
const error = ref<unknown>(null)
let controller: AbortController | null = null

async function load() {
  const name = drawer.id.value
  controller?.abort()
  if (!name) return
  const request = new AbortController()
  controller = request
  try {
    const loaded = await fetchComposeProject(name, request.signal)
    if (drawer.id.value !== name) return
    files.value = loaded
    error.value = null
  } catch (err) {
    if (!isAbortError(err) && drawer.id.value === name) error.value = err
  } finally {
    if (controller === request) controller = null
  }
}

watch(
  () => drawer.id.value,
  (name, before) => {
    if (name !== before) {
      files.value = null
      error.value = null
    }
    if (name) void load()
  },
  { immediate: true },
)

/** After a job or a save: the drawer and the list. */
function changed() {
  void load()
  emit('changed')
}

// The list polls: its view of the project's containers is the freshest.
const project = computed<ComposeProject | null>(
  () => props.list?.projects.find((p) => p.name === drawer.id.value) ?? files.value?.project ?? null,
)
const panel = computed(() => project.value?.panel === true)

const items = computed<DrawerItem<Section>[]>(() => {
  const out: DrawerItem<Section>[] = [{ value: 'overview', label: t('docker.compose.drawer.overview'), icon: LayoutDashboard }]
  if (panel.value) {
    out.push({ value: 'files', label: t('docker.compose.drawer.files'), icon: FileCode })
    out.push({ value: 'versions', label: t('docker.compose.drawer.versions'), icon: History })
  }
  out.push({ value: 'logs', label: t('docker.compose.drawer.logs'), icon: ScrollText })
  return out
})
const dangerItems = computed(() =>
  project.value && panel.value && canManage.value ? [{ value: 'delete', label: t('docker.compose.action.delete'), icon: Trash2 }] : [],
)
const section = computed<Section>(() => items.value.find((item) => item.value === drawer.section.value)?.value ?? 'overview')

const status = computed(() => {
  const p = project.value
  if (!p) return null
  const label = p.state === 'none' ? t('docker.compose.state.none') : t('docker.compose.count', { running: p.running, total: p.total }, p.total)
  return { tone: COMPOSE_TONE[p.state], label }
})

const meta = computed(() => {
  const p = project.value
  if (!p) return ''
  return [p.panel ? t('docker.compose.panel') : t('docker.compose.external'), p.dir ?? ''].filter(Boolean).join(' · ')
})

const busy = computed(() => (project.value ? composeBusy.has(project.value.name) : false) || !props.engineReady)

const more = computed<RowAction[]>(() => {
  const p = project.value
  if (!p) return []
  const out: RowAction[] = []
  if (canOperate.value && p.total > 0) {
    out.push({ key: 'restart', label: t('docker.compose.action.restart'), icon: RotateCw, disabled: busy.value, onSelect: () => controlProject(p, 'restart', changed) })
  }
  if (canManage.value && p.panel) {
    out.push({ key: 'pull', label: t('docker.compose.action.pull'), icon: ArrowDownToLine, disabled: busy.value || p.missing, onSelect: () => pullProject(p, changed) })
    out.push({ key: 'down', label: t('docker.compose.action.down'), icon: Unplug, disabled: busy.value, destructive: true, onSelect: () => askDown(p, changed) })
  }
  return out
})

function onDanger() {
  const p = project.value
  if (p) askDelete(p, () => emit('changed'), () => drawer.close())
}
</script>

<template>
  <SettingsDrawer
    :open="drawer.id.value !== null"
    :title="project?.name ?? drawer.id.value ?? ''"
    :icon="Layers"
    :status="status"
    :meta="meta"
    :items="items"
    :danger-items="dangerItems"
    :section="section"
    :loading="drawer.id.value !== null && !files && !error"
    :error="files ? null : error"
    @close="drawer.close()"
    @update:section="drawer.setSection"
    @danger="onDanger"
    @retry="load"
  >
    <template v-if="project" #actions>
      <Button v-if="canManage && project.panel" size="sm" class="max-md:h-11" :disabled="busy || project.missing" @click="askDeploy(project, changed)">
        <Rocket aria-hidden="true" />
        {{ t('docker.compose.action.deploy') }}
      </Button>
      <template v-if="canOperate && project.total > 0">
        <Button v-if="project.running > 0" variant="outline" size="sm" class="max-md:h-11" :disabled="busy" @click="controlProject(project, 'stop', changed)">
          <Square aria-hidden="true" />
          {{ t('docker.compose.action.stop') }}
        </Button>
        <Button v-else variant="outline" size="sm" class="max-md:h-11" :disabled="busy" @click="controlProject(project, 'start', changed)">
          <Play aria-hidden="true" />
          {{ t('docker.compose.action.start') }}
        </Button>
      </template>
      <RowActions :actions="more" :label="t('docker.compose.action.more', { name: project.name })" />
    </template>

    <template v-if="files && project">
      <OverviewPane v-if="section === 'overview'" :files="files" :project="project" @go="drawer.setSection" />
      <FilesPane v-else-if="section === 'files'" :key="project.name" :files="files" @saved="changed" />
      <VersionsPane v-else-if="section === 'versions'" :key="`v-${project.name}`" :files="files" @restored="changed" />
      <LogsPane v-else :key="`l-${project.name}`" :project="project" :engine-ready="engineReady" />
    </template>
  </SettingsDrawer>
</template>
