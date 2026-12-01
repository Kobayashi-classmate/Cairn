<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { ArrowRightLeft, Dices, ExternalLink, LoaderCircle } from '@lucide/vue'
import { serverNow } from '@/api/client'
import {
  PANEL_MOVE_SECONDS,
  PANEL_PORT_MIN,
  PANEL_RANDOM_MAX,
  PANEL_RANDOM_MIN,
  fetchPanelPort,
  movePanel,
  randomPanelPort,
  type PanelPortStatus,
} from '@/api/settings'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import FormField from '@/components/common/FormField.vue'
import Notice from '@/components/common/Notice.vue'
import PendingChangeBanner from '@/components/common/PendingChangeBanner.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { formatTime } from '@/i18n/format'
import { notifyError } from '@/lib/notify'
import { useSessionStore } from '@/stores/session'
import { MOVED_PATH, addressOn, awaitRestart, moveFragment, parsePort, throughTunnel } from './panelMove'

// The panel's port. Moving it restarts the panel on the new port only; the
// page then opens the new address, which must confirm the move within two
// minutes, or the panel goes back to the old port by itself (a cloud
// provider's security group may block the new one). "Random" asks the
// server for a free port clear of other services' ports.
const { t } = useI18n()
const session = useSessionStore()
const canManage = computed(() => session.can('settings.manage'))

const status = ref<PanelPortStatus | null>(null)
const loadError = ref<unknown>(null)
const port = ref('')
const error = ref('')
/** A random port is being fetched. */
const drawing = ref(false)
/** The move was made: this page goes to the new address. */
const moving = ref<{ port: number; old: number; url: string; expires: number } | null>(null)

async function load() {
  loadError.value = null
  try {
    status.value = await fetchPanelPort()
  } catch (err) {
    loadError.value = err
  }
}

onMounted(load)

const editable = computed(() => canManage.value && !!status.value && !status.value.pending && !moving.value)
/** The address this page reached the panel at. */
const here = window.location.origin
/** A move that went back to the old port in the last half hour. */
const rolledBack = computed(() => {
  const last = status.value?.lastRollback
  return last && serverNow() / 1000 - last.at < 30 * 60 ? last : null
})

async function drawPort() {
  drawing.value = true
  try {
    port.value = String(await randomPanelPort())
    error.value = ''
  } catch (err) {
    notifyError(err)
  } finally {
    drawing.value = false
  }
}

function validate(): number | null {
  const target = parsePort(port.value, PANEL_PORT_MIN)
  if (target === null) {
    error.value = t('settings.panelPort.invalid', { min: PANEL_PORT_MIN })
    return null
  }
  if (target === status.value?.port) {
    error.value = t('settings.panelPort.samePort', { port: target })
    return null
  }
  error.value = ''
  return target
}

async function start(target: number) {
  // Step-up protected: the client asks for the password and retries.
  const move = await movePanel(target)
  const fragment = moveFragment({ id: move.pending.id, token: move.token, oldPort: move.pending.oldPort })
  const url = addressOn(target, MOVED_PATH, `#${fragment}`)
  moving.value = { port: target, old: move.pending.oldPort, url, expires: move.pending.expires }
  // The server restarts on the new port right after answering.
  void awaitRestart().then(() => window.location.assign(url))
}

function submit() {
  const target = validate()
  if (target === null || !status.value) return
  const old = status.value.port
  const address = addressOn(target)
  const minutes = Math.round(PANEL_MOVE_SECONDS / 60)
  let description = t('settings.panelPort.confirmText', { port: target, old, minutes })
  if (throughTunnel()) description += ` ${t('settings.panelPort.confirmTunnel', { port: target })}`
  void confirmAction({
    title: t('settings.panelPort.confirmTitle', { port: target }),
    description,
    detail: address,
    confirmLabel: t('settings.panelPort.submit'),
    destructive: true,
    run: () => start(target),
  })
}
</script>

<template>
  <form novalidate @submit.prevent="submit">
    <Card :title="t('settings.panelPort.title')" :description="t('settings.panelPort.intro')" :level="3">
      <ErrorState v-if="loadError" :error="loadError" compact @retry="load" />
      <div v-else-if="!status" class="flex flex-col gap-2" role="status">
        <span class="sr-only">{{ t('common.state.loading') }}</span>
        <Skeleton class="h-4 w-48" />
        <Skeleton class="h-9 w-64 max-w-full" />
      </div>
      <div v-else class="flex flex-col gap-5">
        <PendingChangeBanner
          v-if="moving"
          :title="t('settings.panelPort.movingTitle', { port: moving.port })"
          :steps="[t('settings.panelPort.step.moved'), t('settings.panelPort.step.open'), t('settings.panelPort.step.kept')]"
          :current="1"
          :countdown="t('settings.panelPort.movingUntil', { time: formatTime(moving.expires), old: moving.old })"
          :time-left="null"
        >
          <template #description>{{ t('settings.panelPort.movingText', { port: moving.port }) }}</template>
          <template #actions>
            <Button as="a" :href="moving.url" variant="outline" size="sm" class="max-md:h-11">
              <ExternalLink aria-hidden="true" />
              {{ t('settings.panelPort.openNow') }}
            </Button>
          </template>
        </PendingChangeBanner>

        <p class="m-0 text-detail">
          {{ t('settings.panelPort.current', { port: status.port }) }}
          <span class="font-mono text-muted-foreground [overflow-wrap:anywhere]" dir="ltr">{{ here }}</span>
        </p>
        <Notice v-if="status.pending && !moving" tone="info">
          {{
            t('settings.panelPort.pending', {
              port: status.pending.newPort,
              old: status.pending.oldPort,
              time: formatTime(status.pending.expires),
            })
          }}
        </Notice>
        <Notice v-else-if="rolledBack" tone="warning">
          {{ t('settings.panelPort.rolledBack', { port: rolledBack.newPort, old: rolledBack.oldPort }) }}
        </Notice>

        <FormField
          v-if="canManage"
          id="panel-port"
          :label="t('settings.panelPort.new')"
          :hint="t('settings.panelPort.randomHint', { min: PANEL_RANDOM_MIN, max: PANEL_RANDOM_MAX })"
          :error="error"
        >
          <template #default="field">
            <div class="flex flex-wrap items-center gap-2">
              <Input
                v-bind="field"
                v-model="port"
                inputmode="numeric"
                autocomplete="off"
                class="w-40 font-mono"
                :placeholder="String(PANEL_RANDOM_MIN + 1234)"
                :disabled="!editable"
              />
              <Button
                type="button"
                variant="outline"
                class="max-md:h-11"
                :title="t('settings.panelPort.randomLabel')"
                :disabled="!editable || drawing"
                @click="drawPort"
              >
                <LoaderCircle v-if="drawing" class="animate-spin" aria-hidden="true" />
                <Dices v-else aria-hidden="true" />
                {{ t('settings.panelPort.random') }}
              </Button>
            </div>
          </template>
        </FormField>
        <p v-if="canManage" class="m-0 text-detail text-muted-foreground">{{ t('settings.panelPort.securityGroup') }}</p>
      </div>
      <template v-if="canManage && status" #footer>
        <Button type="submit" class="ms-auto max-md:h-11" :disabled="!editable">
          <LoaderCircle v-if="moving" class="animate-spin" aria-hidden="true" />
          <ArrowRightLeft v-else aria-hidden="true" />
          {{ t('settings.panelPort.submit') }}
        </Button>
      </template>
    </Card>
  </form>
</template>
