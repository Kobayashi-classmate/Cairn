<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ListChecks, LoaderCircle, X } from '@lucide/vue'
import { TabsContent, TabsList, TabsRoot, TabsTrigger, type StringOrNumber } from 'reka-ui'
import { Button } from '@/components/ui/button'
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { cn } from '@/lib/utils'
import { dialogClass, useDockClearance, type DialogSize } from './formDialog'
import { keepOpenOnCompanion, keepOpenOnEscape, trackOverlay } from './overlayGuard'
import type { FormTab } from './types'

// The dialog for creating and changing things (interface spec, section 6;
// a narrow sheet from the right until R6): centred, the title at the top,
// the form in the middle (it scrolls) and a fixed footer with "Cancel" and
// the action; full screen on phones (formDialog.ts has the sizes). Changes
// to the system list the steps they will run ("Will do") at the end of the
// form.
//
// Larger forms are split into tabs by function: `tabs` names them and each
// tab's fields go in the slot `tab-<value>`; the default slot then holds
// what every tab shows below its fields (notices, the request's error). The
// action works from every tab; it is not a wizard. Tabs holding a field in
// error (aria-invalid, or a message marked data-field-error as FormField's
// are) are marked, and after an attempt to submit the first of them is
// shown, as is the first one when errors appear only in tabs not shown (a
// connection test, the server's answer).
const props = withDefaults(
  defineProps<{
    title: string
    description?: string
    /** The action's verb ("Create site"). */
    submitLabel: string
    /** The request is on its way: the buttons wait. */
    submitting?: boolean
    submitDisabled?: boolean
    /** What the action will do to the system, one step per entry. */
    steps?: readonly string[]
    /** Width from 640px up: sm 480, md 560, lg 720 (forms in tabs), xl 880. */
    size?: DialogSize
    /** Splits the form into these tabs; see above. */
    tabs?: readonly FormTab[]
  }>(),
  { description: undefined, steps: () => [], size: 'md', tabs: () => [] },
)

const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ submit: [] }>()

const { t } = useI18n()
trackOverlay(() => open.value)
const formId = `form-sheet-${useId()}`
const body = ref<HTMLFormElement | null>(null)

const hasTabs = computed(() => props.tabs.length > 0)
const clearance = useDockClearance(
  () => props.size,
  () => hasTabs.value,
)

const chosenTab = ref('')
/** The tab shown: the one chosen while the form offers it, else the first. */
const currentTab = computed(() =>
  props.tabs.some((item) => item.value === chosenTab.value) ? chosenTab.value : (props.tabs[0]?.value ?? ''),
)
/** Tabs holding a field in error, in their order. */
const invalidTabs = ref<string[]>([])

// Each opening starts on the first tab.
watch(
  open,
  (value) => {
    if (!value) return
    chosenTab.value = props.tabs[0]?.value ?? ''
    invalidTabs.value = []
  },
  { immediate: true },
)

function onTabChange(value: StringOrNumber) {
  chosenTab.value = String(value)
  // A tab starts at its top.
  if (body.value) body.value.scrollTop = 0
}

const FIELDS =
  'input:not([type=hidden]):not(:disabled), textarea:not(:disabled), select:not(:disabled), button[role=radio]:not(:disabled), button[role=combobox]:not(:disabled)'
/** A control in error, or the message of a field or group in error. */
const INVALID = '[aria-invalid="true"], [data-field-error]'

/** Focus the first field (of the first tab) instead of the close button. */
function onOpenAutoFocus(event: Event) {
  event.preventDefault()
  void nextTick(() => {
    const fields = body.value?.querySelectorAll<HTMLElement>(FIELDS) ?? []
    // Fields in other tabs are hidden and cannot take the focus.
    const field = Array.from(fields).find((element) => element.closest('[hidden]') === null)
    field?.focus()
  })
}

function panel(value: string): HTMLElement | undefined {
  const panels = body.value?.querySelectorAll<HTMLElement>('[data-form-tab]') ?? []
  return Array.from(panels).find((element) => element.dataset.formTab === value)
}

function findInvalidTabs(): string[] {
  return props.tabs.filter((item) => panel(item.value)?.querySelector(INVALID)).map((item) => item.value)
}

function sameList(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((value, index) => value === b[index])
}

/** Shows a tab with an error and moves to its first field in error. */
async function showInvalid(value: string) {
  onTabChange(value)
  await nextTick()
  const target = panel(value)?.querySelector<HTMLElement>(INVALID)
  if (!target) return
  target.focus()
  // A group's message cannot take the focus: bring it into view instead.
  if (document.activeElement !== target) target.scrollIntoView({ block: 'nearest' })
}

/** After an attempt to submit: the first tab with an error is shown. */
function revealInvalid() {
  const invalid = findInvalidTabs()
  if (!sameList(invalid, invalidTabs.value)) invalidTabs.value = invalid
  const first = invalid[0]
  if (first !== undefined && first !== currentTab.value) void showInvalid(first)
}

