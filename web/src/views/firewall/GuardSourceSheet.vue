<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import { saveGuardSettings, type GuardSourceName, type GuardView } from '@/api/guard'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import OptionGroup from '@/components/common/OptionGroup.vue'
import SelectField from '@/components/common/SelectField.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import type { SelectOption } from '@/components/common/types'
import { Input } from '@/components/ui/input'
import { errorMessage } from '@/i18n/errors'
import { formatDuration, formatNumber } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import { DURATION_UNITS, type DurationUnit } from '@/settings/security'
import {
  GUARD_LIMITS,
  buildSource,
  harshSource,
  settingsWith,
  sourceDraft,
  sourceOrDefault,
  type SourceDraft,
  type SourceField,
} from './guard'

// One source's settings (SSH or the panel): its switch, how many failures
// within which window block an address, for how long, and on which ports.
// Saved with the other source and the main switch as they are
// (re-authenticated). The limits are the server's; it checks them again.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ view: GuardView; source: GuardSourceName }>()
const emit = defineEmits<{ saved: [view: GuardView] }>()

const { t } = useI18n()

const draft = ref<SourceDraft>(sourceDraft(sourceOrDefault(undefined)))
const errors = ref<Partial<Record<SourceField, string>>>({})
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) return
  draft.value = sourceDraft(sourceOrDefault(props.view[props.source], props.source))
  errors.value = {}
  error.value = null
})

/**
 * Settings that lock out whoever mistypes a password a few times, for
 * long or everywhere: said before saving, with the way back.
 */
const harsh = computed(() => {
  const built = buildSource(draft.value)
  return !!built.source && built.source.enabled && harshSource(built.source)
})

const title = computed(() => t('guard.editTitle', { source: t(`guard.sources.${props.source}.title`) }))

const unitOptions = computed<SelectOption[]>(() =>
  DURATION_UNITS.map(({ unit }) => ({ value: unit, label: t(`settings.security.units.${unit}`) })),
)

const scopes = computed(() => [
  { value: 'ports', label: t('guard.scope.ports'), hint: t('guard.field.scopePortsHint') },
  { value: 'all', label: t('guard.scope.all'), hint: t('guard.field.scopeAllHint') },
])

const rangeOf = (field: SourceField) => {
  const limit = GUARD_LIMITS[field === 'failures' ? 'failures' : field]
  const show = (n: number) => (field === 'failures' ? formatNumber(n) : n === GUARD_LIMITS.ban.max ? t('guard.permanent') : formatDuration(n, 4))
  return t('guard.range', { min: show(limit.min), max: show(limit.max) })
}

function edit(change: Partial<SourceDraft>) {
  draft.value = { ...draft.value, ...change }
  for (const key of Object.keys(change)) {
    const field = key === 'windowUnit' ? 'window' : key === 'banUnit' || key === 'permanent' ? 'ban' : key
    if (field in errors.value) {
      const { [field as SourceField]: _gone, ...rest } = errors.value
      errors.value = rest
    }
  }
}

async function submit() {
  const built = buildSource(draft.value)
  if (built.errors) {
    errors.value = Object.fromEntries(Object.keys(built.errors).map((field) => [field, rangeOf(field as SourceField)]))
    return
  }
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks to re-authenticate and retries.
    const view = await saveGuardSettings(settingsWith(props.view, { [props.source]: built.source }))
    emit('saved', view)
    notifySuccess(t('guard.saved'))
    open.value = false
  } catch (err) {
    if (isStepUpRequired(err)) return
    // A value the server refuses belongs to its field ("ssh.max_failures").
    const field = isApiError(err) && err.code === 'validation.invalid' ? String(err.params.field ?? '') : ''
    const map: Record<string, SourceField> = { max_failures: 'failures', window_seconds: 'window', ban_seconds: 'ban' }
    const own = map[field.replace(`${props.source}.`, '')]
    if (own) errors.value = { ...errors.value, [own]: errorMessage(err) }
    else error.value = err
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <FormSheet
    v-model:open="open"
    :title="title"
    :description="t('guard.editDescription')"
    :submit-label="t('guard.save')"
    :submitting="submitting"
    @submit="submit"
  >
    <SwitchField
      :id="`guard-${source}-enabled`"
      :model-value="draft.enabled"
      :label="t('guard.field.enabled')"
      :hint="t(`guard.sources.${source}.description`)"
      :disabled="submitting"
      @update:model-value="edit({ enabled: $event })"
    />

    <FormField :id="`guard-${source}-failures`" :label="t('guard.field.failures')" :hint="`${t('guard.field.failuresHint')} ${rangeOf('failures')}`" :error="errors.failures">
      <template #default="field">
        <Input
          v-bind="field"
          :model-value="draft.failures"
          inputmode="numeric"
          autocomplete="off"
          class="tabular-nums"
          :disabled="submitting"
          @update:model-value="edit({ failures: String($event) })"
        />
      </template>
    </FormField>

    <FormField :id="`guard-${source}-window`" :label="t('guard.field.window')" :hint="rangeOf('window')" :error="errors.window">
      <template #default="field">
        <div class="flex gap-2">
          <Input
            v-bind="field"
            :model-value="draft.window"
            inputmode="numeric"
            autocomplete="off"
            class="min-w-0 flex-1 tabular-nums"
            :disabled="submitting"
            @update:model-value="edit({ window: String($event) })"
          />
          <SelectField
            :model-value="draft.windowUnit"
            :options="unitOptions"
            :disabled="submitting"
            :aria-label="t('guard.field.unit', { name: t('guard.field.window') })"
            class="w-32 shrink-0"
            @update:model-value="edit({ windowUnit: $event as DurationUnit })"
          />
        </div>
      </template>
    </FormField>

    <div class="flex flex-col gap-2">
      <FormField :id="`guard-${source}-ban`" :label="t('guard.field.ban')" :hint="`${t('guard.field.banHint')} ${rangeOf('ban')}`" :error="errors.ban">
        <template #default="field">
          <div class="flex gap-2">
            <Input
              v-bind="field"
              :model-value="draft.ban"
              inputmode="numeric"
              autocomplete="off"
              class="min-w-0 flex-1 tabular-nums"
              :disabled="submitting || draft.permanent"
              @update:model-value="edit({ ban: String($event) })"
            />
            <SelectField
              :model-value="draft.banUnit"
              :options="unitOptions"
              :disabled="submitting || draft.permanent"
              :aria-label="t('guard.field.unit', { name: t('guard.field.ban') })"
              class="w-32 shrink-0"
              @update:model-value="edit({ banUnit: $event as DurationUnit })"
            />
          </div>
        </template>
      </FormField>
      <SwitchField
        :id="`guard-${source}-permanent`"
        :model-value="draft.permanent"
        :label="t('guard.field.permanent')"
        :disabled="submitting"
        @update:model-value="edit({ permanent: $event })"
      />
    </div>

    <div class="flex flex-col gap-1.5">
      <span :id="`guard-${source}-scope-label`" class="text-detail font-medium">{{ t('guard.field.scope') }}</span>
      <OptionGroup
        :model-value="draft.scope"
        :options="scopes"
        :aria-labelledby="`guard-${source}-scope-label`"
        @update:model-value="edit({ scope: $event === 'all' ? 'all' : 'ports' })"
      />
    </div>

    <Notice v-if="harsh" tone="warning" data-guard-harsh>{{ t('guard.field.harsh') }}</Notice>
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
  </FormSheet>
</template>
