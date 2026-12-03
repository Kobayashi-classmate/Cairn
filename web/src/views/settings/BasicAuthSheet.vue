<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import { saveBasicAuth, type BasicAuthSettings } from '@/api/settings'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import PasswordInput from '@/components/common/PasswordInput.vue'
import { Input } from '@/components/ui/input'
import { PASSWORD_MIN } from '@/forms/rules'
import { errorMessage, validationMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'
import { BASIC_AUTH_USER_MAX, basicAuthUserRule } from '@/settings/basicAuth'
import { passwordErrors } from '@/views/users/validation'

// Turning the panel's Basic Auth on, or giving it a new user name and
// password (form sheet; re-authenticated). The answer gives this browser
// its cookie, so that it is not asked for them right away.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{
  /** The user name in force, "" while Basic Auth is off. */
  username: string
}>()
const emit = defineEmits<{ saved: [settings: BasicAuthSettings] }>()

const { t } = useI18n()

const form = reactive({ username: '', password: '', confirm: '' })
const errors = ref<{ username?: string; password?: string; confirm?: string }>({})
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) return
  Object.assign(form, { username: props.username, password: '', confirm: '' })
  errors.value = {}
  error.value = null
})

function validate(): boolean {
  const rule = basicAuthUserRule(form.username)
  const checked = passwordErrors(form.password, form.confirm, 'password')
  const next: typeof errors.value = {
    username: rule ? validationMessage('username', rule, { max: BASIC_AUTH_USER_MAX }) : undefined,
    password: checked.password,
    confirm: checked.confirm,
  }
  for (const key of Object.keys(next) as (keyof typeof next)[]) if (!next[key]) delete next[key]
  errors.value = next
  return Object.keys(next).length === 0
}

async function submit() {
  if (!validate()) return
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks to re-authenticate and retries.
    const saved = await saveBasicAuth(form.username, form.password)
    notifySuccess(t('settings.basicAuth.saved', { username: saved.username }))
    emit('saved', saved)
    open.value = false
  } catch (err) {
    // A refused field belongs to its field; a declined re-authentication
    // stays quiet.
    const field = isApiError(err) && err.code === 'validation.invalid' ? err.params.field : undefined
    if (field === 'username' || field === 'password') errors.value = { [field]: errorMessage(err) }
    else if (!isStepUpRequired(err)) error.value = err
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <FormSheet
    v-model:open="open"
    :title="props.username ? t('settings.basicAuth.changeTitle') : t('settings.basicAuth.onTitle')"
    :description="t('settings.basicAuth.sheetDescription')"
    :submit-label="props.username ? t('settings.basicAuth.changeSubmit') : t('settings.basicAuth.onSubmit')"
    :submitting="submitting"
    @submit="submit"
  >
    <FormField
      id="basic-auth-username"
      :label="t('common.field.username')"
      :hint="t('settings.basicAuth.usernameHint', { max: BASIC_AUTH_USER_MAX })"
      :error="errors.username"
    >
      <template #default="field">
        <Input
          v-bind="field"
          v-model="form.username"
          autocomplete="off"
          autocapitalize="none"
          spellcheck="false"
          :disabled="submitting"
        />
      </template>
    </FormField>
    <FormField
      id="basic-auth-password"
      :label="t('common.field.password')"
      :hint="t('settings.basicAuth.passwordHint', { min: PASSWORD_MIN })"
      :error="errors.password"
    >
      <template #default="field">
        <PasswordInput v-bind="field" v-model="form.password" autocomplete="new-password" :disabled="submitting" />
      </template>
    </FormField>
    <FormField id="basic-auth-confirm" :label="t('common.field.passwordConfirm')" :error="errors.confirm">
      <template #default="field">
        <PasswordInput v-bind="field" v-model="form.confirm" autocomplete="new-password" :disabled="submitting" />
      </template>
    </FormField>
    <Notice tone="info">{{ t('settings.basicAuth.sheetNotice') }}</Notice>
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
  </FormSheet>
</template>
