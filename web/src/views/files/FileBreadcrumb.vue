<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, nextTick, ref, useId, watch, type ComponentPublicInstance } from 'vue'
import { useI18n } from 'vue-i18n'
import { LoaderCircle, TextCursorInput } from '@lucide/vue'
import { isAbortError, isApiError } from '@/api/client'
import { listDir } from '@/api/files'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { absolutePath, cleanAbsolute, locatePath, pathSegments } from '@/files/paths'
import { errorMessage } from '@/i18n/errors'
import { cn } from '@/lib/utils'
import { useFilesStore } from '@/stores/files'
import { useSessionStore } from '@/stores/session'

// The folder shown, as it is on the server (interface spec, section 9
// "Breadcrumb"): the root's own path first, then one button per folder.
// The edit button, or a click on the empty part of the bar, turns it into
// a box for typing an absolute path: Enter opens it in the root it lies in
// (a file opens in its folder), Escape goes back to the buttons.
const props = defineProps<{ root: string; path: string }>()
const emit = defineEmits<{
  navigate: [path: string]
  /** A typed path: its root, the path in it, and whether it is a file. */
  locate: [root: string, path: string, file: boolean]
}>()

const { t } = useI18n()
const store = useFilesStore()
const session = useSessionStore()
const inputId = useId()
const problemId = useId()

const segments = computed(() => pathSegments(props.path))
const base = computed(() => absolutePath(props.root, ''))
/** The whole disk's "/" already reads as the separator before the first folder. */
const baseIsSeparator = computed(() => base.value.endsWith('/'))

const editing = ref(false)
const draft = ref('')
const problem = ref('')
const checking = ref(false)
const editButton = ref<ComponentPublicInstance | null>(null)
let check: AbortController | null = null

function startEdit() {
  if (!store.roots) return
  draft.value = absolutePath(props.root, props.path)
  problem.value = ''
  editing.value = true
  void nextTick(() => {
    const input = document.getElementById(inputId)
    if (input instanceof HTMLInputElement) {
      input.focus()
      input.select()
    }
  })
}

function stopEdit(refocus: boolean) {
  check?.abort()
  check = null
  checking.value = false
  editing.value = false
  problem.value = ''
  if (refocus) void nextTick(() => (editButton.value?.$el as HTMLElement | undefined)?.focus())
}

// Another folder shown (a favourite, the back button) ends the typing.
watch(
  () => [props.root, props.path] as const,
  () => {
    if (editing.value) stopEdit(false)
  },
)

async function submit() {
  const typed = draft.value
  const where = locatePath(typed, store.available)
  if (where.kind === 'invalid') {
    problem.value = cleanAbsolute(typed) === null ? t('files.pathEdit.notAbsolute') : t('files.pathEdit.invalid')
    return
  }
  if (where.kind === 'outside') {
    const shown = cleanAbsolute(typed) ?? typed
    // Administrators may switch on the whole disk (unless the server forbids it); the others are told it is out of reach.
    const settings = store.settings
    problem.value =
      session.can('files.admin') && settings && !settings.fullDisk && !settings.locked
        ? t('files.pathEdit.outsideFullDisk', { path: shown })
        : t('files.pathEdit.outside', { path: shown })
    return
  }
  if (where.root === props.root && where.path === props.path) {
    stopEdit(true)
    return
  }
  // A folder opens; a file opens in its folder; a typo stays in the box with the server's answer.
  check?.abort()
  const request = new AbortController()
  check = request
  checking.value = true
  problem.value = ''
  try {
    await listDir(where.root, where.path, false, request.signal)
    if (check !== request) return
    stopEdit(true)
    emit('locate', where.root, where.path, false)
  } catch (err) {
    if (check !== request || isAbortError(err)) return
    if (isApiError(err) && err.code === 'file.not_dir') {
      stopEdit(true)
      emit('locate', where.root, where.path, true)
      return
    }
    problem.value = errorMessage(err)
  } finally {
    if (check === request) {
      check = null
      checking.value = false
    }
  }
}

/** Focus leaving the box (a click elsewhere) puts the buttons back, unless a typed path is being checked. */
function onFocusOut(event: FocusEvent) {
  if (checking.value) return
  const next = event.relatedTarget
  if (next instanceof Node && (event.currentTarget as HTMLElement).contains(next)) return
  stopEdit(false)
}

const crumb =
  'inline-flex h-7 max-w-full items-center rounded-sm px-1.5 outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/50 max-md:h-11 max-md:min-w-11 max-md:justify-center'
</script>

<template>
  <form
    v-if="editing"
    class="flex min-w-0 flex-1 flex-col gap-1"
    @submit.prevent="submit"
    @focusout="onFocusOut"
  >
    <div class="relative flex min-w-0 items-center">
      <Input
        :id="inputId"
        v-model="draft"
        type="text"
        enterkeyhint="go"
        autocomplete="off"
        autocapitalize="none"
        spellcheck="false"
        dir="ltr"
        class="pe-8 font-mono md:text-[13px]"
        :aria-label="t('files.pathEdit.label')"
        :aria-invalid="problem ? true : undefined"
        :aria-describedby="problem ? problemId : undefined"
        @keydown.esc.prevent.stop="stopEdit(true)"
      />
      <LoaderCircle v-if="checking" class="absolute end-2.5 size-4 animate-spin text-muted-foreground" aria-hidden="true" />
    </div>
    <p v-if="problem" :id="problemId" class="m-0 text-detail text-destructive [overflow-wrap:anywhere]" role="alert">{{ problem }}</p>
  </form>
  <div v-else class="flex min-w-0 flex-1 items-center">
    <nav :aria-label="t('files.breadcrumb')" class="min-w-0" dir="ltr">
      <ol class="m-0 flex min-w-0 list-none flex-wrap items-center p-0 font-mono text-[13px]">
        <li class="flex min-w-0 items-center">
          <button
            type="button"
            :class="
              cn(
                crumb,
                segments.length === 0 ? 'font-semibold text-foreground' : 'text-muted-foreground',
                baseIsSeparator && segments.length > 0 && 'pe-0.5',
              )
            "
            :aria-current="segments.length === 0 ? 'location' : undefined"
            :title="base"
            @click="emit('navigate', '')"
          >
            <span class="truncate">{{ base }}</span>
          </button>
        </li>
        <li v-for="(segment, index) in segments" :key="segment.path" class="flex min-w-0 items-center">
          <span v-if="index > 0 || !baseIsSeparator" class="px-0.5 text-muted-foreground" aria-hidden="true">/</span>
          <button
            type="button"
            :class="cn(crumb, index === segments.length - 1 ? 'font-semibold text-foreground' : 'text-muted-foreground')"
            :aria-current="index === segments.length - 1 ? 'location' : undefined"
            @click="emit('navigate', segment.path)"
          >
            <span class="truncate">{{ segment.name }}</span>
          </button>
        </li>
      </ol>
    </nav>
    <!-- The empty part of the bar: a mouse shortcut to the edit button. -->
    <div class="h-7 min-w-3 flex-1 cursor-text max-md:h-11" aria-hidden="true" @click="startEdit" />
    <Button
      ref="editButton"
      variant="ghost"
      size="icon-sm"
      class="text-muted-foreground"
      :disabled="!store.roots"
      :aria-label="t('files.pathEdit.edit')"
      :title="t('files.pathEdit.edit')"
      @click="startEdit"
    >
      <TextCursorInput aria-hidden="true" />
    </Button>
  </div>
</template>
