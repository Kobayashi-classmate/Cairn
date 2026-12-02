<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { LoaderCircle, RotateCcw, Upload } from '@lucide/vue'
import type { ServerCardFields } from '@/api/session'
import { fetchBranding, resetLogo, saveBranding, uploadLogo, type BrandingSettings } from '@/api/settings'
import Card from '@/components/common/Card.vue'
import CairnLogo from '@/components/common/CairnLogo.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { confirmAction } from '@/composables/useConfirmDialog'
import { errorText, validationMessage } from '@/i18n/errors'
import { formatBytes } from '@/i18n/format'
import { notifyError, notifyErrorText, notifySuccess } from '@/lib/notify'
import {
  brandingFromSettings,
  LOGO_ACCEPT,
  LOGO_MAX_BYTES,
  LOGO_MAX_SIDE,
  TITLE_MAX,
  titleRule,
} from '@/settings/branding'
import { useSessionStore } from '@/stores/session'
import SettingRow from './SettingRow.vue'
import SettingRows from './SettingRows.vue'

// How the panel names and shows itself, for everyone and on the sign-in
// page too: the sidebar title, the browser tab's title (empty: the sidebar
// title), the logo (also the tab's icon) and what the server card at the
// top of the sidebar shows. Administrators change it; every change saves
// at once and applies to this page straight away (other browsers on their
// next load).
const { t } = useI18n()
const session = useSessionStore()

const canManage = computed(() => session.can('settings.manage'))

const settings = ref<BrandingSettings | null>(null)
const loadError = ref<unknown>(null)
const title = ref('')
const tabTitle = ref('')
const titleError = ref<string | null>(null)
const tabTitleError = ref<string | null>(null)
const saving = ref<'title' | 'tabTitle' | null>(null)
const savingCard = ref(false)
const uploading = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)

async function load() {
  loadError.value = null
  try {
    const loaded = await fetchBranding()
    apply(loaded)
    title.value = loaded.title
    tabTitle.value = loaded.tabTitle
  } catch (err) {
    loadError.value = err
  }
}

onMounted(load)

/**
 * Shows the branding as stored, here and in the page around it. The title
 * fields keep what is typed in them until it is saved.
 */
function apply(next: BrandingSettings) {
  settings.value = next
  session.setBranding(brandingFromSettings(next))
}

/** What the tab shows while its own title is empty. */
const tabPlaceholder = computed(() => settings.value?.title || settings.value?.defaultTitle || '')

async function saveTitle(field: 'title' | 'tabTitle') {
  const input = field === 'title' ? title : tabTitle
  const value = input.value.trim()
  const rule = titleRule(value)
  const message = rule ? validationMessage(field, rule, { max: TITLE_MAX }) : null
  if (field === 'title') titleError.value = message
  else tabTitleError.value = message
  if (rule || saving.value || !settings.value) return
  if (value === settings.value[field]) {
    input.value = value
    return
  }
  saving.value = field
  try {
    const next = await saveBranding(field === 'title' ? { title: value } : { tabTitle: value })
    apply(next)
    input.value = next[field]
    notifySuccess(t('settings.branding.saved'))
  } catch (err) {
    notifyError(err)
  } finally {
    saving.value = null
  }
}

const CARD_FIELDS: readonly (keyof ServerCardFields)[] = ['hostname', 'address', 'os']

async function toggleCard(field: keyof ServerCardFields, value: boolean) {
  const current = settings.value
  if (!canManage.value || !current || savingCard.value || current.card[field] === value) return
  savingCard.value = true
  try {
    apply(await saveBranding({ card: { ...current.card, [field]: value } }))
    notifySuccess(t('settings.branding.saved'))
  } catch (err) {
    notifyError(err)
  } finally {
    savingCard.value = false
  }
}

function chooseLogo() {
  fileInput.value?.click()
}

async function onLogoChosen(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  // The same file can be chosen again after a failure.
  input.value = ''
  if (!file) return
  if (file.size > LOGO_MAX_BYTES) {
    notifyErrorText(errorText('panel.logo_too_large', { maxBytes: LOGO_MAX_BYTES }) ?? t('errors.unknown'))
    return
  }
  uploading.value = true
  try {
    apply(await uploadLogo(file))
    notifySuccess(t('settings.branding.logoSaved'))
  } catch (err) {
    notifyError(err)
  } finally {
    uploading.value = false
  }
}

function resetToDefaultLogo() {
  void confirmAction({
    title: t('settings.branding.resetTitle'),
    description: t('settings.branding.resetText'),
    confirmLabel: t('settings.branding.resetConfirm'),
    run: async () => {
      apply(await resetLogo())
      notifySuccess(t('settings.branding.logoReset'))
    },
  })
}

const logoDetails = computed(() => {
  const logo = settings.value?.logo
  if (!logo) return t('settings.branding.logoDefault')
  return t('settings.branding.logoDetails', {
    type: logo.type === 'image/png' ? 'PNG' : 'JPEG',
    width: logo.width,
    height: logo.height,
    size: formatBytes(logo.size),
  })
})
</script>

