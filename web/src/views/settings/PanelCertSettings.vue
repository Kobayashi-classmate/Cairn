<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { regenerateSelfSigned } from '@/api/certs'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import SelectField from '@/components/common/SelectField.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import type { SelectOption } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { colonFingerprint, SELF_SIGNED_NAME_MAX, selfSignedNameRule } from '@/certs/selfSigned'
import { useClock } from '@/composables/useClock'
import { confirmAction } from '@/composables/useConfirmDialog'
import { validationMessage } from '@/i18n/errors'
import { formatDate } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import { certHosts, domainsOnHosts } from '@/sites/panelHost'
import { useCertsStore } from '@/stores/certs'
import { useNavStore } from '@/stores/nav'
import { useSessionStore } from '@/stores/session'
import { useSitesStore } from '@/stores/sites'
import { askPanelCert, canServePanel } from '@/views/certs/actions'
import SettingRow from './SettingRow.vue'
import SettingRows from './SettingRows.vue'

// The certificate the panel serves: a valid certificate from the
// certificates page, or its own self-signed one. Switching is a job (the
// job dock follows it) and asks to re-authenticate; the panel keeps running.
// While the panel serves its self-signed certificate, it can be made anew
// with a name of the administrator's choosing (empty: the host name), after
// a confirmation that says browsers will warn again and a re-authentication.
const { t } = useI18n()
const session = useSessionStore()
const store = useCertsStore()
const sites = useSitesStore()
const now = useClock()

const canManage = computed(() => session.can('certs.manage'))
const list = computed(() => store.list)
const chosen = ref('')

onMounted(() => {
  void store.load()
  // The sites' domains, for the warning below; without them it is not shown.
  if (session.can('sites.read') && useNavStore().entries.some((entry) => entry.route === 'sites') && !sites.list) void sites.load()
})

// Follow the panel's certificate as it changes (after a switch, elsewhere).
watch(
  () => list.value?.panel,
  (panel) => {
    if (panel !== undefined) chosen.value = panel
  },
  { immediate: true },
)

const current = computed(() => list.value?.certs.find((cert) => cert.id === list.value?.panel) ?? null)

/** Only valid, unexpired certificates can be served; "" is the self-signed one. */
const options = computed<SelectOption[]>(() => [
  { value: '', label: t('certs.panel.selfSigned') },
  ...(list.value?.certs ?? [])
    .filter((cert) => canServePanel(cert, now.value) || cert.id === list.value?.panel)
    .map((cert) => ({ value: cert.id, label: `${cert.name} (${cert.domains.join(', ')})` })),
])

const chosenDomain = computed(() => {
  const cert = list.value?.certs.find((c) => c.id === chosen.value)
  return cert?.domains.find((d) => !d.startsWith('*.')) ?? cert?.domains[0] ?? ''
})

/**
 * Website domains that are a host name of the chosen certificate: the
 * panel would be opened on a website's host name (allowed, but warned
 * about).
 */
const sharedWithSites = computed(() => {
  const hosts = certHosts(list.value?.certs.find((cert) => cert.id === chosen.value))
  if (hosts.length === 0) return []
  return [...new Set(sites.sites.flatMap((site) => domainsOnHosts(site.domains, hosts)))]
})

async function apply() {
  const target = list.value?.certs.find((cert) => cert.id === chosen.value) ?? null
  const ok = await askPanelCert(target, current.value ?? undefined)
  // Dismissed: show the certificate in use again.
  if (!ok && list.value) chosen.value = list.value.panel
}

const selfSigned = computed(() => list.value?.selfSigned ?? null)
const renewOpen = ref(false)
const renewName = ref('')
const renewError = ref<string | null>(null)

async function openRenew() {
  renewOpen.value = true
  // The certificate covers only the name given here (an IP address or a
  // host name): offer the address this browser opened the panel at
  // ("[::1]" without its brackets) unless a name was chosen before.
  renewName.value = selfSigned.value?.customName || window.location.hostname.replace(/^\[(.*)\]$/, '$1')
  renewError.value = null
  await nextTick()
  document.getElementById('self-signed-name')?.focus()
}

function closeRenew() {
  renewOpen.value = false
  renewError.value = null
}

function submitRenew() {
  const name = renewName.value.trim()
  const rule = selfSignedNameRule(name)
  renewError.value = rule ? validationMessage('name', rule, { max: SELF_SIGNED_NAME_MAX }) : null
  if (rule) return
  void confirmAction({
    title: t('settings.panelCert.renewTitle'),
    description: t('settings.panelCert.renewText'),
    detail: name || selfSigned.value?.hostName || '',
    warning: t('settings.panelCert.renewWarning'),
    confirmLabel: t('settings.panelCert.renewConfirm'),
    run: async () => {
      const made = await regenerateSelfSigned(name)
      renewOpen.value = false
      notifySuccess(t('settings.panelCert.renewed', { fingerprint: colonFingerprint(made.fingerprint) }))
      void store.load()
    },
  })
}
</script>

