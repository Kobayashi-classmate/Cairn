<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { RefreshCw } from '@lucide/vue'
import { isAbortError } from '@/api/client'
import { fetchContainerProcesses, type DockerContainerTop } from '@/api/docker-containers'
import ErrorState from '@/components/common/ErrorState.vue'
import Notice from '@/components/common/Notice.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'

// A running container's processes as ps shows them, read again on demand.
const props = defineProps<{ id: string; running: boolean }>()

const { t } = useI18n()
const top = ref<DockerContainerTop | null>(null)
const loadError = ref<unknown>(null)
const loading = ref(false)

async function load(): Promise<void> {
  if (!props.running) return
  loading.value = true
  try {
    top.value = await fetchContainerProcesses(props.id)
    loadError.value = null
  } catch (err) {
    if (!isAbortError(err)) loadError.value = err
  } finally {
    loading.value = false
  }
}
onMounted(load)
</script>

<template>
  <Notice v-if="!running" tone="info">{{ t('docker.containers.processes.notRunning') }}</Notice>
  <ErrorState v-else-if="loadError && !top" :error="loadError" @retry="load" />
  <Skeleton v-else-if="!top" class="h-40 w-full rounded-lg" />
  <template v-else>
    <div class="flex items-center gap-2">
      <span class="text-detail text-muted-foreground" role="status">{{ t('docker.containers.processes.count', { count: top.processes.length }, top.processes.length) }}</span>
      <Button variant="outline" size="sm" class="ms-auto max-md:h-11" :disabled="loading" @click="load">
        <RefreshCw :class="loading && 'animate-spin'" aria-hidden="true" />
        {{ t('common.action.refresh') }}
      </Button>
    </div>
    <div class="overflow-x-auto rounded-md border bg-card">
      <table class="w-full min-w-[640px] border-collapse font-mono text-xs" dir="ltr">
        <thead class="bg-muted/60 text-start">
          <tr>
            <th v-for="title in top.titles" :key="title" scope="col" class="px-3 py-2 text-start font-semibold whitespace-nowrap">{{ title }}</th>
          </tr>
        </thead>
        <tbody class="divide-y">
          <tr v-for="(process, index) in top.processes" :key="index">
            <td
              v-for="(cell, col) in process"
              :key="col"
              :class="col === process.length - 1 ? 'px-3 py-1.5 [overflow-wrap:anywhere]' : 'px-3 py-1.5 whitespace-nowrap'"
            >
              {{ cell }}
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </template>
</template>
