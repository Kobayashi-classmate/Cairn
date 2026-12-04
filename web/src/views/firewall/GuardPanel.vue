<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { Ban, Pencil, Plus, Settings2, ShieldBan, ShieldCheck, ShieldOff, Trash2, Undo2 } from '@lucide/vue'
import { serverClockOffset } from '@/api/client'
import { addAddress, deleteAddress, type ChangeResult } from '@/api/firewall'
import {
  deleteGuardAllow,
  fetchGuardHistory,
  saveGuardSettings,
  unbanGuard,
  type GuardAllowEntry,
  type GuardBan,
  type GuardRecord,
  type GuardSourceName,
  type GuardView,
} from '@/api/guard'
import Card from '@/components/common/Card.vue'
import DataTable from '@/components/common/DataTable.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import KeyValueList from '@/components/common/KeyValueList.vue'
import KeyValueRow from '@/components/common/KeyValueRow.vue'
import Notice from '@/components/common/Notice.vue'
import RelativeTime from '@/components/common/RelativeTime.vue'
import RowActions from '@/components/common/RowActions.vue'
import StatusDot from '@/components/common/StatusDot.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import type { RowAction } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import type { ChangeInfo } from '@/composables/useFirewallConfirm'
import { useNow } from '@/composables/useNow'
import { formatFullDateTime, formatNumber } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import type { Tone } from '@/lib/tone'
import { securityTexts } from '@/settings/securityTexts'
import GuardAdvancedSheet from './GuardAdvancedSheet.vue'
import GuardAllowSheet from './GuardAllowSheet.vue'
import GuardBanSheet from './GuardBanSheet.vue'
import GuardSourceSheet from './GuardSourceSheet.vue'
import {
  GUARD_SOURCES,
  banAddress,
  banExemption,
  banIsPermanent,
  banKeyOf,
  guardHealth,
  meansSentences,
  prefixWithin,
  reasonLabel,
  settingsWith,
  sourceLabel,
  sourceOrDefault,
  sourceSummary,
  tuningOrDefault,
  tuningSummary,
  whereBlocked,
} from './guard'

// The firewall page's "Intrusion prevention" tab: the main switch and how
// the guard stands, the two sources, the current bans, the bans that
// ended and the list of addresses never banned. The guard does not depend
// on the firewall; only "block in the firewall" does, through the
// firewall's own change-and-confirm flow (the page's banner).
const props = defineProps<{
  view: GuardView | null
  error: unknown
  /** guard.manage. */
  canManage: boolean
  /** The firewall can take an address rule now (on, nothing pending, firewall.manage). */
  firewallWritable: boolean
  /** The firewall is on. */
  firewallOn: boolean
}>()

const emit = defineEmits<{
  /** The guard changed: read it again (or take this view). */
  reload: [view?: GuardView]
  /** A firewall change made from here, for the page to confirm. */
  firewall: [result: ChangeResult, info: ChangeInfo]
}>()

const { t } = useI18n()
const now = useNow(1000)
/** The server's time in Unix seconds. */
const serverSeconds = computed(() => now.value + serverClockOffset() / 1000)

const HISTORY_LIMIT = 200
const history = ref<GuardRecord[] | null>(null)
const historyError = ref<unknown>(null)

async function loadHistory() {
  try {
    history.value = await fetchGuardHistory(HISTORY_LIMIT)
    historyError.value = null
  } catch (err) {
    historyError.value = err
  }
}
onMounted(loadHistory)
// The history follows each new reading of the status.
watch(
  () => props.view,
  (next, prev) => {
    if (next && prev) void loadHistory()
  },
)

const texts = () => securityTexts()
const health = computed(() => (props.view ? guardHealth(props.view) : null))
const bans = computed(() => props.view?.daemon?.bans ?? [])
const exempt = computed(() => props.view?.daemon?.exempt ?? [])

const state = computed<{ tone: Tone; text: string } | null>(() => {
  switch (health.value) {
    case 'running':
      return { tone: 'success', text: t('guard.state.running') }
    case 'down':
      return { tone: 'destructive', text: t('guard.state.down') }
    case 'off':
      return { tone: 'neutral', text: t('guard.state.off') }
    case 'unconfigured':
      return { tone: 'neutral', text: t('guard.state.unconfigured') }
  }
  return null
})

