<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { FilterX, History, LoaderCircle, RefreshCw, Search, X } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchSshLogins, LOGIN_METHODS, LOGIN_RESULTS, type LoginResult, type SshLogin } from '@/api/ssh'
import DataTable from '@/components/common/DataTable.vue'
import RelativeTime from '@/components/common/RelativeTime.vue'
import SegmentedControl from '@/components/common/SegmentedControl.vue'
import type { SegmentedOption } from '@/components/common/segmented'
import SelectField from '@/components/common/SelectField.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import type { SelectOption } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { useGuardBans } from '@/composables/useGuardBans'
import { notifyError } from '@/lib/notify'
import type { Tone } from '@/lib/tone'
import GuardBadge from '@/views/firewall/GuardBadge.vue'
import { filtersFrom, filtersQuery, loginQuery, searchText, type LoginFilters, type MethodFilter, type ResultFilter } from './loginFilters'

// SSH sign-ins, accepted and refused, newest first; older ones page in with
// "Load older". Shared by the SSH page and the Logs page. The filters (the
// result, the method, text in the user or the address) live in the address
// and the server applies them to the whole log, not only to the rows
// loaded.
const PAGE = 50
const FILTER_DELAY_MS = 400

/** A sign-in with a key of its own (the same user can fail twice in one second). */
type Row = SshLogin & { key: string }

const { t, te } = useI18n()
/** Addresses intrusion prevention blocks now are marked (with guard.read). */
const { banned } = useGuardBans()
const route = useRoute()
const router = useRouter()

const entries = ref<Row[]>([])
let nextKey = 0

function keyed(list: SshLogin[]): Row[] {
  return list.map((entry) => ({ ...entry, key: String(nextKey++) }))
}
const next = ref('')
const loading = ref(false)
const loadingMore = ref(false)
const loaded = ref(false)
const loadError = ref<unknown>(null)

/** The filters in effect (from the address). */
const filters = computed(() => filtersFrom(route.query))
/** What the server filters on; other address changes do not reload. */
const filterKey = computed(() => JSON.stringify(filters.value))
/** The filters of the rows shown. */
let shownKey = ''

/** The search text as typed; applied after a short pause, or with Enter. */
const queryDraft = ref(filters.value.q)
watch(
  () => filters.value.q,
  (q) => {
    if (q !== searchText(queryDraft.value)) queryDraft.value = q
  },
)

let controller: AbortController | null = null

/** Loads the newest page (reset) or the next older one. */
async function load(reset = true) {
  if (!reset && (!next.value || loading.value || loadingMore.value)) return
  // A refresh or new filters drop a page of older entries asked for before.
  controller?.abort()
  const current = new AbortController()
  controller = current
  const key = filterKey.value
  loading.value = reset
  loadingMore.value = !reset
  try {
    const page = await fetchSshLogins(loginQuery(filters.value, PAGE, reset ? undefined : next.value), current.signal)
    if (controller !== current) return
    entries.value = reset ? keyed(page.entries) : entries.value.concat(keyed(page.entries))
    next.value = page.next
    shownKey = key
    loadError.value = null
    loaded.value = true
  } catch (err) {
    if (isAbortError(err) || controller !== current) return
    if (!reset) {
      notifyError(err)
      return
    }
    loadError.value = err
    if (key !== shownKey) {
      // The rows shown belong to other filters.
      entries.value = []
      next.value = ''
      loaded.value = false
    }
  } finally {
    if (controller === current) {
      controller = null
      loading.value = false
      loadingMore.value = false
    }
  }
}

onMounted(() => void load())
watch(filterKey, () => void load())

function setFilters(patch: Partial<LoginFilters>) {
  void router.replace({ query: filtersQuery({ ...filters.value, ...patch }, route.query) })
}

let searchTimer: ReturnType<typeof setTimeout> | undefined

function applySearch() {
  clearTimeout(searchTimer)
  const q = searchText(queryDraft.value)
  if (q !== filters.value.q) setFilters({ q })
}

watch(queryDraft, () => {
  clearTimeout(searchTimer)
  searchTimer = setTimeout(applySearch, FILTER_DELAY_MS)
})
onBeforeUnmount(() => {
  clearTimeout(searchTimer)
  controller?.abort()
})

const anyFilter = computed(() => Object.values(filters.value).some((value) => value !== ''))

function clearFilters() {
  queryDraft.value = ''
  setFilters({ result: '', method: '', q: '' })
}

function label(prefix: string, value: string): string {
  const key = `${prefix}.${value}`
  return value && te(key) ? t(key) : value
}

const resultOptions = computed<SegmentedOption<ResultFilter | 'all'>[]>(() => [
  { value: 'all', label: t('ssh.logins.anyResult') },
  ...LOGIN_RESULTS.map((value) => ({ value, label: t(`ssh.result.${value}`) })),
])
const methodOptions = computed<SelectOption[]>(() => [
  { value: '', label: t('ssh.logins.anyMethod') },
  ...LOGIN_METHODS.map((value) => ({ value, label: t(`ssh.method.${value}`) })),
])

const RESULT_TONES: Record<LoginResult, Tone> = { accepted: 'success', failed: 'destructive', invalid_user: 'warning' }

