<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { connectDockerNetwork, disconnectDockerNetwork, type DockerNetwork } from '@/api/docker-storage'
import ComboboxField from '@/components/common/ComboboxField.vue'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import SelectField from '@/components/common/SelectField.vue'
import { Input } from '@/components/ui/input'
import { isAlias } from '@/docker/storage'
import { errorMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'

// Connect a container to a network (with an alias the other containers on
// it reach it by, except on the default bridge, which has no names), or
// disconnect one of its containers. A running container gets or loses its
// address at once; a stopped one when it starts.
const props = defineProps<{
  mode: 'connect' | 'disconnect'
  network: DockerNetwork
  /** Every container known, for the connect field's suggestions. */
  containers: readonly string[]
}>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ done: [] }>()

const { t } = useI18n()
const container = ref('')
const alias = ref('')
const errors = ref<{ container?: string; alias?: string }>({})
const submitting = ref(false)
const error = ref<unknown>(null)

const members = computed(() => props.network.containers.map((c) => c.name))
const suggestions = computed(() => props.containers.filter((name) => !members.value.includes(name)))
const memberOptions = computed(() => members.value.map((name) => ({ value: name, label: name })))
const takesAlias = computed(() => props.mode === 'connect' && props.network.name !== 'bridge')

watch(
  open,
  (value) => {
    if (!value) return
    container.value = props.mode === 'disconnect' ? (members.value[0] ?? '') : ''
    alias.value = ''
    errors.value = {}
    error.value = null
  },
  { immediate: true },
)

function validate(): boolean {
  const next: { container?: string; alias?: string } = {}
  container.value = container.value.trim()
  alias.value = alias.value.trim()
  if (!container.value) next.container = t('docker.networks.member.containerRequired')
  else if (!/^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,127}$/.test(container.value)) next.container = t('docker.networks.member.containerInvalid')
  else if (props.mode === 'connect' && members.value.includes(container.value)) next.container = t('docker.networks.member.already')
  if (takesAlias.value && alias.value && !isAlias(alias.value)) next.alias = t('docker.networks.member.aliasInvalid')
  errors.value = next
  return Object.keys(next).length === 0
}

async function submit() {
  if (submitting.value || !validate()) return
  submitting.value = true
  error.value = null
  const name = container.value
  try {
    if (props.mode === 'connect') {
      await connectDockerNetwork(props.network.name, name, takesAlias.value && alias.value ? alias.value : undefined)
      notifySuccess(t('docker.networks.member.connected', { container: name, network: props.network.name }))
    } else {
      await disconnectDockerNetwork(props.network.name, name)
      notifySuccess(t('docker.networks.member.disconnected', { container: name, network: props.network.name }))
    }
    emit('done')
    open.value = false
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
    :title="t(`docker.networks.member.${mode}Title`, { network: network.name })"
    :description="t(`docker.networks.member.${mode}Description`)"
    :submit-label="t(`docker.networks.member.${mode}Submit`)"
    :submitting="submitting"
    @submit="submit"
  >
    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
    <FormField id="docker-network-container" :label="t('common.field.container')" :error="errors.container">
      <template #default="field">
        <ComboboxField
          v-if="mode === 'connect'"
          v-bind="field"
          v-model="container"
          :options="suggestions"
          mono
          :placeholder="t('docker.networks.member.containerPlaceholder')"
          :disabled="submitting"
        />
        <SelectField v-else v-bind="field" v-model="container" :options="memberOptions" :disabled="submitting" />
      </template>
    </FormField>
    <FormField
      v-if="takesAlias"
      id="docker-network-alias"
      :label="t('common.field.alias')"
      :hint="t('docker.networks.member.aliasHint')"
      :error="errors.alias"
    >
      <template #default="field">
        <Input v-bind="field" v-model="alias" autocomplete="off" autocapitalize="none" spellcheck="false" dir="ltr" class="font-mono" :disabled="submitting" />
      </template>
    </FormField>
    <p v-else-if="mode === 'connect'" class="m-0 text-xs text-muted-foreground">{{ t('docker.networks.member.bridgeNoAlias') }}</p>
  </FormSheet>
</template>
