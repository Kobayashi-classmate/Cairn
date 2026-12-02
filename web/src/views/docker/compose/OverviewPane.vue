<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { Box } from '@lucide/vue'
import type { ComposeContainer, ComposeFiles, ComposePort, ComposeProject } from '@/api/docker-compose'
import Card from '@/components/common/Card.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import KeyValueList from '@/components/common/KeyValueList.vue'
import KeyValueRow from '@/components/common/KeyValueRow.vue'
import Notice from '@/components/common/Notice.vue'
import RelativeTime from '@/components/common/RelativeTime.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import { containerLocation } from '@/docker/compose'
import type { Tone } from '@/lib/tone'
import { DOCKER_TABS } from '../tabs'

// A project at a glance: where it is, when it was deployed, its services
// and their containers. Projects the panel did not make say so.
const props = defineProps<{ files: ComposeFiles; project: ComposeProject }>()
const emit = defineEmits<{ go: [section: 'files' | 'versions' | 'logs'] }>()

const { t } = useI18n()

/** Containers link to their drawer when the containers tab is there. */
const containersTab = computed(() => DOCKER_TABS.some((tab) => tab.value === 'containers'))

function tone(c: ComposeContainer): Tone {
  switch (c.state) {
    case 'running':
      return 'success'
    case 'restarting':
    case 'paused':
      return 'warning'
    case 'dead':
      return 'destructive'
    default:
      return 'neutral'
  }
}

function portText(p: ComposePort): string {
  const host = p.hostIp && p.hostIp !== '0.0.0.0' && p.hostIp !== '::' ? `${p.hostIp.includes(':') ? `[${p.hostIp}]` : p.hostIp}:` : ''
  return `${host}${p.hostPort} → ${p.containerPort}/${p.protocol}`
}
</script>

<template>
  <div class="flex flex-col gap-4">
    <Notice v-if="!project.panel" tone="info">{{ t('docker.compose.overview.externalText') }}</Notice>
    <Notice v-if="project.missing" tone="destructive">{{ t('docker.compose.overview.missingText', { dir: project.dir ?? '' }) }}</Notice>
    <Notice v-else-if="project.changed" tone="warning">
      {{ t('docker.compose.overview.changedText') }}
      <template #action>
        <button type="button" class="underline underline-offset-2 hover:no-underline" @click="emit('go', 'versions')">
          {{ t('docker.compose.drawer.versions') }}
        </button>
      </template>
    </Notice>

    <Card :title="t('docker.compose.overview.title')" :level="3" flush>
      <KeyValueList>
        <KeyValueRow :label="t('docker.compose.overview.dir')" mono>
          <span dir="ltr">{{ project.dir || '-' }}</span>
        </KeyValueRow>
        <KeyValueRow v-if="!project.panel && project.configFiles?.length" :label="t('docker.compose.overview.configFiles')" mono>
          <span v-for="file in project.configFiles" :key="file" dir="ltr">{{ file }}</span>
        </KeyValueRow>
        <KeyValueRow v-if="project.panel && project.created" :label="t('docker.compose.overview.created')">
          <RelativeTime :value="project.created" />
        </KeyValueRow>
        <KeyValueRow v-if="project.panel" :label="t('docker.compose.overview.deployed')">
          <RelativeTime v-if="project.deployedAt" :value="project.deployedAt" />
          <span v-else class="text-muted-foreground">{{ t('docker.compose.overview.never') }}</span>
        </KeyValueRow>
        <KeyValueRow v-if="project.panel && project.deployedAt" :label="t('docker.compose.overview.firewall')">
          {{ project.openPorts ? t('docker.compose.overview.firewallOpen') : t('docker.compose.overview.firewallClosed') }}
        </KeyValueRow>
        <KeyValueRow v-if="project.panel" :label="t('docker.compose.overview.versions')">
          <button type="button" class="underline underline-offset-2 hover:no-underline" @click="emit('go', 'versions')">
            {{ t('docker.compose.overview.versionsCount', { count: files.versions.length }, files.versions.length) }}
          </button>
        </KeyValueRow>
      </KeyValueList>
    </Card>

    <Card :title="t('docker.compose.overview.services')" :level="3" flush>
      <EmptyState v-if="project.services.length === 0" :icon="Box" compact :title="t('docker.compose.overview.noServices')" />
      <ul v-else class="m-0 list-none divide-y p-0">
        <li v-for="service in project.services" :key="service.name" class="flex flex-col gap-2 px-4 py-3 md:px-[18px]">
          <div class="flex flex-wrap items-center gap-2">
            <span class="font-mono font-semibold" dir="ltr">{{ service.name }}</span>
            <span v-if="service.containers.length === 0" class="text-xs text-muted-foreground">{{ t('docker.compose.overview.noContainers') }}</span>
          </div>
          <ul v-if="service.containers.length > 0" class="m-0 flex list-none flex-col gap-1.5 p-0">
            <li v-for="c in service.containers" :key="c.id" class="flex flex-wrap items-center gap-x-3 gap-y-1 text-detail">
              <RouterLink
                v-if="containersTab"
                :to="containerLocation(c.name)"
                class="font-mono underline decoration-border underline-offset-[3px] hover:decoration-current"
                dir="ltr"
              >
                {{ c.name }}
              </RouterLink>
              <span v-else class="font-mono" dir="ltr">{{ c.name }}</span>
              <StatusPill :tone="tone(c)" dot>{{ c.status || c.state }}</StatusPill>
              <span class="min-w-0 truncate font-mono text-xs text-muted-foreground" dir="ltr" :title="c.image">{{ c.image }}</span>
              <span v-for="p in c.ports" :key="`${p.hostIp}:${p.hostPort}/${p.protocol}`" class="font-mono text-xs text-muted-foreground" dir="ltr">
                {{ portText(p) }}
              </span>
            </li>
          </ul>
        </li>
      </ul>
    </Card>
  </div>
</template>