<template>
  <Card :title="t('settings.branding.title')" :description="t('settings.branding.description')" :level="3" flush>
    <ErrorState v-if="loadError" :error="loadError" compact @retry="load" />
    <div v-else-if="!settings" class="flex flex-col gap-2 px-4 py-4 md:px-[18px]" role="status">
      <span class="sr-only">{{ t('common.state.loading') }}</span>
      <Skeleton class="h-4 w-48" />
      <Skeleton class="h-4 w-72 max-w-full" />
    </div>
    <SettingRows v-else>
      <SettingRow :title="t('settings.branding.sidebarTitle')" label-for="brand-title" :level="4">
        <template #description>
          <span id="brand-title-hint">{{ t('settings.branding.sidebarTitleHint', { name: settings.defaultTitle }) }}</span>
          <span v-if="titleError" id="brand-title-error" class="mt-1 block text-xs font-medium text-destructive">{{ titleError }}</span>
        </template>
        <form class="flex flex-wrap items-center gap-2" novalidate @submit.prevent="saveTitle('title')">
          <Input
            id="brand-title"
            v-model="title"
            :maxlength="TITLE_MAX"
            :placeholder="settings.defaultTitle"
            :disabled="!canManage || saving !== null"
            autocomplete="off"
            dir="auto"
            class="w-full @lg:w-60"
            :aria-invalid="titleError ? true : undefined"
            :aria-describedby="titleError ? 'brand-title-error brand-title-hint' : 'brand-title-hint'"
          />
          <Button
            v-if="canManage"
            type="submit"
            variant="outline"
            size="sm"
            class="max-md:h-11"
            :disabled="saving !== null || title.trim() === settings.title"
          >
            <LoaderCircle v-if="saving === 'title'" class="animate-spin" aria-hidden="true" />
            {{ t('settings.branding.saveTitle') }}
          </Button>
        </form>
      </SettingRow>
      <SettingRow :title="t('settings.branding.tabTitle')" label-for="brand-tab-title" :level="4">
        <template #description>
          <span id="brand-tab-title-hint">{{ t('settings.branding.tabTitleHint') }}</span>
          <span v-if="tabTitleError" id="brand-tab-title-error" class="mt-1 block text-xs font-medium text-destructive">{{ tabTitleError }}</span>
        </template>
        <form class="flex flex-wrap items-center gap-2" novalidate @submit.prevent="saveTitle('tabTitle')">
          <Input
            id="brand-tab-title"
            v-model="tabTitle"
            :maxlength="TITLE_MAX"
            :placeholder="tabPlaceholder"
            :disabled="!canManage || saving !== null"
            autocomplete="off"
            dir="auto"
            class="w-full @lg:w-60"
            :aria-invalid="tabTitleError ? true : undefined"
            :aria-describedby="tabTitleError ? 'brand-tab-title-error brand-tab-title-hint' : 'brand-tab-title-hint'"
          />
          <Button
            v-if="canManage"
            type="submit"
            variant="outline"
            size="sm"
            class="max-md:h-11"
            :disabled="saving !== null || tabTitle.trim() === settings.tabTitle"
          >
            <LoaderCircle v-if="saving === 'tabTitle'" class="animate-spin" aria-hidden="true" />
            {{ t('settings.branding.saveTabTitle') }}
          </Button>
        </form>
      </SettingRow>
      <SettingRow :title="t('settings.branding.logo')" :level="4">
        <template #description>
          <span class="block">{{ logoDetails }}</span>
          <span class="mt-0.5 block">
            {{ t('settings.branding.logoHint', { size: formatBytes(LOGO_MAX_BYTES), side: LOGO_MAX_SIDE }) }}
          </span>
        </template>
        <span class="inline-flex size-10 shrink-0 items-center justify-center rounded-md border bg-background">
          <img
            v-if="settings.logo"
            :src="settings.logo.url"
            :alt="t('settings.branding.logoPreview')"
            class="size-8 object-contain"
          />
          <CairnLogo v-else class="size-8" />
        </span>
        <template v-if="canManage">
          <input ref="fileInput" type="file" :accept="LOGO_ACCEPT" class="hidden" @change="onLogoChosen" />
          <Button type="button" variant="outline" size="sm" class="max-md:h-11" :disabled="uploading" @click="chooseLogo">
            <LoaderCircle v-if="uploading" class="animate-spin" aria-hidden="true" />
            <Upload v-else aria-hidden="true" />
            {{ t('settings.branding.upload') }}
          </Button>
          <Button
            v-if="settings.logo"
            type="button"
            variant="outline"
            size="sm"
            class="max-md:h-11"
            :disabled="uploading"
            @click="resetToDefaultLogo"
          >
            <RotateCcw aria-hidden="true" />
            {{ t('settings.branding.useDefault') }}
          </Button>
        </template>
      </SettingRow>
      <div class="flex flex-col gap-3 px-4 py-4 md:px-[18px]">
        <div class="flex flex-col gap-0.5">
          <h4 id="brand-card-title" class="m-0 text-sm font-semibold">{{ t('settings.branding.card') }}</h4>
          <p class="m-0 text-detail text-muted-foreground">{{ t('settings.branding.cardHint') }}</p>
        </div>
        <div role="group" aria-labelledby="brand-card-title" class="flex flex-col gap-3">
          <SwitchField
            v-for="field in CARD_FIELDS"
            :id="`brand-card-${field}`"
            :key="field"
            :model-value="settings.card[field]"
            :label="t(`settings.branding.cardField.${field}`)"
            :hint="field === 'address' ? t('settings.branding.cardAddressHint') : undefined"
            :disabled="!canManage || savingCard"
            @update:model-value="toggleCard(field, $event)"
          />
        </div>
      </div>
    </SettingRows>
  </Card>
</template>
