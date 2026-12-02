<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, defineAsyncComponent, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { ListChecks, LoaderCircle, Lock, X } from '@lucide/vue'
import { isApiError, isStepUpRequired, type ErrorParams } from '@/api/client'
import { fetchComposeProject, saveComposeProject, type ComposeFiles } from '@/api/docker-compose'
import EmptyState from '@/components/common/EmptyState.vue'
import Notice from '@/components/common/Notice.vue'
import SegmentedControl from '@/components/common/SegmentedControl.vue'
import { Button } from '@/components/ui/button'
import { confirmAction } from '@/composables/useConfirmDialog'
import { COMPOSE_MAX, ENV_MAX, projectDir } from '@/docker/compose'
import { errorText } from '@/i18n/errors'
import { formatBytes } from '@/i18n/format'
import { notifySuccess } from '@/lib/notify'
import { useSessionStore } from '@/stores/session'

// A panel project's two files in the code editor: compose.yaml and .env
// (.env only for those who may change the project: it holds the secrets).
// Saving checks both with docker compose config (and the locked server's
// rules) before they replace the files, and keeps the previous ones as a
// version; it does not deploy.
const CodeEditor = defineAsyncComponent(() => import('@/views/files/CodeEditor.vue'))

type FileId = 'compose' | 'env'

const props = defineProps<{ files: ComposeFiles }>()
const emit = defineEmits<{ saved: [] }>()

const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('docker.manage'))
const name = computed(() => props.files.project.name)
const dir = computed(() => projectDir(name.value))

/** The files as read: what the editors start from and the save's base. */
const base = ref({ compose: props.files.compose, env: props.files.env ?? '', hash: props.files.hash })
const which = ref<FileId>('compose')
const editorKey = ref(0)
const composeText = ref(base.value.compose)
const envText = ref(base.value.env)
const composeEditor = ref<{ getValue: () => string } | null>(null)
const envEditor = ref<{ getValue: () => string } | null>(null)
const dirty = ref(false)
const saving = ref(false)
const conflict = ref(false)
const failure = ref<{ code: string; params: ErrorParams } | null>(null)

const fileOptions = computed(() => [
  { value: 'compose' as const, label: 'compose.yaml' },
  { value: 'env' as const, label: '.env' },
])

/** The editors' text now (the hidden one keeps what it had). */
function current(): { compose: string; env: string } {
  return { compose: composeEditor.value?.getValue() ?? composeText.value, env: envEditor.value?.getValue() ?? envText.value }
}

function switchTo(id: FileId) {
  // The .env editor goes away: it hands its text over. compose.yaml's
  // stays, hidden.
  envText.value = envEditor.value?.getValue() ?? envText.value
  which.value = id
}

function discard() {
  composeText.value = base.value.compose
  envText.value = base.value.env
  editorKey.value++
  dirty.value = false
  failure.value = null
  sizeError.value = ''
}

/** Reads the files again; unsaved edits go only after asking. */
async function reload() {
  if (
    dirty.value &&
    !(await confirmAction({
      title: t('docker.compose.files.reloadTitle'),
      description: t('docker.compose.files.reloadText'),
      confirmLabel: t('docker.compose.files.reload'),
      destructive: true,
    }))
  ) {
    return
  }
  const loaded = await fetchComposeProject(name.value)
  base.value = { compose: loaded.compose, env: loaded.env ?? '', hash: loaded.hash }
  conflict.value = false
  discard()
}

/** A file larger than the server takes, found on saving. */
const sizeError = ref('')

function tooLarge(next: { compose: string; env: string }): string {
  const encoder = new TextEncoder()
  if (encoder.encode(next.compose).length > COMPOSE_MAX) return t('docker.compose.files.tooLarge', { file: 'compose.yaml', max: formatBytes(COMPOSE_MAX) })
  if (encoder.encode(next.env).length > ENV_MAX) return t('docker.compose.files.tooLarge', { file: '.env', max: formatBytes(ENV_MAX) })
  return ''
}

async function save() {
  if (!canManage.value || saving.value) return
  const next = current()
  sizeError.value = tooLarge(next)
  if (sizeError.value) return
  saving.value = true
  failure.value = null
  conflict.value = false
  try {
    const res = await saveComposeProject(name.value, next.compose, next.env, base.value.hash)
    base.value = { compose: next.compose, env: next.env, hash: res.hash }
    dirty.value = false
    notifySuccess(res.changed ? t('docker.compose.files.saved', { name: name.value }) : t('docker.compose.files.unchanged'))
    emit('saved')
  } catch (err) {
    if (isStepUpRequired(err)) return
    if (isApiError(err) && err.code === 'docker.compose_changed') conflict.value = true
    else if (isApiError(err)) failure.value = { code: err.code, params: err.params }
    else failure.value = { code: 'unknown', params: {} }
  } finally {
    saving.value = false
  }
}

