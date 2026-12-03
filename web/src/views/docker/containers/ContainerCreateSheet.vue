<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Plus, Trash2 } from '@lucide/vue'
import { isStepUpRequired } from '@/api/client'
import type { DockerStatus } from '@/api/docker'
import { createContainer, type DockerContainer, type RestartPolicy } from '@/api/docker-containers'
import ComboboxField from '@/components/common/ComboboxField.vue'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import PasswordInput from '@/components/common/PasswordInput.vue'
import SelectField from '@/components/common/SelectField.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import type { FormTab } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import {
  LIMITS,
  createProblems,
  createSpec,
  emptyCreateForm,
  networkSuggestions,
  splitCommand,
  type CreateForm,
  type FormProblem,
} from '@/docker/containers'
import { errorMessage } from '@/i18n/errors'
import { launchJob } from '@/jobs/dock'

// Creating a container (a job: the image is pulled first when it is
// missing). Ports are published on 127.0.0.1 unless "all addresses" is
// ticked; only then can the firewall let them in. A locked server refuses
// the host's network and host directories outside /srv/docker; nothing in
// the form asks for privileges, devices or capabilities. The form is in tabs:
// the container, its ports and network, its mounts, its environment, and
// limits and labels.
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ containers: readonly DockerContainer[]; status: DockerStatus }>()
const emit = defineEmits<{ created: [] }>()

const { t } = useI18n()
const form = ref<CreateForm>(emptyCreateForm())
const submitting = ref(false)
const tried = ref(false)
const error = ref<unknown>(null)

watch(open, (now) => {
  if (!now) return
  form.value = emptyCreateForm()
  tried.value = false
  error.value = null
})

const problems = computed(() => createProblems(form.value))
function problem(field: string): string | null {
  const p: FormProblem | undefined = problems.value[field]
  return tried.value && p ? t(`docker.containers.create.error.${p.key}`, p.params ?? {}) : null
}

const tabs = computed<FormTab[]>(() => [
  { value: 'general', label: t('common.sheet.general') },
  { value: 'network', label: t('common.field.network') },
  { value: 'mounts', label: t('docker.containers.create.mountsTab') },
  { value: 'env', label: t('docker.containers.create.env') },
  { value: 'advanced', label: t('common.sheet.advanced') },
])

const restartOptions = computed(() =>
  (['no', 'always', 'unless-stopped', 'on-failure'] as RestartPolicy[]).map((value) => ({ value, label: t(`docker.containers.restart.${value}`) })),
)
const protocolOptions = [
  { value: 'tcp', label: 'TCP' },
  { value: 'udp', label: 'UDP' },
]
const mountTypeOptions = computed(() => [
  { value: 'volume', label: t('docker.containers.mountType.volume') },
  { value: 'bind', label: t('docker.containers.mountType.bind') },
])
const networks = computed(() => networkSuggestions(props.containers, props.status.locked))

function addEnv() {
  form.value.env.push({ name: '', value: '' })
}
function addPort() {
  form.value.ports.push({ hostPort: '', containerPort: '', protocol: 'tcp', everywhere: false, open: false })
}
function addMount() {
  form.value.mounts.push({ type: 'volume', source: '', target: '', readOnly: false })
}
function addLabel() {
  form.value.labels.push({ key: '', value: '' })
}

/** What the job will do, for the sheet's "Will do" list. */
const steps = computed(() => {
  const f = form.value
  const image = f.image.trim() || '…'
  const list = [t('docker.containers.create.step.pull', { image }), t('docker.containers.create.step.create', { name: f.name.trim() || t('docker.containers.create.generatedName') })]
  if (f.start) list.push(t('docker.containers.create.step.start'))
  const opened = f.ports.filter((p) => p.everywhere && p.open && p.hostPort.trim())
  if (opened.length > 0) list.push(t('docker.containers.create.step.open', { ports: opened.map((p) => `${p.hostPort.trim()}/${p.protocol}`).join(', ') }))
  return list
})

const commandPreview = computed(() => {
  const args = splitCommand(form.value.command)
  return args && args.length > 1 ? args.map((a) => JSON.stringify(a)).join(' ') : ''
})

