<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import { addGuardAllow, type GuardAllowEntry } from '@/api/guard'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import { Input } from '@/components/ui/input'
import { isIpOrCidr, textLength } from '@/forms/rules'
import { errorMessage, validationMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'

/** The longest note of an entry (helperapi.GuardNoteMax). */
const NOTE_MAX = 64

// Adds an address or a network to those intrusion prevention never blocks
// (re-authenticated). Opened empty, or with an address (a ban's, or this
// browser's) filled in.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ address?: string; note?: string }>()
const emit = defineEmits<{ added: [entry: GuardAllowEntry] }>()

const { t } = useI18n()
const form = reactive({ address: '', note: '' })
const errors = ref<Partial<Record<'address' | 'note', string>>>({})
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) return
  Object.assign(form, { address: props.address ?? '', note: props.note ?? '' })
  errors.value = {}
  error.value = null
})

function validate(): boolean {
  const next: typeof errors.value = {}
  const address = form.address.trim()
  if (!address) next.address = validationMessage('address', 'required')
  else if (!isIpOrCidr(address)) next.address = validationMessage('address', 'ip')
  if (textLength(form.note.trim()) > NOTE_MAX) next.note = validationMessage('note', 'max_length', { max: NOTE_MAX })
  errors.value = next
  return Object.keys(next).length === 0
}

async function submit() {
  if (!validate()) return
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks to re-authenticate and retries.
    const entry = await addGuardAllow({ address: form.address.trim(), note: form.note.trim() || undefined })
    notifySuccess(t('guard.allow.added', { address: entry.address }))
    emit('added', entry)
    open.value = false
  } catch (err) {
    if (isStepUpRequired(err)) return
    const field = isApiError(err)
      ? err.code === 'validation.invalid'
        ? String(err.params.field ?? '')
        : err.code === 'guard.allow_exists'
          ? 'address'
          : ''
      : ''
    if (field === 'address' || field === 'note') errors.value = { ...errors.value, [field]: errorMessage(err) }
    else error.value = err
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <FormSheet
    v-model:open="open"
    :title="t('guard.allow.addTitle')"
    :description="t('guard.allow.addDescription')"
    :submit-label="t('guard.allow.submit')"
    :submitting="submitting"
    size="sm"
    @submit="submit"
  >
    <FormField id="guard-allow-address" :label="t('guard.allow.column.address')" :error="errors.address">
      <template #default="field">
        <Input
          v-bind="field"
          v-model="form.address"
          autocomplete="off"
          autocapitalize="none"
          spellcheck="false"
          dir="ltr"
          class="font-mono"
          placeholder="198.51.100.0/24"
        />
      </template>
    </FormField>
    <FormField id="guard-allow-note" :label="t('guard.allow.note')" :error="errors.note">
      <template #default="field">
        <Input v-bind="field" v-model="form.note" :maxlength="NOTE_MAX" autocomplete="off" />
      </template>
    </FormField>
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
  </FormSheet>
</template>
