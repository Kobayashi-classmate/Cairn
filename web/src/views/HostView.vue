<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { fetchHost, rebootHost, type HostView } from '@/api/host'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import type { PageTab } from '@/components/common/types'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { useNavRoutes } from '@/composables/useNavRoutes'
import { usePageTab } from '@/composables/usePageTab'
import { formatDuration } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import { timeSyncInstall } from '@/software/display'
import { useSessionStore } from '@/stores/session'
import { useSoftwareStore } from '@/stores/software'
import GeneralPanel from './host/GeneralPanel.vue'
import SourcesPanel from './host/SourcesPanel.vue'
import SwapPanel from './host/SwapPanel.vue'
import UpdatesPanel from './host/UpdatesPanel.vue'
import InstallSheet from './software/InstallSheet.vue'

// The host ("list" skeleton with tabs, ?tab=): host name, time and restart;
// swap; system updates; the distribution's package sources. Long changes
// run as jobs in the job dock.
type Tab = 'general' | 'swap' | 'updates' | 'sources'
const TABS: readonly Tab[] = ['general', 'swap', 'updates', 'sources']

/** How often the page asks whether the server is back, and how long one try may take. */
const RESTART_POLL_MS = 3000
const RESTART_TRY_MS = 5000
/**
 * Still answering from the same boot this long after the request: the
 * restart has not happened yet (a slow shutdown, or a failed one).
 */
const RESTART_NOT_DONE_S = 120
/** Not back after this long: the page says so and asks less often. */
const RESTART_LATE_S = 600
const RESTART_LATE_POLL_MS = 15000
/** The systemd unit the helper runs the reboot in. */
const RESTART_UNIT = 'cairn-reboot.service'

const { t } = useI18n()
const session = useSessionStore()
const { tab, tabLocation } = usePageTab(TABS, 'general')

const view = ref<HostView | null>(null)
const loadError = ref<unknown>(null)
/**
 * A restart asked for on this page: waiting for the server to come back,
 * late (not back after RESTART_LATE_S), or not done yet (the same boot
 * still answers after RESTART_NOT_DONE_S; the page keeps checking).
 */
const restart = ref<'idle' | 'waiting' | 'late' | 'notDone'>('idle')
/** Seconds since the restart was asked for. */
const restartElapsed = ref(0)
const rebooting = computed(() => restart.value === 'waiting')

const canManage = computed(() => session.can('host.manage'))

let loadSeq = 0
async function load() {
  const mine = ++loadSeq
  try {
    const next = await fetchHost()
    if (mine !== loadSeq) return
    view.value = next
    loadError.value = null
  } catch (err) {
    if (mine === loadSeq) loadError.value = err
  }
}

onMounted(load)

// Without a time sync service, the general tab offers the catalog's
// (systemd-timesyncd on Debian and Ubuntu, chrony on EL) to those who may
// install software, in the software install sheet. The catalog reloads
// when a software job ends, and the host with it: once installed, the
// service shows and its switch can be used.
const software = useSoftwareStore()
const navRoutes = useNavRoutes()
const canInstall = computed(() => session.can('software.manage') && navRoutes.value.has('software'))
const needsTimeSync = computed(() => canInstall.value && view.value?.ntp.available === false)
watch(
  needsTimeSync,
  (need) => {
    if (need) void software.ensure()
  },
  { immediate: true },
)
const timeSync = computed(() => {
  const found = needsTimeSync.value ? timeSyncInstall(software.software) : null
  return found ? { name: found.entry.name, busy: software.runningFor(found.entry.id) !== null } : null
})
watch(
  () => software.catalog,
  (now, before) => {
    // Not when the catalog is first read, nor when it is dropped at sign-out.
    if (now && before) void load()
  },
)
/** The install sheet is mounted when first opened. */
const installUsed = ref(false)
function installTimeSync() {
  const found = timeSyncInstall(software.software)
  if (!found) return
  installUsed.value = true
  software.openInstall(found.entry.id, found.line)
}

/** Comparing the mirrors takes some seconds: only once the tab was opened, then kept. */
const sourcesUsed = ref(tab.value === 'sources')
watch(tab, (value) => {
  if (value === 'sources') sourcesUsed.value = true
})

const updateCount = computed(() => view.value?.updates.packages.length)
const securityCount = computed(() => view.value?.updates.packages.filter((pkg) => pkg.security).length ?? 0)

const tabs = computed<PageTab<Tab>[]>(() => [
  { value: 'general', label: t('host.tabs.general') },
  { value: 'swap', label: t('host.tabs.swap') },
  { value: 'updates', label: t('host.tabs.updates'), count: updateCount.value || undefined },
  { value: 'sources', label: t('host.tabs.sources') },
])

const status = computed(() => {
  const current = view.value
  if (!current) return ''
  const parts = [current.hostname, current.timezone]
  const count = current.updates.packages.length
  if (count > 0) {
    parts.push(
      securityCount.value > 0
        ? t('host.status.updatesSecurity', { count, security: securityCount.value }, count)
        : t('host.status.updates', { count }, count),
    )
  } else if (current.updates.checkedAt > 0) {
    parts.push(t('host.status.upToDate'))
  }
  return parts.join(' · ')
})

// Restarting: the panel goes away and comes back from a new boot of the
// system, told by its boot id. Watched only while this page is open, and
// timed by this browser's clock (the server's may differ).
let pollTimer: ReturnType<typeof setTimeout> | undefined
let tickTimer: ReturnType<typeof setInterval> | undefined
/** Bumped to stop the current wait; a check still under way then drops its answer. */
let waitSeq = 0
let unmounted = false

