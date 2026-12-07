<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Check, Copy, Eye, EyeOff, Globe, LoaderCircle, MonitorSmartphone } from '@lucide/vue'
import { isStepUpRequired, serverNow } from '@/api/client'
import { PANEL_MOVE_SECONDS, confirmPanelListen, fetchEntry, fetchPanelListen, switchPanelListen } from '@/api/settings'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import PendingChangeBanner from '@/components/common/PendingChangeBanner.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { formatTime } from '@/i18n/format'
import { copyText, notifyError, notifySuccess } from '@/lib/notify'
import { maskedEntryUrl } from '@/settings/entry'
import {
  commandServer,
  listenPhase,
  loopbackLater,
  secondsLeft,
  shouldPoll,
  timeLeftShare,
  tunnelAddress,
  tunnelCommand,
  type ListenScope,
  type ListenStatus,
} from '@/settings/panelListen'
import { useSessionStore } from '@/stores/session'
import { awaitRestart } from './panelMove'

// Where the panel listens: on all the server's addresses (as installed),
// or on this machine only, reached through an SSH tunnel. A switch goes
// the way a move of the port does: the panel listens per both until the
// switch is confirmed over the new way in (through the tunnel for this
// machine only, from another host for all), and goes back by itself after
// two minutes otherwise. The confirm button shows on the page that can
// confirm; the console's sudo cairn panel-listen all is the way back.
// The address to open through the tunnel carries the secret entry path:
// masked like the entry card's until asked for (copying takes it whole).
const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('settings.manage'))

const status = ref<ListenStatus | null>(null)
const loadError = ref<unknown>(null)
/** The entry path, for the address to open through the tunnel ("" without one or unknown). */
const entry = ref('')
/** The administrator asked to see the entry path in the tunnel address. */
const addressShown = ref(false)
/** The administrator ticked "the tunnel is open". */
const tunnelReady = ref(false)
/** A switch or a confirmation is under way (the panel restarts after either). */
const busy = ref(false)
/** Server time in seconds, for the countdown. */
const now = ref(serverNow() / 1000)
let ticker: ReturnType<typeof setInterval> | undefined

/** When this page last asked for a switch (server seconds), for polling while the panel restarts. */
const requestedAt = ref<number | null>(null)
let polling = false

/** Reads the status; a poll keeps what is shown when the panel does not answer (it restarts). */
async function load(poll = false) {
  if (!poll) loadError.value = null
  try {
    status.value = await fetchPanelListen()
  } catch (err) {
    if (!poll) loadError.value = err
  }
}

onMounted(async () => {
  ticker = setInterval(() => {
    now.value = serverNow() / 1000
    // Every few seconds while something may change here (shouldPoll): a
    // switch waits or was just asked for, or this page could confirm one
    // made elsewhere (a tab opened through the tunnel beforehand).
    if (!busy.value && !polling && Math.floor(now.value) % 4 === 0 && shouldPoll(status.value, now.value, requestedAt.value)) {
      polling = true
      void load(true).finally(() => (polling = false))
    }
  }, 1000)
  await load()
  if (canManage.value) {
    try {
      entry.value = (await fetchEntry()).entry
    } catch {
      // The address is shown without the entry path; the text says to add it.
      entry.value = ''
    }
  }
})

onBeforeUnmount(() => clearInterval(ticker))

const local = computed(() => status.value?.scope === 'local')
const pending = computed(() => status.value?.pending ?? null)
const phase = computed(() => (status.value ? listenPhase(status.value, now.value) : 'idle'))
const left = computed(() => (pending.value ? secondsLeft(pending.value, now.value) : 0))
const share = computed(() => (pending.value ? timeLeftShare(pending.value, now.value, PANEL_MOVE_SECONDS) : null))
const minutes = Math.round(PANEL_MOVE_SECONDS / 60)
const editable = computed(() => canManage.value && !!status.value && !pending.value && !status.value.portPending && !busy.value)

/** The server in the command: the host this browser uses, or SERVER when that is no address of the server's. */
const server = computed(() => commandServer(window.location.hostname, status.value?.connection.viaProxy === true))
/** The command for the administrator's computer. */
const command = computed(() => (status.value ? tunnelCommand(status.value.port, server.value, status.value.sshPorts) : ''))
/** 127.0.0.1 is not served before the switch (a specific listen address): the tunnel can only be tried after it. */
const later = computed(() => (status.value ? loopbackLater(status.value) : false))
const effectiveAddresses = computed(() => (status.value?.effective?.addresses ?? []).join(', '))
const tunnels = computed(() => (status.value?.tunnels ?? []).join(', '))
const neverBlocked = computed(() => (status.value?.neverBlocked ?? []).join(', '))
const address = computed(() => (status.value ? tunnelAddress(status.value.port, entry.value) : ''))
/** The address as shown: the entry path masked unless asked for. */
const masked = computed(() => !!entry.value && !addressShown.value)
const shownAddress = computed(() =>
  masked.value && status.value ? maskedEntryUrl(tunnelAddress(status.value.port).replace(/\/$/, '')) : address.value,
)
/** A switch that went back in the last half hour. */
const rolledBack = computed(() => {
  const last = status.value?.lastRollback
  return last && now.value - last.at < 30 * 60 ? last : null
})

