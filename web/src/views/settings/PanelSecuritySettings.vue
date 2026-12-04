<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Pencil, RotateCcw } from '@lucide/vue'
import { isApiError } from '@/api/client'
import { fetchSecuritySettings, saveSecuritySettings } from '@/api/settings'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { notifySuccess } from '@/lib/notify'
import {
  canReset,
  defaultHint,
  fieldErrorMessage,
  formatSettingValue,
  groupSettings,
  groupTitle,
  standingWarning,
  resetChanges,
  serverFieldErrors,
  settingHint,
  settingLabel,
  STEP_UP_KEY,
  type SecurityChanges,
  type SecurityClient,
  type SecurityGroup,
  type SecuritySetting,
  type SecuritySettingsView,
} from '@/settings/security'
import { securityTexts } from '@/settings/securityTexts'
import { useSessionStore } from '@/stores/session'
import SecurityGroupSheet from './SecurityGroupSheet.vue'
import SettingRow from './SettingRow.vue'
import SettingRows from './SettingRows.vue'

// The panel's security settings (`settings.read` to see them,
// `settings.manage` to change them), as the server's registry lists them:
// one card per group, one row per setting with its value and default.
// A group is changed in one form (SecurityGroupSheet); a setting or a
// whole group goes back to its default after a confirmation. Every change
// re-authenticates and applies at once to every signed-in session.
const { t } = useI18n()
const session = useSessionStore()

const canManage = computed(() => session.can('settings.manage'))
const items = ref<SecuritySetting[] | null>(null)
/** Where the page's last request for the settings came from (the proxy group shows it). */
const client = ref<SecurityClient | null>(null)
const loadError = ref<unknown>(null)
/** Refusals of a reset, shown at their row. */
const rowErrors = ref<Record<string, string>>({})
const sheetGroup = ref<SecurityGroup | null>(null)
const sheetOpen = ref(false)

async function load() {
  loadError.value = null
  try {
    applied(await fetchSecuritySettings())
  } catch (err) {
    loadError.value = err
  }
}

onMounted(load)

const groups = computed(() => groupSettings(items.value ?? []))

const label = (item: SecuritySetting) => settingLabel(securityTexts(), item.name)
const hint = (item: SecuritySetting) => settingHint(securityTexts(), item.name)
const shown = (item: SecuritySetting) => formatSettingValue(securityTexts(), item, item.value)
const defaultText = (item: SecuritySetting) => defaultHint(securityTexts(), item)
const title = (group: SecurityGroup) => groupTitle(securityTexts(), group.group)
/**
 * The standing warnings of a group: those of the options its settings hold
 * now, and of the values weaker than their defaults.
 */
const warnings = (group: SecurityGroup) =>
  group.items.map((item) => standingWarning(securityTexts(), item, item.value)).filter((text) => text !== '')

function applied(view: SecuritySettingsView) {
  items.value = view.items
  client.value = view.client ?? null
  rowErrors.value = {}
  // The step-up switch is one of the settings: the session store follows it.
  const stepUp = view.items.find((item) => item.key === STEP_UP_KEY)
  if (typeof stepUp?.value === 'boolean') session.setStepUpRequired(stepUp.value)
}

/** Whether the request came through a proxy that is not on the list. */
const untrustedProxy = computed(() => client.value?.forwarded === true)

function openSheet(group: SecurityGroup) {
  sheetGroup.value = group
  sheetOpen.value = true
}

/**
 * Sends a reset. A value the server refuses (a conflict with a setting
 * outside the reset) is shown at its row, a conflict at both rows, and the
 * confirmation closes;
 * other errors stay in the confirmation.
 */
async function sendReset(changes: SecurityChanges) {
  // The server refuses an empty change; there is nothing to reset then.
  if (Object.keys(changes).length === 0) return
  try {
    applied(await saveSecuritySettings(changes))
    notifySuccess(t('settings.security.resetDone'))
  } catch (err) {
    const fields = isApiError(err) ? serverFieldErrors(err.code, err.params) : []
    if (fields.length === 0) throw err
    const all = items.value ?? []
    rowErrors.value = Object.fromEntries(
      fields.map((field) => [
        field.key,
        fieldErrorMessage(securityTexts(), all.find((i) => i.key === field.key), field.error, all),
      ]),
    )
  }
}

function askReset(item: SecuritySetting) {
  void confirmAction({
    title: t('settings.security.resetTitle', { name: label(item) }),
    description: t('settings.security.resetDescription', {
      name: label(item),
      value: formatSettingValue(securityTexts(), item, item.default),
    }),
    confirmLabel: t('settings.security.reset'),
    run: () => sendReset({ [item.key]: null }),
  })
}