function stopWaiting() {
  waitSeq++
  clearTimeout(pollTimer)
  clearInterval(tickTimer)
}

function waitForRestart(before: string) {
  stopWaiting()
  const mine = waitSeq
  const started = Date.now()
  const elapsed = () => Math.floor((Date.now() - started) / 1000)
  let sawDown = false
  restart.value = 'waiting'
  restartElapsed.value = 0
  tickTimer = setInterval(() => {
    restartElapsed.value = elapsed()
    if (restartElapsed.value < RESTART_LATE_S) return
    restart.value = 'late'
    clearInterval(tickTimer)
  }, 1000)

  const poll = async () => {
    let next: HostView | null = null
    try {
      // A server going down may not answer at all: stop waiting for a try early.
      next = await fetchHost(AbortSignal.timeout(RESTART_TRY_MS))
    } catch {
      sawDown = true
    }
    if (unmounted || mine !== waitSeq) return
    // Back from another boot. Without a boot id, being away and back counts.
    if (next && (before ? next.bootId !== before : sawDown)) {
      stopWaiting()
      restart.value = 'idle'
      notifySuccess(t('host.reboot.back'))
      void load()
      return
    }
    if (next && restart.value === 'waiting' && elapsed() >= RESTART_NOT_DONE_S) {
      // The same boot still answers: the shutdown is slow or the reboot
      // failed. Keep asking, less often, in case it still happens.
      clearInterval(tickTimer)
      restart.value = 'notDone'
    }
    pollTimer = setTimeout(() => void poll(), restart.value === 'waiting' ? RESTART_POLL_MS : RESTART_LATE_POLL_MS)
  }
  pollTimer = setTimeout(() => void poll(), RESTART_POLL_MS)
}

function dismissRestart() {
  stopWaiting()
  restart.value = 'idle'
}

function reboot() {
  const current = view.value
  if (!current || rebooting.value) return
  void confirmAction({
    title: t('host.reboot.title', { host: current.hostname }),
    description: t('host.reboot.text'),
    confirmLabel: t('host.reboot.submit'),
    destructive: true,
    run: async () => {
      // Step-up protected: the client asks for the password and retries.
      const { bootId } = await rebootHost()
      if (!unmounted) waitForRestart(bootId || current.bootId)
    },
  })
}

onBeforeUnmount(() => {
  unmounted = true
  stopWaiting()
})
</script>

<template>
  <div>
    <PageHeader
      :title="t('host.title')"
      :status="status"
      :status-loading="!view && !loadError"
      :tabs="tabs"
      :tab="tab"
      :tab-location="tabLocation"
    />

    <div class="flex flex-col gap-4">
      <ErrorState v-if="loadError && !view" :error="loadError" class="rounded-lg border bg-card" @retry="load" />

      <template v-else-if="view">
        <Notice v-if="loadError" tone="destructive">
          {{ t('common.state.refreshFailed') }}
          <template #action>
            <button type="button" class="underline underline-offset-2 hover:no-underline" @click="load">{{ t('common.action.retry') }}</button>
          </template>
        </Notice>
        <Notice v-if="restart === 'waiting'" tone="info">
          {{ t('host.reboot.waiting') }}
          <!-- Ticks every second: not read out each time. -->
          <span class="font-normal tabular-nums" aria-hidden="true">{{ t('host.reboot.elapsed', { time: formatDuration(restartElapsed) }) }}</span>
        </Notice>
        <Notice v-else-if="restart === 'late'" tone="destructive">
          {{ t('host.reboot.late', { time: formatDuration(RESTART_LATE_S) }) }}
        </Notice>
        <Notice v-else-if="restart === 'notDone'" tone="warning" dismissible @dismiss="dismissRestart">
          {{ t('host.reboot.notDone', { unit: RESTART_UNIT }) }}
          <template v-if="session.can('logs.read')" #action>
            <RouterLink :to="{ name: 'logs', query: { unit: RESTART_UNIT } }" class="underline underline-offset-2 hover:no-underline">
              {{ t('logs.openInLogs') }}
            </RouterLink>
          </template>
        </Notice>
        <Notice v-else-if="view.rebootRequired" tone="warning">
          {{ t('host.reboot.required') }}
          <template v-if="canManage" #action>
            <button type="button" class="underline underline-offset-2 hover:no-underline" @click="reboot">{{ t('host.reboot.submit') }}</button>
          </template>
        </Notice>

        <GeneralPanel
          v-if="tab === 'general'"
          :view="view"
          :can-manage="canManage"
          :rebooting="rebooting"
          :time-sync="timeSync"
          @changed="load"
          @reboot="reboot"
          @install-time-sync="installTimeSync"
        />
        <SwapPanel v-else-if="tab === 'swap'" :view="view" :can-manage="canManage" @changed="load" />
        <UpdatesPanel v-else-if="tab === 'updates'" :view="view" :can-manage="canManage" :reload="load" />
      </template>

      <div v-else-if="tab !== 'sources'" class="grid gap-4 lg:grid-cols-2" aria-hidden="true">
        <Skeleton class="h-44 w-full rounded-lg" />
        <Skeleton class="h-44 w-full rounded-lg" />
      </div>

      <SourcesPanel v-if="sourcesUsed" v-show="tab === 'sources'" :can-manage="canManage" />
    </div>

    <InstallSheet v-if="canInstall && installUsed" />
  </div>
</template>