/** Why a guard that is on does not work. */
const downWhy = computed(() => {
  const v = props.view
  if (!v) return ''
  if (v.systemd && !v.active) return t('guard.downWhy.service')
  if (!v.running || !v.daemon) return t('guard.downWhy.daemon')
  return t('guard.downWhy.table')
})

const settings = computed(() =>
  props.view
    ? {
        enabled: props.view.enabled,
        ssh: sourceOrDefault(props.view.ssh),
        panel: sourceOrDefault(props.view.panel),
        probe: sourceOrDefault(props.view.probe, 'probe'),
        tuning: tuningOrDefault(props.view.tuning),
      }
    : null,
)
const means = computed(() => (settings.value ? meansSentences(texts(), settings.value) : []))

// The main switch.
async function setEnabled(enabled: boolean) {
  const current = settings.value
  if (!current) return
  const run = async () => {
    // Step-up protected: the client asks to re-authenticate and retries.
    const view = await saveGuardSettings(settingsWith(current, { enabled }))
    notifySuccess(enabled ? t('guard.on') : t('guard.off'))
    emit('reload', view)
  }
  if (enabled) {
    void confirmAction({
      title: t('guard.enable.title'),
      description: t('guard.enable.text', { means: [...means.value, t('guard.means.never')].join(' ') }),
      confirmLabel: t('guard.enable.submit'),
      run,
    })
  } else {
    void confirmAction({
      title: t('guard.disable.title'),
      description: t('guard.disable.text'),
      confirmLabel: t('guard.disable.submit'),
      destructive: true,
      run,
    })
  }
}

const enabledModel = computed({
  get: () => props.view?.enabled === true && props.view.configured,
  set: (value: boolean) => void setEnabled(value),
})

// The sources.
const editing = ref<GuardSourceName>('ssh')
const showSource = ref(false)
function editSource(name: GuardSourceName) {
  editing.value = name
  showSource.value = true
}

// The advanced settings.
const showAdvanced = ref(false)

function sourcePorts(name: GuardSourceName): string {
  const ports = name === 'ssh' ? props.view?.sshPorts : props.view?.panelPorts
  return (ports ?? []).join(', ')
}

// Current bans.
const search = ref('')
const banColumns = computed<ColumnDef<GuardBan>[]>(() => [
  { id: 'address', header: t('guard.bans.column.address'), accessorFn: (b) => b.key, meta: { class: 'min-w-[200px]' } },
  { id: 'where', header: t('guard.bans.column.where'), accessorFn: (b) => b.set, meta: { class: 'min-w-[150px]' } },
  { id: 'source', header: t('guard.bans.column.source'), accessorFn: (b) => b.source, meta: { class: 'w-[90px]' } },
  { id: 'reason', header: t('guard.bans.column.reason'), accessorFn: (b) => b.reason ?? '', meta: { class: 'min-w-[140px]' } },
  // The user names tried go to those who manage the guard only.
  ...(props.canManage
    ? [{ id: 'user', header: t('guard.bans.column.user'), accessorFn: (b: GuardBan) => b.user ?? '', meta: { class: 'min-w-[120px]' } }]
    : []),
  { id: 'start', header: t('guard.bans.column.start'), accessorFn: (b) => b.start, meta: { class: 'w-[130px]' } },
  { id: 'end', header: t('guard.bans.column.end'), accessorFn: (b) => b.end, meta: { class: 'w-[130px]' } },
  { id: 'offence', header: t('guard.bans.column.offence'), accessorFn: (b) => b.offence, meta: { class: 'w-[80px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[70px] text-end' } },
])

function exemptionOf(ban: GuardBan) {
  return banExemption(ban, exempt.value, props.view?.allow ?? [])
}

function askUnban(ban: GuardBan) {
  const address = banAddress(ban.key)
  void confirmAction({
    title: t('guard.bans.unbanTitle', { address }),
    description: t('guard.bans.unbanText', { where: props.view ? whereBlocked(texts(), ban, props.view) : '' }),
    confirmLabel: t('guard.bans.unban'),
    run: async () => {
      const lifted = await unbanGuard({ address: ban.key, set: ban.set })
      notifySuccess(t('guard.bans.unbanned', { count: lifted.length }, lifted.length))
      emit('reload')
    },
  })
}

