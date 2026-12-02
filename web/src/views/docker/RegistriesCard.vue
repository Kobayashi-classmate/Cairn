<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { LogIn, LogOut } from '@lucide/vue'
import { isStepUpRequired } from '@/api/client'
import { fetchDockerRegistries, loginDockerRegistry, logoutDockerRegistry, type DockerRegistry } from '@/api/docker'
import Card from '@/components/common/Card.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import FormField from '@/components/common/FormField.vue'
import FormSheet from '@/components/common/FormSheet.vue'
import Notice from '@/components/common/Notice.vue'
import PasswordInput from '@/components/common/PasswordInput.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { isRegistry, isRegistryPassword, isRegistryUser } from '@/docker/engine'
import { errorMessage, validationMessage } from '@/i18n/errors'
import { notifySuccess } from '@/lib/notify'

// Registry logins (administrators only): the server and user of each,
// never the password. Logging in asks for the password of the panel
// account first (step-up); the engine checks the credentials with the
// registry before the panel keeps them, so it has to run.
const props = defineProps<{ reachable: boolean }>()

const { t } = useI18n()
const registries = ref<DockerRegistry[] | null>(null)
const loadError = ref<unknown>(null)

async function load() {
  try {
    registries.value = await fetchDockerRegistries()
    loadError.value = null
  } catch (err) {
    loadError.value = err
  }
}
onMounted(load)

// ---- Login -----------------------------------------------------------------

const open = ref(false)
const form = reactive({ server: 'docker.io', username: '', password: '' })
type Field = 'server' | 'username' | 'password'
const errors = ref<Partial<Record<Field, string>>>({})
const submitting = ref(false)
const error = ref<unknown>(null)

watch(open, (value) => {
  if (!value) {
    form.password = ''
    return
  }
  Object.assign(form, { server: 'docker.io', username: '', password: '' })
  errors.value = {}
  error.value = null
})

function validate(): boolean {
  const next: Partial<Record<Field, string>> = {}
  form.server = form.server.trim().toLowerCase()
  form.username = form.username.trim()
  if (!form.server) next.server = validationMessage('server', 'required')
  else if (!isRegistry(form.server)) next.server = validationMessage('server', 'host_port')
  if (!form.username) next.username = validationMessage('username', 'required')
  else if (!isRegistryUser(form.username)) next.username = validationMessage('username', 'printable')
  if (!form.password) next.password = validationMessage('password', 'required')
  else if (!isRegistryPassword(form.password)) next.password = validationMessage('password', 'printable')
  errors.value = next
  return Object.keys(next).length === 0
}

async function submit() {
  if (submitting.value || !validate()) return
  submitting.value = true
  error.value = null
  try {
    // Step-up protected: the client asks for the password and retries.
    const saved = await loginDockerRegistry(form.server, form.username, form.password)
    open.value = false
    notifySuccess(t('docker.engine.registries.loggedIn', { server: saved.server }))
    await load()
  } catch (err) {
    if (!isStepUpRequired(err)) error.value = err
  } finally {
    submitting.value = false
  }
}

function logout(registry: DockerRegistry) {
  void confirmAction({
    title: t('docker.engine.registries.logoutTitle', { server: registry.server }),
    description: t('docker.engine.registries.logoutText'),
    confirmLabel: t('docker.engine.registries.logout'),
    destructive: true,
    run: async () => {
      await logoutDockerRegistry(registry.server)
      notifySuccess(t('docker.engine.registries.loggedOut', { server: registry.server }))
      await load()
    },
  })
}

const loginDisabled = computed(() => !props.reachable)
</script>

<template>
  <Card :title="t('docker.engine.registries.title')" :description="t('docker.engine.registries.description')" flush>
    <template #actions>
      <Button size="sm" class="max-md:h-11" :disabled="loginDisabled" :title="loginDisabled ? t('docker.engine.registries.needsEngine') : undefined" @click="open = true">
        <LogIn aria-hidden="true" />
        {{ t('docker.engine.registries.add') }}
      </Button>
    </template>
    <ErrorState v-if="loadError && !registries" :error="loadError" compact @retry="load" />
    <div v-else-if="!registries" class="flex flex-col gap-2 px-4 py-4 md:px-[18px]" aria-hidden="true">
      <Skeleton class="h-5 w-1/2" />
      <Skeleton class="h-5 w-1/3" />
    </div>
    <EmptyState v-else-if="registries.length === 0" compact :title="t('docker.engine.registries.empty')" :text="t('docker.engine.registries.emptyText')" />
    <ul v-else class="m-0 list-none divide-y p-0">
      <li v-for="registry in registries" :key="registry.server" class="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 md:px-[18px]">
        <div class="flex min-w-0 flex-col">
          <span class="truncate font-mono text-[12.5px]" dir="ltr">{{ registry.server }}</span>
          <span class="truncate text-xs text-muted-foreground">{{ t('docker.engine.registries.as', { username: registry.username }) }}</span>
        </div>
        <Button size="sm" variant="ghost" class="text-destructive hover:bg-destructive-soft hover:text-destructive max-md:h-11" @click="logout(registry)">
          <LogOut aria-hidden="true" />
          {{ t('docker.engine.registries.logout') }}
        </Button>
      </li>
    </ul>

    <FormSheet
      v-model:open="open"
      :title="t('docker.engine.registries.loginTitle')"
      :description="t('docker.engine.registries.loginDescription')"
      :submit-label="t('docker.engine.registries.submit')"
      :submitting="submitting"
      @submit="submit"
    >
      <Notice v-if="error" tone="destructive">{{ errorMessage(error) }}</Notice>
      <FormField id="docker-registry-server" :label="t('common.field.server')" :hint="t('docker.engine.registries.serverHint')" :error="errors.server">
        <template #default="field">
          <Input v-bind="field" v-model="form.server" autocomplete="off" autocapitalize="none" spellcheck="false" dir="ltr" class="font-mono" />
        </template>
      </FormField>
      <FormField id="docker-registry-user" :label="t('common.field.username')" :error="errors.username">
        <template #default="field">
          <Input v-bind="field" v-model="form.username" autocomplete="off" autocapitalize="none" spellcheck="false" dir="ltr" />
        </template>
      </FormField>
      <FormField id="docker-registry-password" :label="t('common.field.password')" :hint="t('docker.engine.registries.passwordHint')" :error="errors.password">
        <template #default="field">
          <PasswordInput v-bind="field" v-model="form.password" autocomplete="new-password" />
        </template>
      </FormField>
    </FormSheet>
  </Card>
</template>
