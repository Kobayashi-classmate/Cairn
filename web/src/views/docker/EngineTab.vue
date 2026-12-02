<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { LoaderCircle, Play, RotateCw, Square } from '@lucide/vue'
import { ORIGIN_EXTERNAL, controlDocker, saveDockerSettings, type DockerServiceAction, type DockerSettings } from '@/api/docker'
import Card from '@/components/common/Card.vue'
import KeyValueList from '@/components/common/KeyValueList.vue'
import KeyValueRow from '@/components/common/KeyValueRow.vue'
import Notice from '@/components/common/Notice.vue'
import SelectField from '@/components/common/SelectField.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import TagInput from '@/components/common/TagInput.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { confirmAction } from '@/composables/useConfirmDialog'
import {
  ENGINE_TONE,
  LOG_FILES_MAX,
  LOG_UNITS,
  MIRRORS_MAX,
  engineState,
  formatLogSize,
  isMirrorUrl,
  parseLogSize,
  sameSettings,
  type LogUnit,
} from '@/docker/engine'
import { launchJob } from '@/jobs/dock'
import { useSessionStore } from '@/stores/session'
import RegistriesCard from './RegistriesCard.vue'
import type { TabProps } from './tabs'

// The engine: what it is and whether it runs (start, stop, restart), its
// settings in daemon.json (a job: Docker restarts to read them) and the
// registry logins. Read-only users see the same, without the buttons.
const props = defineProps<TabProps>()

const { t, te } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('docker.manage'))

const st = computed(() => props.status)
const state = computed(() => engineState(st.value))
const external = computed(() => st.value.origin === ORIGIN_EXTERNAL)

const originText = computed(() => {
  const origin = st.value.origin
  const key = `docker.engine.origin.${origin}`
  if (origin === '') return ''
  return te(key) ? t(key) : t('docker.engine.origin.repo', { repo: origin })
})

// ---- Service ---------------------------------------------------------------

/** The service job that runs. */
const serviceBusy = ref<DockerServiceAction | null>(null)

async function runService(action: DockerServiceAction, rethrow: boolean) {
  serviceBusy.value = action
  const job = await launchJob(() => controlDocker(action), {
    rethrow,
    onFinished: () => {
      serviceBusy.value = null
      void props.reload()
    },
  }).catch((err: unknown) => {
    serviceBusy.value = null
    throw err
  })
  if (!job) serviceBusy.value = null
}

function service(action: DockerServiceAction) {
  if (action === 'start') {
    void runService(action, false)
    return
  }
  void confirmAction({
    title: t(`docker.engine.service.${action}Title`),
    description: t(`docker.engine.service.${action}Text`, { containers: st.value.containers.running }, st.value.containers.running),
    confirmLabel: t(`docker.engine.service.${action}`),
    destructive: action === 'stop',
    run: () => runService(action, true),
  })
}

// ---- Settings --------------------------------------------------------------

const mirrors = ref<string[]>([])
const rotate = ref(true)
const sizeAmount = ref('10')
const sizeUnit = ref<LogUnit>('m')
const files = ref('3')
const liveRestore = ref(false)
const mirrorsInput = ref<InstanceType<typeof TagInput> | null>(null)
const saving = ref(false)

/** The form shows the settings in effect, again after every save. */
watch(
  () => st.value.settings,
  (s) => {
    mirrors.value = [...s.registryMirrors]
    const size = parseLogSize(s.logMaxSize)
    rotate.value = size !== null
    sizeAmount.value = size ? String(size.amount) : '10'
    sizeUnit.value = size?.unit ?? 'm'
    files.value = String(s.logMaxFiles > 0 ? s.logMaxFiles : 3)
    liveRestore.value = s.liveRestore
  },
  { immediate: true },
)

const unitOptions = computed(() => LOG_UNITS.map((unit) => ({ value: unit, label: t(`docker.engine.settings.unit.${unit}`) })))
const filesNumber = computed(() => (/^\d{1,3}$/.test(files.value.trim()) ? Number(files.value.trim()) : Number.NaN))

