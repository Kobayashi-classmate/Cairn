<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import Notice from '@/components/common/Notice.vue'
import type { EngineState } from '@/docker/engine'

// A tab that needs the engine to answer, while it does not: why, and the
// way to the engine tab.
defineProps<{ state: EngineState }>()
const { t } = useI18n()
</script>

<template>
  <Notice :tone="state === 'failed' ? 'destructive' : 'warning'">
    {{ t(`docker.common.engineDown.${state === 'old' ? 'old' : 'notRunning'}`) }}
    <template #action>
      <RouterLink :to="{ name: 'docker', query: { tab: 'engine' } }" class="underline underline-offset-2 hover:no-underline">
        {{ t('docker.common.engineDown.open') }}
      </RouterLink>
    </template>
  </Notice>
</template>