function askUnbanAll() {
  const count = bans.value.length
  void confirmAction({
    title: t('guard.bans.unbanAllTitle'),
    description: t('guard.bans.unbanAllText', { count }, count),
    confirmLabel: t('guard.bans.unbanAll'),
    destructive: true,
    run: async () => {
      const lifted = await unbanGuard({ all: true })
      notifySuccess(t('guard.bans.unbanned', { count: lifted.length }, lifted.length))
      emit('reload')
    },
  })
}

// The never-block list, opened empty or with an address.
const showAllow = ref(false)
const allowAddress = ref('')
const allowNote = ref('')
function openAllow(address = '', note = '') {
  allowAddress.value = address
  allowNote.value = note
  showAllow.value = true
}

function askBlockForGood(ban: GuardBan) {
  const address = banAddress(ban.key)
  void confirmAction({
    title: t('guard.bans.blockForGoodTitle', { address }),
    description: t('guard.bans.blockForGoodText'),
    confirmLabel: t('guard.bans.blockForGood'),
    destructive: true,
    run: async () => {
      // The firewall's own change: confirmed from a new connection by the
      // page, rolled back otherwise.
      const result = await addAddress({ address, action: 'deny', note: '' })
      emit('firewall', result, {
        summary: t('firewall.summary.address.deny', { address: result.address.address }),
        undo: () => deleteAddress(result.address.id),
      })
    },
  })
}

function banActions(ban: GuardBan): RowAction[] {
  const actions: RowAction[] = [
    { key: 'unban', label: t('guard.bans.unban'), icon: Undo2, onSelect: () => askUnban(ban) },
    { key: 'allow', label: t('guard.bans.neverBlock'), icon: ShieldCheck, onSelect: () => openAllow(banAddress(ban.key)) },
  ]
  // Never this browser's address or its proxy's: the firewall refuses
  // them too.
  const own = [props.view?.clientIp, props.view?.peer].some((a) => !!a && banKeyOf(a) === ban.key)
  if (props.firewallOn && !own) {
    actions.push({
      key: 'firewall',
      label: t('guard.bans.blockForGood'),
      icon: ShieldBan,
      destructive: true,
      disabled: !props.firewallWritable,
      onSelect: () => askBlockForGood(ban),
    })
  }
  return actions
}

// Ended bans.
const historyColumns = computed<ColumnDef<GuardRecord>[]>(() => [
  { id: 'address', header: t('guard.bans.column.address'), accessorFn: (b) => b.key, meta: { class: 'min-w-[200px]' } },
  { id: 'source', header: t('guard.bans.column.source'), accessorFn: (b) => b.source, meta: { class: 'w-[90px]' } },
  { id: 'reason', header: t('guard.bans.column.reason'), accessorFn: (b) => b.reason ?? '', meta: { class: 'min-w-[140px]' } },
  ...(props.canManage
    ? [{ id: 'user', header: t('guard.bans.column.user'), accessorFn: (b: GuardRecord) => b.user ?? '', meta: { class: 'min-w-[120px]' } }]
    : []),
  { id: 'start', header: t('guard.bans.column.start'), accessorFn: (b) => b.start, meta: { class: 'w-[130px]' } },
  { id: 'ended', header: t('guard.history.column.ended'), accessorFn: (b) => b.ended, meta: { class: 'w-[130px]' } },
  { id: 'why', header: t('guard.history.column.why'), accessorFn: (b) => b.end_reason, meta: { class: 'w-[150px]' } },
  { id: 'offence', header: t('guard.bans.column.offence'), accessorFn: (b) => b.offence, meta: { class: 'w-[80px]' } },
])

// The never-block list: the guard's own entries and, read only, the
// firewall's trusted addresses and the panel's trusted proxies.
interface AllowRow {
  address: string
  note: string
  origin: string
  added: number | null
  own: GuardAllowEntry | null
}