const columns = computed<ColumnDef<Row>[]>(() => [
  { id: 'time', header: t('ssh.logins.time'), accessorFn: (entry) => entry.time, meta: { class: 'w-[150px]' } },
  { id: 'user', header: t('common.field.user'), accessorFn: (entry) => entry.user, meta: { class: 'w-[160px]' } },
  { id: 'ip', header: t('ssh.logins.ip'), accessorFn: (entry) => entry.ip, meta: { class: 'min-w-[160px]' } },
  { id: 'method', header: t('ssh.logins.method'), accessorFn: (entry) => entry.method, meta: { class: 'w-[170px]' } },
  { id: 'result', header: t('ssh.logins.result'), accessorFn: (entry) => entry.result, meta: { class: 'w-[140px]' } },
])
</script>

<template>
  <div class="flex min-w-0 flex-col overflow-hidden rounded-lg border bg-card">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-2 border-b px-4 py-3">
      <label
        class="flex h-9 min-w-0 flex-[1_1_200px] items-center gap-2 rounded-md border border-input bg-card px-2.5 text-muted-foreground focus-within:border-ring focus-within:ring-2 focus-within:ring-ring/50 sm:max-w-64 max-md:h-11"
      >
        <Search class="size-4 shrink-0" aria-hidden="true" />
        <input
          v-model="queryDraft"
          type="search"
          :aria-label="t('ssh.logins.search')"
          :placeholder="t('ssh.logins.search')"
          autocapitalize="none"
          spellcheck="false"
          class="h-full min-w-0 flex-1 bg-transparent text-base text-foreground outline-none placeholder:text-muted-foreground md:text-sm [&::-webkit-search-cancel-button]:hidden"
          @keydown.enter.prevent="applySearch"
        />
        <button
          v-if="queryDraft"
          type="button"
          class="inline-flex size-6 shrink-0 items-center justify-center rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 max-md:-me-2.5 max-md:size-11"
          :aria-label="t('common.table.clearSearch')"
          @click="queryDraft = ''"
        >
          <X class="size-3.5" aria-hidden="true" />
        </button>
      </label>
      <SelectField
        :model-value="filters.method"
        :options="methodOptions"
        :aria-label="t('ssh.logins.methodLabel')"
        class="w-full sm:w-44 max-md:h-11"
        @update:model-value="(value: string) => setFilters({ method: value as MethodFilter })"
      />
      <SegmentedControl
        :model-value="filters.result || 'all'"
        :options="resultOptions"
        :label="t('ssh.logins.resultLabel')"
        class="w-full sm:w-auto"
        @update:model-value="(value) => setFilters({ result: value === 'all' ? '' : value })"
      />
      <Button v-if="anyFilter" variant="ghost" size="sm" class="max-md:h-11" @click="clearFilters">
        <FilterX aria-hidden="true" />
        {{ t('ssh.logins.clear') }}
      </Button>
      <Button variant="ghost" size="sm" class="ms-auto max-md:h-11" :disabled="loading" @click="load()">
        <RefreshCw :class="loading ? 'animate-spin' : ''" aria-hidden="true" />
        {{ t('common.action.refresh') }}
      </Button>
    </div>

    <DataTable
      flat
      :data="entries"
      :columns="columns"
      :row-key="(entry) => entry.key"
      :label="t('ssh.tabs.logins')"
      :loading="loading && !loaded"
      :error="loadError"
      :empty-title="anyFilter ? t('ssh.logins.emptyFiltered') : t('ssh.logins.empty')"
      :empty-text="next ? t('ssh.logins.emptyLoadMore') : undefined"
      :min-width="720"
      :initial-sort="[{ id: 'time', desc: true }]"
      @retry="load()"
    >
      <template #cell-time="{ row }">
        <RelativeTime :value="row.time" class="text-muted-foreground" />
      </template>
      <template #cell-user="{ row }">
        <span class="font-mono text-[12.5px]" dir="ltr">{{ row.user || '—' }}</span>
      </template>
      <template #cell-ip="{ row }">
        <span class="inline-flex flex-wrap items-center gap-2">
          <span class="font-mono text-[12.5px]" dir="ltr">{{ row.ip }}</span>
          <GuardBadge v-if="banned(row.ip, 'ssh')" :ban="banned(row.ip, 'ssh')!" />
        </span>
      </template>
      <template #cell-method="{ row }">
        <span :class="row.method ? '' : 'text-muted-foreground'">{{ label('ssh.method', row.method) || '—' }}</span>
      </template>
      <template #cell-result="{ row }">
        <StatusPill :tone="RESULT_TONES[row.result] ?? 'neutral'">{{ label('ssh.result', row.result) }}</StatusPill>
      </template>
      <template v-if="anyFilter" #empty>
        <Button variant="outline" size="sm" @click="clearFilters">{{ t('ssh.logins.clear') }}</Button>
      </template>
    </DataTable>

    <div v-if="next && loaded" class="flex justify-center border-t px-4 py-3">
      <Button variant="outline" class="max-md:h-11" :disabled="loadingMore || loading" @click="load(false)">
        <LoaderCircle v-if="loadingMore" class="animate-spin" aria-hidden="true" />
        <History v-else aria-hidden="true" />
        {{ t('ssh.logins.older') }}
      </Button>
    </div>
  </div>
</template>
