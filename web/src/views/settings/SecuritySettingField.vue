<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import FormField from '@/components/common/FormField.vue'
import SelectField from '@/components/common/SelectField.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import TagInput from '@/components/common/TagInput.vue'
import type { SelectOption } from '@/components/common/types'
import { isIpOrCidr } from '@/forms/rules'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import Notice from '@/components/common/Notice.vue'
import {
  DURATION_UNITS,
  defaultDraft,
  defaultHint,
  draftValue,
  formatSettingValue,
  optionLabel,
  optionWarning,
  rangeHint,
  sameValue,
  settingHint,
  settingLabel,
  type DurationUnit,
  type SecurityDraft,
  type SecuritySetting,
  weakerWarning,
  zeroHint,
} from '@/settings/security'
import { securityTexts } from '@/settings/securityTexts'

// One security setting in its group's form, drawn by its kind: a number
// with a unit for a duration, a number for an int, a switch, a list of
// options, entries for a list. Its texts come from the locales by the
// setting's name; one without texts (newer than this page) shows its raw
// name.
const props = defineProps<{
  item: SecuritySetting
  error?: string | null
  disabled?: boolean
}>()
const draft = defineModel<SecurityDraft>('draft', { required: true })

const { t } = useI18n()

const id = computed(() => `security-${props.item.name.replace(/[^A-Za-z0-9_-]/g, '-')}`)
const label = computed(() => settingLabel(securityTexts(), props.item.name))
const hint = computed(() => {
  const texts = securityTexts()
  return [settingHint(texts, props.item.name), rangeHint(texts, props.item), zeroHint(texts, props.item)].filter(Boolean).join(' ')
})
/** The warning of what the field holds: its option's, or that it is weaker than the default. */
const warning = computed(() => {
  if (props.item.kind === 'enum') return optionWarning(securityTexts(), props.item, draft.value.option)
  if (props.item.kind === 'bool') return optionWarning(securityTexts(), props.item, draft.value.flag)
  const held = draftValue(props.item, draft.value)
  return held.error === null ? weakerWarning(securityTexts(), props.item, held.value) : ''
})
const defaultText = computed(() => defaultHint(securityTexts(), props.item))
const defaultValue = computed(() => formatSettingValue(securityTexts(), props.item, props.item.default))

const unitOptions = computed<SelectOption[]>(() =>
  DURATION_UNITS.map(({ unit }) => ({ value: unit, label: t(`settings.security.units.${unit}`) })),
)
/**
 * The page's own check of a list's entries, by setting, for marking the
 * ones the server will refuse; the server checks every entry anyway.
 */
const LIST_ENTRY_CHECKS: Record<string, (entry: string) => boolean> = {
  trusted_proxies: isIpOrCidr,
}
const entryValid = computed(() => LIST_ENTRY_CHECKS[props.item.name])

const enumOptions = computed<SelectOption[]>(() =>
  (props.item.options ?? []).map((option) => ({ value: option, label: optionLabel(securityTexts(), props.item.name, option) })),
)

/**
 * "Use default" is offered while the field holds something else than the
 * default, or while the setting was set by an administrator (choosing it
 * makes the setting follow the default again).
 */
const offerDefault = computed(() => {
  if (draft.value.reset) return false
  return props.item.changed || !sameValue(draftValue(props.item, draft.value).value, props.item.default)
})

// Any edit is a value of its own, no longer "the default".
function edit(change: Partial<SecurityDraft>) {
  draft.value = { ...draft.value, ...change, reset: false }
}

function useDefault() {
  draft.value = defaultDraft(props.item)
}
</script>

<template>
  <div class="flex flex-col gap-1.5">
    <div v-if="item.kind === 'bool'" class="flex flex-col gap-1.5">
      <SwitchField
        :id="id"
        :model-value="draft.flag"
        :label="label"
        :hint="hint || undefined"
        :disabled="disabled"
        @update:model-value="edit({ flag: $event })"
      />
      <p v-if="error" class="m-0 text-xs font-medium text-destructive" data-field-error>{{ error }}</p>
    </div>
    <FormField v-else :id="id" :label="label" :hint="hint || undefined" :error="error">
      <template #default="field">
        <div v-if="item.kind === 'duration'" class="flex gap-2">
          <Input
            v-bind="field"
            :model-value="draft.text"
            inputmode="numeric"
            autocomplete="off"
            class="min-w-0 flex-1 tabular-nums"
            :disabled="disabled"
            @update:model-value="edit({ text: String($event) })"
          />
          <SelectField
            :model-value="draft.unit"
            :options="unitOptions"
            :disabled="disabled"
            :aria-label="t('settings.security.unit', { name: label })"
            class="w-32 shrink-0"
            @update:model-value="edit({ unit: $event as DurationUnit })"
          />
        </div>
        <TagInput
          v-else-if="item.kind === 'list'"
          v-bind="field"
          :model-value="draft.entries"
          :valid="entryValid"
          :max="item.maxItems ?? undefined"
          :disabled="disabled"
          :placeholder="t('settings.security.list.placeholder')"
          mono
          @update:model-value="edit({ entries: $event })"
        />
        <Input
          v-else-if="item.kind === 'int'"
          v-bind="field"
          :model-value="draft.text"
          inputmode="numeric"
          autocomplete="off"
          class="tabular-nums"
          :disabled="disabled"
          @update:model-value="edit({ text: String($event) })"
        />
        <SelectField
          v-else
          v-bind="field"
          :model-value="draft.option"
          :options="enumOptions"
          :disabled="disabled"
          @update:model-value="edit({ option: $event })"
        />
      </template>
    </FormField>
    <Notice v-if="warning" tone="warning">{{ warning }}</Notice>
    <div class="flex flex-wrap items-center gap-x-2 text-xs text-muted-foreground">
      <span>{{ draft.reset ? t('settings.security.followsDefault', { value: defaultValue }) : defaultText }}</span>
      <Button
        v-if="offerDefault"
        type="button"
        variant="link"
        size="sm"
        class="h-auto p-0 text-xs max-md:min-h-11"
        :disabled="disabled"
        @click="useDefault"
      >
        {{ t('settings.security.useDefault') }}
      </Button>
    </div>
  </div>
</template>
