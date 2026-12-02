<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { DockerContainer, DockerContainerDetail } from '@/api/docker-containers'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import KeyValueList from '@/components/common/KeyValueList.vue'
import KeyValueRow from '@/components/common/KeyValueRow.vue'
import Notice from '@/components/common/Notice.vue'
import { Skeleton } from '@/components/ui/skeleton'
import { portLabels, shortId } from '@/docker/containers'
import { formatBytes, formatDateTime, formatNumber } from '@/i18n/format'

// A container at a glance: its image and command, how it runs (state,
// health, restarts, limits), where its ports, mounts and networks go, its
// environment (names only for those who may not change it) and labels.
const props = defineProps<{
  detail: DockerContainerDetail | null
  error: unknown
  row: DockerContainer | null
}>()
const emit = defineEmits<{ retry: [] }>()

const { t, te } = useI18n()

/** Unix seconds of an RFC 3339 time; null for the engine's zero time. */
function unix(time: string | undefined): number | null {
  if (!time || time.startsWith('0001-')) return null
  const ms = Date.parse(time)
  return Number.isNaN(ms) ? null : Math.floor(ms / 1000)
}

const d = computed(() => props.detail)
const command = computed(() => [...(d.value?.entrypoint ?? []), ...(d.value?.cmd ?? [])].join(' '))
const started = computed(() => unix(d.value?.state.startedAt))
const finished = computed(() => unix(d.value?.state.finishedAt))
const restart = computed(() => {
  const policy = d.value?.restartPolicy || 'no'
  const key = `docker.containers.restart.${policy}`
  const text = te(key) ? t(key) : policy
  return policy === 'on-failure' && d.value?.restartRetries ? t('docker.containers.overview.retries', { policy: text, count: d.value.restartRetries }) : text
})
const limits = computed(() => {
  const parts: string[] = []
  if (d.value?.memory) parts.push(t('docker.containers.overview.memoryLimit', { size: formatBytes(d.value.memory) }))
  if (d.value?.nanoCpus) parts.push(t('docker.containers.overview.cpuLimit', { cpus: formatNumber(d.value.nanoCpus / 1e9, 2) }))
  return parts.length > 0 ? parts.join(' · ') : t('docker.containers.overview.noLimits')
})
const labels = computed(() => Object.entries(d.value?.labels ?? {}).sort(([a], [b]) => a.localeCompare(b)))
</script>

