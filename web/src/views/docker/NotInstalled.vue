<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Container, LoaderCircle } from '@lucide/vue'
import EmptyState from '@/components/common/EmptyState.vue'
import { Button } from '@/components/ui/button'

// No engine on this server: what Docker brings, and the software install
// sheet for those who may install software.
defineProps<{ canInstall: boolean; busy: boolean }>()
const emit = defineEmits<{ install: [] }>()
const { t } = useI18n()
</script>

<template>
  <section class="rounded-lg border bg-card">
    <EmptyState :icon="Container" :title="t('docker.common.notInstalled.title')" :text="t('docker.common.notInstalled.text')">
      <template #actions>
        <Button v-if="canInstall" type="button" class="max-md:h-11" :disabled="busy" @click="emit('install')">
          <LoaderCircle v-if="busy" class="animate-spin" aria-hidden="true" />
          {{ busy ? t('docker.common.notInstalled.installing') : t('docker.common.notInstalled.install') }}
        </Button>
        <p v-else class="m-0 text-detail text-muted-foreground">{{ t('docker.common.notInstalled.noPermission') }}</p>
      </template>
    </EmptyState>
  </section>
</template>
