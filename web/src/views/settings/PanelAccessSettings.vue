<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { LoaderCircle, TriangleAlert, Undo2 } from '@lucide/vue'
import {
  CONFIRM_SECONDS,
  SOURCES_MAX,
  SSH_ACCESS_MODES,
  fetchFirewall,
  setPanelAccess,
  type FirewallView,
  type PanelAccess,
  type SshAccessMode,
} from '@/api/firewall'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import FormField from '@/components/common/FormField.vue'
import Notice from '@/components/common/Notice.vue'
import OptionGroup from '@/components/common/OptionGroup.vue'
import PendingChangeBanner from '@/components/common/PendingChangeBanner.vue'
import StatusDot from '@/components/common/StatusDot.vue'
import TagInput from '@/components/common/TagInput.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { useFirewallConfirm, type ChangeInfo } from '@/composables/useFirewallConfirm'
import { isIpOrCidr } from '@/forms/rules'
import { errorMessage, validationMessage } from '@/i18n/errors'
import { notifyError } from '@/lib/notify'
import type { Tone } from '@/lib/tone'
import { useSessionStore } from '@/stores/session'

// Who may reach the panel from other hosts: every host, only some
// addresses, or none (the panel is then reached through an SSH tunnel to
// this server). Like SSH access on the SSH page it is a firewall change:
// limiting asks first, with what to do should the panel become
// unreachable, the server refuses a setting that keeps this browser out,
// and the change is rolled back unless the browser confirms it over a new
// connection. It sits next to the panel's port because it decides, with
// it, how the panel is reached; the firewall page shows it and links here.
const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('firewall.manage'))

/** What the recovery command is, for the warning and the confirmation. */
const OPEN_COMMAND = 'cairn-helper firewall panel-open'

const view = ref<FirewallView | null>(null)
const loadError = ref<unknown>(null)
const form = reactive({ mode: 'open' as SshAccessMode, sources: [] as string[] })
const errors = ref<{ sources?: string }>({})
const sourcesInput = ref<InstanceType<typeof TagInput> | null>(null)
/** The change is being sent. */
const sending = ref(false)

async function load() {
  loadError.value = null
  try {
    view.value = await fetchFirewall()
  } catch (err) {
    loadError.value = err
  }
}

onMounted(load)

const changes = useFirewallConfirm(() => void load())
const { pending, info, abandoned, unconfirmed, busy, remaining } = changes

const access = computed<PanelAccess>(() => view.value?.panelAccess ?? { mode: 'open' })

function reset() {
  form.mode = access.value.mode
  form.sources = [...(access.value.sources ?? [])]
  errors.value = {}
}

// The form starts from what the server has, and follows it when that
// changes (not at every reload).
watch(() => `${access.value.mode} ${(access.value.sources ?? []).join(',')}`, reset, { immediate: true })

const firewallOn = computed(() => !!view.value?.enabled)
const editable = computed(() => canManage.value && firewallOn.value && !sending.value && !busy.value)
const changed = computed(() => {
  if (form.mode !== access.value.mode) return true
  return form.mode === 'sources' && form.sources.join(',') !== (access.value.sources ?? []).join(',')
})
const limiting = computed(() => form.mode !== 'open')
const ports = computed(() => (view.value?.panelPorts ?? []).join(', '))
const port = computed(() => view.value?.panelPort ?? 0)

const options = computed(() =>
  SSH_ACCESS_MODES.map((mode) => ({
    value: mode,
    label: t(`settings.panelAccess.mode.${mode}`),
    hint: t(`settings.panelAccess.mode.${mode}Hint`, { port: port.value }),
  })),
)

function stateOf(current: PanelAccess): { tone: Tone; text: string } {
  if (current.mode === 'closed') return { tone: 'success', text: t('settings.panelAccess.state.closed') }
  if (current.mode === 'sources') {
    return { tone: 'success', text: t('settings.panelAccess.state.sources', { sources: (current.sources ?? []).join(', ') }) }
  }
  return { tone: 'neutral', text: t('settings.panelAccess.state.open') }
}
const state = computed(() => stateOf(firewallOn.value ? access.value : { mode: 'open' }))

