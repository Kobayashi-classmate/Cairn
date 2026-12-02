<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { LoaderCircle } from '@lucide/vue'
import { isStepUpRequired } from '@/api/client'
import FormField from '@/components/common/FormField.vue'
import Notice from '@/components/common/Notice.vue'
import { keepOpenOnCompanion, keepOpenOnEscape, trackOverlay } from '@/components/common/overlayGuard'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { errorMessage } from '@/i18n/errors'

// Asks for one value on the Docker page: a container's new name, an image
// to pull. `check` says what is wrong with a value (null when it is
// fine); `action` does the change, and the dialog closes when it resolves.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{
  title: string
  description: string
  label: string
  hint?: string
  placeholder?: string
  initial?: string
  submitLabel: string
  check: (value: string) => string | null
  action: (value: string) => Promise<void>
}>()

const { t } = useI18n()
trackOverlay(() => open.value)
const value = ref('')
const fieldError = ref<string | null>(null)
const error = ref<unknown>(null)
const submitting = ref(false)
const input = ref<InstanceType<typeof Input> | null>(null)

watch(open, (now) => {
  if (!now) return
  value.value = props.initial ?? ''
  fieldError.value = null
  error.value = null
})

function onOpenAutoFocus(event: Event) {
  event.preventDefault()
  void nextTick(() => {
    const el = (input.value?.$el as HTMLInputElement | undefined) ?? null
    el?.focus()
    el?.select()
  })
}

async function submit() {
  const text = value.value.trim()
  fieldError.value = props.check(text)
  if (fieldError.value) return
  submitting.value = true
  error.value = null
  try {
    await props.action(text)
    open.value = false
  } catch (err) {
    if (!isStepUpRequired(err)) error.value = err
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent
      class="sm:max-w-[460px]"
      @open-auto-focus="onOpenAutoFocus"
      @interact-outside="keepOpenOnCompanion"
      @escape-key-down="keepOpenOnEscape"
    >
      <form class="flex flex-col gap-4" novalidate @submit.prevent="submit">
        <div class="flex flex-col gap-1.5 pe-6">
          <DialogTitle class="text-title [overflow-wrap:anywhere]">{{ title }}</DialogTitle>
          <DialogDescription class="m-0 text-detail text-muted-foreground [overflow-wrap:anywhere]">{{ description }}</DialogDescription>
        </div>
        <FormField id="docker-input" :label="label" :hint="hint" :error="fieldError">
          <template #default="field">
            <Input
              ref="input"
              v-bind="field"
              v-model="value"
              class="font-mono"
              :placeholder="placeholder"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              dir="ltr"
              :disabled="submitting"
            />
          </template>
        </FormField>
        <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
        <div class="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
          <Button type="button" variant="outline" class="max-md:h-11" :disabled="submitting" @click="open = false">
            {{ t('common.action.cancel') }}
          </Button>
          <Button type="submit" class="max-md:h-11" :disabled="submitting">
            <LoaderCircle v-if="submitting" class="animate-spin" aria-hidden="true" />
            {{ submitLabel }}
          </Button>
        </div>
      </form>
    </DialogContent>
  </Dialog>
</template>
