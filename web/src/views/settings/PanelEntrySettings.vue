<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Copy, Eye, EyeOff, LoaderCircle } from '@lucide/vue'
import { fetchEntry, saveEntry, saveEntryHours } from '@/api/settings'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { validationMessage } from '@/i18n/errors'
import { copyText, notifyError, notifySuccess } from '@/lib/notify'
import {
  ENTRY_HOURS_MAX,
  ENTRY_HOURS_MIN,
  ENTRY_MAX,
  entryRule,
  entryUrl,
  maskedEntryUrl,
  parseEntryHours,
  randomEntry,
} from '@/settings/entry'
import SettingRow from './SettingRow.vue'
import SettingRows from './SettingRows.vue'

// The panel's secret entry address (administrators only): the panel
// answers only browsers that opened it first. Shown masked until asked
// for; a new one, random or typed, is saved after a confirmation that
// shows the whole address and asks whether it was kept, and after a
// re-authentication. The old address stops working at once, in every
// browser; this one moves to the new address. How many hours a browser
// keeps access once it opened the address is set here too (with a
// re-authentication); a shorter time applies to every browser at once.
const { t } = useI18n()

const entry = ref<string | null>(null)
const loadError = ref<unknown>(null)
const shown = ref(false)
const customOpen = ref(false)
const custom = ref('')
const customError = ref<string | null>(null)
/** The hours in force, and the field that changes them. */
const hours = ref(0)
const hoursText = ref('')
const hoursError = ref<string | null>(null)
const savingHours = ref(false)

async function load() {
  loadError.value = null
  try {
    const settings = await fetchEntry()
    entry.value = settings.entry
    hours.value = settings.hours
    hoursText.value = String(settings.hours)
  } catch (err) {
    loadError.value = err
  }
}

onMounted(load)

const address = computed(() => (entry.value ? entryUrl(entry.value) : ''))

async function change(next: string) {
  const url = entryUrl(next)
  await confirmAction({
    title: t('settings.entry.confirmTitle'),
    description: t('settings.entry.confirmDescription'),
    detail: url,
    confirmLabel: t('settings.entry.confirmLabel'),
    option: { label: t('settings.entry.confirmSaved'), required: true },
    run: async () => {
      await saveEntry(next)
      entry.value = next
      customOpen.value = false
      notifySuccess(t('settings.entry.changed'))
      // The answer gave this browser the new cookie: the new address
      // lets it in and leads on to the overview.
      window.location.assign(url)
    },
  })
}

function generate() {
  void change(randomEntry())
}

async function openCustom() {
  customOpen.value = true
  custom.value = ''
  customError.value = null
  await nextTick()
  document.getElementById('entry-custom')?.focus()
}

function closeCustom() {
  customOpen.value = false
  customError.value = null
}

function submitCustom() {
  const value = custom.value.trim()
  const rule = entryRule(value)
  customError.value = rule ? validationMessage('entry', rule) : null
  if (!rule) void change(value)
}

async function submitHours() {
  const value = parseEntryHours(hoursText.value)
  hoursError.value = value === null ? validationMessage('hours', 'range', { min: ENTRY_HOURS_MIN, max: ENTRY_HOURS_MAX }) : null
  if (value === null || value === hours.value || savingHours.value) return
  savingHours.value = true
  try {
    // Step-up protected: the client asks to re-authenticate and retries.
    hours.value = await saveEntryHours(value)
    hoursText.value = String(hours.value)
    notifySuccess(t('settings.entry.hoursSaved', { hours: hours.value }, hours.value))
  } catch (err) {
    notifyError(err)
  } finally {
    savingHours.value = false
  }
}
</script>