async function submit() {
  tried.value = true
  if (Object.keys(problems.value).length > 0) return
  const spec = createSpec(form.value)
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks for the password and retries.
    const job = await launchJob(() => createContainer(spec), { rethrow: true, onFinished: () => emit('created') })
    if (job) open.value = false
  } catch (err) {
    if (!isStepUpRequired(err)) error.value = err
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <FormSheet
    v-model:open="open"
    :title="t('docker.containers.create.title')"
    :description="t('docker.containers.create.description')"
    :submit-label="t('docker.containers.create.submit')"
    :submitting="submitting"
    :steps="steps"
    size="lg"
    :tabs="tabs"
    @submit="submit"
  >
    <template #tab-general>
      <Notice v-if="status.locked" tone="info">{{ t('docker.containers.create.locked') }}</Notice>

      <FormField id="create-image" :label="t('docker.containers.create.image')" :hint="t('docker.containers.create.imageHint')" :error="problem('image')">
        <template #default="field">
          <Input v-bind="field" v-model="form.image" class="font-mono" placeholder="nginx:1.30" autocomplete="off" spellcheck="false" dir="ltr" :disabled="submitting" />
        </template>
      </FormField>
      <FormField id="create-name" :label="t('common.field.name')" :hint="t('docker.containers.create.nameHint')" :error="problem('name')">
        <template #default="field">
          <Input v-bind="field" v-model="form.name" class="font-mono" autocomplete="off" spellcheck="false" dir="ltr" :disabled="submitting" />
        </template>
      </FormField>
      <FormField id="create-command" :label="t('common.field.command')" :hint="commandPreview || t('docker.containers.create.commandHint')" :error="problem('command')">
        <template #default="field">
          <Input v-bind="field" v-model="form.command" class="font-mono" autocomplete="off" spellcheck="false" dir="ltr" :disabled="submitting" />
        </template>
      </FormField>

      <div class="grid gap-3 sm:grid-cols-2">
        <FormField id="create-restart" :label="t('docker.containers.create.restart')">
          <template #default="field">
            <SelectField v-bind="field" v-model="form.restart" :options="restartOptions" :disabled="submitting" class="max-md:h-11" />
          </template>
        </FormField>
        <FormField v-if="form.restart === 'on-failure'" id="create-retries" :label="t('docker.containers.create.retries')" :error="problem('retries')">
          <template #default="field">
            <Input v-bind="field" v-model="form.retries" inputmode="numeric" :placeholder="t('docker.containers.create.retriesPlaceholder')" :disabled="submitting" />
          </template>
        </FormField>
      </div>

      <SwitchField v-model="form.start" :label="t('docker.containers.create.start')" :disabled="submitting" />
    </template>

    <template #tab-network>
      <fieldset class="m-0 flex min-w-0 flex-col gap-2 border-0 p-0">
        <legend class="mb-1.5 p-0 text-detail font-medium">{{ t('docker.containers.create.ports') }}</legend>
        <p class="m-0 text-xs text-muted-foreground">{{ t('docker.containers.create.portsHint') }}</p>
        <div v-for="(port, index) in form.ports" :key="index" class="flex flex-col gap-2 rounded-md border p-3">
          <div class="flex items-start gap-2">
            <Input v-model="port.hostPort" inputmode="numeric" :aria-label="t('docker.containers.create.hostPort', { n: index + 1 })"
              :placeholder="t('docker.containers.create.hostPortPlaceholder')" class="w-28 font-mono" dir="ltr" :disabled="submitting" />
            <span class="pt-2 text-muted-foreground" aria-hidden="true">→</span>
            <Input v-model="port.containerPort" inputmode="numeric" :aria-label="t('docker.containers.create.containerPort', { n: index + 1 })"
              :placeholder="t('docker.containers.create.containerPortPlaceholder')" class="w-28 font-mono" dir="ltr" :disabled="submitting" />
            <SelectField v-model="port.protocol" :options="protocolOptions" :aria-label="t('common.field.protocol')" class="w-24 max-md:h-11" :disabled="submitting" />
            <Button type="button" variant="ghost" size="icon-lg" class="ms-auto shrink-0 text-muted-foreground max-md:size-11"
              :aria-label="t('docker.containers.create.remove', { n: index + 1 })" :disabled="submitting" @click="form.ports.splice(index, 1)">
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
          <label class="flex cursor-pointer items-center gap-2.5 text-detail">
            <Checkbox :model-value="port.everywhere" :disabled="submitting"
              @update:model-value="(v: boolean | 'indeterminate') => { port.everywhere = v === true; if (!port.everywhere) port.open = false }" />
            {{ t('docker.containers.create.everywhere') }}
          </label>
          <label v-if="port.everywhere" class="flex cursor-pointer items-center gap-2.5 text-detail">
            <Checkbox :model-value="port.open" :disabled="submitting" @update:model-value="(v: boolean | 'indeterminate') => (port.open = v === true)" />
            {{ t('docker.containers.create.openFirewall') }}
          </label>
          <p v-if="port.everywhere && !port.open" class="m-0 text-xs text-muted-foreground">{{ t('docker.containers.create.everywhereHint') }}</p>
        </div>
        <p v-if="problem('ports')" class="m-0 text-xs font-medium text-destructive" data-field-error>{{ problem('ports') }}</p>
        <Button type="button" variant="outline" size="sm" class="self-start max-md:h-11" :disabled="submitting || form.ports.length >= LIMITS.ports" @click="addPort">
          <Plus aria-hidden="true" />
          {{ t('docker.containers.create.addPort') }}
        </Button>
      </fieldset>

      <FormField id="create-network" :label="t('docker.containers.create.network')" :hint="t('docker.containers.create.networkHint')" :error="problem('network')">
        <template #default="field">
          <ComboboxField v-bind="field" v-model="form.network" :options="networks" mono :placeholder="'bridge'" :disabled="submitting" />
        </template>
      </FormField>
    </template>

    <template #tab-mounts>
      <fieldset class="m-0 flex min-w-0 flex-col gap-2 border-0 p-0">
        <legend class="mb-1.5 p-0 text-detail font-medium">{{ t('docker.containers.create.mounts') }}</legend>
        <p class="m-0 text-xs text-muted-foreground">{{ status.locked ? t('docker.containers.create.mountsLocked') : t('docker.containers.create.mountsHint') }}</p>
        <div v-for="(mount, index) in form.mounts" :key="index" class="flex flex-col gap-2 rounded-md border p-3">
          <div class="flex items-start gap-2">
            <SelectField v-model="mount.type" :options="mountTypeOptions" :aria-label="t('docker.containers.create.mountType', { n: index + 1 })"
              class="w-36 max-md:h-11" :disabled="submitting" />
            <Input v-model="mount.source" :aria-label="t('docker.containers.create.mountSource', { n: index + 1 })"
              :placeholder="mount.type === 'volume' ? t('docker.containers.create.volumePlaceholder') : '/srv/docker/app/data'"
              class="min-w-0 flex-1 font-mono" autocomplete="off" spellcheck="false" dir="ltr" :disabled="submitting" />
            <Button type="button" variant="ghost" size="icon-lg" class="shrink-0 text-muted-foreground max-md:size-11"
              :aria-label="t('docker.containers.create.remove', { n: index + 1 })" :disabled="submitting" @click="form.mounts.splice(index, 1)">
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
          <div class="flex items-center gap-2">
            <Input v-model="mount.target" :aria-label="t('docker.containers.create.mountTarget', { n: index + 1 })"
              :placeholder="t('docker.containers.create.targetPlaceholder')" class="min-w-0 flex-1 font-mono" autocomplete="off" spellcheck="false" dir="ltr" :disabled="submitting" />
            <label class="flex shrink-0 cursor-pointer items-center gap-2 text-detail">
              <Checkbox :model-value="mount.readOnly" :disabled="submitting" @update:model-value="(v: boolean | 'indeterminate') => (mount.readOnly = v === true)" />
              {{ t('docker.containers.create.readOnly') }}
            </label>
          </div>
        </div>
        <p v-if="problem('mounts')" class="m-0 text-xs font-medium text-destructive" data-field-error>{{ problem('mounts') }}</p>
        <Button type="button" variant="outline" size="sm" class="self-start max-md:h-11" :disabled="submitting || form.mounts.length >= LIMITS.mounts" @click="addMount">
          <Plus aria-hidden="true" />
          {{ t('docker.containers.create.addMount') }}
        </Button>
      </fieldset>
    </template>

    <template #tab-env>
      <fieldset class="m-0 flex min-w-0 flex-col gap-2 border-0 p-0">
        <legend class="mb-1.5 p-0 text-detail font-medium">{{ t('docker.containers.create.env') }}</legend>
        <div v-for="(variable, index) in form.env" :key="index" class="flex items-start gap-2">
          <Input
            v-model="variable.name"
            :aria-label="t('docker.containers.create.envName', { n: index + 1 })"
            :placeholder="t('docker.containers.create.envNamePlaceholder')"
            class="flex-[2_1_0] font-mono"
            autocomplete="off"
            spellcheck="false"
            dir="ltr"
            :disabled="submitting"
          />
          <PasswordInput
            v-model="variable.value"
            :aria-label="t('docker.containers.create.envValue', { n: index + 1 })"
            :placeholder="t('docker.containers.create.envValuePlaceholder')"
            class="flex-[3_1_0] [&_input]:font-mono"
            autocomplete="off"
            spellcheck="false"
            dir="ltr"
            :disabled="submitting"
          />
          <Button type="button" variant="ghost" size="icon-lg" class="shrink-0 text-muted-foreground max-md:size-11"
            :aria-label="t('docker.containers.create.remove', { n: index + 1 })" :disabled="submitting" @click="form.env.splice(index, 1)">
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
        <p v-if="problem('env')" class="m-0 text-xs font-medium text-destructive" data-field-error>{{ problem('env') }}</p>
        <Button type="button" variant="outline" size="sm" class="self-start max-md:h-11" :disabled="submitting || form.env.length >= LIMITS.env" @click="addEnv">
          <Plus aria-hidden="true" />
          {{ t('docker.containers.create.addEnv') }}
        </Button>
      </fieldset>
    </template>

    <template #tab-advanced>
      <div class="grid gap-3 sm:grid-cols-2">
        <FormField id="create-memory" :label="t('docker.containers.create.memory')" :hint="t('docker.containers.create.memoryHint')" :error="problem('memory')">
          <template #default="field">
            <Input v-bind="field" v-model="form.memory" inputmode="numeric" :placeholder="t('docker.containers.create.unlimited')" :disabled="submitting" />
          </template>
        </FormField>
        <FormField id="create-cpus" :label="t('docker.containers.create.cpus')" :hint="t('docker.containers.create.cpusHint')" :error="problem('cpus')">
          <template #default="field">
            <Input v-bind="field" v-model="form.cpus" inputmode="decimal" :placeholder="t('docker.containers.create.unlimited')" :disabled="submitting" />
          </template>
        </FormField>
      </div>

      <fieldset class="m-0 flex min-w-0 flex-col gap-2 border-0 p-0">
        <legend class="mb-1.5 p-0 text-detail font-medium">{{ t('docker.containers.create.labels') }}</legend>
        <div v-for="(label, index) in form.labels" :key="index" class="flex items-start gap-2">
          <Input v-model="label.key" :aria-label="t('docker.containers.create.labelKey', { n: index + 1 })" placeholder="org.example.team"
            class="flex-[2_1_0] font-mono" autocomplete="off" spellcheck="false" dir="ltr" :disabled="submitting" />
          <Input v-model="label.value" :aria-label="t('docker.containers.create.labelValue', { n: index + 1 })"
            class="flex-[3_1_0] font-mono" autocomplete="off" spellcheck="false" dir="ltr" :disabled="submitting" />
          <Button type="button" variant="ghost" size="icon-lg" class="shrink-0 text-muted-foreground max-md:size-11"
            :aria-label="t('docker.containers.create.remove', { n: index + 1 })" :disabled="submitting" @click="form.labels.splice(index, 1)">
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
        <p v-if="problem('labels')" class="m-0 text-xs font-medium text-destructive" data-field-error>{{ problem('labels') }}</p>
        <Button type="button" variant="outline" size="sm" class="self-start max-md:h-11" :disabled="submitting || form.labels.length >= LIMITS.labels" @click="addLabel">
          <Plus aria-hidden="true" />
          {{ t('docker.containers.create.addLabel') }}
        </Button>
      </fieldset>
    </template>

    <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
  </FormSheet>
</template>
