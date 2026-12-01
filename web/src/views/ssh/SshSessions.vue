<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { RefreshCw, Unplug } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { endSshSession, fetchSshSessions, sshSessionFrom, type SshSession } from '@/api/ssh'
import DataTable from '@/components/common/DataTable.vue'
import RelativeTime from '@/components/common/RelativeTime.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { ColumnDef } from '@/components/common/dataTable'
import { Button } from '@/components/ui/button'
import { confirmAction } from '@/composables/useConfirmDialog'
import { notifySuccess } from '@/lib/notify'

// Who is signed in over SSH right now; each session can be ended
// (step-up protected). A session from this browser's own address, or one
// the panel is reached through (an SSH tunnel), is marked, and ending it
// warns that it may be the user's own connection.
defineProps<{ canManage: boolean }>()

const { t } = useI18n()
const sessions = ref<SshSession[]>([])
const loading = ref(false)
const loaded = ref(false)
const loadError = ref<unknown>(null)
const search = ref('')
let controller: AbortController | null = null

async function load() {
  controller?.abort()
  const current = new AbortController()
  controller = current
  loading.value = true
  try {
    sessions.value = await fetchSshSessions(current.signal)
    loadError.value = null
    loaded.value = true
  } catch (err) {
    if (isAbortError(err) || controller !== current) return
    loadError.value = err
  } finally {
    if (controller === current) {
      controller = null
      loading.value = false
    }
  }
}

onMounted(load)
onBeforeUnmount(() => controller?.abort())

/** Why ending the session may cut this user off, if it may. */
function ownWarning(session: SshSession): string | undefined {
  if (session.tunnel) return t('ssh.sessions.ownTunnel')
  if (session.sameAddress) return t('ssh.sessions.ownAddress', { address: session.address })
  return undefined
}

function askEnd(session: SshSession) {
  const named = { user: session.user, address: session.address || t('ssh.sessions.unknownAddress') }
  void confirmAction({
    title: t('ssh.sessions.endTitle', named),
    description: t('ssh.sessions.endText', named),
    warning: ownWarning(session),
    confirmLabel: t('ssh.sessions.end'),
    destructive: true,
    run: async () => {
      try {
        // Step-up protected: the client asks for the password and retries.
        await endSshSession(session.id)
      } catch (err) {
        // It may have ended already: the list shows what is left.
        void load()
        throw err
      }
      notifySuccess(t('ssh.sessions.ended', named))
      void load()
    },
  })
}

const columns = computed<ColumnDef<SshSession>[]>(() => [
  { id: 'user', header: t('common.field.user'), accessorFn: (session) => session.user, meta: { class: 'w-[160px]' } },
  { id: 'from', header: t('ssh.sessions.from'), accessorFn: (session) => session.address, meta: { class: 'min-w-[240px]' } },
  { id: 'tty', header: t('ssh.sessions.tty'), accessorFn: (session) => session.tty, meta: { class: 'w-[150px]' } },
  { id: 'started', header: t('ssh.sessions.started'), accessorFn: (session) => session.started, meta: { class: 'w-[150px]' } },
  { id: 'actions', header: '', enableSorting: false, meta: { class: 'w-[64px] text-end' } },
])
</script>

<template>
  <DataTable
    v-model:search="search"
    :data="sessions"
    :columns="columns"
    :row-key="(session) => session.id"
    :label="t('ssh.sessions.label')"
    :loading="loading && !loaded"
    :error="loadError"
    :search-placeholder="t('ssh.sessions.search')"
    :search-text="(session) => [session.user, sshSessionFrom(session), session.tty].join(' ')"
    :empty-title="t('ssh.sessions.empty')"
    :min-width="720"
    :initial-sort="[{ id: 'started', desc: false }]"
    @retry="load"
  >
    <template #toolbar>
      <Button variant="outline" class="max-md:h-11" :disabled="loading" @click="load">
        <RefreshCw :class="loading ? 'animate-spin' : ''" aria-hidden="true" />
        {{ t('common.action.refresh') }}
      </Button>
    </template>
    <template #cell-user="{ row }">
      <span class="font-mono text-[12.5px] [overflow-wrap:anywhere]" dir="ltr">{{ row.user || '—' }}</span>
    </template>
    <template #cell-from="{ row }">
      <span class="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span class="font-mono text-[12.5px] [overflow-wrap:anywhere]" dir="ltr">{{ sshSessionFrom(row) || '—' }}</span>
        <StatusPill v-if="row.tunnel" tone="warning">{{ t('ssh.sessions.yourTunnel') }}</StatusPill>
        <StatusPill v-else-if="row.sameAddress" tone="warning">{{ t('ssh.sessions.yourAddress') }}</StatusPill>
      </span>
    </template>
    <template #cell-tty="{ row }">
      <span v-if="row.tty" class="font-mono text-[12.5px]" dir="ltr">{{ row.tty }}</span>
      <span v-else class="text-muted-foreground">{{ t('ssh.sessions.noTty') }}</span>
    </template>
    <template #cell-started="{ row }">
      <RelativeTime v-if="row.started" :value="row.started" class="text-muted-foreground" />
      <span v-else class="text-muted-foreground">—</span>
    </template>
    <template #cell-actions="{ row }">
      <div v-if="canManage" class="flex justify-end">
        <Button
          variant="ghost"
          size="icon"
          class="text-destructive hover:bg-destructive-soft hover:text-destructive max-md:size-11"
          :aria-label="t('ssh.sessions.endOne', { user: row.user, address: sshSessionFrom(row) || t('ssh.sessions.unknownAddress') })"
          :title="t('ssh.sessions.end')"
          @click="askEnd(row)"
        >
          <Unplug aria-hidden="true" />
        </Button>
      </div>
    </template>
  </DataTable>
</template>
