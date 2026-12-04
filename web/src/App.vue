<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, defineAsyncComponent, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterView, useRoute } from 'vue-router'
import { CircleAlert, KeyRound } from '@lucide/vue'
import { entryExpired, panelUnreachable } from '@/auth/entryGate'
import BrandLogo from '@/components/common/BrandLogo.vue'
import { Button } from '@/components/ui/button'
import { Toaster } from '@/components/ui/sonner'
import { TooltipProvider } from '@/components/ui/tooltip'
import { errorMessage } from '@/i18n/errors'
import { setFavicon } from '@/settings/branding'
import { useJobDockStore } from '@/stores/jobDock'
import { useSessionStore } from '@/stores/session'
import { useThemeStore } from '@/stores/theme'

// Only signed-in users can be asked to re-authenticate; keep it out of the entry chunk.
const StepUpDialog = defineAsyncComponent(() => import('@/components/StepUpDialog.vue'))
// A task's details and output open over any signed-in page (?job=<id>), the wizard included.
const JobDrawer = defineAsyncComponent(() => import('@/views/jobs/JobDrawer.vue'))

const { t } = useI18n()
const route = useRoute()
const session = useSessionStore()
const theme = useThemeStore()

// Toasts sit above the job dock (both live in the bottom right corner).
const dock = useJobDockStore()
const toastOffset = computed(() => (dock.height > 0 && !dock.aside ? { bottom: dock.height + 28, right: 16 } : undefined))
const toastMobileOffset = computed(() => (dock.height > 0 ? { bottom: dock.height + (dock.aside ? 96 : 28) } : undefined))

// The tab shows the panel's own title (settings › General); until the
// metadata has come, the one cairn-web wrote into the page, so that the
// tab does not show a default in between.
const servedTitle = document.title
watchEffect(() => {
  const app = session.meta ? session.branding.tabTitle : servedTitle
  const key = route.meta.titleKey
  document.title = key ? t('common.app.pageTitle', { page: t(key), app }) : app
})
// The tab icon follows the logo; cairn-web wrote the right one into the page.
watchEffect(() => {
  if (session.meta) setFavicon(document, session.branding.logo)
})

function reload() {
  window.location.reload()
}
</script>

<template>
  <TooltipProvider :delay-duration="300">
    <!-- The entry gate turned this page's requests away: nothing else works until the address is opened again. -->
    <main v-if="entryExpired" class="flex min-h-dvh items-center justify-center p-4">
      <div role="alert" class="flex max-w-md flex-col items-center gap-3 text-center">
        <KeyRound class="size-8 text-muted-foreground" aria-hidden="true" />
        <h1 class="m-0 text-title">{{ t('common.entryExpired.title') }}</h1>
        <p class="m-0">{{ t('common.entryExpired.text') }}</p>
        <p class="m-0 text-detail text-muted-foreground">{{ t('common.entryExpired.lost') }}</p>
      </div>
    </main>
    <!-- No answer for minutes: the entry access ran out ("close" style) or the panel is down; the page asks no more. -->
    <main v-else-if="panelUnreachable" class="flex min-h-dvh items-center justify-center p-4">
      <div role="alert" class="flex max-w-md flex-col items-center gap-3 text-center" data-panel-unreachable>
        <KeyRound class="size-8 text-muted-foreground" aria-hidden="true" />
        <h1 class="m-0 text-title">{{ t('common.unreachable.title') }}</h1>
        <p class="m-0">{{ t('common.unreachable.text') }}</p>
        <Button class="mt-2" @click="reload">{{ t('common.unreachable.reload') }}</Button>
      </div>
    </main>
    <main v-else-if="session.bootError" class="flex min-h-dvh items-center justify-center p-4">
      <div role="alert" class="flex max-w-md flex-col items-center gap-3 text-center">
        <CircleAlert class="size-8 text-destructive" aria-hidden="true" />
        <h1 class="m-0 text-title">{{ t('common.boot.failed') }}</h1>
        <p class="m-0 text-muted-foreground">{{ errorMessage(session.bootError) }}</p>
        <Button class="mt-2" @click="reload">{{ t('common.action.retry') }}</Button>
      </div>
    </main>
    <div
      v-else-if="!session.initialized"
      class="flex min-h-dvh items-center justify-center"
      role="status"
    >
      <BrandLogo class="size-9 animate-pulse" />
      <span class="sr-only">{{ t('common.boot.loading') }}</span>
    </div>
    <RouterView v-else />
    <JobDrawer v-if="session.isAuthenticated && !entryExpired && !panelUnreachable && route.meta.requiresAuth" />
    <StepUpDialog v-if="session.isAuthenticated && !entryExpired && !panelUnreachable" />
    <Toaster
      position="bottom-right"
      :theme="theme.resolved"
      :duration="3000"
      :offset="toastOffset"
      :mobile-offset="toastMobileOffset"
    />
  </TooltipProvider>
</template>
