<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { jobFromQuery, withJobLog, type JobSection } from '@/jobs/logRoute'

// A link that opens a task's drawer over the current page (?job=<id>), on
// its output or its overview, without leaving the page; Back closes it. A
// task drawer that is already open shows the new task instead (the
// history entry is replaced). Attributes (class) go to the link.
defineOptions({ inheritAttrs: false })

const props = defineProps<{
  /** The task's id. */
  job: string
  /** The sub-item to open; the first one (overview) when left out. */
  section?: JobSection
}>()

const route = useRoute()
const to = computed(() => ({ query: withJobLog(route.query, props.job, props.section) }))
const replace = computed(() => jobFromQuery(route.query) !== null)
</script>

<template>
  <!-- custom: a link to the same page is not "the current page" for screen readers. -->
  <RouterLink v-slot="{ href, navigate }" :to="to" :replace="replace" custom>
    <a v-bind="$attrs" :href="href" @click="navigate"><slot /></a>
  </RouterLink>
</template>
