<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, defineAsyncComponent, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { LoaderCircle, SquareTerminal, X } from '@lucide/vue'
import { isAbortError, isStepUpRequired } from '@/api/client'
import {
  closeContainerTerminal,
  containerTerminalSocketUrl,
  fetchContainerTerminals,
  openContainerTerminal,
  type ContainerTerminal,
} from '@/api/docker-containers'
import type { TermConnection } from '@/api/terminal'
import FormField from '@/components/common/FormField.vue'
import Notice from '@/components/common/Notice.vue'
import SelectField from '@/components/common/SelectField.vue'
import StatusDot from '@/components/common/StatusDot.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { isContainerUser, isShellPath } from '@/docker/containers'
import { errorMessage } from '@/i18n/errors'
import { notifyError } from '@/lib/notify'

// A shell in the container, in the browser (administrators, after a
// re-authentication): /bin/sh, /bin/bash or another shell the image has,
// as the container's own user or another one. The terminal stays open for
// a few minutes when the drawer closes; coming back picks it up again.
const TerminalPane = defineAsyncComponent(() => import('@/views/terminal/TerminalPane.vue'))

const props = defineProps<{ id: string; name: string; running: boolean }>()

const { t } = useI18n()
const CUSTOM = 'custom'
const shellChoice = ref('/bin/sh')
const customShell = ref('')
const user = ref('')
const opening = ref(false)
const openError = ref<unknown>(null)
const sessions = ref<ContainerTerminal[]>([])
const active = ref<string | null>(null)
const connection = ref<TermConnection>('connecting')

const shellOptions = computed(() => [
  { value: '/bin/sh', label: '/bin/sh' },
  { value: '/bin/bash', label: '/bin/bash' },
  { value: CUSTOM, label: t('docker.containers.terminal.customShell') },
])
const shell = computed(() => (shellChoice.value === CUSTOM ? customShell.value.trim() : shellChoice.value))
const shellError = computed(() => (shellChoice.value === CUSTOM && customShell.value.trim() && !isShellPath(shell.value) ? t('docker.containers.terminal.shellInvalid') : null))
const userError = computed(() => (user.value.trim() && !isContainerUser(user.value.trim()) ? t('docker.containers.terminal.userInvalid') : null))
const canOpen = computed(() => props.running && !opening.value && isShellPath(shell.value) && !userError.value)

async function loadSessions(): Promise<void> {
  try {
    sessions.value = (await fetchContainerTerminals()).filter((s) => s.container === props.id)
    if (active.value && !sessions.value.some((s) => s.id === active.value)) active.value = null
    if (!active.value) active.value = sessions.value.at(-1)?.id ?? null
  } catch (err) {
    if (!isAbortError(err)) notifyError(err)
  }
}
onMounted(loadSessions)

async function open(): Promise<void> {
  if (!canOpen.value) return
  opening.value = true
  openError.value = null
  try {
    // Step-up protected: the client asks for the password and retries.
    const session = await openContainerTerminal(props.id, { shell: shell.value, ...(user.value.trim() ? { user: user.value.trim() } : {}), cols: 80, rows: 24 })
    sessions.value = [...sessions.value, session]
    active.value = session.id
  } catch (err) {
    if (!isStepUpRequired(err)) openError.value = err
  } finally {
    opening.value = false
  }
}

async function close(id: string): Promise<void> {
  try {
    await closeContainerTerminal(id)
  } catch (err) {
    notifyError(err)
  }
  await loadSessions()
}

async function exists(id: string): Promise<boolean> {
  return (await fetchContainerTerminals()).some((s) => s.id === id)
}

const CONNECTION_TONE = { connecting: 'progress', open: 'success', reconnecting: 'warning', ended: 'neutral' } as const
</script>

<template>
  <Notice v-if="!running" tone="info">{{ t('docker.containers.terminal.notRunning') }}</Notice>
  <form class="flex flex-wrap items-end gap-3" novalidate @submit.prevent="open">
    <FormField id="exec-shell" :label="t('docker.containers.terminal.shell')" class="w-40">
      <template #default="field">
        <SelectField v-bind="field" v-model="shellChoice" :options="shellOptions" :disabled="opening" class="max-md:h-11" />
      </template>
    </FormField>
    <FormField v-if="shellChoice === CUSTOM" id="exec-custom-shell" :label="t('docker.containers.terminal.shellPath')" :error="shellError" class="w-52">
      <template #default="field">
        <Input v-bind="field" v-model="customShell" class="font-mono" placeholder="/bin/ash" autocomplete="off" spellcheck="false" dir="ltr" :disabled="opening" />
      </template>
    </FormField>
    <FormField id="exec-user" :label="t('docker.containers.terminal.user')" :error="userError" class="w-44">
      <template #default="field">
        <Input
          v-bind="field"
          v-model="user"
          class="font-mono"
          :placeholder="t('docker.containers.terminal.userPlaceholder')"
          autocomplete="off"
          spellcheck="false"
          dir="ltr"
          :disabled="opening"
        />
      </template>
    </FormField>
    <Button type="submit" class="max-md:h-11" :disabled="!canOpen">
      <LoaderCircle v-if="opening" class="animate-spin" aria-hidden="true" />
      <SquareTerminal v-else aria-hidden="true" />
      {{ t('docker.containers.terminal.open') }}
    </Button>
  </form>
  <p class="m-0 text-xs text-muted-foreground">{{ t('docker.containers.terminal.hint') }}</p>
  <Notice v-if="openError" tone="destructive">{{ errorMessage(openError) }}</Notice>

  <div v-if="sessions.length > 0" class="flex flex-wrap items-center gap-2" role="tablist" :aria-label="t('docker.containers.terminal.sessions')">
    <span v-for="(session, index) in sessions" :key="session.id" class="inline-flex items-center rounded-md border bg-card">
      <button
        type="button"
        role="tab"
        :aria-selected="session.id === active"
        class="inline-flex h-9 items-center gap-2 rounded-s-md px-3 text-detail outline-none focus-visible:ring-2 focus-visible:ring-ring/50 max-md:h-11"
        :class="session.id === active ? 'bg-accent font-semibold' : 'text-muted-foreground hover:bg-accent/60'"
        @click="active = session.id"
      >
        <SquareTerminal class="size-4" aria-hidden="true" />
        <span dir="ltr">{{ t('docker.containers.terminal.tab', { n: index + 1, shell: session.shell, user: session.user || t('docker.containers.terminal.containerUser') }) }}</span>
      </button>
      <button
        type="button"
        class="inline-flex size-9 items-center justify-center rounded-e-md text-muted-foreground hover:bg-accent/60 hover:text-foreground max-md:size-11"
        :aria-label="t('docker.containers.terminal.close', { n: index + 1 })"
        :title="t('docker.containers.terminal.close', { n: index + 1 })"
        @click="close(session.id)"
      >
        <X class="size-4" aria-hidden="true" />
      </button>
    </span>
    <StatusDot v-if="active" :tone="CONNECTION_TONE[connection]" class="ms-auto text-detail text-muted-foreground">
      {{ t(`docker.containers.terminal.connection.${connection}`) }}
    </StatusDot>
  </div>
  <div v-if="active" class="h-[min(60vh,560px)] overflow-hidden rounded-md border">
    <TerminalPane
      :key="active"
      :session-id="active"
      :active="true"
      :socket-url="containerTerminalSocketUrl"
      :session-exists="exists"
      @status="(value: TermConnection) => (connection = value)"
    />
  </div>
</template>
