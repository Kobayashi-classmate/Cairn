<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import { banGuard, type GuardBan } from '@/api/guard'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import SelectField from '@/components/common/SelectField.vue'
import type { SelectOption } from '@/components/common/types'
import { Input } from '@/components/ui/input'
import { isIpOrCidr } from '@/forms/rules'
import { errorMessage, validationMessage } from '@/i18n/errors'
import { formatDuration } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import { BAN_CHOICES, PERMANENT_SECONDS, banAddress, ownAddress } from './guard'

// Blocks an address by hand on every port for a time, or for good
// (re-authenticated). This browser's own address, and the trusted proxy
// its requests come through, are refused here, and again by the server,
// whose refusal is shown as it comes.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ clientIp: string; peer?: string }>()
const emit = defineEmits<{ banned: [bans: GuardBan[]] }>()

const { t } = useI18n()
const form = reactive({ address: '', seconds: String(BAN_CHOICES[0]) })
const addressError = ref('')
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) return
  Object.assign(form, { address: '', seconds: String(BAN_CHOICES[0]) })
  addressError.value = ''
  error.value = null
})

const durations = computed<SelectOption[]>(() =>
  BAN_CHOICES.map((seconds) => ({ value: String(seconds), label: seconds === PERMANENT_SECONDS ? t('guard.permanent') : formatDuration(seconds) })),
)

/** Blocking the address this browser or its proxy comes from would lock it out: which one. */
const self = computed(() => ownAddress(form.address.trim(), [props.clientIp, props.peer]))

async function submit() {
  const address = form.address.trim()
  addressError.value = !address
    ? validationMessage('address', 'required')
    : !isIpOrCidr(address) || address.includes('/')
      ? validationMessage('address', 'ip')
      : ''
  if (addressError.value || self.value) return
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks to re-authenticate and retries.
    const bans = await banGuard({ address, seconds: Number(form.seconds) })
    notifySuccess(t('guard.ban.done', { address: banAddress(bans[0]?.key ?? address) }))
    emit('banned', bans)
    open.value = false
  } catch (err) {
    if (isStepUpRequired(err)) return
    if (isApiError(err) && (err.code === 'validation.invalid' || err.code.startsWith('guard.')) && err.code !== 'guard.disabled' && err.code !== 'guard.not_running') {
      addressError.value = errorMessage(err)
    } else {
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
    :title="t('guard.ban.title')"
    :description="t('guard.ban.description')"
    :submit-label="t('guard.ban.submit')"
    :submitting="submitting"
    :submit-disabled="!!self"
    size="sm"
    @submit="submit"
  >
    <FormField id="guard-ban-address" :label="t('guard.ban.address')" :hint="t('guard.ban.addressHint')" :error="addressError">
      <template #default="field">
        <Input
          v-bind="field"
          v-model="form.address"
          autocomplete="off"
          autocapitalize="none"
          spellcheck="false"
          dir="ltr"
          class="font-mono"
          placeholder="203.0.113.7"
        />
      </template>
    </FormField>
    <FormField id="guard-ban-duration" :label="t('guard.ban.duration')">
      <template #default="field">
        <SelectField v-bind="field" v-model="form.seconds" :options="durations" />
      </template>
    </FormField>
    <Notice v-if="self" tone="destructive">{{ t('guard.ban.self', { address: self }) }}</Notice>
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
  </FormSheet>
</template>