<template>
  <Card :title="t('certs.panel.title')" :level="3" flush>
    <ErrorState v-if="store.loadError && !list" :error="store.loadError" compact @retry="store.load()" />
    <div v-else-if="!list" class="flex flex-col gap-2 px-4 py-4 md:px-[18px]" role="status">
      <span class="sr-only">{{ t('common.state.loading') }}</span>
      <Skeleton class="h-4 w-48" />
      <Skeleton class="h-4 w-72 max-w-full" />
    </div>
    <SettingRows v-else>
      <SettingRow :title="t('settings.panelCert.inUse')" :level="4">
        <template #description>
          <template v-if="current">
            <span dir="auto">{{ current.name }}</span>
            <template v-if="current.notAfter"> · {{ t('settings.panelCert.until', { date: formatDate(current.notAfter) }) }}</template>
          </template>
          <template v-else>{{ t('certs.panel.currentSelfSigned') }}</template>
        </template>
        <template #badge>
          <StatusPill v-if="!current" tone="warning">{{ t('settings.panelCert.selfSignedTag') }}</StatusPill>
        </template>
        <RouterLink
          v-if="current"
          :to="{ name: 'certs', query: { open: `cert:${current.id}` } }"
          class="text-detail text-link underline-offset-2 hover:underline tap-y"
        >
          {{ t('certs.panel.view') }}
        </RouterLink>
      </SettingRow>
      <SettingRow
        v-if="canManage"
        :level="4"
        :title="t('settings.panelCert.choose')"
        :description="chosen && chosenDomain ? t('certs.panel.openBy', { domain: chosenDomain }) : t('certs.panel.noRestart')"
        label-for="panel-cert"
      >
        <SelectField id="panel-cert" v-model="chosen" :options="options" class="w-full @lg:w-72" />
        <Button class="max-md:h-11" :disabled="chosen === list.panel" @click="apply">{{ t('certs.panel.apply') }}</Button>
      </SettingRow>
      <SettingRow v-if="selfSigned" :title="t('certs.panel.selfSigned')" :level="4">
        <template #description>
          <span dir="auto">{{ selfSigned.name }}</span>
          <template v-if="selfSigned.notAfter"> · {{ t('settings.panelCert.until', { date: formatDate(selfSigned.notAfter) }) }}</template>
          <span class="mt-0.5 block font-mono text-xs [overflow-wrap:anywhere]" dir="ltr">
            {{ t('settings.panelCert.fingerprint', { fingerprint: colonFingerprint(selfSigned.fingerprint) }) }}
          </span>
          <span v-if="!selfSigned.inUse" class="mt-0.5 block">{{ t('settings.panelCert.renewNotInUse') }}</span>
        </template>
        <Button
          v-if="canManage && selfSigned.inUse && !renewOpen"
          type="button"
          variant="outline"
          class="max-md:h-11"
          @click="openRenew"
        >
          {{ t('settings.panelCert.renew') }}
        </Button>
      </SettingRow>
      <form
        v-if="renewOpen && selfSigned?.inUse"
        class="flex flex-col gap-2 px-4 py-4 md:px-[18px]"
        novalidate
        @submit.prevent="submitRenew"
      >
        <label for="self-signed-name" class="text-sm font-semibold">{{ t('settings.panelCert.renewName') }}</label>
        <div class="flex flex-wrap items-start gap-2">
          <Input
            id="self-signed-name"
            v-model="renewName"
            :maxlength="SELF_SIGNED_NAME_MAX"
            :placeholder="selfSigned.hostName"
            autocomplete="off"
            autocapitalize="none"
            spellcheck="false"
            dir="auto"
            class="w-full @lg:w-72"
            :aria-invalid="renewError ? true : undefined"
            :aria-describedby="renewError ? 'self-signed-name-error self-signed-name-hint' : 'self-signed-name-hint'"
          />
          <Button type="submit" class="max-md:h-11">{{ t('settings.panelCert.renewConfirm') }}</Button>
          <Button type="button" variant="outline" class="max-md:h-11" @click="closeRenew">
            {{ t('common.action.cancel') }}
          </Button>
        </div>
        <p v-if="renewError" id="self-signed-name-error" class="m-0 text-xs font-medium text-destructive">{{ renewError }}</p>
        <p id="self-signed-name-hint" class="m-0 text-detail text-muted-foreground">
          {{ t('settings.panelCert.renewHint', { host: selfSigned.hostName }) }}
        </p>
      </form>
    </SettingRows>
    <Notice v-if="list && selfSigned?.inUse && selfSigned.legacy" tone="warning" class="mx-4 mb-4 md:mx-[18px]">
      {{ t('settings.panelCert.legacy') }}
    </Notice>
    <Notice v-if="list && canManage && sharedWithSites.length > 0" tone="warning" class="mx-4 mb-4 md:mx-[18px]">
      {{ t('settings.panelCert.siteHost', { domains: sharedWithSites.join(', ') }, sharedWithSites.length) }}
    </Notice>
  </Card>
</template>
