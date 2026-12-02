<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Eraser, LoaderCircle, RefreshCw } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchDockerDiskUsage, pruneDocker, type DiskUsageKind, type DockerDiskUsage, type DockerPruneRequest, type Prunable } from '@/api/docker-storage'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import OptionGroup from '@/components/common/OptionGroup.vue'
import StatCard from '@/components/common/StatCard.vue'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { confirmAction } from '@/composables/useConfirmDialog'
import { engineState } from '@/docker/engine'
import { pruneChosen, pruneSpace } from '@/docker/storage'
import { formatBytes } from '@/i18n/format'
import { launchJob } from '@/jobs/dock'
import { useSessionStore } from '@/stores/session'
import EngineDown from './EngineDown.vue'
import type { TabProps } from './tabs'

// Docker's disk usage by kind ("docker system df") and, for
// administrators, the cleanup: stopped containers, unused networks,
// dangling or all unused images and the build cache, each with what it
// would free now; volumes only when ticked (unticked by default: their
// data goes with them). The cleanup is a job; its log lists what went.
const props = defineProps<TabProps>()

const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('docker.manage'))
const state = computed(() => engineState(props.status))
const ready = computed(() => state.value === 'ready')

const usage = ref<DockerDiskUsage | null>(null)
const loading = ref(false)
const loadError = ref<unknown>(null)
let controller: AbortController | null = null

