<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import { saveGuardSettings, type GuardView } from '@/api/guard'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import SelectField from '@/components/common/SelectField.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import type { SelectOption } from '@/components/common/types'
import { Input } from '@/components/ui/input'
import { errorMessage } from '@/i18n/errors'
import { formatDuration, formatNumber } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import { DURATION_UNITS, type DurationUnit } from '@/settings/security'
import {
  DEFAULT_TUNING,
  TUNING_LIMITS,
  buildTuning,
  settingsWith,
  tuningDraft,
  tuningOrDefault,
  type TuningDraft,
  type TuningField,
} from './guard'

// The guard's settings beyond the sources' (re-authenticated): how far
// repeated bans grow, when an address is forgotten, how long ended bans are
// kept, how long an administrator's address keeps reaching the panel after
// their last request. The limits are the server's; it checks them again.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ view: GuardView }>()
const emit = defineEmits<{ saved: [view: GuardView] }>()

const { t } = useI18n()

const draft = ref<TuningDraft>(tuningDraft(DEFAULT_TUNING))
const errors = ref<Partial<Record<TuningField, string>>>({})
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) return
  draft.value = tuningDraft(tuningOrDefault(props.view.tuning))
  errors.value = {}
  error.value = null
})

const unitOptions = computed<SelectOption[]>(() =>
  DURATION_UNITS.map(({ unit }) => ({ value: unit, label: t(`settings.security.units.${unit}`) })),
)

const rangeOf = (field: TuningField) => {
  const limit = TUNING_LIMITS[field]
  const show = (n: number) =>
    field === 'history' || field === 'adminDays' ? formatNumber(n) : field === 'escalated' && n === limit.max ? t('guard.permanent') : formatDuration(n, 4)
  return t('guard.range', { min: show(limit.min), max: show(limit.max) })
}

function edit(change: Partial<TuningDraft>) {
  draft.value = { ...draft.value, ...change }
  for (const key of Object.keys(change)) {
    const field = key.replace(/Unit$|Permanent$/, '') as TuningField
    if (field in errors.value) {
      const { [field]: _gone, ...rest } = errors.value
      errors.value = rest
    }
  }
}

async function submit() {
  const built = buildTuning(draft.value)
  if (built.errors) {
    errors.value = Object.fromEntries(Object.keys(built.errors).map((field) => [field, rangeOf(field as TuningField)]))
    return
  }
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks to re-authenticate and retries.
    const view = await saveGuardSettings(settingsWith(props.view, { tuning: built.tuning }))
    emit('saved', view)
    notifySuccess(t('guard.saved'))
    open.value = false
  } catch (err) {
    if (isStepUpRequired(err)) return
    const field = isApiError(err) && err.code === 'validation.invalid' ? String(err.params.field ?? '') : ''
    const map: Record<string, TuningField> = {
      'tuning.max_escalated_seconds': 'escalated',
      'tuning.forget_seconds': 'forget',
      'tuning.history_days': 'history',
      'tuning.exempt_seconds': 'exempt',
      'tuning.admin_probe_days': 'adminDays',
    }
    const own = map[field]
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
    :title="t('guard.tuning.title')"
    :description="t('guard.tuning.description')"
    :submit-label="t('guard.save')"
    :submitting="submitting"
    @submit="submit"
  >
    <div class="flex flex-col gap-2">
      <FormField id="guard-escalated" :label="t('guard.tuning.escalated')" :hint="`${t('guard.tuning.escalatedHint')} ${rangeOf('escalated')}`" :error="errors.escalated">
        <template #default="field">
          <div class="flex gap-2">
            <Input
              v-bind="field"
              :model-value="draft.escalated"
              inputmode="numeric"
              autocomplete="off"
              class="min-w-0 flex-1 tabular-nums"
              :disabled="submitting || draft.escalatedPermanent"
              @update:model-value="edit({ escalated: String($event) })"
            />
            <SelectField
              :model-value="draft.escalatedUnit"
              :options="unitOptions"
              :disabled="submitting || draft.escalatedPermanent"
              :aria-label="t('guard.field.unit', { name: t('guard.tuning.escalated') })"
              class="w-32 shrink-0"
              @update:model-value="edit({ escalatedUnit: $event as DurationUnit })"
            />
          </div>
        </template>
      </FormField>
      <SwitchField
        id="guard-escalated-permanent"
        :model-value="draft.escalatedPermanent"
        :label="t('guard.tuning.escalatedPermanent')"
        :disabled="submitting"
        @update:model-value="edit({ escalatedPermanent: $event })"
      />
    </div>

    <FormField id="guard-forget" :label="t('guard.tuning.forget')" :hint="`${t('guard.tuning.forgetHint')} ${rangeOf('forget')}`" :error="errors.forget">
      <template #default="field">
        <div class="flex gap-2">
          <Input
            v-bind="field"
            :model-value="draft.forget"
            inputmode="numeric"
            autocomplete="off"
            class="min-w-0 flex-1 tabular-nums"
            :disabled="submitting"
            @update:model-value="edit({ forget: String($event) })"
          />
          <SelectField
            :model-value="draft.forgetUnit"
            :options="unitOptions"
            :disabled="submitting"
            :aria-label="t('guard.field.unit', { name: t('guard.tuning.forget') })"
            class="w-32 shrink-0"
            @update:model-value="edit({ forgetUnit: $event as DurationUnit })"
          />
        </div>
      </template>
    </FormField>

    <FormField id="guard-history" :label="t('guard.tuning.history')" :hint="`${t('guard.tuning.historyHint')} ${rangeOf('history')}`" :error="errors.history">
      <template #default="field">
        <Input
          v-bind="field"
          :model-value="draft.history"
          inputmode="numeric"
          autocomplete="off"
          class="tabular-nums"
          :disabled="submitting"
          @update:model-value="edit({ history: String($event) })"
        />
      </template>
    </FormField>

    <FormField id="guard-exempt" :label="t('guard.tuning.exempt')" :hint="`${t('guard.tuning.exemptHint')} ${rangeOf('exempt')}`" :error="errors.exempt">
      <template #default="field">
        <div class="flex gap-2">
          <Input
            v-bind="field"
            :model-value="draft.exempt"
            inputmode="numeric"
            autocomplete="off"
            class="min-w-0 flex-1 tabular-nums"
            :disabled="submitting"
            @update:model-value="edit({ exempt: String($event) })"
          />
          <SelectField
            :model-value="draft.exemptUnit"
            :options="unitOptions"
            :disabled="submitting"
            :aria-label="t('guard.field.unit', { name: t('guard.tuning.exempt') })"
            class="w-32 shrink-0"
            @update:model-value="edit({ exemptUnit: $event as DurationUnit })"
          />
        </div>
      </template>
    </FormField>

    <FormField id="guard-admin-days" :label="t('guard.tuning.adminDays')" :hint="`${t('guard.tuning.adminDaysHint')} ${rangeOf('adminDays')}`" :error="errors.adminDays">
      <template #default="field">
        <Input
          v-bind="field"
          :model-value="draft.adminDays"
          inputmode="numeric"
          autocomplete="off"
          class="tabular-nums"
          :disabled="submitting"
          @update:model-value="edit({ adminDays: String($event) })"
        />
      </template>
    </FormField>

    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
  </FormSheet>
</template>
