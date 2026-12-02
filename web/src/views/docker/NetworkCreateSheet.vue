<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { createDockerNetwork, type DockerNetwork } from '@/api/docker-storage'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { isGateway, isObjectName, LABELS_MAX, overlappingNetwork, parseLabels, parseSubnet } from '@/docker/storage'
import { errorMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'

// A new bridge network: its name, an IPv4 subnet and gateway of the
// administrator's choosing perhaps (else the engine picks them), internal
// (no route out of the host) perhaps, and labels. The server refuses a
// subnet that overlaps another network or the server's own addresses and
// routes; the form already points out the networks it knows.
const props = defineProps<{ networks: readonly DockerNetwork[] }>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ created: [network: DockerNetwork] }>()

const { t } = useI18n()
const form = reactive({ name: '', subnet: '', gateway: '', internal: false, labels: '' })
type Field = 'name' | 'subnet' | 'gateway' | 'labels'
const errors = ref<Partial<Record<Field, string>>>({})
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) return
  Object.assign(form, { name: '', subnet: '', gateway: '', internal: false, labels: '' })
  errors.value = {}
  error.value = null
})

// A gateway goes with its subnet: the field is off without one.
watch(
  () => form.subnet.trim() === '',
  (empty) => {
    if (empty) form.gateway = ''
  },
)

const taken = computed(() => new Set(props.networks.map((n) => n.name)))

function validate(): Record<string, string> | null {
  const next: Partial<Record<Field, string>> = {}
  form.name = form.name.trim()
  form.subnet = form.subnet.trim()
  form.gateway = form.gateway.trim()
  if (!form.name) next.name = t('docker.networks.form.nameRequired')
  else if (!isObjectName(form.name)) next.name = t('docker.networks.form.nameInvalid')
  else if (taken.value.has(form.name)) next.name = t('docker.networks.form.nameTaken')
  if (form.subnet) {
    const subnet = parseSubnet(form.subnet)
    if (!subnet) next.subnet = t('docker.networks.form.subnetInvalid')
    else {
      const clash = overlappingNetwork(subnet, props.networks)
      if (clash) next.subnet = t('docker.networks.form.subnetOverlap', { network: clash.network, subnet: clash.subnet })
      else if (form.gateway && !isGateway(subnet, form.gateway)) next.gateway = t('docker.networks.form.gatewayInvalid')
    }
  } else if (form.gateway) {
    next.gateway = t('docker.networks.form.gatewayNeedsSubnet')
  }
  const labels = parseLabels(form.labels)
  if (labels.error) next.labels = t(`docker.common.labels.${labels.error}`, { line: labels.line, max: LABELS_MAX })
  errors.value = next
  return Object.keys(next).length === 0 ? labels.labels : null
}

async function submit() {
  if (submitting.value) return
  const labels = validate()
  if (!labels) return
  submitting.value = true
  error.value = null
  try {
    const network = await createDockerNetwork({
      name: form.name,
      ...(form.subnet ? { subnet: form.subnet } : {}),
      ...(form.gateway ? { gateway: form.gateway } : {}),
      internal: form.internal,
      ...(Object.keys(labels).length > 0 ? { labels } : {}),
    })
    open.value = false
    notifySuccess(t('docker.networks.created', { name: network.name }))
    emit('created', network)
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
    :title="t('docker.networks.createTitle')"
    :description="t('docker.networks.createDescription')"
    :submit-label="t('docker.networks.createSubmit')"
    :submitting="submitting"
    @submit="submit"
  >
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
    <FormField id="docker-network-name" :label="t('common.field.name')" :hint="t('docker.networks.form.nameHint')" :error="errors.name">
      <template #default="field">
        <Input v-bind="field" v-model="form.name" autocomplete="off" autocapitalize="none" spellcheck="false" dir="ltr" class="font-mono" :disabled="submitting" />
      </template>
    </FormField>
    <FormField id="docker-network-subnet" :label="t('common.field.subnet')" :hint="t('docker.networks.form.subnetHint')" :error="errors.subnet">
      <template #default="field">
        <Input
          v-bind="field"
          v-model="form.subnet"
          autocomplete="off"
          spellcheck="false"
          dir="ltr"
          class="font-mono"
          :placeholder="t('docker.networks.form.subnetPlaceholder')"
          :disabled="submitting"
        />
      </template>
    </FormField>
    <FormField id="docker-network-gateway" :label="t('common.field.gateway')" :hint="t('docker.networks.form.gatewayHint')" :error="errors.gateway">
      <template #default="field">
        <Input
          v-bind="field"
          v-model="form.gateway"
          autocomplete="off"
          spellcheck="false"
          dir="ltr"
          class="font-mono"
          :placeholder="t('docker.networks.form.gatewayPlaceholder')"
          :disabled="submitting || !form.subnet.trim()"
        />
      </template>
    </FormField>
    <SwitchField v-model="form.internal" :label="t('docker.networks.form.internal')" :hint="t('docker.networks.form.internalHint')" :disabled="submitting" />
    <FormField id="docker-network-labels" :label="t('common.field.labels')" :hint="t('docker.common.labels.hint', { max: LABELS_MAX })" :error="errors.labels">
      <template #default="field">
        <Textarea v-bind="field" v-model="form.labels" rows="3" spellcheck="false" dir="ltr" class="font-mono" :placeholder="t('docker.common.labels.placeholder')" :disabled="submitting" />
      </template>
    </FormField>
  </FormSheet>
</template>
