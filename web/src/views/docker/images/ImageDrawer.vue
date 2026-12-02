<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { History, Layers, LayoutDashboard, Trash2 } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchImage, type DockerImage, type DockerImageDetail } from '@/api/docker-images'
import Card from '@/components/common/Card.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import KeyValueList from '@/components/common/KeyValueList.vue'
import KeyValueRow from '@/components/common/KeyValueRow.vue'
import Notice from '@/components/common/Notice.vue'
import SettingsDrawer from '@/components/common/SettingsDrawer.vue'
import type { DrawerItem } from '@/components/common/types'
import { Skeleton } from '@/components/ui/skeleton'
import { useDrawerRoute } from '@/composables/useDrawerRoute'
import { shortId } from '@/docker/containers'
import { imageName } from '@/docker/images'
import { formatBytes, formatDateTime } from '@/i18n/format'
import { useSessionStore } from '@/stores/session'
import { askRemoveImage } from './actions'

// An image's drawer: ?open=image:<id>&section=overview|history. Its
// configuration and the containers made from it, and the steps it was
// built in with their sizes.
type Section = 'overview' | 'history'

const props = defineProps<{ images: readonly DockerImage[] | null; loadError: unknown }>()
const emit = defineEmits<{ changed: []; retry: [] }>()

const { t } = useI18n()
const session = useSessionStore()
const drawer = useDrawerRoute('image')

const row = computed(() => (drawer.id.value ? (props.images?.find((i) => i.id === drawer.id.value) ?? null) : null))
const detail = ref<DockerImageDetail | null>(null)
const detailError = ref<unknown>(null)
let seq = 0