async function load() {
  controller?.abort()
  const current = new AbortController()
  controller = current
  loading.value = true
  try {
    usage.value = await fetchDockerDiskUsage(current.signal)
    loadError.value = null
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

// ---- Disk usage ------------------------------------------------------------

const KINDS = ['containers', 'images', 'volumes', 'buildCache'] as const
type Kind = (typeof KINDS)[number]

function caption(kind: Kind, k: DiskUsageKind): string {
  return t(`docker.cleanup.usage.${kind}Caption`, { count: k.count, active: k.active, reclaimable: formatBytes(k.reclaimable) }, k.count)
}

// ---- Cleanup ---------------------------------------------------------------

const choice = reactive<DockerPruneRequest>({ containers: true, networks: true, images: 'dangling', buildCache: true, volumes: '' })
const volumesTicked = ref(false)
const volumeMode = ref<'anonymous' | 'all'>('anonymous')
watch([volumesTicked, volumeMode], ([ticked, mode]) => {
  choice.volumes = ticked ? mode : ''
})
const running = ref(false)

/** "3 now, 1.2 GB": what a cleanup would remove. */
function amount(p: Prunable, withSize = true): string {
  return withSize && p.size > 0
    ? t('docker.cleanup.amountSize', { count: p.count, size: formatBytes(p.size) }, p.count)
    : t('docker.cleanup.amount', { count: p.count }, p.count)
}

const imageOptions = computed(() => {
  const p = usage.value?.prune
  return [
    { value: 'dangling', label: t('docker.cleanup.images.dangling'), hint: p ? `${t('docker.cleanup.images.danglingHint')} ${amount(p.danglingImages)}` : t('docker.cleanup.images.danglingHint') },
    { value: 'all', label: t('docker.cleanup.images.all'), hint: p ? `${t('docker.cleanup.images.allHint')} ${amount(p.unusedImages)}` : t('docker.cleanup.images.allHint') },
    { value: 'keep', label: t('docker.cleanup.images.none'), hint: t('docker.cleanup.images.noneHint') },
  ]
})
// The radio group takes no empty value: "keep" stands for none.
const imageChoice = computed({
  get: () => choice.images || 'keep',
  set: (value: string) => {
    choice.images = value === 'all' ? 'all' : value === 'dangling' ? 'dangling' : ''
  },
})
const volumeOptions = computed(() => {
  const p = usage.value?.prune
  return [
    { value: 'anonymous', label: t('docker.cleanup.volumes.anonymous'), hint: p ? `${t('docker.cleanup.volumes.anonymousHint')} ${amount(p.anonymousVolumes)}` : t('docker.cleanup.volumes.anonymousHint') },
    { value: 'all', label: t('docker.cleanup.volumes.all'), hint: p ? `${t('docker.cleanup.volumes.allHint')} ${amount(p.unusedVolumes)}` : t('docker.cleanup.volumes.allHint') },
  ]
})
const volumeChoice = computed({
  get: () => volumeMode.value as string,
  set: (value: string) => {
    volumeMode.value = value === 'all' ? 'all' : 'anonymous'
  },
})

const chosen = computed(() => pruneChosen(choice))
const space = computed(() => (usage.value ? pruneSpace(usage.value, choice) : 0))

function run() {
  if (!chosen.value || running.value) return
  const request: DockerPruneRequest = { ...choice }
  const parts: string[] = []
  if (request.containers) parts.push(t('docker.cleanup.what.containers'))
  if (request.networks) parts.push(t('docker.cleanup.what.networks'))
  if (request.images) parts.push(t(`docker.cleanup.what.images.${request.images}`))
  if (request.buildCache) parts.push(t('docker.cleanup.what.buildCache'))
  if (request.volumes) parts.push(t(`docker.cleanup.what.volumes.${request.volumes}`))
  void confirmAction({
    title: t('docker.cleanup.confirmTitle'),
    description: t('docker.cleanup.confirmText', { what: parts.join(t('docker.cleanup.what.separator')), size: formatBytes(space.value) }),
    warning: request.volumes ? t('docker.cleanup.confirmVolumes') : undefined,
    confirmLabel: t('docker.cleanup.run'),
    destructive: true,
    run: async () => {
      running.value = true
      try {
        const job = await launchJob(() => pruneDocker(request), {
          rethrow: true,
          onFinished: () => {
            running.value = false
            void load()
            void props.reload()
          },
        })
        if (!job) running.value = false
      } catch (err) {
        running.value = false
        throw err
      }
    },
  })
}
</script>

<template>
  <div class="flex flex-col gap-4">
    <EngineDown v-if="!ready" :state="state" />

    <template v-else>
      <ErrorState v-if="loadError && !usage" :error="loadError" class="rounded-lg border bg-card" @retry="load" />

      <template v-else>
        <section class="grid gap-4 sm:grid-cols-2 xl:grid-cols-4" :aria-label="t('docker.cleanup.usage.title')">
          <StatCard
            v-for="kind in KINDS"
            :key="kind"
            :label="t(`docker.cleanup.usage.${kind}`)"
            :value="usage ? formatBytes(usage[kind].size) : ''"
            :caption="usage ? caption(kind, usage[kind]) : ''"
            :loading="!usage"
          />
        </section>

        <Card :title="t('docker.cleanup.title')" :description="t('docker.cleanup.description')">
          <template #actions>
            <Button variant="outline" size="icon" class="max-md:size-11" :aria-label="t('common.action.refresh')" :title="t('common.action.refresh')" :disabled="loading" @click="load">
              <RefreshCw :class="loading ? 'animate-spin' : ''" aria-hidden="true" />
            </Button>
          </template>
          <Notice v-if="loadError" tone="destructive" class="mb-4">{{ t('common.state.refreshFailed') }}</Notice>
          <p v-if="!canManage" class="m-0 text-detail text-muted-foreground">{{ t('docker.cleanup.readOnly') }}</p>
          <form v-else class="flex flex-col gap-4" novalidate @submit.prevent="run">
            <fieldset class="m-0 flex min-w-0 flex-col gap-3 border-0 p-0" :disabled="running">
              <legend class="mb-1 p-0 text-detail font-medium">{{ t('docker.cleanup.choose') }}</legend>
              <label class="flex cursor-pointer items-start gap-2.5 text-detail">
                <Checkbox :model-value="choice.containers" class="mt-0.5" @update:model-value="(v: boolean | 'indeterminate') => (choice.containers = v === true)" />
                <span class="flex min-w-0 flex-col">
                  <span class="font-medium">{{ t('docker.cleanup.containers') }}</span>
                  <span class="text-muted-foreground">
                    {{ t('docker.cleanup.containersHint') }}<template v-if="usage"> {{ amount(usage.prune.containers) }}</template>
                  </span>
                </span>
              </label>
              <label class="flex cursor-pointer items-start gap-2.5 text-detail">
                <Checkbox :model-value="choice.networks" class="mt-0.5" @update:model-value="(v: boolean | 'indeterminate') => (choice.networks = v === true)" />
                <span class="flex min-w-0 flex-col">
                  <span class="font-medium">{{ t('docker.cleanup.networks') }}</span>
                  <span class="text-muted-foreground">
                    {{ t('docker.cleanup.networksHint') }}<template v-if="usage"> {{ amount(usage.prune.networks, false) }}</template>
                  </span>
                </span>
              </label>
              <label class="flex cursor-pointer items-start gap-2.5 text-detail">
                <Checkbox :model-value="choice.buildCache" class="mt-0.5" @update:model-value="(v: boolean | 'indeterminate') => (choice.buildCache = v === true)" />
                <span class="flex min-w-0 flex-col">
                  <span class="font-medium">{{ t('docker.cleanup.buildCache') }}</span>
                  <span class="text-muted-foreground">
                    {{ t('docker.cleanup.buildCacheHint') }}<template v-if="usage"> {{ amount(usage.prune.buildCache) }}</template>
                  </span>
                </span>
              </label>

              <div class="flex flex-col gap-1.5">
                <span id="docker-cleanup-images" class="text-detail font-medium">{{ t('docker.cleanup.images.title') }}</span>
                <OptionGroup v-model="imageChoice" :options="imageOptions" grid aria-labelledby="docker-cleanup-images" :disabled="running" />
              </div>

              <div class="flex flex-col gap-2 rounded-md border border-dashed px-3 py-3">
                <label class="flex cursor-pointer items-start gap-2.5 text-detail">
                  <Checkbox :model-value="volumesTicked" class="mt-0.5" @update:model-value="(v: boolean | 'indeterminate') => (volumesTicked = v === true)" />
                  <span class="flex min-w-0 flex-col">
                    <span class="font-medium">{{ t('docker.cleanup.volumes.title') }}</span>
                    <span class="text-muted-foreground">{{ t('docker.cleanup.volumes.hint') }}</span>
                  </span>
                </label>
                <template v-if="volumesTicked">
                  <OptionGroup v-model="volumeChoice" :options="volumeOptions" grid :label="t('docker.cleanup.volumes.title')" :disabled="running" />
                  <Notice tone="warning">{{ t('docker.cleanup.volumes.warning') }}</Notice>
                </template>
              </div>
            </fieldset>

            <div class="flex flex-wrap items-center gap-3">
              <Button type="submit" variant="destructive" class="max-md:h-11" :disabled="!chosen || running || !usage">
                <LoaderCircle v-if="running" class="animate-spin" aria-hidden="true" />
                <Eraser v-else aria-hidden="true" />
                {{ t('docker.cleanup.run') }}
              </Button>
              <p v-if="usage && chosen" class="m-0 text-detail text-muted-foreground tabular-nums">
                {{ t('docker.cleanup.frees', { size: formatBytes(space) }) }}
              </p>
              <p v-else-if="!chosen" class="m-0 text-detail text-muted-foreground">{{ t('docker.cleanup.nothing') }}</p>
            </div>
          </form>
        </Card>
      </template>
    </template>
  </div>
</template>
