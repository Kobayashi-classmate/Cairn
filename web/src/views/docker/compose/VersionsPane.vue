<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { History, LoaderCircle, RotateCcw } from '@lucide/vue'
import { isApiError } from '@/api/client'
import { fetchComposeVersion, restoreComposeVersion, type ComposeFiles, type ComposeVersionFiles } from '@/api/docker-compose'
import Card from '@/components/common/Card.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Notice from '@/components/common/Notice.vue'
import RelativeTime from '@/components/common/RelativeTime.vue'
import SegmentedControl from '@/components/common/SegmentedControl.vue'
import { Button } from '@/components/ui/button'
import { confirmAction } from '@/composables/useConfirmDialog'
import { diffStats, lineDiff } from '@/docker/compose'
import { formatBytes } from '@/i18n/format'
import { notifyError, notifySuccess } from '@/lib/notify'
import { cn } from '@/lib/utils'
import { useSessionStore } from '@/stores/session'

// The kept versions of a project's files (the 20 before the latest saves),
// each compared with the files as they are now; restoring one saves it
// again, checked as any save is.
const props = defineProps<{ files: ComposeFiles }>()
const emit = defineEmits<{ restored: [] }>()

const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('docker.manage'))
const name = computed(() => props.files.project.name)

const shown = ref<ComposeVersionFiles | null>(null)
const loading = ref<string | null>(null)
const which = ref<'compose' | 'env'>('compose')
let seq = 0

async function show(id: string) {
  const mine = ++seq
  loading.value = id
  try {
    const version = await fetchComposeVersion(name.value, id)
    if (mine === seq) shown.value = version
  } catch (err) {
    if (mine === seq) notifyError(err)
  } finally {
    if (mine === seq) loading.value = null
  }
}

const fileOptions = computed(() => [
  { value: 'compose' as const, label: 'compose.yaml' },
  { value: 'env' as const, label: '.env' },
])

/** The version (before) against the files now (after). */
const diff = computed(() => {
  const v = shown.value
  if (!v) return null
  if (which.value === 'env') return lineDiff(v.env ?? '', props.files.env ?? '')
  return lineDiff(v.compose, props.files.compose)
})
const stats = computed(() => (diff.value ? diffStats(diff.value) : null))
const identical = computed(() => stats.value !== null && stats.value.added === 0 && stats.value.removed === 0)

function restore() {
  const v = shown.value
  if (!v) return
  void confirmAction({
    title: t('docker.compose.versions.restoreTitle'),
    description: t('docker.compose.versions.restoreText'),
    confirmLabel: t('docker.compose.versions.restore'),
    run: async () => {
      try {
        await restoreComposeVersion(name.value, v.id, props.files.hash)
      } catch (err) {
        // The files changed since they were read: read them again.
        if (isApiError(err) && err.code === 'docker.compose_changed') emit('restored')
        throw err
      }
      notifySuccess(t('docker.compose.versions.restored', { name: name.value }))
      shown.value = null
      emit('restored')
    },
  })
}

const LINE_CLASS = { same: '', add: 'bg-success-soft', del: 'bg-destructive-soft' } as const
const SIGN = { same: ' ', add: '+', del: '-' } as const
</script>

<template>
  <div class="flex flex-col gap-4">
    <p class="m-0 text-muted-foreground">{{ t('docker.compose.versions.intro') }}</p>

    <Card v-if="shown" :level="3" flush>
      <template #title>
        <span class="flex flex-wrap items-center gap-2 text-sm font-semibold">
          {{ t('docker.compose.versions.compare') }}
          <RelativeTime :value="shown.savedAt" class="font-normal text-muted-foreground" />
        </span>
      </template>
      <template #actions>
        <SegmentedControl v-if="canManage" v-model="which" :options="fileOptions" :label="t('docker.compose.files.which')" class="w-56" />
        <Button v-if="canManage" variant="outline" size="sm" @click="restore">
          <RotateCcw aria-hidden="true" />
          {{ t('docker.compose.versions.restore') }}
        </Button>
        <Button variant="ghost" size="sm" @click="shown = null">{{ t('common.action.close') }}</Button>
      </template>
      <p v-if="stats && !identical" class="m-0 border-b px-4 py-2 text-xs text-muted-foreground md:px-[18px]">
        {{ t('docker.compose.versions.stats', { added: stats.added, removed: stats.removed }) }}
      </p>
      <Notice v-if="diff === null" tone="info" class="m-4">{{ t('docker.compose.versions.tooLarge') }}</Notice>
      <p v-else-if="identical" class="m-0 px-4 py-3 text-muted-foreground md:px-[18px]">{{ t('docker.compose.versions.identical') }}</p>
      <div v-else tabindex="0" class="max-h-[55vh] overflow-auto py-2 font-mono text-xs" dir="ltr" :aria-label="t('docker.compose.versions.compare')">
        <div v-for="(line, index) in diff" :key="index" :class="cn('flex min-w-max gap-3 px-4 md:px-[18px]', LINE_CLASS[line.kind])">
          <span class="w-8 shrink-0 text-end text-muted-foreground select-none">{{ line.old || '' }}</span>
          <span class="w-8 shrink-0 text-end text-muted-foreground select-none">{{ line.new || '' }}</span>
          <span class="w-3 shrink-0 select-none" aria-hidden="true">{{ SIGN[line.kind] }}</span>
          <span class="whitespace-pre">{{ line.text }}</span>
        </div>
      </div>
    </Card>

    <Card :title="t('docker.compose.versions.title')" :level="3" flush>
      <EmptyState v-if="files.versions.length === 0" :icon="History" compact :title="t('docker.compose.versions.empty')" />
      <ul v-else class="m-0 list-none divide-y p-0">
        <li v-for="item in files.versions" :key="item.id" class="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-2.5 md:px-[18px]">
          <span class="flex min-w-0 flex-1 flex-col">
            <RelativeTime :value="item.savedAt" class="font-medium" />
            <span class="text-xs text-muted-foreground tabular-nums">
              compose.yaml {{ formatBytes(item.composeSize) }} · .env {{ formatBytes(item.envSize) }}
            </span>
          </span>
          <Button variant="outline" size="sm" :disabled="loading !== null" :aria-pressed="shown?.id === item.id" @click="show(item.id)">
            <LoaderCircle v-if="loading === item.id" class="animate-spin" aria-hidden="true" />
            {{ t('docker.compose.versions.view') }}
          </Button>
        </li>
      </ul>
    </Card>
  </div>
</template>