<template>
  <Card :title="t('settings.entry.title')" :description="t('settings.entry.description')" :level="3" flush>
    <ErrorState v-if="loadError" :error="loadError" compact @retry="load" />
    <div v-else-if="entry === null" class="flex flex-col gap-2 px-4 py-4 md:px-[18px]" role="status">
      <span class="sr-only">{{ t('common.state.loading') }}</span>
      <Skeleton class="h-4 w-48" />
      <Skeleton class="h-4 w-72 max-w-full" />
    </div>
    <template v-else>
      <SettingRows>
        <SettingRow :title="t('settings.entry.current')" :level="4">
          <template #description>
            <template v-if="!entry">{{ t('settings.entry.off') }}</template>
            <span v-else class="font-mono [overflow-wrap:anywhere]" dir="ltr">
              <template v-if="shown">{{ address }}</template>
              <template v-else>
                <!-- The bullets mean nothing read aloud. -->
                <span aria-hidden="true">{{ maskedEntryUrl() }}</span>
                <span class="sr-only">{{ t('settings.entry.masked') }}</span>
              </template>
            </span>
          </template>
          <template v-if="entry">
            <Button type="button" variant="outline" size="sm" class="max-md:h-11" :aria-pressed="shown" @click="shown = !shown">
              <EyeOff v-if="shown" aria-hidden="true" />
              <Eye v-else aria-hidden="true" />
              {{ shown ? t('settings.entry.hide') : t('settings.entry.show') }}
            </Button>
            <Button type="button" variant="outline" size="sm" class="max-md:h-11" @click="copyText(address)">
              <Copy aria-hidden="true" />
              {{ t('settings.entry.copy') }}
            </Button>
          </template>
        </SettingRow>
        <form v-if="customOpen" class="flex flex-col gap-2 px-4 py-4 md:px-[18px]" novalidate @submit.prevent="submitCustom">
          <label for="entry-custom" class="text-sm font-semibold">{{ t('settings.entry.customLabel') }}</label>
          <div class="flex flex-wrap items-start gap-2">
            <Input
              id="entry-custom"
              v-model="custom"
              :maxlength="ENTRY_MAX"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              dir="ltr"
              class="w-full font-mono @lg:w-72"
              :aria-invalid="customError ? true : undefined"
              :aria-describedby="customError ? 'entry-custom-error entry-custom-hint' : 'entry-custom-hint'"
            />
            <Button type="submit" class="max-md:h-11">{{ t('settings.entry.save') }}</Button>
            <Button type="button" variant="outline" class="max-md:h-11" @click="closeCustom">
              {{ t('common.action.cancel') }}
            </Button>
          </div>
          <p v-if="customError" id="entry-custom-error" class="m-0 text-xs font-medium text-destructive">{{ customError }}</p>
          <p id="entry-custom-hint" class="m-0 text-detail text-muted-foreground">{{ t('settings.entry.customHint') }}</p>
        </form>
        <SettingRow v-if="entry" :title="t('settings.entry.hoursTitle')" label-for="entry-hours" :level="4">
          <template #description>
            <span id="entry-hours-hint">{{ t('settings.entry.hoursDescription') }}</span>
            <span v-if="hoursError" id="entry-hours-error" class="mt-1 block text-xs font-medium text-destructive">{{ hoursError }}</span>
          </template>
          <form class="flex flex-wrap items-center gap-2" novalidate @submit.prevent="submitHours">
            <Input
              id="entry-hours"
              v-model="hoursText"
              inputmode="numeric"
              autocomplete="off"
              maxlength="4"
              class="w-20 tabular-nums"
              :disabled="savingHours"
              :aria-invalid="hoursError ? true : undefined"
              :aria-describedby="hoursError ? 'entry-hours-error entry-hours-hint' : 'entry-hours-hint'"
            />
            <span class="text-sm text-muted-foreground">{{ t('settings.entry.hoursUnit') }}</span>
            <Button type="submit" variant="outline" size="sm" class="max-md:h-11" :disabled="savingHours || hoursText.trim() === String(hours)">
              <LoaderCircle v-if="savingHours" class="animate-spin" aria-hidden="true" />
              {{ t('settings.entry.hoursSave') }}
            </Button>
          </form>
        </SettingRow>
      </SettingRows>
      <Notice v-if="!entry" tone="warning" class="mx-4 mt-1 md:mx-[18px]">{{ t('settings.entry.offWarning') }}</Notice>
      <div class="flex flex-wrap items-center justify-end gap-2 border-t px-4 py-3 md:px-[18px]">
        <Button v-if="!customOpen" type="button" variant="outline" class="max-md:h-11" @click="openCustom">
          {{ t('settings.entry.custom') }}
        </Button>
        <Button type="button" class="max-md:h-11" @click="generate">{{ t('settings.entry.generate') }}</Button>
      </div>
    </template>
  </Card>
</template>
