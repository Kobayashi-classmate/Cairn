<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { CircleCheck, LoaderCircle } from '@lucide/vue'
import { isApiError } from '@/api/client'
import { confirmPanelMove } from '@/api/settings'
import Notice from '@/components/common/Notice.vue'
import { Button } from '@/components/ui/button'
import { errorMessage } from '@/i18n/errors'
import AuthLayout from '@/layouts/AuthLayout.vue'
import { addressOn, parseMoveFragment, type MoveTicket } from '@/views/settings/panelMove'

// Where the panel's settings page sends the browser after moving the panel
// to another port: it confirms the move from here, the new address, with
// the token in the address's fragment (taken out of the address and the
// history at once). There is no session here yet: the session key belongs
// to the page's origin, which includes the port, so the next step is to
// sign in again.
const { t } = useI18n()

const ticket = ref<MoveTicket | null>(parseMoveFragment(window.location.hash))
const state = ref<'confirming' | 'kept' | 'gone' | 'failed' | 'none'>(ticket.value ? 'confirming' : 'none')
const error = ref<unknown>(null)
const port = window.location.port || '443'

if (window.location.hash) {
  window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search)
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

/** Retryable: the server is still starting, or the network hiccuped. */
function retryable(err: unknown): boolean {
  return !isApiError(err) || err.status === 0 || err.status >= 500
}

onMounted(async () => {
  const move = ticket.value
  if (!move) return
  const until = Date.now() + 30_000
  for (;;) {
    try {
      await confirmPanelMove(move.id, move.token)
      state.value = 'kept'
      return
    } catch (err) {
      if (isApiError(err) && err.code === 'panel.port_no_pending') {
        state.value = 'gone'
        return
      }
      if (!retryable(err) || Date.now() > until) {
        error.value = err
        state.value = 'failed'
        return
      }
    }
    await sleep(1500)
  }
})
</script>

<template>
  <AuthLayout :title="t('settings.panelMoved.title')">
    <p v-if="state === 'confirming'" class="m-0 flex items-center gap-2 text-detail" role="status">
      <LoaderCircle class="size-4 animate-spin" aria-hidden="true" />
      {{ t('settings.panelMoved.confirming') }}
    </p>
    <template v-else-if="state === 'kept'">
      <p class="m-0 flex items-start gap-2 text-detail" role="status">
        <CircleCheck class="mt-0.5 size-4 shrink-0 text-success" aria-hidden="true" />
        {{ t('settings.panelMoved.kept', { port, old: ticket?.oldPort }) }}
      </p>
      <Button as-child class="w-full max-md:h-11">
        <RouterLink :to="{ name: 'login', query: { redirect: '/settings/panel' } }">{{ t('settings.panelMoved.signIn') }}</RouterLink>
      </Button>
    </template>
    <template v-else-if="state === 'gone'">
      <Notice tone="warning">{{ t('settings.panelMoved.gone', { port, old: ticket?.oldPort }) }}</Notice>
      <a v-if="ticket" :href="addressOn(ticket.oldPort)" class="text-detail text-link underline-offset-2 hover:underline [overflow-wrap:anywhere]">
        {{ addressOn(ticket.oldPort) }}
      </a>
    </template>
    <template v-else-if="state === 'failed'">
      <Notice tone="destructive">{{ t('settings.panelMoved.failed', { error: errorMessage(error), old: ticket?.oldPort }) }}</Notice>
    </template>
    <template v-else>
      <p class="m-0 text-detail">{{ t('settings.panelMoved.none') }}</p>
      <Button as-child class="w-full max-md:h-11">
        <RouterLink :to="{ name: 'login' }">{{ t('settings.panelMoved.signIn') }}</RouterLink>
      </Button>
    </template>
  </AuthLayout>
</template>
