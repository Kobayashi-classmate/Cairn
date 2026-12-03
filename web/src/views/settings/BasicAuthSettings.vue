<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { KeyRound, LockKeyhole, LockKeyholeOpen } from '@lucide/vue'
import { deleteBasicAuth, fetchBasicAuth, type BasicAuthSettings } from '@/api/settings'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { notifySuccess } from '@/lib/notify'
import BasicAuthSheet from './BasicAuthSheet.vue'
import SettingRow from './SettingRow.vue'
import SettingRows from './SettingRows.vue'

// HTTP Basic Auth in front of the panel (administrators only): behind the
// entry address, browsers are asked for a user name and password of its
// own before the panel's sign-in page. Turned on and changed in a form
// sheet, turned off after a confirmation; each change re-authenticates.
// The browser that made the change stays in; the others are asked.
const { t } = useI18n()

const state = ref<BasicAuthSettings | null>(null)
const loadError = ref<unknown>(null)
const sheetOpen = ref(false)

async function load() {
  loadError.value = null
  try {
    state.value = await fetchBasicAuth()
  } catch (err) {
    loadError.value = err
  }
}

onMounted(load)

function askOff() {
  void confirmAction({
    title: t('settings.basicAuth.offTitle'),
    description: t('settings.basicAuth.offDescription'),
    confirmLabel: t('settings.basicAuth.turnOff'),
    destructive: true,
    run: async () => {
      state.value = await deleteBasicAuth()
      notifySuccess(t('settings.basicAuth.turnedOff'))
    },
  })
}
</script>

<template>
  <Card :title="t('settings.basicAuth.title')" :description="t('settings.basicAuth.description')" :level="3" flush>
    <ErrorState v-if="loadError" :error="loadError" compact @retry="load" />
    <div v-else-if="state === null" class="flex flex-col gap-2 px-4 py-4 md:px-[18px]" role="status">
      <span class="sr-only">{{ t('common.state.loading') }}</span>
      <Skeleton class="h-4 w-48" />
      <Skeleton class="h-4 w-72 max-w-full" />
    </div>
    <SettingRows v-else>
      <SettingRow :title="t('settings.basicAuth.state')" :level="4">
        <template #badge>
          <StatusPill :tone="state.enabled ? 'success' : 'neutral'" dot>
            {{ state.enabled ? t('common.status.on') : t('common.status.off') }}
          </StatusPill>
        </template>
        <template #description>
          <template v-if="state.enabled">{{ t('settings.basicAuth.onText', { username: state.username }) }}</template>
          <template v-else>{{ t('settings.basicAuth.offText') }}</template>
        </template>
        <Button v-if="!state.enabled" class="max-md:h-11" @click="sheetOpen = true">
          <LockKeyhole aria-hidden="true" />
          {{ t('settings.basicAuth.turnOn') }}
        </Button>
        <template v-else>
          <Button variant="outline" class="max-md:h-11" @click="sheetOpen = true">
            <KeyRound aria-hidden="true" />
            {{ t('settings.basicAuth.change') }}
          </Button>
          <Button variant="outline" class="text-destructive hover:text-destructive max-md:h-11" @click="askOff">
            <LockKeyholeOpen aria-hidden="true" />
            {{ t('settings.basicAuth.turnOff') }}
          </Button>
        </template>
      </SettingRow>
    </SettingRows>
  </Card>
  <BasicAuthSheet v-model:open="sheetOpen" :username="state?.username ?? ''" @saved="state = $event" />
</template>
