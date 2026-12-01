<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ProbeResult, Repository } from '@/api/software'
import { formatBytes, formatDuration } from '@/i18n/format'
import { estimateDownload } from '@/software/estimate'

// How much the probed lines download and roughly how long it takes; parts
// that cannot be estimated say so instead of guessing. Packages of a
// repository added during the installation cannot be counted beforehand:
// without anything else counted the size is unknown, otherwise the
// figures are a lower bound.
const props = defineProps<{
  result: ProbeResult
  /** Chosen candidate per selectable slot id. */
  selection: Record<string, string>
  /** Catalog repositories by id, for naming the ones added during the installation. */
  repos: ReadonlyMap<string, Repository>
}>()

const { t } = useI18n()

const estimate = computed(() => estimateDownload(props.result, props.selection))

const packages = computed(() => {
  const e = estimate.value
  if (e.packageBytes === null) return t('software.estimate.unknown')
  const named = { size: formatBytes(e.packageBytes), count: e.packageCount }
  return e.partial
    ? t('software.estimate.packageValueAtLeast', named, e.packageCount)
    : t('software.estimate.packageValue', named, e.packageCount)
})

/** Why packages are left out: the repositories added during the installation. */
const partialNote = computed(() => {
  const ids = estimate.value.pendingRepos
  if (ids.length === 0) return t('software.estimate.partial')
  const names = ids.map((id) => props.repos.get(id)?.name ?? id).join(t('software.steps.separator'))
  return t('software.estimate.partialRepos', { repos: names }, ids.length)
})

const total = computed(() => {
  const e = estimate.value
  if (e.totalBytes === 0 && !e.complete) return t('software.estimate.unknown')
  const size = formatBytes(e.totalBytes)
  return e.complete ? t('software.estimate.about', { value: size }) : t('software.estimate.atLeast', { value: size })
})

const time = computed(() => {
  const e = estimate.value
  if (e.seconds === null) return t('software.estimate.unknown')
  const value = formatDuration(Math.max(1, Math.ceil(e.seconds)))
  return e.complete ? t('software.estimate.about', { value }) : t('software.estimate.atLeast', { value })
})
</script>

<template>
  <dl class="m-0 grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-1 rounded-md border px-3 py-2.5 text-detail">
    <template v-if="estimate.hasPackages">
      <dt class="text-muted-foreground">{{ t('software.estimate.packages') }}</dt>
      <dd class="m-0 tabular-nums">
        {{ packages }}
        <span v-if="estimate.partial" class="block text-xs text-muted-foreground">{{ partialNote }}</span>
      </dd>
    </template>
    <template v-if="estimate.hasRuntimes">
      <dt class="text-muted-foreground">{{ t('software.estimate.runtimes') }}</dt>
      <dd class="m-0 tabular-nums">
        {{ estimate.runtimeUnknown && estimate.runtimeBytes === 0 ? t('software.estimate.unknown') : formatBytes(estimate.runtimeBytes) }}
      </dd>
    </template>
    <dt class="text-muted-foreground">{{ t('software.estimate.total') }}</dt>
    <dd class="m-0 font-semibold tabular-nums">{{ total }}</dd>
    <dt class="text-muted-foreground">{{ t('software.estimate.time') }}</dt>
    <dd class="m-0 font-semibold tabular-nums">{{ time }}</dd>
  </dl>
</template>
