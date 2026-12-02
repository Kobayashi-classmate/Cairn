<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { createDockerVolume, type DockerVolume } from '@/api/docker-storage'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { isObjectName, LABELS_MAX, parseLabels } from '@/docker/storage'
import { errorMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'

// A new volume, with the local driver: Docker keeps its data under its own
// data directory. Its name and labels; no driver options (they could bind
// any directory of the host).
const props = defineProps<{ taken: readonly string[] }>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ created: [volume: DockerVolume] }>()

const { t } = useI18n()
const form = reactive({ name: '', labels: '' })
const errors = ref<{ name?: string; labels?: string }>({})
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) return
  Object.assign(form, { name: '', labels: '' })
  errors.value = {}
  error.value = null
})

async function submit() {
  if (submitting.value) return
  const next: { name?: string; labels?: string } = {}
  form.name = form.name.trim()
  if (!form.name) next.name = t('docker.volumes.form.nameRequired')
  else if (!isObjectName(form.name)) next.name = t('docker.volumes.form.nameInvalid')
  else if (props.taken.includes(form.name)) next.name = t('docker.volumes.form.nameTaken')
  const labels = parseLabels(form.labels)
  if (labels.error) next.labels = t(`docker.common.labels.${labels.error}`, { line: labels.line, max: LABELS_MAX })
  errors.value = next
  if (Object.keys(next).length > 0) return
  submitting.value = true
  error.value = null
  try {
    const volume = await createDockerVolume({ name: form.name, ...(Object.keys(labels.labels).length > 0 ? { labels: labels.labels } : {}) })
    open.value = false
    notifySuccess(t('docker.volumes.created', { name: volume.name }))
    emit('created', volume)
  } catch (err) {
    error.value = err
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <FormSheet
    v-model:open="open"
    :title="t('docker.volumes.createTitle')"
    :description="t('docker.volumes.createDescription')"
    :submit-label="t('docker.volumes.createSubmit')"
    :submitting="submitting"
    @submit="submit"
  >
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
    <FormField id="docker-volume-name" :label="t('common.field.name')" :hint="t('docker.volumes.form.nameHint')" :error="errors.name">
      <template #default="field">
        <Input v-bind="field" v-model="form.name" autocomplete="off" autocapitalize="none" spellcheck="false" dir="ltr" class="font-mono" :disabled="submitting" />
      </template>
    </FormField>
    <FormField id="docker-volume-labels" :label="t('common.field.labels')" :hint="t('docker.common.labels.hint', { max: LABELS_MAX })" :error="errors.labels">
      <template #default="field">
        <Textarea v-bind="field" v-model="form.labels" rows="3" spellcheck="false" dir="ltr" class="font-mono" :placeholder="t('docker.common.labels.placeholder')" :disabled="submitting" />
      </template>
    </FormField>
  </FormSheet>
</template>