function onMode(value: string) {
  form.mode = value as SshAccessMode
  errors.value = {}
}

function validate(): boolean {
  const next: typeof errors.value = {}
  if (form.mode === 'sources') {
    if (form.sources.length === 0 || form.sources.length > SOURCES_MAX) next.sources = validationMessage('sources', 'count')
    else if (!form.sources.every(isIpOrCidr)) next.sources = validationMessage('sources', 'ip')
  }
  errors.value = next
  return Object.keys(next).length === 0
}

async function send(body: PanelAccess, about: ChangeInfo, rethrow: boolean) {
  sending.value = true
  try {
    // Step-up protected: the client asks for the password and retries.
    const result = await setPanelAccess(body)
    if (result.pending) void changes.confirm(result.pending, about)
    else void load()
  } catch (err) {
    if (rethrow) throw err
    notifyError(err)
  } finally {
    sending.value = false
  }
}

function submit() {
  sourcesInput.value?.commit()
  if (!changed.value || !validate()) return
  const body: PanelAccess = form.mode === 'sources' ? { mode: 'sources', sources: [...form.sources] } : { mode: form.mode }
  const sources = form.sources.join(', ')
  const about: ChangeInfo = { summary: t(`settings.panelAccess.summary.${body.mode}`, { sources }) }
  if (body.mode === 'open') {
    void send(body, about, false)
    return
  }
  const closing = body.mode === 'closed'
  void confirmAction({
    title: closing ? t('settings.panelAccess.closeTitle') : t('settings.panelAccess.limitTitle'),
    description: closing
      ? t('settings.panelAccess.closeText', { ports: ports.value, port: port.value })
      : t('settings.panelAccess.limitText', { ports: ports.value, sources }),
    detail: OPEN_COMMAND,
    confirmLabel: closing ? t('settings.panelAccess.closeSubmit') : t('settings.panelAccess.limitSubmit'),
    destructive: true,
    run: () => send(body, about, true),
  })
}

const steps = computed(() => [t('firewall.pending.step.applied'), t('firewall.pending.step.confirm'), t('firewall.pending.step.saved')])
const timeLeft = computed(() => (remaining.value / CONFIRM_SECONDS) * 100)
</script>