async function copy(text: string) {
  await copyText(text)
}

/** Waits for the panel's restart after a switch or a confirmation, then reads where it stands. */
async function afterRestart() {
  await awaitRestart()
  await load()
}

async function start(scope: ListenScope) {
  busy.value = true
  try {
    // Step-up protected: the client asks for the password and retries.
    await switchPanelListen(scope)
    requestedAt.value = serverNow() / 1000
    await afterRestart()
  } catch (err) {
    if (!isStepUpRequired(err)) notifyError(err)
  } finally {
    busy.value = false
  }
}

function askLocal() {
  void confirmAction({
    title: t('settings.panelListen.toLocalTitle'),
    description: t('settings.panelListen.toLocalText', { minutes }),
    detail: command.value,
    confirmLabel: t('settings.panelListen.toLocal'),
    destructive: true,
    run: () => start('local'),
  })
}

function askAll() {
  void confirmAction({
    title: t('settings.panelListen.toAllTitle'),
    description: t('settings.panelListen.toAllText', { minutes, port: status.value?.port ?? 0 }),
    confirmLabel: t('settings.panelListen.toAll'),
    destructive: true,
    run: () => start('all'),
  })
}

async function confirm() {
  const p = pending.value
  if (!p) return
  busy.value = true
  try {
    await confirmPanelListen(p.id)
    notifySuccess(t(p.to === 'local' ? 'settings.panelListen.confirmedLocal' : 'settings.panelListen.confirmedAll'))
    await afterRestart()
  } catch (err) {
    notifyError(err)
    await load()
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Card :title="t('settings.panelListen.title')" :description="t('settings.panelListen.intro')" :level="3" data-panel-listen>
    <ErrorState v-if="loadError" :error="loadError" compact @retry="load" />
    <div v-else-if="!status" class="flex flex-col gap-2" role="status">
      <span class="sr-only">{{ t('common.state.loading') }}</span>
      <Skeleton class="h-4 w-48" />
      <Skeleton class="h-9 w-64 max-w-full" />
    </div>
    <div v-else class="flex flex-col gap-4">
      <PendingChangeBanner
        v-if="pending"
        :title="t(pending.to === 'local' ? 'settings.panelListen.pendingLocal' : 'settings.panelListen.pendingAll')"
        :steps="[
          t('settings.panelListen.step.applied'),
          t(pending.to === 'local' ? 'settings.panelListen.step.tunnel' : 'settings.panelListen.step.outside'),
          t('settings.panelListen.step.kept'),
        ]"
        :current="1"
        :tone="phase === 'confirm' ? 'waiting' : 'progress'"
        :countdown="t('settings.panelListen.until', { time: formatTime(pending.expires), seconds: left })"
        :time-left="share"
        data-listen-pending
      >
        <template #description>
          <template v-if="phase === 'confirm'">{{ t('settings.panelListen.confirmHere') }}</template>
          <template v-else-if="pending.to === 'local'">
            {{ t('settings.panelListen.waitTunnel', { address: shownAddress }) }} {{ t('settings.panelListen.waitPoll') }}
          </template>
          <template v-else>{{ t('settings.panelListen.waitOutside', { port: status.port }) }} {{ t('settings.panelListen.waitPoll') }}</template>
        </template>
        <template v-if="phase === 'confirm' && canManage" #actions>
          <Button size="sm" class="max-md:h-11" :disabled="busy" data-listen-confirm @click="confirm">
            <LoaderCircle v-if="busy" class="animate-spin" aria-hidden="true" />
            <Check v-else aria-hidden="true" />
            {{ t('settings.panelListen.confirm') }}
          </Button>
        </template>
      </PendingChangeBanner>

      <div class="flex flex-wrap items-center gap-2">
        <StatusPill :tone="local ? 'success' : 'neutral'" dot data-listen-scope>
          {{ local ? t('settings.panelListen.scopeLocal') : t('settings.panelListen.scopeAll') }}
        </StatusPill>
        <span class="text-detail text-muted-foreground">
          {{ local ? t('settings.panelListen.localNow', { port: status.port }) : t('settings.panelListen.allNow', { port: status.port }) }}
        </span>
      </div>

      <Notice v-if="rolledBack && !pending" tone="warning">
        {{ t(rolledBack.to === 'local' ? 'settings.panelListen.rolledBackLocal' : 'settings.panelListen.rolledBackAll') }}
      </Notice>
      <Notice v-if="status.restartNeeded" tone="destructive" data-listen-restart>{{ t('settings.panelListen.restartNeeded') }}</Notice>
      <Notice v-if="status.portPending" tone="info">{{ t('settings.panelListen.portPending') }}</Notice>
      <!-- SSH is the only way in once the panel listens here only: what keeps it open. -->
      <Notice :tone="local ? 'warning' : 'info'" data-listen-ssh>
        {{ t('settings.panelListen.sshOnly') }}
        <span v-if="neverBlocked" class="mt-1 block">{{ t('settings.panelListen.neverBlocked', { addresses: neverBlocked }) }}</span>
        <span v-if="tunnels" class="mt-1 block">{{ t('settings.panelListen.tunnelsNow', { addresses: tunnels }) }}</span>
      </Notice>
      <Notice v-if="later && !pending" tone="warning" data-listen-later>
        <span class="block font-medium">{{ t('settings.panelListen.specificTitle', { addresses: effectiveAddresses }) }}</span>
        <span class="block">{{ t('settings.panelListen.specificText', { minutes }) }}</span>
      </Notice>

      <!-- How to reach the panel through the tunnel: before a switch to it, and while it is in force. -->
      <div class="flex flex-col gap-3" data-listen-tunnel>
        <p v-if="local || !later" class="m-0 text-detail">
          {{ t(local ? 'settings.panelListen.howLocal' : 'settings.panelListen.howAll') }}
        </p>
        <div class="flex flex-col gap-1.5">
          <span class="text-detail font-medium">{{ t('settings.panelListen.commandLabel') }}</span>
          <div class="flex items-start gap-2">
            <code
              class="min-w-0 flex-1 rounded-md bg-muted px-2.5 py-2 font-mono text-detail [overflow-wrap:anywhere]"
              dir="ltr"
              data-listen-command
              >{{ command }}</code
            >
            <Button variant="outline" size="icon" class="shrink-0 max-md:size-11" :aria-label="t('settings.panelListen.copy')" @click="copy(command)">
              <Copy aria-hidden="true" />
            </Button>
          </div>
          <span class="text-xs text-muted-foreground">{{ t('settings.panelListen.commandHint') }}</span>
          <span v-if="server === null" class="text-xs text-muted-foreground" data-listen-server-hint>{{ t('settings.panelListen.serverHint') }}</span>
        </div>
        <div class="flex flex-col gap-1.5">
          <span class="text-detail font-medium">{{ t('settings.panelListen.addressLabel') }}</span>
          <div class="flex items-start gap-2">
            <code
              class="min-w-0 flex-1 rounded-md bg-muted px-2.5 py-2 font-mono text-detail [overflow-wrap:anywhere]"
              dir="ltr"
              data-listen-address
              ><template v-if="masked"
                ><!-- The bullets mean nothing read aloud. --><span aria-hidden="true">{{ shownAddress }}</span
                ><span class="sr-only">{{ t('settings.entry.masked') }}</span></template
              ><template v-else>{{ address }}</template></code
            >
            <Button
              v-if="entry"
              variant="outline"
              size="icon"
              class="shrink-0 max-md:size-11"
              :aria-label="addressShown ? t('settings.panelListen.hideAddress') : t('settings.panelListen.showAddress')"
              :aria-pressed="addressShown"
              data-listen-address-toggle
              @click="addressShown = !addressShown"
            >
              <EyeOff v-if="addressShown" aria-hidden="true" />
              <Eye v-else aria-hidden="true" />
            </Button>
            <Button variant="outline" size="icon" class="shrink-0 max-md:size-11" :aria-label="t('settings.panelListen.copy')" @click="copy(address)">
              <Copy aria-hidden="true" />
            </Button>
          </div>
          <span class="text-xs text-muted-foreground">{{ t('settings.panelListen.entryNote') }}</span>
        </div>
        <Notice tone="info">{{ t('settings.panelListen.certNote') }}</Notice>
        <p class="m-0 text-detail text-muted-foreground">{{ t('settings.panelListen.wayBack') }}</p>
      </div>

      <label v-if="canManage && !local && !pending" class="flex cursor-pointer items-start gap-2.5 text-detail" data-listen-ready>
        <Checkbox
          :model-value="tunnelReady"
          class="mt-0.5"
          :disabled="!editable"
          @update:model-value="(on: boolean | 'indeterminate') => (tunnelReady = on === true)"
        />
        <span>{{ t(later ? 'settings.panelListen.readySpecific' : 'settings.panelListen.ready', { minutes }) }}</span>
      </label>
    </div>
    <template v-if="canManage && status && !pending" #footer>
      <Button
        v-if="!local"
        class="ms-auto max-md:h-11"
        :disabled="!editable || !tunnelReady"
        data-listen-switch
        @click="askLocal"
      >
        <LoaderCircle v-if="busy" class="animate-spin" aria-hidden="true" />
        <MonitorSmartphone v-else aria-hidden="true" />
        {{ t('settings.panelListen.toLocal') }}
      </Button>
      <Button v-else variant="outline" class="ms-auto max-md:h-11" :disabled="!editable" data-listen-switch @click="askAll">
        <LoaderCircle v-if="busy" class="animate-spin" aria-hidden="true" />
        <Globe v-else aria-hidden="true" />
        {{ t('settings.panelListen.toAll') }}
      </Button>
    </template>
  </Card>
</template>