const errors = computed(() => {
  const out: { mirrors?: string; size?: string; files?: string } = {}
  if (mirrors.value.length > MIRRORS_MAX) out.mirrors = t('docker.engine.settings.mirrorsTooMany', { max: MIRRORS_MAX })
  else if (mirrors.value.some((m) => !isMirrorUrl(m))) out.mirrors = t('docker.engine.settings.mirrorInvalid')
  else if (new Set(mirrors.value).size !== mirrors.value.length) out.mirrors = t('docker.engine.settings.mirrorTwice')
  if (rotate.value) {
    if (!formatLogSize(sizeAmount.value, sizeUnit.value)) out.size = t('docker.engine.settings.sizeInvalid')
    if (!(filesNumber.value >= 1 && filesNumber.value <= LOG_FILES_MAX)) out.files = t('docker.engine.settings.filesInvalid', { max: LOG_FILES_MAX })
  }
  return out
})
const valid = computed(() => Object.keys(errors.value).length === 0)

const next = computed<DockerSettings>(() => ({
  registryMirrors: mirrors.value,
  logMaxSize: rotate.value ? formatLogSize(sizeAmount.value, sizeUnit.value) : '',
  logMaxFiles: rotate.value ? filesNumber.value : 0,
  liveRestore: liveRestore.value,
}))
const changed = computed(() => !sameSettings(next.value, st.value.settings))
const settingsLocked = computed(() => !canManage.value || saving.value || !!st.value.daemonJson.invalid)

function save() {
  mirrorsInput.value?.commit()
  if (!valid.value || !changed.value || settingsLocked.value) return
  const body = { ...next.value, registryMirrors: [...next.value.registryMirrors] }
  const running = st.value.service === 'running'
  void confirmAction({
    title: t('docker.engine.settings.saveTitle'),
    description: running ? t('docker.engine.settings.saveText') : t('docker.engine.settings.saveTextStopped'),
    confirmLabel: running ? t('docker.engine.settings.saveRestart') : t('docker.engine.settings.save'),
    run: async () => {
      saving.value = true
      try {
        // Step-up protected: the client asks for the password and retries.
        const job = await launchJob(() => saveDockerSettings(body), {
          rethrow: true,
          onFinished: () => {
            saving.value = false
            void props.reload()
          },
        })
        if (!job) saving.value = false
      } catch (err) {
        saving.value = false
        throw err
      }
    },
  })
}
</script>

