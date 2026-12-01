<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { FirewallPlan, FirewallRule } from '@/api/firewall'
import Notice from '@/components/common/Notice.vue'
import { protocolLabel } from '@/views/firewall/labels'
import { ownerLabel } from '@/views/firewall/owners'

// What turning the firewall on keeps open and closes, as the server worked
// it out (FirewallPlan): the first-run wizard shows it before doing it.
defineProps<{ plan: FirewallPlan }>()

const { t } = useI18n()

/** Whose rule it is: SSH, the panel, the websites, another feature, or its note. */
function purpose(rule: FirewallRule): string {
  if (rule.owner) return ownerLabel(rule.owner)
  return rule.note === 'web' ? t('wizard.firewall.web') : rule.note
}
</script>

<template>
  <div class="flex flex-col gap-3">
    <div>
      <h3 class="m-0 mb-1.5 text-detail font-semibold">{{ t('wizard.firewall.open') }}</h3>
      <ul class="m-0 flex list-none flex-col gap-1 p-0" :aria-label="t('wizard.firewall.open')">
        <li v-for="(rule, index) in plan.open" :key="`${rule.id}-${index}`" class="flex flex-wrap items-baseline gap-x-2 text-detail">
          <span class="font-mono" dir="ltr">{{ rule.ports.join(', ') }}</span>
          <span class="text-muted-foreground">{{ protocolLabel(rule.protocol) }}</span>
          <span v-if="purpose(rule)">· {{ purpose(rule) }}</span>
        </li>
      </ul>
    </div>
    <Notice v-if="plan.sshPorts.length === 0" tone="warning">{{ t('wizard.firewall.noSsh') }}</Notice>
    <Notice v-else-if="plan.sshUnread" tone="warning">{{ t('firewall.sshUnread') }}</Notice>
    <div>
      <h3 class="m-0 mb-1.5 text-detail font-semibold">{{ t('wizard.firewall.closing') }}</h3>
      <ul v-if="plan.closing.length" class="m-0 flex list-none flex-col gap-1 p-0" :aria-label="t('wizard.firewall.closing')">
        <li v-for="item in plan.closing" :key="`${item.protocol}-${item.port}`" class="flex flex-wrap items-baseline gap-x-2 text-detail">
          <span class="font-mono" dir="ltr">{{ item.port }}</span>
          <span class="text-muted-foreground">{{ protocolLabel(item.protocol) }}</span>
          <span v-if="item.process" class="font-mono">· {{ item.process }}</span>
        </li>
      </ul>
      <p v-else class="m-0 text-detail text-muted-foreground">{{ t('wizard.firewall.closingNone') }}</p>
    </div>
    <p v-if="plan.install.length" class="m-0 text-detail text-muted-foreground">
      {{ t('wizard.firewall.install', { packages: plan.install.join(', ') }) }}
    </p>
  </div>
</template>