<template>
  <ErrorState v-if="error && !detail" :error="error" @retry="emit('retry')" />
  <template v-else-if="!detail">
    <Skeleton class="h-40 w-full rounded-lg" />
    <Skeleton class="h-28 w-full rounded-lg" />
  </template>
  <template v-else>
    <Notice v-if="detail.privileged" tone="warning">{{ t('docker.containers.overview.privileged') }}</Notice>
    <Notice v-if="detail.state.oomKilled" tone="destructive">{{ t('docker.containers.overview.oomKilled') }}</Notice>
    <Notice v-if="detail.state.error" tone="destructive">{{ detail.state.error }}</Notice>
    <Card :title="t('docker.containers.overview.title')" :level="3" flush>
      <KeyValueList>
        <KeyValueRow :label="t('docker.containers.overview.status')">{{ row?.status ?? detail.state.status }}</KeyValueRow>
        <KeyValueRow v-if="detail.state.health" :label="t('docker.containers.overview.health')">
          {{ te(`docker.containers.health.${detail.state.health.status}`) ? t(`docker.containers.health.${detail.state.health.status}`) : detail.state.health.status }}
          <span v-if="detail.state.health.failingStreak > 0" class="text-muted-foreground">
            · {{ t('docker.containers.overview.failing', { count: detail.state.health.failingStreak }, detail.state.health.failingStreak) }}
          </span>
          <pre v-if="detail.state.health.output" class="m-0 mt-1 max-h-28 overflow-auto font-mono text-xs whitespace-pre-wrap text-muted-foreground" dir="ltr">{{ detail.state.health.output }}</pre>
        </KeyValueRow>
        <KeyValueRow :label="t('docker.containers.overview.image')" mono>
          <span dir="ltr">{{ detail.image }}</span>
          <span class="text-muted-foreground"> · {{ shortId(detail.imageId) }}</span>
        </KeyValueRow>
        <KeyValueRow :label="t('docker.containers.overview.command')" mono>
          <span class="[overflow-wrap:anywhere]" dir="ltr">{{ command || '—' }}</span>
        </KeyValueRow>
        <KeyValueRow v-if="detail.workingDir" :label="t('docker.containers.overview.workingDir')" mono>{{ detail.workingDir }}</KeyValueRow>
        <KeyValueRow :label="t('docker.containers.overview.user')" mono>{{ detail.user || t('docker.containers.overview.imageUser') }}</KeyValueRow>
        <KeyValueRow :label="t('docker.containers.overview.created')">{{ unix(detail.created) ? formatDateTime(unix(detail.created)!) : '—' }}</KeyValueRow>
        <KeyValueRow v-if="started" :label="t('docker.containers.overview.started')">{{ formatDateTime(started) }}</KeyValueRow>
        <KeyValueRow v-if="finished && !detail.state.running" :label="t('docker.containers.overview.finished')">
          {{ formatDateTime(finished) }}
          <span class="text-muted-foreground"> · {{ t('docker.containers.overview.exitCode', { code: detail.state.exitCode }) }}</span>
        </KeyValueRow>
        <KeyValueRow :label="t('docker.containers.overview.restart')">
          {{ restart }}<span v-if="detail.restartCount > 0" class="text-muted-foreground"> · {{ t('docker.containers.overview.restarts', { count: detail.restartCount }, detail.restartCount) }}</span>
        </KeyValueRow>
        <KeyValueRow :label="t('docker.containers.overview.limits')">{{ limits }}</KeyValueRow>
        <KeyValueRow v-if="detail.project" :label="t('docker.containers.column.project')">
          <span dir="ltr">{{ detail.project }}</span><span v-if="detail.service" class="text-muted-foreground"> · {{ detail.service }}</span>
        </KeyValueRow>
      </KeyValueList>
    </Card>

    <Card :title="t('docker.containers.overview.network')" :level="3" flush>
      <KeyValueList>
        <KeyValueRow :label="t('docker.containers.overview.networkMode')" mono>{{ detail.networkMode }}</KeyValueRow>
        <KeyValueRow v-for="net in detail.networks" :key="net.name" :label="net.name" mono>
          <span dir="ltr">{{ [net.ipAddress, net.ipv6Address].filter(Boolean).join(', ') || '—' }}</span>
          <span v-if="net.aliases?.length" class="text-muted-foreground"> · {{ net.aliases.join(', ') }}</span>
        </KeyValueRow>
        <KeyValueRow :label="t('docker.containers.column.ports')" mono>
          <span v-if="detail.ports.length === 0" class="text-muted-foreground">—</span>
          <span v-else class="flex flex-col" dir="ltr">
            <span v-for="port in portLabels(detail.ports)" :key="port">{{ port }}</span>
          </span>
        </KeyValueRow>
      </KeyValueList>
    </Card>

    <Card :title="t('docker.containers.overview.mounts')" :level="3" flush>
      <p v-if="detail.mounts.length === 0" class="m-0 px-4 py-3 text-detail text-muted-foreground md:px-[18px]">{{ t('docker.containers.overview.noMounts') }}</p>
      <KeyValueList v-else>
        <KeyValueRow v-for="mount in detail.mounts" :key="mount.destination" :label="mount.destination" mono>
          <span dir="ltr" class="[overflow-wrap:anywhere]">{{ mount.type === 'volume' && mount.name ? mount.name : mount.source }}</span>
          <span class="text-muted-foreground">
            · {{ te(`docker.containers.mountType.${mount.type}`) ? t(`docker.containers.mountType.${mount.type}`) : mount.type }}
            · {{ mount.rw ? t('docker.containers.overview.readWrite') : t('docker.containers.overview.readOnly') }}
          </span>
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

    <Card v-if="labels.length > 0" :title="t('docker.containers.overview.labels')" :level="3" flush>
      <ul class="m-0 flex list-none flex-col divide-y p-0">
        <li v-for="[key, value] in labels" :key="key" class="flex flex-wrap gap-x-2 px-4 py-2 font-mono text-xs md:px-[18px]" dir="ltr">
          <span class="text-muted-foreground [overflow-wrap:anywhere]">{{ key }}</span>
          <span class="[overflow-wrap:anywhere]">{{ value }}</span>
        </li>
      </ul>
    </Card>
  </template>
</template>