<template>
  <div class="flex flex-col gap-4">
    <Notice v-if="external" tone="info">{{ t('docker.engine.notice.external') }}</Notice>
    <Notice v-if="state === 'old'" tone="warning">
      {{ t('docker.engine.notice.old', { version: st.version ?? '', apiVersion: st.apiVersion ?? '', minApiVersion: st.minApiVersion }) }}
    </Notice>
    <Notice v-else-if="state === 'failed'" tone="destructive">{{ t('docker.engine.notice.failed') }}</Notice>
    <Notice v-else-if="state === 'stopped'" tone="warning">{{ t('docker.engine.notice.stopped') }}</Notice>
    <Notice v-else-if="state === 'silent'" tone="warning">{{ t('docker.engine.notice.silent') }}</Notice>
    <Notice v-if="st.daemonJson.invalid" tone="destructive">{{ t('docker.engine.notice.daemonJsonInvalid', { path: st.daemonJson.path }) }}</Notice>
    <Notice v-if="st.locked" tone="info">{{ t('docker.engine.notice.locked') }}</Notice>
    <Notice v-if="!canManage" tone="info">{{ t('docker.engine.notice.readOnly') }}</Notice>

    <div class="grid items-start gap-4 lg:grid-cols-2">
      <Card :title="t('docker.engine.status.title')" flush>
        <template v-if="canManage && st.systemd" #actions>
          <Button
            v-if="st.service !== 'running'"
            size="sm"
            class="max-md:h-11"
            :disabled="serviceBusy !== null"
            @click="service('start')"
          >
            <LoaderCircle v-if="serviceBusy === 'start'" class="animate-spin" aria-hidden="true" />
            <Play v-else aria-hidden="true" />
            {{ t('docker.engine.service.start') }}
          </Button>
          <template v-else>
            <Button size="sm" variant="outline" class="max-md:h-11" :disabled="serviceBusy !== null" @click="service('restart')">
              <LoaderCircle v-if="serviceBusy === 'restart'" class="animate-spin" aria-hidden="true" />
              <RotateCw v-else aria-hidden="true" />
              {{ t('docker.engine.service.restart') }}
            </Button>
            <Button size="sm" variant="outline" class="max-md:h-11" :disabled="serviceBusy !== null" @click="service('stop')">
              <LoaderCircle v-if="serviceBusy === 'stop'" class="animate-spin" aria-hidden="true" />
              <Square v-else aria-hidden="true" />
              {{ t('docker.engine.service.stop') }}
            </Button>
          </template>
        </template>
        <KeyValueList>
          <KeyValueRow :label="t('docker.engine.status.state')">
            <StatusPill :tone="ENGINE_TONE[state]" dot>{{ t(`docker.common.state.${state}`) }}</StatusPill>
          </KeyValueRow>
          <KeyValueRow v-if="st.version" :label="t('docker.engine.status.version')" mono>
            {{ st.version }}<span v-if="st.apiVersion" class="text-muted-foreground"> · {{ t('docker.engine.status.api', { version: st.apiVersion }) }}</span>
          </KeyValueRow>
          <KeyValueRow v-if="originText" :label="t('docker.engine.status.origin')">
            {{ originText }}<span v-if="st.line" class="text-muted-foreground"> · {{ t('docker.engine.status.line', { line: st.line }) }}</span>
          </KeyValueRow>
          <KeyValueRow v-if="st.packages?.length" :label="t('docker.engine.status.packages')" mono>
            {{ st.packages.map((p) => `${p.name} ${p.version}`).join(', ') }}
          </KeyValueRow>
          <KeyValueRow v-if="state === 'ready'" :label="t('docker.engine.status.containers')">
            {{ t('docker.engine.status.containersValue', { running: st.containers.running, total: st.containers.total }, st.containers.total) }}
          </KeyValueRow>
          <KeyValueRow v-if="state === 'ready'" :label="t('docker.engine.status.images')">{{ st.images }}</KeyValueRow>
          <KeyValueRow v-if="st.storageDriver" :label="t('docker.engine.status.storageDriver')" mono>{{ st.storageDriver }}</KeyValueRow>
          <KeyValueRow v-if="st.rootDir" :label="t('docker.engine.status.rootDir')" mono>{{ st.rootDir }}</KeyValueRow>
          <KeyValueRow v-if="st.cgroupDriver" :label="t('docker.engine.status.cgroup')" mono>
            {{ t('docker.engine.status.cgroupValue', { version: st.cgroupVersion ?? '', driver: st.cgroupDriver }) }}
          </KeyValueRow>
          <KeyValueRow v-if="st.logDriver" :label="t('docker.engine.status.logDriver')" mono>{{ st.logDriver }}</KeyValueRow>
          <KeyValueRow :label="t('docker.engine.status.daemonJson')">
            <span class="font-mono text-[12.5px]" dir="ltr">{{ st.daemonJson.path }}</span>
            <span class="text-muted-foreground">
              ·
              {{
                !st.daemonJson.exists
                  ? t('docker.engine.status.daemonJsonMissing')
                  : st.daemonJson.managed
                    ? t('docker.engine.status.daemonJsonManaged')
                    : t('docker.engine.status.daemonJsonOther')
              }}
            </span>
          </KeyValueRow>
        </KeyValueList>
        <div v-if="st.warnings.length > 0" class="border-t px-4 py-3 md:px-[18px]">
          <p class="m-0 mb-1 text-detail font-medium">{{ t('docker.engine.status.warnings') }}</p>
          <ul class="m-0 flex list-none flex-col gap-0.5 p-0 text-xs text-muted-foreground">
            <li v-for="warning in st.warnings" :key="warning" class="font-mono" dir="ltr">{{ warning }}</li>
          </ul>
        </div>
      </Card>

      <Card :title="t('docker.engine.settings.title')" :description="t('docker.engine.settings.description', { path: st.daemonJson.path })">
        <form class="flex flex-col gap-4" novalidate @submit.prevent="save">
          <div class="flex flex-col gap-1.5">
            <label for="docker-mirrors" class="text-detail font-medium">{{ t('common.field.registryMirrors') }}</label>
            <TagInput
              id="docker-mirrors"
              ref="mirrorsInput"
              v-model="mirrors"
              mono
              :placeholder="t('docker.engine.settings.mirrorsPlaceholder')"
              :valid="isMirrorUrl"
              :max="MIRRORS_MAX"
              :disabled="settingsLocked"
              aria-describedby="docker-mirrors-hint"
            />
            <p v-if="errors.mirrors" class="m-0 text-xs font-medium text-destructive">{{ errors.mirrors }}</p>
            <p id="docker-mirrors-hint" class="m-0 text-xs text-muted-foreground">{{ t('docker.engine.settings.mirrorsHint') }}</p>
          </div>

          <div class="flex flex-col gap-3">
            <SwitchField v-model="rotate" :label="t('docker.engine.settings.rotate')" :hint="t('docker.engine.settings.rotateHint')" :disabled="settingsLocked" />
            <div v-if="rotate" class="flex flex-wrap items-start gap-3 ps-11">
              <div class="flex flex-col gap-1.5">
                <label for="docker-log-size" class="text-detail font-medium">{{ t('common.field.logMaxSize') }}</label>
                <div class="flex items-center gap-2">
                  <Input
                    id="docker-log-size"
                    v-model="sizeAmount"
                    inputmode="numeric"
                    autocomplete="off"
                    class="w-24 font-mono"
                    :aria-invalid="errors.size ? true : undefined"
                    :disabled="settingsLocked"
                  />
                  <SelectField v-model="sizeUnit" :options="unitOptions" class="w-24" :aria-label="t('docker.engine.settings.unitLabel')" :disabled="settingsLocked" />
                </div>
                <p v-if="errors.size" class="m-0 text-xs font-medium text-destructive">{{ errors.size }}</p>
              </div>
              <div class="flex flex-col gap-1.5">
                <label for="docker-log-files" class="text-detail font-medium">{{ t('common.field.logMaxFiles') }}</label>
                <Input
                  id="docker-log-files"
                  v-model="files"
                  inputmode="numeric"
                  autocomplete="off"
                  class="w-24 font-mono"
                  :aria-invalid="errors.files ? true : undefined"
                  :disabled="settingsLocked"
                />
                <p v-if="errors.files" class="m-0 text-xs font-medium text-destructive">{{ errors.files }}</p>
              </div>
            </div>
          </div>

          <SwitchField v-model="liveRestore" :label="t('docker.engine.settings.liveRestore')" :hint="t('docker.engine.settings.liveRestoreHint')" :disabled="settingsLocked" />

          <div v-if="canManage" class="flex flex-wrap items-center gap-3">
            <Button type="submit" class="max-md:h-11" :disabled="!valid || !changed || settingsLocked">
              <LoaderCircle v-if="saving" class="animate-spin" aria-hidden="true" />
              {{ st.service === 'running' ? t('docker.engine.settings.saveRestart') : t('docker.engine.settings.save') }}
            </Button>
            <p v-if="external && !st.daemonJson.managed" class="m-0 text-xs text-muted-foreground">{{ t('docker.engine.settings.externalHint') }}</p>
          </div>
        </form>
      </Card>

      <RegistriesCard v-if="canManage" class="lg:col-span-2" :reachable="state === 'ready'" />
    </div>
  </div>
</template>
