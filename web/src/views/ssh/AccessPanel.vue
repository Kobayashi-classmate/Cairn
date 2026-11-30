<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { LoaderCircle, TriangleAlert, Undo2 } from '@lucide/vue'
import { CONFIRM_SECONDS, SOURCES_MAX, SSH_ACCESS_MODES, setSshAccess, type SshAccess, type SshAccessMode } from '@/api/firewall'
import type { SshView } from '@/api/ssh'
import Card from '@/components/common/Card.vue'
import FormField from '@/components/common/FormField.vue'
import Notice from '@/components/common/Notice.vue'
import OptionGroup from '@/components/common/OptionGroup.vue'
import PendingChangeBanner from '@/components/common/PendingChangeBanner.vue'
import StatusDot from '@/components/common/StatusDot.vue'
import TagInput from '@/components/common/TagInput.vue'
import { Button } from '@/components/ui/button'
import { confirmAction } from '@/composables/useConfirmDialog'
import { useFirewallConfirm, type ChangeInfo } from '@/composables/useFirewallConfirm'
import { isIpOrCidr } from '@/forms/rules'
import { errorMessage, validationMessage } from '@/i18n/errors'
import { notifyError } from '@/lib/notify'
import type { Tone } from '@/lib/tone'

// Who may connect to SSH from other hosts: every host, only some addresses,
// or none (the server is then managed through the panel alone). It is a
// firewall change: limiting access asks first, with what to do should the
// panel become unreachable too, and like every firewall change it is
// rolled back unless the browser confirms it over a new connection, which
// shows the panel (where SSH is opened again) can still be reached.
const props = defineProps<{
  view: SshView
  /** May change the firewall. */
  canManage: boolean
}>()
const emit = defineEmits<{ changed: [] }>()

/** What the recovery command is, for the warning and the confirmation. */
const OPEN_COMMAND = 'cairn-helper firewall ssh-open'

const { t } = useI18n()
const form = reactive({ mode: 'open' as SshAccessMode, sources: [] as string[] })
const errors = ref<{ sources?: string }>({})
const sourcesInput = ref<InstanceType<typeof TagInput> | null>(null)
/** The change is being sent. */
const sending = ref(false)

const changes = useFirewallConfirm(() => emit('changed'))
const { pending, info, abandoned, unconfirmed, busy, remaining } = changes

function reset() {
  form.mode = props.view.access.mode
  form.sources = [...(props.view.access.sources ?? [])]
  errors.value = {}
}

// The form starts from what the server has, and follows it when that
// changes (not at every reload of the page).
watch(() => `${props.view.access.mode} ${(props.view.access.sources ?? []).join(',')}`, reset, { immediate: true })

const firewallOn = computed(() => !!props.view.firewall)
const editable = computed(() => props.canManage && firewallOn.value && props.view.installed && !sending.value && !busy.value)
const changed = computed(() => {
  const now = props.view.access
  if (form.mode !== now.mode) return true
  return form.mode === 'sources' && form.sources.join(',') !== (now.sources ?? []).join(',')
})
/** The chosen setting keeps some or all other hosts out. */
const limiting = computed(() => form.mode !== 'open')
const ports = computed(() => props.view.ports.join(', '))

const options = computed(() =>
  SSH_ACCESS_MODES.map((mode) => ({ value: mode, label: t(`ssh.access.mode.${mode}`), hint: t(`ssh.access.mode.${mode}Hint`) })),
)

/** How SSH access stands, in words. */
function stateOf(access: SshAccess): { tone: Tone; text: string } {
  if (access.mode === 'closed') return { tone: 'success', text: t('ssh.access.state.closed') }
  if (access.mode === 'sources') return { tone: 'success', text: t('ssh.access.state.sources', { sources: (access.sources ?? []).join(', ') }) }
  return { tone: 'neutral', text: t('ssh.access.state.open') }
}
const state = computed(() => stateOf(firewallOn.value ? props.view.access : { mode: 'open' }))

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

