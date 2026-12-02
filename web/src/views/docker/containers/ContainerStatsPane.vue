<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { isAbortError } from '@/api/client'
import { fetchContainerStats, type DockerContainerStats } from '@/api/docker-containers'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import KeyValueList from '@/components/common/KeyValueList.vue'
import KeyValueRow from '@/components/common/KeyValueRow.vue'
import Notice from '@/components/common/Notice.vue'
import { Skeleton } from '@/components/ui/skeleton'
import { usePolling } from '@/composables/usePolling'
import { formatBytes, formatNumber, formatPercent } from '@/i18n/format'

// A running container's resources, sampled every five seconds: CPU (of
// one CPU, as docker stats shows it), memory against its limit, network
// and block I/O since it started, processes.
const props = defineProps<{ id: string; running: boolean }>()

const POLL_MS = 5000
const { t } = useI18n()
const stats = ref<DockerContainerStats | null>(null)
const loadError = ref<unknown>(null)

async function load(signal?: AbortSignal): Promise<void> {
  if (!props.running) return
  try {
    stats.value = await fetchContainerStats(props.id, signal)
    loadError.value = null
  } catch (err) {
    if (!isAbortError(err)) loadError.value = err
  }
}
usePolling(load, POLL_MS)

const s = computed(() => stats.value)
</script>

<template>
  <Notice v-if="!running" tone="info">{{ t('docker.containers.stats.notRunning') }}</Notice>
  <ErrorState v-else-if="loadError && !stats" :error="loadError" @retry="load()" />
  <Skeleton v-else-if="!s" class="h-56 w-full rounded-lg" />
  <Card v-else :title="t('docker.containers.stats.title')" :description="t('docker.containers.stats.hint')" :level="3" flush>
    <KeyValueList>
      <KeyValueRow :label="t('docker.containers.stats.cpu')">
        {{ formatPercent(s.cpuPercent) }}
        <span class="text-muted-foreground"> · {{ t('docker.containers.stats.cpus', { count: s.onlineCpus }, s.onlineCpus) }}</span>
      </KeyValueRow>
      <KeyValueRow :label="t('docker.containers.stats.memory')">
        {{ formatBytes(s.memoryUsage) }}
        <span class="text-muted-foreground"> · {{ t('docker.containers.stats.ofLimit', { limit: formatBytes(s.memoryLimit), percent: formatPercent(s.memoryPercent) }) }}</span>
      </KeyValueRow>
      <KeyValueRow :label="t('docker.containers.stats.network')">
        {{ t('docker.containers.stats.rxTx', { rx: formatBytes(s.netRx), tx: formatBytes(s.netTx) }) }}
      </KeyValueRow>
      <KeyValueRow :label="t('docker.containers.stats.block')">
        {{ t('docker.containers.stats.readWrite', { read: formatBytes(s.blockRead), write: formatBytes(s.blockWrite) }) }}
      </KeyValueRow>
      <KeyValueRow :label="t('docker.containers.stats.pids')">{{ formatNumber(s.pids) }}</KeyValueRow>
    </KeyValueList>
  </Card>
</template>
