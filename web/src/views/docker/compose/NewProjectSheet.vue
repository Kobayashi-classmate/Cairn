<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import { createComposeProject } from '@/api/docker-compose'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import OptionGroup from '@/components/common/OptionGroup.vue'
import { Input } from '@/components/ui/input'
import { STARTERS, isComposeName, projectDir, starterFiles, type StarterId } from '@/docker/compose'
import { errorMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'

// A new Compose project: its name and the files it starts from. The panel
// makes its directory and checks the files with docker compose config; it
// is deployed from its drawer once the files are as wanted.
const props = defineProps<{ taken: readonly string[] }>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ created: [name: string] }>()

const { t } = useI18n()
const name = ref('')
const starter = ref<StarterId>('web')
const submitting = ref(false)
const error = ref<unknown>(null)
/** Compose's own words when it refused the starter's files. */
const output = ref('')

watch(open, (now) => {
  if (now) {
    name.value = ''
    starter.value = 'web'
    error.value = null
    output.value = ''
  }
})

const nameError = computed(() => {
  const value = name.value.trim()
  if (value === '') return null
  if (!isComposeName(value)) return t('docker.compose.new.nameInvalid')
  if (props.taken.includes(value)) return t('docker.compose.new.nameTaken')
  return null
})

const options = computed(() =>
  STARTERS.map((id) => ({ value: id, label: t(`docker.compose.new.starter.${id}`), hint: t(`docker.compose.new.starter.${id}Hint`) })),
)

const steps = computed(() => {
  const dir = projectDir(name.value.trim() || t('docker.compose.new.namePlaceholder'))
  return [t('docker.compose.new.steps.dir', { dir }), t('docker.compose.new.steps.files'), t('docker.compose.new.steps.check'), t('docker.compose.new.steps.noDeploy')]
})

async function submit() {
  const value = name.value.trim()
  if (!isComposeName(value) || nameError.value) return
  submitting.value = true
  error.value = null
  output.value = ''
  try {
    const files = starterFiles(starter.value)
    await createComposeProject(value, files.compose, files.env)
    notifySuccess(t('docker.compose.new.created', { name: value }))
    open.value = false
    emit('created', value)
  } catch (err) {
    if (isStepUpRequired(err)) return
    error.value = err
    const out = isApiError(err) ? err.params?.output : undefined
    output.value = typeof out === 'string' ? out : ''
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <FormSheet
    v-model:open="open"
    :title="t('docker.compose.new.title')"
    :description="t('docker.compose.new.description')"
    :submit-label="t('docker.compose.new.submit')"
    :submitting="submitting"
    :submit-disabled="!isComposeName(name.trim()) || nameError !== null"
    :steps="steps"
    @submit="submit"
  >
    <FormField id="compose-name" v-slot="field" :label="t('docker.compose.new.name')" :hint="t('docker.compose.new.nameHint')" :error="nameError">
      <Input
        v-bind="field"
        v-model="name"
        autocomplete="off"
        autocapitalize="none"
        spellcheck="false"
        dir="ltr"
        class="font-mono"
        :placeholder="t('docker.compose.new.namePlaceholder')"
        maxlength="63"
      />
    </FormField>
    <div class="flex flex-col gap-1.5">
      <span id="compose-starter" class="text-detail font-medium">{{ t('docker.compose.new.starterLabel') }}</span>
      <OptionGroup v-model="starter" :options="options" aria-labelledby="compose-starter" />
    </div>
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
    <pre
      v-if="output"
      tabindex="0"
      class="m-0 max-h-60 overflow-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap [overflow-wrap:anywhere]"
      dir="ltr"
    >{{ output }}</pre>
  </FormSheet>
</template>