// The marks follow the fields: errors appear and go as the form validates.
let observer: MutationObserver | null = null
function onMutation() {
  const before = invalidTabs.value
  const now = findInvalidTabs()
  if (sameList(now, before)) return
  invalidTabs.value = now
  const appeared = now.some((value) => !before.includes(value))
  if (appeared && !now.includes(currentTab.value)) void showInvalid(now[0]!)
}
watch([body, hasTabs], ([element, tabbed]) => {
  observer?.disconnect()
  observer = null
  if (!element || !tabbed) return
  observer = new MutationObserver(onMutation)
  observer.observe(element, {
    subtree: true,
    childList: true,
    attributes: true,
    attributeFilter: ['aria-invalid', 'data-field-error'],
  })
})
onBeforeUnmount(() => observer?.disconnect())

function onSubmit() {
  if (props.submitting || props.submitDisabled) return
  emit('submit')
  if (hasTabs.value) void nextTick(revealInvalid)
}

// The server's answer may mark fields too.
watch(
  () => props.submitting,
  (now, before) => {
    if (before && !now && hasTabs.value) void nextTick(revealInvalid)
  },
)

const tabClass =
  'inline-flex h-10 shrink-0 items-center gap-1.5 rounded-t-sm border-b-2 border-transparent px-3 font-medium whitespace-nowrap text-muted-foreground outline-none transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:ring-inset max-md:h-11 data-[state=active]:border-primary data-[state=active]:font-semibold data-[state=active]:text-foreground'
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent
      :show-close-button="false"
      :class="dialogClass(size, hasTabs)"
      :style="clearance"
      @open-auto-focus="onOpenAutoFocus"
      @interact-outside="keepOpenOnCompanion"
      @escape-key-down="keepOpenOnEscape"
    >
      <header :class="cn('flex shrink-0 items-start gap-3 px-5 py-4', hasTabs ? 'pb-2' : 'border-b')">
        <div class="flex min-w-0 flex-1 flex-col gap-0.5">
          <DialogTitle class="text-title [overflow-wrap:anywhere]">{{ title }}</DialogTitle>
          <DialogDescription v-if="description" class="text-detail text-muted-foreground">
            {{ description }}
          </DialogDescription>
          <DialogDescription v-else class="sr-only">{{ title }}</DialogDescription>
        </div>
        <DialogClose as-child>
          <Button variant="ghost" size="icon" class="-me-1.5 max-md:size-11" :aria-label="t('common.action.close')">
            <X aria-hidden="true" />
          </Button>
        </DialogClose>
      </header>

      <TabsRoot
        :model-value="currentTab"
        :unmount-on-hide="false"
        class="flex min-h-0 flex-auto flex-col"
        @update:model-value="onTabChange"
      >
        <!--
          The baseline is an inset shadow, as under the page tabs: the chosen
          tab's underline is drawn over it.
        -->
        <TabsList
          v-if="hasTabs"
          :aria-label="title"
          class="flex shrink-0 gap-1 overflow-x-auto overflow-y-hidden px-2 shadow-[inset_0_-1px_0_var(--border)] [scrollbar-width:thin]"
        >
          <TabsTrigger v-for="item in tabs" :key="item.value" :value="item.value" :class="tabClass">
            {{ item.label }}
            <template v-if="invalidTabs.includes(item.value)">
              <span class="size-1.5 shrink-0 rounded-full bg-destructive" aria-hidden="true" />
              <span class="sr-only">{{ t('common.sheet.tabInvalid') }}</span>
            </template>
          </TabsTrigger>
        </TabsList>

        <form
          :id="formId"
          ref="body"
          class="flex min-h-0 flex-auto flex-col gap-5 overflow-y-auto px-5 py-5"
          novalidate
          @submit.prevent="onSubmit"
        >
          <TabsContent
            v-for="item in tabs"
            :key="item.value"
            :value="item.value"
            :data-form-tab="item.value"
            class="flex flex-col gap-5 outline-none"
          >
            <slot :name="`tab-${item.value}`" />
          </TabsContent>

          <slot />

          <section v-if="steps.length > 0" class="flex flex-col gap-2" :aria-label="t('common.sheet.willDo')">
            <h3 class="m-0 flex items-center gap-1.5 text-detail font-semibold">
              <ListChecks class="size-4 text-muted-foreground" aria-hidden="true" />
              {{ t('common.sheet.willDo') }}
            </h3>
            <ol class="m-0 flex list-decimal flex-col gap-1.5 rounded-md bg-muted py-3 ps-8 pe-4 text-detail text-muted-foreground">
              <li v-for="(step, index) in steps" :key="index" class="[overflow-wrap:anywhere]">{{ step }}</li>
            </ol>
          </section>
        </form>
      </TabsRoot>

      <footer class="flex shrink-0 flex-wrap items-center justify-end gap-2 border-t px-5 py-3.5">
        <slot name="footer-start" />
        <DialogClose as-child>
          <Button variant="outline" class="max-md:h-11">{{ t('common.action.cancel') }}</Button>
        </DialogClose>
        <Button type="submit" :form="formId" :disabled="submitting || submitDisabled" class="max-md:h-11">
          <LoaderCircle v-if="submitting" class="animate-spin" aria-hidden="true" />
          {{ submitLabel }}
        </Button>
      </footer>
    </DialogContent>
  </Dialog>
</template>
