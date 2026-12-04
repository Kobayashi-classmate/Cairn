<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { ChevronDown, CircleAlert, CircleCheck, CircleHelp, RefreshCw, TriangleAlert } from '@lucide/vue'
import { fetchCheckup } from '@/api/settings'
import Card from '@/components/common/Card.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { useNavRoutes } from '@/composables/useNavRoutes'
import {
  findingText,
  findingTitle,
  sortFindings,
  summarize,
  type CheckupFinding,
  type CheckupTexts,
} from '@/settings/checkup'

// The outward security check-up at the top of settings › Security: each
// finding with its status and a link to where it is dealt with; the ones
// in order folded into a count. Nothing is changed from here. Findings the
// signed-in user may not read are "unknown".
const { t, te } = useI18n()
const navRoutes = useNavRoutes()

const findings = ref<CheckupFinding[] | null>(null)
const error = ref<unknown>(null)
const loading = ref(false)
const showOk = ref(false)

async function load(fresh = false) {
  loading.value = true
  error.value = null
  try {
    findings.value = sortFindings(await fetchCheckup(fresh))
  } catch (err) {
    error.value = err
  } finally {
    loading.value = false
  }
}

onMounted(() => load())

const texts: CheckupTexts = {
  t: (key, params, plural) => (plural === undefined ? t(key, params ?? {}) : t(key, params ?? {}, plural)),
  te: (key) => te(key),
}

const summary = computed(() => summarize(findings.value ?? []))
const open = computed(() => (findings.value ?? []).filter((f) => f.status !== 'ok'))
const inOrder = computed(() => (findings.value ?? []).filter((f) => f.status === 'ok'))

/** Routes of the settings pages are always there; others only when their module is on and may be opened. */
function target(f: CheckupFinding) {
  const to = f.action?.kind === 'route' ? f.action.to : ''
  if (!to) return null
  if (to.startsWith('settings-') || navRoutes.value.has(to)) return { name: to }
  return null
}

const ICONS = { ok: CircleCheck, warn: TriangleAlert, bad: CircleAlert, unknown: CircleHelp } as const
const ICON_CLASS = { ok: 'text-success', warn: 'text-warning', bad: 'text-destructive', unknown: 'text-muted-foreground' } as const
</script>

<template>
  <Card id="security-checkup" :title="t('settings.checkup.title')" :description="t('settings.checkup.description')" flush>
    <template #actions>
      <Button variant="outline" size="sm" class="max-md:h-11" :disabled="loading" @click="load(true)">
        <RefreshCw aria-hidden="true" :class="loading && 'animate-spin'" />
        {{ t('settings.checkup.refresh') }}
      </Button>
    </template>
    <ErrorState v-if="error" :error="error" class="m-4" @retry="load(true)" />
    <div v-else-if="findings === null" class="flex flex-col gap-2 p-4 md:px-[18px]" role="status">
      <Skeleton v-for="n in 3" :key="n" class="h-6 w-full" />
    </div>
    <template v-else>
      <p class="m-0 border-b px-4 py-3 text-detail md:px-[18px]" data-testid="checkup-summary">
        {{
          summary.attention > 0
            ? t('settings.checkup.attention', { count: summary.attention }, summary.attention)
            : t('settings.checkup.allGood')
        }}
      </p>
      <ul class="m-0 list-none p-0">
        <li
          v-for="f in open"
          :key="f.id"
          class="flex items-start gap-3 border-b px-4 py-3 last:border-b-0 md:px-[18px]"
          :data-finding="f.id"
          :data-status="f.status"
        >
          <component :is="ICONS[f.status]" class="mt-0.5 size-4 shrink-0" :class="ICON_CLASS[f.status]" aria-hidden="true" />
          <div class="flex min-w-0 flex-1 flex-col gap-0.5">
            <span class="text-detail font-medium">
              {{ findingTitle(texts, f) }}
              <span class="sr-only">({{ t(`settings.checkup.status.${f.status}`) }})</span>
            </span>
            <span class="text-detail text-muted-foreground">{{ findingText(texts, f) }}</span>
          </div>
          <Button v-if="target(f)" as-child variant="outline" size="sm" class="shrink-0 max-md:h-11">
            <RouterLink :to="target(f)!">{{ t('settings.checkup.open') }}</RouterLink>
          </Button>
        </li>
      </ul>
      <div v-if="inOrder.length > 0" class="border-t px-4 py-2 md:px-[18px]">
        <button
          type="button"
          class="flex items-center gap-1.5 rounded-sm py-1 text-detail text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50"
          :aria-expanded="showOk"
          aria-controls="security-checkup-ok"
          @click="showOk = !showOk"
        >
          <CircleCheck class="size-4 text-success" aria-hidden="true" />
          {{ t('settings.checkup.okCount', { count: inOrder.length }, inOrder.length) }}
          <ChevronDown class="size-4 transition-transform" :class="showOk && 'rotate-180'" aria-hidden="true" />
        </button>
        <ul v-show="showOk" id="security-checkup-ok" class="m-0 list-none p-0">
          <li v-for="f in inOrder" :key="f.id" class="flex items-start gap-3 py-2" :data-finding="f.id" data-status="ok">
            <CircleCheck class="mt-0.5 size-4 shrink-0 text-success" aria-hidden="true" />
            <div class="flex min-w-0 flex-col gap-0.5">
              <span class="text-detail font-medium">{{ findingTitle(texts, f) }}</span>
              <span class="text-detail text-muted-foreground">{{ findingText(texts, f) }}</span>
            </div>
          </li>
        </ul>
      </div>
    </template>
  </Card>
</template>
