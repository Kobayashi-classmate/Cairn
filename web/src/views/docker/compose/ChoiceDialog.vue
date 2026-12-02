<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { LoaderCircle } from '@lucide/vue'
import { isStepUpRequired } from '@/api/client'
import { focusReturnTarget, returnFocus } from '@/components/common/focusReturn'
import Notice from '@/components/common/Notice.vue'
import { keepOpenOnCompanion, keepOpenOnEscape, trackOverlay } from '@/components/common/overlayGuard'
import { AlertDialog, AlertDialogContent, AlertDialogDescription, AlertDialogTitle } from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { errorMessage } from '@/i18n/errors'
import { choiceRequest } from './actions'

// A confirmation with several choices (deploying a project: pull first,
// recreate, open the ports; deleting one: its volumes, its files), as
// ConfirmHost renders the single-choice ones. Rendered once by the tab.
const { t } = useI18n()

const open = ref(false)
trackOverlay(() => open.value)
const values = reactive<Record<string, boolean>>({})
const typed = ref('')
const running = ref(false)
const error = ref<unknown>(null)
const options = computed(() => choiceRequest.value?.options ?? null)
let returnTo: HTMLElement | null = null

watch(choiceRequest, (request) => {
  if (!request) return
  if (!open.value) returnTo = focusReturnTarget()
  for (const key of Object.keys(values)) delete values[key]
  for (const choice of request.options.choices) values[choice.key] = choice.checked === true
  typed.value = ''
  error.value = null
  running.value = false
  open.value = true
})

const ready = computed(() => !options.value?.typeToConfirm || typed.value.trim() === options.value.typeToConfirm)

function finish(confirmed: boolean) {
  const request = choiceRequest.value
  open.value = false
  choiceRequest.value = null
  request?.resolve(confirmed)
  const target = returnTo
  returnTo = null
  void nextTick(() => returnFocus(target))
}

function onOpenChange(value: boolean) {
  if (!value && !running.value) finish(false)
}

async function confirm() {
  const current = options.value
  if (!current || !ready.value || running.value) return
  running.value = true
  error.value = null
  try {
    await current.run({ ...values })
    running.value = false
    finish(true)
  } catch (err) {
    running.value = false
    if (!isStepUpRequired(err)) error.value = err
  }
}
</script>

<template>
  <AlertDialog :open="open" @update:open="onOpenChange">
    <AlertDialogContent v-if="options" class="sm:max-w-[500px]" @interact-outside="keepOpenOnCompanion" @escape-key-down="keepOpenOnEscape">
      <form class="flex flex-col gap-4" novalidate @submit.prevent="confirm">
        <div class="flex flex-col gap-2">
          <AlertDialogTitle class="text-title [overflow-wrap:anywhere]">{{ options.title }}</AlertDialogTitle>
          <AlertDialogDescription class="m-0 text-muted-foreground [overflow-wrap:anywhere]">{{ options.description }}</AlertDialogDescription>
          <code
            v-if="options.detail"
            class="block rounded-md bg-muted px-3 py-2 font-mono text-[12.5px] [overflow-wrap:anywhere] select-all"
            dir="ltr"
          >{{ options.detail }}</code>
        </div>

        <Notice v-if="options.warning" tone="warning">{{ options.warning }}</Notice>

        <div class="flex flex-col gap-3">
          <label v-for="choice in options.choices" :key="choice.key" class="flex cursor-pointer items-start gap-2.5 text-detail">
            <Checkbox
              :model-value="values[choice.key] === true"
              class="mt-0.5"
              :disabled="running"
              @update:model-value="(value: boolean | 'indeterminate') => (values[choice.key] = value === true)"
            />
            <span class="flex flex-col gap-0.5">
              <span>{{ choice.label }}</span>
              <span v-if="choice.hint" class="text-xs text-muted-foreground">{{ choice.hint }}</span>
            </span>
          </label>
        </div>

        <div v-if="options.typeToConfirm" class="flex flex-col gap-1.5">
          <label for="choice-typed" class="text-detail font-medium">
            {{ t('common.confirm.typeToConfirm', { text: options.typeToConfirm }) }}
          </label>
          <Input id="choice-typed" v-model="typed" autocomplete="off" autocapitalize="none" spellcheck="false" dir="ltr" class="font-mono" :disabled="running" />
        </div>

        <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
        <p v-if="running" role="status" class="sr-only">{{ t('common.state.working') }}</p>

        <div class="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
          <Button type="button" variant="outline" class="max-md:h-11" :disabled="running" @click="finish(false)">
            {{ t('common.action.cancel') }}
          </Button>
          <Button type="submit" :variant="options.destructive ? 'destructive' : 'default'" class="max-md:h-11" :disabled="!ready || running">
            <LoaderCircle v-if="running" class="animate-spin" aria-hidden="true" />
            {{ options.confirmLabel }}
          </Button>
        </div>
      </form>
    </AlertDialogContent>
  </AlertDialog>
</template>