function askResetGroup(group: SecurityGroup) {
  void confirmAction({
    title: t('settings.security.resetAllTitle', { group: title(group) }),
    description: t('settings.security.resetAllDescription'),
    confirmLabel: t('settings.security.resetAll'),
    run: () => sendReset(resetChanges(group.items)),
  })
}
</script>

<template>
  <Notice v-if="!canManage" tone="info">{{ t('settings.panel.readOnly') }}</Notice>

  <Card v-if="loadError || items === null" :title="t('settings.security.panelTitle')" :level="3" flush>
    <ErrorState v-if="loadError" :error="loadError" compact @retry="load" />
    <div v-else class="flex flex-col gap-2 px-4 py-4 md:px-[18px]" role="status">
      <span class="sr-only">{{ t('common.state.loading') }}</span>
      <Skeleton class="h-4 w-48" />
      <Skeleton class="h-4 w-72 max-w-full" />
      <Skeleton class="h-4 w-60 max-w-full" />
    </div>
  </Card>

  <template v-else>
    <Card
      v-for="group in groups"
      :key="group.group"
      :title="title(group)"
      :description="t('settings.security.panelDescription')"
      :level="3"
      flush
    >
      <template v-if="canManage" #actions>
        <Button
          v-if="group.items.some(canReset)"
          variant="outline"
          size="sm"
          class="max-md:h-11"
          @click="askResetGroup(group)"
        >
          <RotateCcw aria-hidden="true" />
          {{ t('settings.security.resetAll') }}
        </Button>
        <Button variant="outline" size="sm" class="max-md:h-11" @click="openSheet(group)">
          <Pencil aria-hidden="true" />
          {{ t('settings.security.change') }}
        </Button>
      </template>
      <p
        v-if="group.group === 'access' && client?.tls"
        class="m-0 px-4 pt-3 text-detail text-muted-foreground md:px-[18px]"
        role="status"
        data-tls-connection
      >
        {{ t(client.viaProxy ? 'settings.security.tls.connectionProxy' : 'settings.security.tls.connection', { version: client.tls }) }}
      </p>
      <div v-if="warnings(group).length > 0" class="flex flex-col gap-2 px-4 pt-3 md:px-[18px]" data-option-warnings>
        <Notice v-for="text in warnings(group)" :key="text" tone="warning">{{ text }}</Notice>
      </div>
      <div
        v-if="group.group === 'proxy' && client"
        class="flex flex-col gap-2 px-4 pt-3 text-sm md:px-[18px]"
        data-proxy-client
      >
        <p class="m-0" role="status">
          <span>{{ t('settings.security.proxy.seen', { address: client.address }) }}</span>
          <span v-if="client.viaProxy" class="text-muted-foreground">
            {{ ' ' + t('settings.security.proxy.via', { peer: client.peer }) }}
          </span>
        </p>
        <Notice v-if="untrustedProxy" tone="warning">{{ t('settings.security.proxy.untrusted', { peer: client.peer }) }}</Notice>
        <Notice tone="info">{{ t('settings.security.groupNotes.proxy') }}</Notice>
      </div>
      <SettingRows>
        <SettingRow
          v-for="item in group.items"
          :key="item.key"
          :title="label(item)"
          :title-id="`security-row-${item.name}`"
          :level="4"
          :data-setting="item.key"
        >
          <template v-if="canReset(item)" #badge>
            <StatusPill tone="neutral">{{ t('settings.security.custom') }}</StatusPill>
          </template>
          <template #description>
            <span v-if="hint(item)" class="block">{{ hint(item) }}</span>
            <span class="block">{{ defaultText(item) }}</span>
            <span v-if="rowErrors[item.key]" class="mt-1 block text-xs font-medium text-destructive" role="alert">
              {{ rowErrors[item.key] }}
            </span>
          </template>
          <span class="text-sm font-medium tabular-nums">{{ shown(item) }}</span>
          <Button
            v-if="canManage && canReset(item)"
            variant="ghost"
            size="sm"
            class="max-md:h-11"
            :aria-describedby="`security-row-${item.name}`"
            @click="askReset(item)"
          >
            <RotateCcw aria-hidden="true" />
            {{ t('settings.security.reset') }}
          </Button>
        </SettingRow>
      </SettingRows>
    </Card>
  </template>

  <SecurityGroupSheet v-model:open="sheetOpen" :group="sheetGroup" :items="items ?? []" :client="client" @saved="applied" />
</template>
