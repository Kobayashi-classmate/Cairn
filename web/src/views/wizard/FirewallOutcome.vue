<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { LoaderCircle } from '@lucide/vue'
import Notice from '@/components/common/Notice.vue'
import type { WizardFirewallPhase } from './useWizardFirewall'

// How turning the firewall on goes while the wizard finishes: the job, the
// confirmation over a new connection with the time left, and how it ended.
defineProps<{ phase: WizardFirewallPhase; remaining: number; error: string }>()

const { t } = useI18n()
</script>

<template>
  <div v-if="phase === 'enabling' || phase === 'confirming'" class="flex items-center gap-2.5 text-muted-foreground" role="status">
    <LoaderCircle class="size-4 shrink-0 animate-spin" aria-hidden="true" />
    <span>{{ phase === 'enabling' ? t('wizard.firewall.enabling') : t('wizard.firewall.confirming', { seconds: remaining }) }}</span>
  </div>
  <Notice v-else-if="phase === 'on'" tone="success" role="status">{{ t('wizard.firewall.done') }}</Notice>
  <Notice v-else-if="phase === 'failed'" tone="destructive" role="alert">{{ t('wizard.firewall.failed', { error }) }}</Notice>
  <Notice v-else-if="phase === 'rolledBack'" tone="warning" role="alert">
    {{ error ? t('wizard.firewall.rolledBackWhy', { error }) : t('wizard.firewall.rolledBack') }}
  </Notice>
</template>