const allowRows = computed<AllowRow[]>(() => {
  const v = props.view
  if (!v) return []
  const own: AllowRow[] = v.own.map((entry) => ({ address: entry.address, note: entry.note ?? '', origin: entry.origin, added: entry.added, own: entry }))
  const others: AllowRow[] = v.allow
    .filter((entry) => entry.from === 'firewall' || entry.from === 'proxy')
    .map((entry) => ({ address: entry.address, note: entry.note ?? '', origin: entry.from, added: null, own: null }))
  return [...own, ...others]
})

const allowColumns = computed<ColumnDef<AllowRow>[]>(() => [
  { id: 'address', header: t('guard.allow.column.address'), accessorFn: (r) => r.address, meta: { class: 'min-w-[200px]' } },
  { id: 'note', header: t('guard.allow.column.note'), accessorFn: (r) => r.note.toLowerCase(), meta: { class: 'min-w-[160px]' } },
  { id: 'origin', header: t('guard.allow.column.origin'), accessorFn: (r) => r.origin, meta: { class: 'w-[170px]' } },
  { id: 'added', header: t('guard.allow.column.added'), accessorFn: (r) => r.added ?? 0, meta: { class: 'w-[130px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[70px] text-end' } },
])

function askDeleteAllow(row: AllowRow) {
  void confirmAction({
    title: t('guard.allow.deleteTitle', { address: row.address }),
    description: t('guard.allow.deleteText'),
    confirmLabel: t('guard.allow.delete'),
    destructive: true,
    run: async () => {
      await deleteGuardAllow(row.address)
      notifySuccess(t('guard.allow.deleted', { address: row.address }))
      emit('reload')
    },
  })
}

/** This browser's address, when no entry of the list covers it yet. */
const suggestion = computed(() => {
  const v = props.view
  if (!v || !v.clientIp || !props.canManage) return ''
  const covered = v.allow.some((entry) => prefixWithin(v.clientIp, entry.address))
  return covered || !/^[0-9a-f.:]+$/i.test(v.clientIp) || v.clientIp.startsWith('127.') || v.clientIp === '::1' ? '' : v.clientIp
})

// Manual bans.
const showBan = ref(false)

</script>

