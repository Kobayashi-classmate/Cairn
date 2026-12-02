<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RefreshCw } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchComposeLogs, type ComposeLogLine, type ComposeProject } from '@/api/docker-compose'
import LogView from '@/components/common/LogView.vue'
import Notice from '@/components/common/Notice.vue'
import SelectField from '@/components/common/SelectField.vue'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { logLineTime } from '@/docker/compose'
import { formatLogTime } from '@/i18n/format'
import { cn } from '@/lib/utils'

// A project's logs: the last lines of its containers (all services or
// one), merged in time order. Following asks again every few seconds for
// the lines after the last one shown.
const FOLLOW_MS = 3000
/** Lines kept while following. */
const KEEP = 5000
const TAILS = ['100', '200', '500', '1000']

const props = defineProps<{ project: ComposeProject; engineReady: boolean }>()

const { t } = useI18n()
const service = ref('')
const tail = ref('200')
const follow = ref(false)
const wrap = ref(true)
const lines = ref<ComposeLogLine[]>([])
const loaded = ref(false)
const loading = ref(false)
const error = ref<unknown>(null)
const truncated = ref(false)
let controller: AbortController | null = null
let timer: ReturnType<typeof setTimeout> | undefined

const serviceOptions = computed(() => [
  { value: '', label: t('docker.compose.logs.allServices') },
  ...props.project.services.map((s) => ({ value: s.name, label: s.name })),
])
const tailOptions = computed(() => TAILS.map((n) => ({ value: n, label: t('docker.compose.logs.tail', { count: Number(n) }) })))

/** Reads the last lines again (since: only those after it, appended). */
async function load(since?: string) {
  controller?.abort()
  const request = new AbortController()
  controller = request
  loading.value = true
  try {
    const got = await fetchComposeLogs(props.project.name, { tail: Number(tail.value), service: service.value, since }, request.signal)
    if (since) {
      const next = [...lines.value, ...got.lines]
      lines.value = next.length > KEEP ? next.slice(next.length - KEEP) : next
    } else {
      lines.value = got.lines
    }
    truncated.value = got.truncated === true
    loaded.value = true
    error.value = null
  } catch (err) {
    if (!isAbortError(err)) error.value = err
  } finally {
    if (controller === request) {
      controller = null
      loading.value = false
    }
  }
}

function schedule() {
  clearTimeout(timer)
  if (!follow.value) return
  timer = setTimeout(async () => {
    if (document.visibilityState === 'visible') await load(lines.value[lines.value.length - 1]?.time || undefined)
    schedule()
  }, FOLLOW_MS)
}

watch([service, tail], () => void load(), { immediate: true })
watch(follow, schedule)
onBeforeUnmount(() => {
  clearTimeout(timer)
  controller?.abort()
})

function copyText(): string {
  return lines.value.map((l) => `${l.time} ${l.service} ${l.text}`).join('\n')
}
</script>

<template>
  <div class="flex flex-col gap-3">
    <Notice v-if="!engineReady" tone="warning">{{ t('docker.compose.logs.engineDown') }}</Notice>
    <div class="flex flex-wrap items-center gap-3">
      <SelectField v-model="service" :options="serviceOptions" class="w-48" :aria-label="t('docker.compose.logs.service')" />
      <SelectField v-model="tail" :options="tailOptions" class="w-40" :aria-label="t('docker.compose.logs.lines')" />
      <Button variant="outline" size="sm" class="max-md:h-11" :disabled="loading" @click="load()">
        <RefreshCw :class="cn(loading && 'animate-spin')" aria-hidden="true" />
        {{ t('docker.compose.logs.refresh') }}
      </Button>
      <label class="ms-auto flex h-9 cursor-pointer items-center gap-2 text-detail font-medium">
        <Switch v-model="follow" />
        {{ t('docker.compose.logs.follow') }}
      </label>
    </div>
    <LogView
      v-model:wrap="wrap"
      :label="t('docker.compose.logs.label', { name: project.name })"
      :loading="!loaded && !error"
      :error="error"
      :empty="lines.length === 0"
      :empty-text="t('docker.compose.logs.empty')"
      :copy-text="copyText"
      box-class="h-[max(320px,calc(100dvh-380px))]"
      @retry="load()"
    >
      <template #toolbar>
        <span class="text-xs text-muted-foreground" role="status">
          <template v-if="truncated">{{ t('docker.compose.logs.truncated') }}</template>
          <template v-else-if="loaded">{{ t('docker.compose.logs.count', { count: lines.length }, lines.length) }}</template>
        </span>
      </template>
      <ol class="m-0 list-none p-0 py-1.5 font-mono text-xs">
        <li
          v-for="(line, index) in lines"
          :key="index"
          :class="cn('flex items-start gap-x-3 px-3 py-0.5 hover:bg-accent/40 max-md:flex-wrap', line.stream === 'stderr' && 'text-destructive')"
        >
          <span class="shrink-0 text-muted-foreground tabular-nums">{{ logLineTime(line.time) ? formatLogTime(logLineTime(line.time)) : '' }}</span>
          <span class="w-[16ch] shrink-0 truncate text-muted-foreground" :title="line.container" dir="ltr">{{ line.service }}</span>
          <span :class="cn('min-w-0 flex-1 max-md:basis-full', wrap ? 'whitespace-pre-wrap [overflow-wrap:anywhere]' : 'whitespace-pre')" dir="ltr">{{ line.text }}</span>
        </li>
      </ol>
    </LogView>
  </div>
</template>