const failureText = computed(() => (failure.value ? (errorText(failure.value.code, failure.value.params) ?? failure.value.code) : ''))
const failureOutput = computed(() => {
  const output = failure.value?.params.output
  return typeof output === 'string' ? output.trim() : ''
})

const steps = computed(() => [
  t('docker.compose.files.steps.check'),
  t('docker.compose.files.steps.keep'),
  t('docker.compose.files.steps.write', { dir: dir.value }),
  t('docker.compose.files.steps.noDeploy'),
])
</script>

<template>
  <div class="flex flex-col gap-4">
    <Notice v-if="!canManage" tone="info">{{ t('docker.compose.files.readOnly') }}</Notice>
    <Notice v-if="conflict" tone="warning">
      {{ t('docker.compose.files.conflict') }}
      <template #action>
        <button type="button" class="underline underline-offset-2 hover:no-underline" @click="reload">{{ t('docker.compose.files.reload') }}</button>
      </template>
    </Notice>
    <div v-if="failure" role="alert" class="flex flex-col gap-2 rounded-lg bg-destructive-soft px-4 py-3 text-destructive">
      <div class="flex items-start gap-2 font-medium">
        <span class="flex-1">{{ failureText }}</span>
        <button
          type="button"
          class="inline-flex size-7 shrink-0 items-center justify-center rounded-sm opacity-80 outline-none hover:opacity-100 focus-visible:ring-2 focus-visible:ring-ring/50"
          :aria-label="t('common.action.dismiss')"
          @click="failure = null"
        >
          <X class="size-4" aria-hidden="true" />
        </button>
      </div>
      <pre
        v-if="failureOutput"
        tabindex="0"
        class="m-0 max-h-60 overflow-auto rounded-md bg-card p-3 font-mono text-xs whitespace-pre-wrap text-foreground [overflow-wrap:anywhere]"
        dir="ltr"
      >{{ failureOutput }}</pre>
    </div>
    <Notice v-if="sizeError" tone="destructive">{{ sizeError }}</Notice>

    <div class="flex flex-wrap items-center gap-3">
      <SegmentedControl :model-value="which" :options="fileOptions" :label="t('docker.compose.files.which')" class="w-56" @update:model-value="switchTo" />
      <span class="min-w-0 flex-1 truncate font-mono text-xs text-muted-foreground" dir="ltr">{{ dir }}/{{ which === 'compose' ? 'compose.yaml' : '.env' }}</span>
    </div>

    <div v-show="which === 'compose'" class="h-[min(60vh,520px)] min-h-64">
      <CodeEditor
        ref="composeEditor"
        :key="`c-${editorKey}`"
        :value="composeText"
        :path="`${dir}/compose.yaml`"
        :read-only="!canManage || saving"
        :autofocus="false"
        @changed="dirty = true"
        @save="save"
      />
    </div>
    <template v-if="which === 'env'">
      <EmptyState
        v-if="!canManage"
        :icon="Lock"
        class="rounded-lg border bg-card"
        :title="t('docker.compose.files.envHidden')"
        :text="t('docker.compose.files.envHiddenText', { size: formatBytes(files.envSize) })"
      />
      <div v-else class="h-[min(60vh,520px)] min-h-64">
        <CodeEditor
          ref="envEditor"
          :key="`e-${editorKey}`"
          :value="envText"
          :path="`${dir}/.env`"
          :read-only="saving"
          :autofocus="false"
          @changed="dirty = true"
          @save="save"
        />
      </div>
    </template>

    <section v-if="canManage && dirty" class="flex flex-col gap-2" :aria-label="t('common.sheet.willDo')">
      <h3 class="m-0 flex items-center gap-1.5 text-detail font-semibold">
        <ListChecks class="size-4 text-muted-foreground" aria-hidden="true" />
        {{ t('common.sheet.willDo') }}
      </h3>
      <ol class="m-0 flex list-decimal flex-col gap-1.5 rounded-md bg-muted py-3 ps-8 pe-4 text-detail text-muted-foreground">
        <li v-for="(step, index) in steps" :key="index" class="[overflow-wrap:anywhere]">{{ step }}</li>
      </ol>
    </section>

    <div v-if="canManage" class="flex flex-wrap items-center gap-2">
      <Button class="max-md:h-11" :disabled="!dirty || saving" @click="save">
        <LoaderCircle v-if="saving" class="animate-spin" aria-hidden="true" />
        {{ t('docker.compose.files.save') }}
      </Button>
      <Button v-if="dirty" variant="ghost" class="max-md:h-11" :disabled="saving" @click="discard">{{ t('docker.compose.files.discard') }}</Button>
    </div>
  </div>
</template>