async function send(body: SshAccess, about: ChangeInfo, rethrow: boolean) {
  sending.value = true
  try {
    // Step-up protected: the client asks for the password and retries.
    const result = await setSshAccess(body)
    if (result.pending) void changes.confirm(result.pending, about)
    else emit('changed')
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
  const body: SshAccess = form.mode === 'sources' ? { mode: 'sources', sources: [...form.sources] } : { mode: form.mode }
  const sources = form.sources.join(', ')
  const about: ChangeInfo = { summary: t(`ssh.access.summary.${body.mode}`, { sources }) }
  if (body.mode === 'open') {
    void send(body, about, false)
    return
  }
  const closing = body.mode === 'closed'
  void confirmAction({
    title: closing ? t('ssh.access.closeTitle') : t('ssh.access.limitTitle'),
    description: closing ? t('ssh.access.closeText', { ports: ports.value }) : t('ssh.access.limitText', { ports: ports.value, sources }),
    detail: OPEN_COMMAND,
    confirmLabel: closing ? t('ssh.access.closeSubmit') : t('ssh.access.limitSubmit'),
    destructive: true,
    run: () => send(body, about, true),
  })
}

// The banner while the change is confirmed or rolled back.
const steps = computed(() => [t('firewall.pending.step.applied'), t('firewall.pending.step.confirm'), t('firewall.pending.step.saved')])
const timeLeft = computed(() => (remaining.value / CONFIRM_SECONDS) * 100)
</script>

<template>
  <div class="flex max-w-[720px] flex-col gap-4">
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
        <Button variant="outline" size="sm" class="max-md:h-11" @click="changes.abandon()">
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

    <form novalidate @submit.prevent="submit">
      <Card :title="t('ssh.access.title')" :description="t('ssh.access.intro')">
        <div class="flex flex-col gap-5">
          <StatusDot :tone="state.tone" class="text-detail" wrap>{{ state.text }}</StatusDot>

          <Notice v-if="!firewallOn && view.access.mode !== 'open'" tone="info">
            {{ t('ssh.access.firewallOffKept', { state: stateOf(view.access).text }) }}
          </Notice>
          <Notice v-else-if="!firewallOn" tone="info">
            {{ t('ssh.access.firewallOff') }}
            <template #action>
              <RouterLink :to="{ name: 'firewall' }" class="underline underline-offset-2 hover:no-underline">
                {{ t('ssh.access.openFirewall') }}
              </RouterLink>
            </template>
          </Notice>
          <p v-else-if="!canManage" class="m-0 text-detail text-muted-foreground">{{ t('ssh.access.noPermission') }}</p>

          <OptionGroup
            :model-value="form.mode"
            :options="options"
            :label="t('ssh.access.title')"
            :disabled="!editable"
            @update:model-value="onMode"
          />

          <FormField
            v-if="form.mode === 'sources'"
            id="ssh-access-sources"
            :label="t('ssh.access.sources')"
            :hint="t('ssh.access.sourcesHint', { max: SOURCES_MAX })"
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
            :aria-label="t('ssh.access.warningTitle')"
          >
            <h3 class="m-0 flex items-center gap-1.5 font-semibold text-warning">
              <TriangleAlert class="size-4" aria-hidden="true" />
              {{ t('ssh.access.warningTitle') }}
            </h3>
            <ul class="m-0 flex list-disc flex-col gap-1 ps-5">
              <li>{{ t('ssh.access.warning.cut', { ports }) }}</li>
              <li>{{ t('ssh.access.warning.kept') }}</li>
              <li class="[overflow-wrap:anywhere]">{{ t('ssh.access.warning.panel') }}</li>
              <li>{{ t('ssh.access.warning.confirm') }}</li>
            </ul>
          </section>
        </div>
        <template v-if="canManage && firewallOn" #footer>
          <div class="ms-auto flex flex-wrap items-center gap-2">
            <Button v-if="changed && !sending" type="button" variant="ghost" class="max-md:h-11" :disabled="busy" @click="reset">
              {{ t('ssh.access.discard') }}
            </Button>
            <Button type="submit" class="max-md:h-11" :disabled="!editable || !changed">
              <LoaderCircle v-if="sending" class="animate-spin" aria-hidden="true" />
              {{ t('ssh.access.submit') }}
            </Button>
          </div>
        </template>
      </Card>
    </form>
  </div>
</template>
