<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Copy } from '@lucide/vue'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { copyText } from '@/lib/notify'
import { entryUrl } from '@/settings/entry'

// The wizard's reminder to keep the panel's address: after the setup the
// address bar shows only the server's address, while the panel answers
// only browsers that opened the secret entry address first. A page cannot
// bookmark itself, so the address is shown in full with a copy button,
// with how long this browser keeps access, and the wizard goes on only once
// "I have saved the panel address" is ticked.
const props = defineProps<{
  /** The entry path (not empty). */
  entry: string
  /** Hours this browser keeps access once it opened the address. */
  hours: number
}>()

const saved = defineModel<boolean>('saved', { required: true })

const { t } = useI18n()
const address = computed(() => entryUrl(props.entry))
</script>

<template>
  <section class="rounded-lg border border-border p-4" aria-labelledby="wizard-address-title">
    <h3 id="wizard-address-title" class="m-0 mb-2 text-section">{{ t('wizard.address.title') }}</h3>
    <p class="m-0 mb-3">{{ t('wizard.address.why') }}</p>
    <div class="mb-3 flex flex-wrap items-center gap-2">
      <code
        class="min-w-0 rounded-md bg-muted px-3 py-2 font-mono text-[12.5px] [overflow-wrap:anywhere] select-all"
        dir="ltr"
      >{{ address }}</code>
      <Button type="button" variant="outline" size="sm" class="max-md:h-11" @click="copyText(address)">
        <Copy aria-hidden="true" />
        {{ t('settings.entry.copy') }}
      </Button>
    </div>
    <p class="m-0 text-detail text-muted-foreground">{{ t('wizard.address.hours', { hours: props.hours }, props.hours) }}</p>
    <p class="m-0 mb-3 text-detail text-muted-foreground">{{ t('wizard.address.lost') }}</p>
    <label class="flex cursor-pointer items-start gap-2.5 text-detail font-medium">
      <Checkbox
        :model-value="saved"
        class="mt-0.5"
        @update:model-value="(value: boolean | 'indeterminate') => (saved = value === true)"
      />
      <span>{{ t('wizard.address.saved') }}</span>
    </label>
  </section>
</template>
