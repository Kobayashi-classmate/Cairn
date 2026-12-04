<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import { saveSecuritySettings } from '@/api/settings'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import { errorMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'
import {
  buildChanges,
  draftFor,
  fieldErrorMessage,
  groupTitle,
  serverFieldErrors,
  type SecurityDraft,
  type SecurityFieldError,
  type SecurityClient,
  type SecurityGroup,
  type SecuritySetting,
  type SecuritySettingsView,
} from '@/settings/security'
import { tlsCutsOff } from '@/settings/tlsVersion'
import { securityTexts } from '@/settings/securityTexts'
import SecuritySettingField from './SecuritySettingField.vue'

// The form for one group of security settings (re-authenticated). Every
// value that changed goes in one request, so that settings bound to each
// other (the idle time within the longest sign-in) can change together.
// A value the page or the server refuses is shown at its field; a
// conflict at both settings it is between.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{
  group: SecurityGroup | null
  /** Every setting, for naming the other one of a conflict. */
  items: readonly SecuritySetting[]
  /** Where the page's request came from, its TLS version among it. */
  client?: SecurityClient | null
}>()
const emit = defineEmits<{ saved: [view: SecuritySettingsView] }>()

const { t, te } = useI18n()

const drafts = ref<Record<string, SecurityDraft>>({})
const errors = ref<Record<string, string>>({})
const submitting = ref(false)
const error = ref<unknown>(null)

const groupItems = computed(() => props.group?.items ?? [])
const title = computed(() => (props.group ? groupTitle(securityTexts(), props.group.group) : ''))
/** What the group's changes do to signed-in sessions, if the page says it. */
const note = computed(() => {
  const key = `settings.security.groupNotes.${props.group?.group ?? ''}`
  return props.group && te(key) ? t(key) : ''
})

watch(open, (value) => {
  if (!value) return
  drafts.value = Object.fromEntries(groupItems.value.map((item) => [item.key, draftFor(item)]))
  errors.value = {}
  error.value = null
})

const pending = computed(() => buildChanges(groupItems.value, drafts.value))
/** A lowest TLS version chosen above this browser's own: it is cut off once saved. */
const tlsCutOff = computed(() =>
  groupItems.value.some((item) => tlsCutsOff(item.name, drafts.value[item.key]?.option, props.client?.tls)),
)
const dirty = computed(() => Object.keys(pending.value.changes).length > 0 || Object.keys(pending.value.errors).length > 0)

function message(key: string, refused: SecurityFieldError): string {
  const item = props.items.find((i) => i.key === key)
  return fieldErrorMessage(securityTexts(), item, refused, props.items)
}

function setDraft(key: string, draft: SecurityDraft) {
  drafts.value = { ...drafts.value, [key]: draft }
  if (errors.value[key]) {
    const { [key]: _gone, ...rest } = errors.value
    errors.value = rest
  }
}

async function submit() {
  const { changes, errors: refused } = pending.value
  errors.value = Object.fromEntries(Object.entries(refused).map(([key, why]) => [key, message(key, why)]))
  if (Object.keys(refused).length > 0) return
  if (Object.keys(changes).length === 0) {
    open.value = false
    return
  }
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks to re-authenticate and retries.
    const view = await saveSecuritySettings(changes)
    emit('saved', view)
    notifySuccess(t('settings.security.saved'))
    open.value = false
  } catch (err) {
    // A refused value belongs to its field; a declined re-authentication
    // stays quiet.
    const fields = (isApiError(err) ? serverFieldErrors(err.code, err.params) : []).filter((field) =>
      groupItems.value.some((item) => item.key === field.key),
    )
    if (fields.length > 0) {
      errors.value = Object.fromEntries(fields.map((field) => [field.key, message(field.key, field.error)]))
    } else if (!isStepUpRequired(err)) {
      error.value = err
    }
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <FormSheet
    v-model:open="open"
    :title="title"
    :description="t('settings.security.sheetDescription')"
    :submit-label="t('settings.security.save')"
    :submitting="submitting"
    :submit-disabled="!dirty"
    @submit="submit"
  >
    <template v-for="item in groupItems" :key="item.key">
      <SecuritySettingField
        v-if="drafts[item.key]"
        :item="item"
        :draft="drafts[item.key]!"
        :error="errors[item.key]"
        :disabled="submitting"
        @update:draft="setDraft(item.key, $event)"
      />
    </template>
    <Notice v-if="tlsCutOff" tone="destructive" data-tls-cut-off>
      {{ t(client?.viaProxy ? 'settings.security.tls.cutOffProxy' : 'settings.security.tls.cutOff', { version: client?.tls ?? '' }) }}
    </Notice>
    <Notice v-if="note" :tone="group?.group === 'proxy' ? 'warning' : 'info'">{{ note }}</Notice>
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
  </FormSheet>
</template>