<template>
  <form novalidate @submit.prevent="submit">
    <Card :title="t('settings.panelAccess.title')" :description="t('settings.panelAccess.intro')" :level="3">
      <ErrorState v-if="loadError" :error="loadError" compact @retry="load" />
      <div v-else-if="!view" class="flex flex-col gap-2" role="status">
        <span class="sr-only">{{ t('common.state.loading') }}</span>
        <Skeleton class="h-4 w-48" />
        <Skeleton class="h-16 w-full" />
      </div>
      <div v-else class="flex flex-col gap-5">
        <PendingChangeBanner
          v-if="pending"
          :title="t('firewall.pending.checkingTitle')"
          :steps="steps"
          :current="1"
          :countdown="t('firewall.pending.countdown', { seconds: remaining })"
          :time-left="timeLeft"
        >
          <template #description>
            <span v-if="info?.summary" class="font-medium text-foreground">{{ info.summary }}. </span>
            {{ t('firewall.pending.checkingText') }}
          </template>
          <template #actions>
            <Button type="button" variant="outline" size="sm" class="max-md:h-11" @click="changes.abandon()">
              <Undo2 aria-hidden="true" />
              {{ t('firewall.pending.rollBack') }}
            </Button>
          </template>
        </PendingChangeBanner>
        <PendingChangeBanner
          v-else-if="abandoned"
          tone="warning"
          :title="unconfirmed ? t('firewall.pending.unconfirmedTitle') : t('firewall.pending.abandonedTitle')"
          :description="unconfirmed ? t('firewall.pending.unconfirmedText', { error: errorMessage(unconfirmed) }) : t('firewall.pending.abandonedText')"
          :steps="steps"
          :current="1"
          :countdown="t('firewall.pending.abandonedCountdown', { seconds: remaining })"
          :time-left="timeLeft"
        />

        <StatusDot :tone="state.tone" class="text-detail" wrap>{{ state.text }}</StatusDot>

        <Notice v-if="view.panelLocal" tone="info" data-panel-local>
          {{ t('settings.panelAccess.panelLocal', { state: stateOf(view.panelAccess).text }) }}
        </Notice>
        <Notice v-else-if="!firewallOn && view.panelAccess.mode !== 'open'" tone="info">
          {{ t('settings.panelAccess.firewallOffKept', { state: stateOf(view.panelAccess).text }) }}
        </Notice>
        <Notice v-else-if="!firewallOn" tone="info">
          {{ t('settings.panelAccess.firewallOff') }}
          <template #action>
            <RouterLink :to="{ name: 'firewall' }" class="underline underline-offset-2 hover:no-underline">
              {{ t('settings.panelAccess.openFirewall') }}
            </RouterLink>
          </template>
        </Notice>
        <p v-else-if="!canManage" class="m-0 text-detail text-muted-foreground">{{ t('settings.panelAccess.noPermission') }}</p>

        <OptionGroup
          :model-value="form.mode"
          :options="options"
          :label="t('settings.panelAccess.title')"
          :disabled="!editable"
          @update:model-value="onMode"
        />

        <FormField
          v-if="form.mode === 'sources'"
          id="panel-access-sources"
          :label="t('settings.panelAccess.sources')"
          :hint="t('settings.panelAccess.sourcesHint', { max: SOURCES_MAX, ip: view.clientIp })"
          :error="errors.sources"
        >
          <template #default="field">
            <TagInput
              ref="sourcesInput"
              v-bind="field"
              v-model="form.sources"
              :valid="isIpOrCidr"
              :max="SOURCES_MAX"
              :disabled="!editable"
              mono
              placeholder="203.0.113.0/24"
            />
          </template>
        </FormField>

        <section
          v-if="limiting && changed && editable"
          class="flex flex-col gap-2 rounded-lg bg-warning-soft px-4 py-3 text-detail"
          :aria-label="t('settings.panelAccess.warningTitle')"
        >
          <h4 class="m-0 flex items-center gap-1.5 font-semibold text-warning">
            <TriangleAlert class="size-4" aria-hidden="true" />
            {{ t('settings.panelAccess.warningTitle') }}
          </h4>
          <ul class="m-0 flex list-disc flex-col gap-1 ps-5">
            <li>{{ t('settings.panelAccess.warning.cut', { ports }) }}</li>
            <li>{{ t('settings.panelAccess.warning.kept', { ip: view.clientIp }) }}</li>
            <li v-if="form.mode === 'closed'" class="[overflow-wrap:anywhere]">{{ t('settings.panelAccess.warning.tunnel', { port }) }}</li>
            <li class="[overflow-wrap:anywhere]">{{ t('settings.panelAccess.warning.console', { command: OPEN_COMMAND }) }}</li>
            <li>{{ t('settings.panelAccess.warning.confirm') }}</li>
          </ul>
        </section>
      </div>
      <template v-if="view && canManage && firewallOn" #footer>
        <div class="ms-auto flex flex-wrap items-center gap-2">
          <Button v-if="changed && !sending" type="button" variant="ghost" class="max-md:h-11" :disabled="busy" @click="reset">
            {{ t('settings.panelAccess.discard') }}
          </Button>
          <Button type="submit" class="max-md:h-11" :disabled="!editable || !changed">
            <LoaderCircle v-if="sending" class="animate-spin" aria-hidden="true" />
            {{ t('settings.panelAccess.submit') }}
          </Button>
        </div>
      </template>
    </Card>
  </form>
</template>