<template>
  <div class="flex flex-col gap-4">
    <p class="m-0 text-detail text-muted-foreground">{{ t('guard.intro') }}</p>
    <!-- The way back when the panel itself cannot be reached. -->
    <p class="m-0 text-xs text-muted-foreground" data-guard-console>
      {{ t('guard.consoleHelp') }}
      <code class="font-mono" dir="ltr">sudo cairn guard unban --all</code>
      ·
      <code class="font-mono" dir="ltr">sudo cairn guard off</code>
    </p>

    <ErrorState v-if="error && !view" :error="error" class="rounded-lg border bg-card" @retry="emit('reload')" />

    <template v-else-if="!view">
      <Skeleton class="h-40 w-full rounded-lg" />
      <div class="grid gap-4 lg:grid-cols-2" aria-hidden="true">
        <Skeleton class="h-40 w-full rounded-lg" />
        <Skeleton class="h-40 w-full rounded-lg" />
      </div>
    </template>

    <template v-else>
      <!-- Installs upgraded from a version without the guard: off until switched on. -->
      <Card v-if="!view.configured" :title="t('guard.unconfigured.title')" data-guard-unconfigured>
        <div class="flex flex-col items-start gap-3">
          <p class="m-0 text-detail">{{ t('guard.unconfigured.text') }}</p>
          <p class="m-0 text-detail text-muted-foreground">{{ means.join(' ') }}</p>
          <Button v-if="canManage" @click="setEnabled(true)">
            <ShieldCheck aria-hidden="true" />
            {{ t('guard.enable.submit') }}
          </Button>
          <p v-else class="m-0 text-detail text-muted-foreground">{{ t('guard.unconfigured.readOnly') }}</p>
        </div>
      </Card>

      <Card v-else :title="t('guard.title')" flush data-guard-state>
        <template #actions>
          <SwitchField
            id="guard-enabled"
            v-model="enabledModel"
            :label="t('guard.switch')"
            :disabled="!canManage"
            class="[&_label]:sr-only"
          />
        </template>
        <KeyValueList>
          <KeyValueRow :label="t('guard.state.label')">
            <StatusDot v-if="state" :tone="state.tone">{{ state.text }}</StatusDot>
          </KeyValueRow>
          <template v-if="view.enabled">
            <KeyValueRow :label="t('guard.service')">
              <StatusDot :tone="view.running ? 'success' : 'destructive'">
                {{ view.running ? t('guard.serviceRunning') : t('guard.serviceStopped') }}
              </StatusDot>
            </KeyValueRow>
            <KeyValueRow :label="t('guard.table')">
              <StatusDot :tone="view.daemon?.table ? 'success' : 'destructive'">
                {{ view.daemon?.table ? t('guard.tableLoaded') : t('guard.tableMissing') }}
              </StatusDot>
            </KeyValueRow>
          </template>
          <KeyValueRow :label="t('guard.blockedNow')">
            <span class="tabular-nums" data-guard-count>{{ formatNumber(bans.length) }}</span>
          </KeyValueRow>
          <KeyValueRow :label="t('guard.blockedLast24h')">
            <span class="tabular-nums" data-guard-last24h>{{ formatNumber(view.last24h ?? 0) }}</span>
          </KeyValueRow>
          <KeyValueRow v-if="view.proxyEnforced" :label="t('guard.refusedLast24h')">
            <span class="tabular-nums" data-guard-refused>{{ formatNumber(view.refusedLast24h ?? 0) }}</span>
          </KeyValueRow>
        </KeyValueList>
        <div class="flex flex-col gap-1 border-t px-4 py-3 text-detail text-muted-foreground md:px-[18px]">
          <p v-for="(line, i) in means" :key="i" class="m-0" data-guard-means>{{ line }}</p>
          <p class="m-0">{{ t('guard.means.never') }}</p>
        </div>
      </Card>

      <Notice v-if="health === 'down'" tone="destructive" data-guard-down>{{ t('guard.down', { why: downWhy }) }}</Notice>
      <Notice v-if="view.enabled && !view.systemd" tone="warning">{{ t('guard.noSystemd') }}</Notice>
      <Notice v-if="view.tunnelScope" tone="warning" data-guard-tunnel>{{ t('guard.tunnelScope') }}</Notice>

      <!-- Behind a trusted proxy the network cannot keep a client out of the panel: the panel does. -->
      <Notice v-if="view.proxyEnforced && view.enabled" tone="info" data-guard-proxy>
        {{ t('guard.proxyEnforced') }}
        <template #action>
          <RouterLink :to="{ name: 'settings-security' }" class="underline underline-offset-2 hover:no-underline">
            {{ t('guard.proxySettings') }}
          </RouterLink>
        </template>
      </Notice>

      <div class="grid gap-4 lg:grid-cols-3">
        <Card
          v-for="name in GUARD_SOURCES"
          :key="name"
          :title="t(`guard.sources.${name}.title`)"
          :description="t(`guard.sources.${name}.description`)"
          :data-guard-source="name"
          flush
        >
          <template v-if="canManage" #actions>
            <Button variant="outline" size="sm" class="max-md:h-11" @click="editSource(name)">
              <Pencil aria-hidden="true" />
              {{ t('guard.editSource') }}
            </Button>
          </template>
          <KeyValueList>
            <KeyValueRow :label="t('guard.state.label')">
              <StatusDot :tone="sourceOrDefault(view[name], name).enabled ? 'success' : 'neutral'">
                {{ sourceOrDefault(view[name], name).enabled ? t('common.status.on') : t('guard.sourceOff') }}
              </StatusDot>
            </KeyValueRow>
            <KeyValueRow :label="t('guard.field.failures')">
              <span data-guard-rule>{{ sourceSummary(texts(), sourceOrDefault(view[name], name)) }}</span>
            </KeyValueRow>
            <KeyValueRow v-if="sourceOrDefault(view[name], name).scope === 'ports'" :label="t('guard.bans.column.where')" mono>
              <span dir="ltr">{{ sourcePorts(name) || '—' }}</span>
            </KeyValueRow>
          </KeyValueList>
        </Card>
      </div>

      <Card :title="t('guard.tuning.title')" :description="t('guard.tuning.description')" flush data-guard-advanced>
        <template v-if="canManage" #actions>
          <Button variant="outline" size="sm" class="max-md:h-11" @click="showAdvanced = true">
            <Settings2 aria-hidden="true" />
            {{ t('guard.editSource') }}
          </Button>
        </template>
        <p class="m-0 px-4 py-3 text-detail md:px-[18px]" data-guard-tuning>{{ tuningSummary(texts(), tuningOrDefault(view.tuning)) }}</p>
      </Card>

      <Card :title="t('guard.bans.title')" flush data-guard-bans>
        <template v-if="canManage" #actions>
          <Button variant="outline" size="sm" class="max-md:h-11" :disabled="bans.length === 0" @click="askUnbanAll">
            <ShieldOff aria-hidden="true" />
            {{ t('guard.bans.unbanAll') }}
          </Button>
          <Button size="sm" class="max-md:h-11" :disabled="!view.enabled" @click="showBan = true">
            <Ban aria-hidden="true" />
            {{ t('guard.ban.add') }}
          </Button>
        </template>
        <DataTable
          v-model:search="search"
          :data="bans"
          :columns="banColumns"
          :row-key="(b) => `${b.set}:${b.key}`"
          :label="t('guard.bans.title')"
          :search-placeholder="t('guard.bans.search')"
          :search-text="(b) => [banAddress(b.key), b.user ?? '', b.reason ?? ''].join(' ')"
          :empty-title="t('guard.bans.empty')"
          :empty-text="t('guard.bans.emptyText')"
          :min-width="1000"
          :initial-sort="[{ id: 'start', desc: true }]"
          flat
        >
          <template #cell-address="{ row }">
            <span class="inline-flex flex-wrap items-center gap-2">
              <span class="font-mono text-[12.5px]" dir="ltr">{{ banAddress(row.key) }}</span>
              <StatusPill
                v-if="exemptionOf(row)"
                tone="progress"
                :title="exemptionOf(row) === 'exempt' ? t('guard.bans.exemptHint') : t('guard.bans.allowedHint')"
                data-guard-exempt
              >
                {{ exemptionOf(row) === 'exempt' ? t('guard.bans.exempt') : t('guard.bans.allowed') }}
              </StatusPill>
            </span>
          </template>
          <template #cell-where="{ row }">{{ whereBlocked(texts(), row, view) }}</template>
          <template #cell-source="{ row }">{{ sourceLabel(texts(), row.source) }}</template>
          <template #cell-reason="{ row }">{{ reasonLabel(texts(), row.reason) }}</template>
          <!-- The attacker's text: shown as text, never as markup. -->
          <template #cell-user="{ row }"><span class="font-mono text-[12.5px] [overflow-wrap:anywhere]">{{ row.user ?? '' }}</span></template>
          <template #cell-start="{ row }"><RelativeTime :value="row.start" /></template>
          <template #cell-end="{ row }">
            <span v-if="banIsPermanent(row, serverSeconds)" :title="formatFullDateTime(row.end)">{{ t('guard.permanent') }}</span>
            <RelativeTime v-else :value="row.end" />
          </template>
          <template #cell-offence="{ row }">{{ t('guard.bans.offence', { n: row.offence }) }}</template>
          <template #cell-actions="{ row }">
            <div v-if="canManage" class="flex justify-end">
              <RowActions :actions="banActions(row)" :label="t('guard.bans.more', { address: banAddress(row.key) })" />
            </div>
          </template>
        </DataTable>
        <p v-if="canManage && !firewallOn && bans.length > 0" class="m-0 border-t px-4 py-2.5 text-xs text-muted-foreground md:px-[18px]">
          {{ t('guard.bans.blockForGoodOff') }}
        </p>
      </Card>

      <Card :title="t('guard.allow.title')" :description="t('guard.allow.description')" flush data-guard-allow>
        <template v-if="canManage" #actions>
          <Button variant="outline" size="sm" class="max-md:h-11" @click="openAllow()">
            <Plus aria-hidden="true" />
            {{ t('guard.allow.add') }}
          </Button>
        </template>
        <Notice v-if="suggestion" tone="info" class="m-3">
          {{ t('guard.allow.suggest', { address: suggestion }) }}
          <template #action>
            <button type="button" class="underline underline-offset-2 hover:no-underline" @click="openAllow(suggestion, t('guard.allow.suggestNote'))">
              {{ t('guard.allow.suggestAdd') }}
            </button>
          </template>
        </Notice>
        <DataTable
          :data="allowRows"
          :columns="allowColumns"
          :row-key="(r) => `${r.origin}:${r.address}`"
          :label="t('guard.allow.title')"
          :empty-title="t('guard.allow.empty')"
          :min-width="700"
          flat
        >
          <template #cell-address="{ row }"><span class="font-mono text-[12.5px]" dir="ltr">{{ row.address }}</span></template>
          <template #cell-note="{ row }"><span class="[overflow-wrap:anywhere]">{{ row.note }}</span></template>
          <template #cell-origin="{ row }">
            <RouterLink
              v-if="row.origin === 'proxy'"
              :to="{ name: 'settings-security' }"
              :title="t('guard.allow.proxyHint')"
              class="underline underline-offset-2 hover:no-underline"
              data-guard-origin="proxy"
            >
              {{ t('guard.allow.origin.proxy') }}
            </RouterLink>
            <RouterLink
              v-else-if="row.origin === 'firewall'"
              :to="{ name: 'firewall', query: { tab: 'addresses' } }"
              :title="t('guard.allow.firewallHint')"
              class="underline underline-offset-2 hover:no-underline"
            >
              {{ t('guard.allow.origin.firewall') }}
            </RouterLink>
            <StatusPill v-else :tone="row.origin === 'install' ? 'progress' : 'neutral'" :data-guard-origin="row.origin">
              {{ t(`guard.allow.origin.${row.origin}`) }}
            </StatusPill>
          </template>
          <template #cell-added="{ row }"><RelativeTime v-if="row.added" :value="row.added" /></template>
          <template #cell-actions="{ row }">
            <div v-if="canManage && row.own" class="flex justify-end">
              <RowActions
                :actions="[{ key: 'delete', label: t('guard.allow.delete'), icon: Trash2, destructive: true, onSelect: () => askDeleteAllow(row) }]"
                :label="t('guard.allow.more', { address: row.address })"
              />
            </div>
          </template>
        </DataTable>
      </Card>

      <Card :title="t('guard.history.title')" :description="t('guard.history.description', { count: HISTORY_LIMIT })" flush data-guard-history>
        <DataTable
          :data="history ?? []"
          :columns="historyColumns"
          :row-key="(b) => `${b.seq}:${b.set}`"
          :label="t('guard.history.title')"
          :loading="history === null && !historyError"
          :error="historyError"
          :empty-title="t('guard.history.empty')"
          :min-width="900"
          :initial-sort="[{ id: 'ended', desc: true }]"
          flat
          @retry="loadHistory"
        >
          <template #cell-address="{ row }"><span class="font-mono text-[12.5px]" dir="ltr">{{ banAddress(row.key) }}</span></template>
          <template #cell-source="{ row }">{{ sourceLabel(texts(), row.source) }}</template>
          <template #cell-reason="{ row }">{{ reasonLabel(texts(), row.reason) }}</template>
          <template #cell-user="{ row }"><span class="font-mono text-[12.5px] [overflow-wrap:anywhere]">{{ row.user ?? '' }}</span></template>
          <template #cell-start="{ row }"><RelativeTime :value="row.start" /></template>
          <template #cell-ended="{ row }"><RelativeTime :value="row.ended" /></template>
          <template #cell-why="{ row }">{{ t(`guard.history.why.${row.end_reason}`) }}</template>
          <template #cell-offence="{ row }">{{ t('guard.bans.offence', { n: row.offence }) }}</template>
        </DataTable>
      </Card>
    </template>

    <template v-if="view">
      <GuardSourceSheet v-model:open="showSource" :view="view" :source="editing" @saved="emit('reload', $event)" />
      <GuardAdvancedSheet v-model:open="showAdvanced" :view="view" @saved="emit('reload', $event)" />
      <GuardAllowSheet v-model:open="showAllow" :address="allowAddress" :note="allowNote" @added="emit('reload')" />
      <GuardBanSheet v-model:open="showBan" :client-ip="view.clientIp" :peer="view.peer" @banned="emit('reload')" />
    </template>
  </div>
</template>
