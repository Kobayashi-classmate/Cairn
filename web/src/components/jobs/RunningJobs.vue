<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink, useRoute } from 'vue-router'
import { ArrowRight, LoaderCircle } from '@lucide/vue'
import type { Job } from '@/api/jobs'
import RelativeTime from '@/components/common/RelativeTime.vue'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { formatNumber, formatPercent } from '@/i18n/format'
import { jobActorLabel, jobKindLabel, jobStateLabel } from '@/jobs/labels'
import { ACTIVE_LIMIT, useActiveJobsStore } from '@/stores/activeJobs'
import JobLogLink from './JobLogLink.vue'

// The shell's running-tasks entry (sidebar, icon rail, phone top bar): how
// many tasks are queued or running on the server, among those the user may
// see, wherever they were started; hidden while none are. It opens their
// list with progress and age; each opens its task drawer over the page,
// and a link leads to the tasks page. The shell polls the list
// (stores/activeJobs.ts).
const props = withDefaults(
  defineProps<{
    /** An icon with the count, for the icon rail and the phone top bar. */
    compact?: boolean
    /** Where the list opens. */
    side?: 'right' | 'bottom'
  }>(),
  { side: 'right' },
)

const { t } = useI18n()
const route = useRoute()
const store = useActiveJobsStore()
const open = ref(false)

const count = computed(() => store.jobs.length)
const countText = computed(() => (store.more ? `${formatNumber(ACTIVE_LIMIT)}+` : formatNumber(count.value)))
const label = computed(() => t('jobs.running.label', { count: countText.value }, count.value))

// Fresh numbers when the list opens; following a link closes it.
watch(open, (value) => {
  if (value) store.refresh()
})
watch(
  () => route.fullPath,
  () => {
    open.value = false
  },
)
watch(count, (value) => {
  if (value === 0) open.value = false
})

/** Progress in percent, or null when the task does not tell. */
function progressOf(job: Job): number | null {
  return job.state === 'running' && typeof job.progress === 'number' ? Math.min(100, Math.max(0, job.progress * 100)) : null
}

function stateText(job: Job): string {
  const progress = progressOf(job)
  return progress === null ? jobStateLabel(job.state) : formatPercent(progress, 0)
}

/** When the task started, or was queued. */
function since(job: Job): number {
  return job.startedAt || job.createdAt
}
</script>

<template>
  <Popover v-if="count > 0" v-model:open="open">
    <Tooltip v-if="props.compact">
      <TooltipTrigger as-child>
        <PopoverTrigger as-child>
          <Button variant="ghost" size="icon-lg" class="relative size-10 shrink-0 max-md:size-11" :aria-label="label" data-running-jobs>
            <LoaderCircle class="animate-spin text-primary" aria-hidden="true" />
            <span
              class="absolute end-0.5 top-0.5 min-w-4 rounded-full bg-primary px-1 text-center text-[10px] leading-4 font-semibold text-primary-foreground tabular-nums"
              aria-hidden="true"
            >
              {{ countText }}
            </span>
          </Button>
        </PopoverTrigger>
      </TooltipTrigger>
      <TooltipContent :side="props.side">{{ label }}</TooltipContent>
    </Tooltip>
    <PopoverTrigger v-else as-child>
      <button
        type="button"
        class="flex h-[34px] w-full items-center gap-2.5 rounded-[7px] px-2.5 font-medium text-sidebar-foreground outline-none transition-colors hover:bg-sidebar-accent/70 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 max-md:h-11"
        :aria-label="label"
        data-running-jobs
      >
        <LoaderCircle class="size-4 shrink-0 animate-spin text-primary" aria-hidden="true" />
        <span class="min-w-0 flex-1 truncate text-start" aria-hidden="true">{{ t('jobs.running.title') }}</span>
        <span class="rounded-full bg-primary-soft px-1.5 text-caption text-primary-soft-foreground tabular-nums" aria-hidden="true">
          {{ countText }}
        </span>
      </button>
    </PopoverTrigger>

    <PopoverContent :side="props.side" align="end" class="flex w-[min(340px,calc(100vw-32px))] flex-col p-0" :aria-label="label">
      <p class="m-0 border-b px-3.5 py-2.5 text-detail font-semibold">{{ label }}</p>
      <ul class="m-0 flex max-h-[min(60vh,420px)] list-none flex-col overflow-y-auto p-1.5">
        <li v-for="job in store.jobs" :key="job.id">
          <JobLogLink
            :job="job.id"
            section="log"
            class="flex flex-col gap-1.5 rounded-md px-2.5 py-2 text-foreground outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/50 max-md:min-h-11"
            @click="open = false"
          >
            <span class="flex min-w-0 items-center gap-2">
              <span class="min-w-0 flex-1 truncate text-detail font-medium">{{ jobKindLabel(job.kind, job.params) }}</span>
              <span class="shrink-0 text-xs text-muted-foreground tabular-nums">{{ stateText(job) }}</span>
            </span>
            <span
              v-if="progressOf(job) !== null"
              role="progressbar"
              :aria-label="jobKindLabel(job.kind, job.params)"
              aria-valuemin="0"
              aria-valuemax="100"
              :aria-valuenow="Math.round(progressOf(job) ?? 0)"
              class="block h-1 overflow-hidden rounded-full bg-track"
            >
              <span class="block h-full rounded-full bg-primary transition-[width] duration-200" :style="{ width: `${progressOf(job)}%` }" />
            </span>
            <span class="truncate text-xs text-muted-foreground">
              {{ jobActorLabel(job.username) }} · <RelativeTime :value="since(job)" />
            </span>
          </JobLogLink>
        </li>
      </ul>
      <RouterLink
        :to="{ name: 'jobs', query: { state: 'active' } }"
        class="m-1.5 mt-0 inline-flex items-center gap-1 rounded-md px-2.5 py-2 text-detail font-medium text-link outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/50 max-md:min-h-11"
        @click="open = false"
      >
        {{ t('jobs.running.all') }}
        <ArrowRight class="size-3.5" aria-hidden="true" />
      </RouterLink>
    </PopoverContent>
  </Popover>
</template>
