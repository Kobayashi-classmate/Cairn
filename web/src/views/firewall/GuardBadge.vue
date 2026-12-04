<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { GuardBan } from '@/api/guard'
import StatusPill from '@/components/common/StatusPill.vue'
import { useNow } from '@/composables/useNow'
import { formatFullDateTime } from '@/i18n/format'
import { banIsPermanent } from './guard'

// The mark of an address intrusion prevention blocks now, next to it in
// lists of sign-ins (useGuardBans).
const props = defineProps<{ ban: GuardBan }>()

const { t } = useI18n()
const now = useNow(60_000)

const title = computed(() =>
  banIsPermanent(props.ban, now.value) ? t('guard.blockedForGood') : t('guard.blockedTitle', { until: formatFullDateTime(props.ban.end) }),
)
/** Where it is blocked: SSH, the panel or every port. */
const where = computed(() => t(`guard.blockedWhere.${props.ban.set === 'ssh' || props.ban.set === 'panel' ? props.ban.set : 'all'}`))
</script>

<template>
  <StatusPill tone="destructive" :title="title" data-guard-blocked>{{ where }}</StatusPill>
</template>
