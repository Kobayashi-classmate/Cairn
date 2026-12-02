<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { ref, type HTMLAttributes } from 'vue'
import { cn } from '@/lib/utils'
import { useSessionStore } from '@/stores/session'
import CairnLogo from './CairnLogo.vue'

// The panel's logo where it shows itself: the one an administrator
// uploaded (settings › General), or the Cairn mark. Decorative like the
// mark: the panel's name is always written next to it or given as
// accessible text. An image that does not load gives way to the mark.
const props = defineProps<{ class?: HTMLAttributes['class'] }>()

const session = useSessionStore()
/** The address of a logo that did not load (a newer one is tried again). */
const failed = ref('')
</script>

<template>
  <img
    v-if="session.branding.logo && failed !== session.branding.logo"
    :src="session.branding.logo"
    alt=""
    aria-hidden="true"
    :class="cn('inline-block size-7 shrink-0 rounded-md object-contain', props.class)"
    @error="failed = session.branding.logo"
  />
  <CairnLogo v-else :class="props.class" />
</template>
