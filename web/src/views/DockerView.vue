<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { fetchDockerStatus, type DockerStatus } from '@/api/docker'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import type { PageTab } from '@/components/common/types'
import { Skeleton } from '@/components/ui/skeleton'
import { usePageTab } from '@/composables/usePageTab'
import { engineState } from '@/docker/engine'
import { useSessionStore } from '@/stores/session'
import { useSoftwareStore } from '@/stores/software'
import NotInstalled from './docker/NotInstalled.vue'
import { DOCKER_TABS } from './docker/tabs'
import InstallSheet from './software/InstallSheet.vue'

// Docker ("list" skeleton with tabs, ?tab=): the tabs of views/docker/tabs.ts,
// each given the engine's status. Without an engine there is nothing to
// show but how to install one.
const { t } = useI18n()
const session = useSessionStore()

const tabs = computed(() => DOCKER_TABS.filter((tab) => session.can(tab.permission ?? 'docker.read')))
const values = computed(() => tabs.value.map((tab) => tab.value))
const { tab, tabLocation } = usePageTab(values, DOCKER_TABS[0]?.value ?? 'engine')
const current = computed(() => tabs.value.find((item) => item.value === tab.value) ?? tabs.value[0] ?? null)
const pageTabs = computed<PageTab[]>(() => tabs.value.map((item) => ({ value: item.value, label: t(item.labelKey) })))

const status = ref<DockerStatus | null>(null)
const loadError = ref<unknown>(null)
let loadSeq = 0
async function load(): Promise<void> {
  const mine = ++loadSeq
  try {
    const next = await fetchDockerStatus()
    if (mine !== loadSeq) return
    status.value = next
    loadError.value = null
  } catch (err) {
    if (mine === loadSeq) loadError.value = err
  }
}
onMounted(load)

const state = computed(() => (status.value ? engineState(status.value) : null))

const headerStatus = computed(() => {
  const st = status.value
  if (!st || !state.value) return ''
  if (state.value === 'none') return t('docker.common.state.none')
  const parts = [st.version ? t('docker.common.versionLabel', { version: st.version }) : t('docker.common.name'), t(`docker.common.state.${state.value}`)]
  if (state.value === 'ready') {
    parts.push(t('docker.common.containersRunning', { running: st.containers.running, total: st.containers.total }, st.containers.total))
  }
  return parts.join(' · ')
})

// The software install sheet installs Docker where it is missing, for those
// who may install software; the catalog reloads when its job ends, and the
// engine with it.
const software = useSoftwareStore()
const canInstall = computed(() => session.can('software.manage'))
const installUsed = ref(false)
function install() {
  installUsed.value = true
  void software.ensure().then(() => software.openInstall('docker'))
}
watch(
  () => software.catalog,
  (now, before) => {
    if (now && before) void load()
  },
)
</script>

<template>
  <div>
    <PageHeader
      :title="t('docker.title')"
      :status="headerStatus"
      :status-loading="!status && !loadError"
      :tabs="state && state !== 'none' ? pageTabs : undefined"
      :tab="tab"
      :tab-location="tabLocation"
    />

    <div class="flex flex-col gap-4">
      <ErrorState v-if="loadError && !status" :error="loadError" class="rounded-lg border bg-card" @retry="load" />

      <template v-else-if="status">
        <Notice v-if="loadError" tone="destructive">
          {{ t('common.state.refreshFailed') }}
          <template #action>
            <button type="button" class="underline underline-offset-2 hover:no-underline" @click="load">{{ t('common.action.retry') }}</button>
          </template>
        </Notice>
        <NotInstalled v-if="state === 'none'" :can-install="canInstall" :busy="software.runningFor('docker') !== null" @install="install" />
        <component :is="current.component" v-else-if="current" :key="current.value" :status="status" :reload="load" />
      </template>

      <div v-else class="grid gap-4 lg:grid-cols-2" aria-hidden="true">
        <Skeleton class="h-44 w-full rounded-lg" />
        <Skeleton class="h-44 w-full rounded-lg" />
      </div>
    </div>

    <InstallSheet v-if="canInstall && installUsed" />
  </div>
</template>
