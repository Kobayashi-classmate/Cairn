<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { LogOut, ShieldCheck } from '@lucide/vue'
import { serverNow } from '@/api/client'
import Notice from '@/components/common/Notice.vue'
import TotpEnrollment from '@/components/TotpEnrollment.vue'
import { Button } from '@/components/ui/button'
import { graceDaysLeft } from '@/auth/secondFactor'
import { formatFullDateTime } from '@/i18n/format'
import AuthLayout from '@/layouts/AuthLayout.vue'
import { homeLocation } from '@/layouts/navigation'
import { notifyError } from '@/lib/notify'
import { useSessionStore } from '@/stores/session'

// Where an account the panel requires two-step verification of sets it
// up (security.require_2fa). Once its grace period is over, the router
// keeps it here: setting it up, its language and colour scheme, and
// signing out are all that is open to it. Within the grace period it can
// come here from the banner, and leave.
const { t } = useI18n()
const router = useRouter()
const session = useSessionStore()

const enrolling = ref(false)
const retrying = ref(false)

/** Reads the account's standing again after it could not be read. */
async function retry() {
  retrying.value = true
  try {
    await session.refreshSession()
    if (!session.secondFactor.required) await router.replace(homeLocation(router))
  } catch (err) {
    notifyError(err)
  } finally {
    retrying.value = false
  }
}
const blocked = computed(() => session.secondFactor.blocked)
const daysLeft = computed(() => graceDaysLeft(session.secondFactor, Math.floor(serverNow() / 1000)))
const deadline = computed(() => formatFullDateTime(session.secondFactor.deadline))

async function done() {
  enrolling.value = false
  try {
    await session.refreshSession()
  } catch {
    // The store already knows two-step verification is on.
  }
  await router.replace(homeLocation(router))
}

async function signOut() {
  try {
    await session.signOut()
    await router.replace({ name: 'login' })
  } catch (err) {
    notifyError(err)
  }
}

async function later() {
  await router.replace(homeLocation(router))
}
</script>

<template>
  <AuthLayout :title="t('auth.secondFactor.title')">
    <p class="m-0 text-detail">{{ t('auth.secondFactor.intro') }}</p>
    <Notice v-if="session.secondFactorStale" tone="destructive">
      {{ t('auth.secondFactor.stale') }}
      <template #action>
        <button
          type="button"
          class="rounded-sm whitespace-nowrap underline-offset-2 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/50"
          :disabled="retrying"
          @click="retry"
        >
          {{ t('auth.secondFactor.retry') }}
        </button>
      </template>
    </Notice>
    <Notice v-else-if="blocked" tone="warning">{{ t('auth.secondFactor.blocked') }}</Notice>
    <Notice v-else tone="info">
      {{ t('auth.secondFactor.grace', { count: daysLeft, deadline }, daysLeft) }}
    </Notice>
    <TotpEnrollment v-if="enrolling" @done="done" @cancel="enrolling = false" />
    <div v-else class="flex flex-col gap-2">
      <Button class="w-full max-md:h-11" @click="enrolling = true">
        <ShieldCheck aria-hidden="true" />
        {{ t('settings.security.enable') }}
      </Button>
      <Button v-if="!blocked" variant="outline" class="w-full max-md:h-11" @click="later">
        {{ t('auth.secondFactor.later') }}
      </Button>
      <Button variant="ghost" class="w-full max-md:h-11" @click="signOut">
        <LogOut aria-hidden="true" />
        {{ t('auth.secondFactor.signOut') }}
      </Button>
    </div>
  </AuthLayout>
</template>
