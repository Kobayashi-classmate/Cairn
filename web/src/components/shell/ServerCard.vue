<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Copy, Eye, EyeOff, Server } from '@lucide/vue'
import { fetchSystemHost, type HostSummary } from '@/api/system'
import { maskAddress, useAddressMask } from '@/composables/useAddressMask'
import { copyText } from '@/lib/notify'
import { hasLines, serverCardLines, serverCardOn } from '@/settings/branding'
import { useSessionStore } from '@/stores/session'

// The server this panel manages, from the light host endpoint (only for
// users who may read the system status). What it shows is the
// administrators' choice (settings › General): by default the primary
// address only; the host name and the operating system can be added, and
// with nothing chosen there is no card. The addresses are masked unless
// this browser chose to show them; copying always takes the real address.
const { t } = useI18n()
const session = useSessionStore()
const host = ref<HostSummary | null>(null)
const { shown } = useAddressMask()

const card = computed(() => session.branding.card)
let loading = false

// Asked for once the card is to be shown (it may be switched on later).
watch(
  () => serverCardOn(card.value),
  async (on) => {
    if (!on || host.value || loading || !session.can('system.read')) return
    loading = true
    try {
      host.value = await fetchSystemHost()
    } catch (err) {
      // The card is informational; the overview page reports errors.
      console.warn('cairn: failed to load host information', err)
    } finally {
      loading = false
    }
  },
  { immediate: true },
)

const lines = computed(() => serverCardLines(host.value, card.value))
const visible = computed(() => serverCardOn(card.value) && hasLines(lines.value))
const address = computed(() => lines.value.address ?? '')
/** Every address, one per line, for the tooltip; masked like the first. */
const allAddresses = computed(
  () => host.value?.addresses.map((a) => (shown.value ? a : maskAddress(a))).join('\n') ?? '',
)
const iconButton =
  'inline-flex size-7 shrink-0 items-center justify-center rounded-sm text-muted-foreground outline-none transition-colors hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 max-md:size-11'
const copyLabel = computed(() =>
  shown.value ? t('shell.copyAddress', { address: address.value }) : t('shell.copyHiddenAddress'),
)
</script>

<template>
  <section
    v-if="visible"
    :aria-label="t('shell.server')"
    class="flex items-center gap-2.5 rounded-md border border-sidebar-border bg-card py-2 ps-2.5 pe-1 text-card-foreground"
  >
    <Server class="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
    <span class="flex min-w-0 flex-1 flex-col leading-tight">
      <span v-if="lines.hostname" class="truncate text-detail font-semibold" :title="lines.hostname">{{ lines.hostname }}</span>
      <span
        v-if="address"
        :class="[
          'truncate font-mono text-sidebar-foreground',
          lines.hostname ? 'text-xs' : 'text-detail font-semibold',
        ]"
        dir="ltr"
        :title="allAddresses"
      >
        <template v-if="shown">{{ address }}</template>
        <template v-else>
          <!-- The bullets mean nothing read aloud. -->
          <span aria-hidden="true">{{ maskAddress(address) }}</span>
          <span class="sr-only">{{ t('shell.addressHidden') }}</span>
        </template>
      </span>
      <span
        v-if="lines.os"
        :class="['truncate', lines.hostname || address ? 'text-xs text-muted-foreground' : 'text-detail font-semibold']"
        :title="lines.os"
      >
        {{ lines.os }}
      </span>
    </span>
    <button
      v-if="address"
      type="button"
      :class="iconButton"
      :aria-label="shown ? t('shell.hideAddress') : t('shell.showAddress')"
      :aria-pressed="shown"
      :title="shown ? t('shell.hideAddress') : t('shell.showAddress')"
      @click="shown = !shown"
    >
      <EyeOff v-if="shown" class="size-3.5" aria-hidden="true" />
      <Eye v-else class="size-3.5" aria-hidden="true" />
    </button>
    <button
      v-if="address"
      type="button"
      :class="iconButton"
      :aria-label="copyLabel"
      :title="copyLabel"
      @click="copyText(address)"
    >
      <Copy class="size-3.5" aria-hidden="true" />
    </button>
  </section>
</template>
