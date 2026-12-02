<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RefreshCw } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchContainerLogs, type DockerLogLine } from '@/api/docker-containers'
import LogView from '@/components/common/LogView.vue'
import SelectField from '@/components/common/SelectField.vue'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { LOG_TAILS, appendLogLines, logTimeMs } from '@/docker/containers'
import { formatLogTime, formatNumber } from '@/i18n/format'
import { cn } from '@/lib/utils'

// A container's log: its last lines (how many is a choice), each with its
// time when asked for, stderr apart in colour. Following polls for the
// lines after the last one every two seconds while the container runs.
const props = defineProps<{ id: string; running: boolean }>()

const FOLLOW_MS = 2000
const { t } = useI18n()

const tail = ref('500')
const timestamps = ref(true)
const follow = ref(false)
const wrap = ref(true)
const lines = ref<DockerLogLine[]>([])
const truncated = ref(false)
const loading = ref(false)
const loaded = ref(false)
const loadError = ref<unknown>(null)
let controller: AbortController | null = null
let timer: ReturnType<typeof setTimeout> | undefined

const tailOptions = computed(() => LOG_TAILS.map((n) => ({ value: String(n), label: t('docker.containers.logs.tail', { count: formatNumber(n) }, n) })))

async function load(): Promise<void> {
  controller?.abort()
  const request = new AbortController()
  controller = request
  loading.value = true
  try {
    const logs = await fetchContainerLogs(props.id, { tail: Number(tail.value) }, request.signal)
    lines.value = logs.lines
    truncated.value = logs.truncated
    loaded.value = true
    loadError.value = null
  } catch (err) {
    if (!isAbortError(err)) loadError.value = err
  } finally {
    if (controller === request) loading.value = false
  }
  schedule()
}

async function poll(): Promise<void> {
  const since = lines.value.at(-1)?.time
  if (!since) return load()
  const request = new AbortController()
  controller = request
  try {
    const logs = await fetchContainerLogs(props.id, { since }, request.signal)
    lines.value = appendLogLines(lines.value, logs.lines)
    loadError.value = null
  } catch (err) {
    if (!isAbortError(err)) loadError.value = err
  }
  schedule()
}

function schedule() {
  clearTimeout(timer)
  if (follow.value && props.running && document.visibilityState === 'visible') timer = setTimeout(() => void poll(), FOLLOW_MS)
}

watch(tail, () => void load())
watch([follow, () => props.running], () => schedule())
void load()

function onVisibility() {
  if (document.visibilityState === 'visible') schedule()
}
document.addEventListener('visibilitychange', onVisibility)
onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', onVisibility)
  clearTimeout(timer)
  controller?.abort()
})

function timeText(line: DockerLogLine): string {
  const ms = logTimeMs(line.time)
  return ms === null ? '' : formatLogTime(ms)
}

function copyText(): string {
  return lines.value.map((line) => (timestamps.value && line.time ? `${line.time} ${line.text}` : line.text)).join('\n')
}
</script>

<template>
  <div class="flex flex-wrap items-center gap-3">
    <SelectField v-model="tail" :options="tailOptions" :aria-label="t('docker.containers.logs.tailLabel')" class="w-44 max-md:h-11" />
    <label class="flex h-9 cursor-pointer items-center gap-2 text-detail font-medium max-md:h-11">
      <Switch v-model="timestamps" />
      {{ t('docker.containers.logs.timestamps') }}
    </label>
    <label class="flex h-9 cursor-pointer items-center gap-2 text-detail font-medium max-md:h-11" :class="!running && 'opacity-60'">
      <Switch v-model="follow" :disabled="!running" />
      {{ t('docker.containers.logs.follow') }}
    </label>
    <Button variant="outline" size="sm" class="ms-auto max-md:h-11" :disabled="loading" @click="load">
      <RefreshCw :class="loading && 'animate-spin'" aria-hidden="true" />
      {{ t('common.action.refresh') }}
    </Button>
  </div>
  <LogView
    v-model:wrap="wrap"
    :label="t('docker.containers.drawer.logs')"
    :loading="loading && !loaded"
    :error="loadError"
    :empty="lines.length === 0"
    :empty-text="t('docker.containers.logs.empty')"
    :copy-text="copyText"
    box-class="h-[max(360px,calc(100dvh-340px))]"
    @retry="load"
  >
    <template #toolbar>
      <span class="text-xs text-muted-foreground" role="status">
        <template v-if="truncated">{{ t('docker.containers.logs.truncated') }}</template>
        <template v-else-if="loaded">{{ t('docker.containers.logs.lines', { count: formatNumber(lines.length) }, lines.length) }}</template>
      </span>
    </template>
    <ol class="m-0 list-none p-0 py-1.5">
      <li
        v-for="(line, index) in lines"
        :key="index"
        :class="cn('flex items-start gap-x-3 px-3 py-0.5 hover:bg-accent/40', line.stream === 'stderr' && 'text-destructive')"
      >
        <span v-if="timestamps" class="shrink-0 text-muted-foreground tabular-nums" :title="line.time">{{ timeText(line) }}</span>
        <span :class="wrap ? 'min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere]' : 'whitespace-pre'">{{ line.text }}</span>
      </li>
    </ol>
  </LogView>
</template>