async function loadDetail(): Promise<void> {
  const id = drawer.id.value
  if (!id) return
  const mine = ++seq
  try {
    const next = await fetchImage(id)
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

const items = computed<DrawerItem<Section>[]>(() => [
  { value: 'overview', label: t('docker.images.drawer.overview'), icon: LayoutDashboard },
  { value: 'history', label: t('docker.images.drawer.history'), icon: History },
])
const dangerItems = computed(() => (session.can('docker.manage') && row.value ? [{ value: 'remove', label: t('docker.images.remove.confirm'), icon: Trash2 }] : []))
const section = computed<Section>(() => items.value.find((item) => item.value === drawer.section.value)?.value ?? 'overview')
const title = computed(() => (row.value ? imageName(row.value) : detail.value ? imageName(detail.value) : shortId(drawer.id.value ?? '')))
const meta = computed(() => {
  const d = detail.value
  return d ? [shortId(d.id), `${d.os}/${d.architecture}`, formatBytes(d.size)].join(' · ') : ''
})
const loading = computed(() => drawer.id.value !== null && !detail.value && !detailError.value)
const error = computed(() => (detail.value ? null : (detailError.value ?? (row.value ? null : props.loadError))))

function created(time: string): string {
  const ms = Date.parse(time)
  return Number.isNaN(ms) ? time : formatDateTime(Math.floor(ms / 1000))
}

async function onDanger() {
  if (row.value && (await askRemoveImage(row.value, () => emit('changed')))) drawer.close()
}
</script>

<template>
  <SettingsDrawer
    :open="drawer.id.value !== null"
    :title="title"
    :icon="Layers"
    :meta="meta"
    :items="items"
    :danger-items="dangerItems"
    :section="section"
    :loading="loading"
    :error="error"
    @close="drawer.close()"
    @update:section="drawer.setSection"
    @danger="onDanger"
    @retry="loadDetail"
  >
    <template v-if="detail">
      <template v-if="section === 'overview'">
        <Card :title="t('docker.images.drawer.overview')" :level="3" flush>
          <KeyValueList>
            <KeyValueRow :label="t('docker.images.drawer.tags')" mono>
              <span dir="ltr">{{ detail.tags.join(', ') || t('docker.images.dangling') }}</span>
            </KeyValueRow>
            <KeyValueRow v-if="detail.digests.length" :label="t('docker.images.drawer.digests')" mono>
              <span class="flex flex-col [overflow-wrap:anywhere]" dir="ltr"><span v-for="d in detail.digests" :key="d">{{ d }}</span></span>
            </KeyValueRow>
            <KeyValueRow :label="t('docker.images.column.id')" mono><span class="[overflow-wrap:anywhere]" dir="ltr">{{ detail.id }}</span></KeyValueRow>
            <KeyValueRow :label="t('docker.images.column.created')">{{ created(detail.created) }}</KeyValueRow>
            <KeyValueRow :label="t('docker.images.column.size')">{{ formatBytes(detail.size) }}</KeyValueRow>
            <KeyValueRow :label="t('docker.images.drawer.platform')" mono>{{ detail.os }}/{{ detail.architecture }}</KeyValueRow>
            <KeyValueRow :label="t('docker.containers.overview.command')" mono>
              <span class="[overflow-wrap:anywhere]" dir="ltr">{{ [...detail.entrypoint, ...detail.cmd].join(' ') || '—' }}</span>
            </KeyValueRow>
            <KeyValueRow v-if="detail.workingDir" :label="t('docker.containers.overview.workingDir')" mono>{{ detail.workingDir }}</KeyValueRow>
            <KeyValueRow v-if="detail.user" :label="t('docker.containers.overview.user')" mono>{{ detail.user }}</KeyValueRow>
            <KeyValueRow v-if="detail.exposedPorts.length" :label="t('docker.images.drawer.exposed')" mono>{{ detail.exposedPorts.join(', ') }}</KeyValueRow>
            <KeyValueRow v-if="detail.volumes.length" :label="t('docker.images.drawer.volumes')" mono>{{ detail.volumes.join(', ') }}</KeyValueRow>
            <KeyValueRow :label="t('docker.images.column.containers')">
              <span v-if="detail.containers.length" dir="ltr">{{ detail.containers.join(', ') }}</span>
              <span v-else class="text-muted-foreground">{{ t('docker.images.unused') }}</span>
            </KeyValueRow>
          </KeyValueList>
        </Card>
        <Card :title="t('docker.containers.overview.env')" :level="3" flush>
          <Notice v-if="detail.envHidden" tone="info" class="m-3">{{ t('docker.containers.overview.envHidden') }}</Notice>
          <p v-if="detail.env.length === 0" class="m-0 px-4 py-3 text-detail text-muted-foreground md:px-[18px]">{{ t('docker.containers.overview.noEnv') }}</p>
          <ul v-else class="m-0 flex list-none flex-col divide-y p-0">
            <li v-for="(variable, i) in detail.env" :key="i" class="px-4 py-2 font-mono text-xs [overflow-wrap:anywhere] md:px-[18px]" dir="ltr">{{ variable }}</li>
          </ul>
        </Card>
      </template>
      <ol v-else class="m-0 flex list-none flex-col divide-y rounded-md border bg-card p-0">
        <li v-for="(layer, index) in detail.history" :key="index" class="flex flex-col gap-1 px-4 py-2.5">
          <span class="flex flex-wrap items-center gap-x-3 text-xs text-muted-foreground">
            <span class="tabular-nums">{{ formatBytes(layer.size) }}</span>
            <span>{{ formatDateTime(layer.created) }}</span>
            <span v-if="layer.tags?.length" class="font-mono" dir="ltr">{{ layer.tags.join(', ') }}</span>
          </span>
          <code class="font-mono text-xs [overflow-wrap:anywhere] whitespace-pre-wrap" dir="ltr">{{ layer.createdBy || layer.comment || '—' }}</code>
        </li>
      </ol>
    </template>
    <ErrorState v-else-if="detailError" :error="detailError" @retry="loadDetail" />
    <Skeleton v-else-if="drawer.id.value" class="h-40 w-full rounded-lg" />
    <EmptyState v-else :title="t('docker.images.drawer.unknown')" />
  </SettingsDrawer>
</template>
