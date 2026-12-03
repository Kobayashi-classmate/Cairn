<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { FolderOpen } from '@lucide/vue'
import { fetchSiteDirs } from '@/api/sites'
import DirBrowser from '@/components/common/DirBrowser.vue'
import FormField from '@/components/common/FormField.vue'
import type { DirBase, DirListing } from '@/components/common/types'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { browseStart } from '@/sites/form'
import { isRelativePath } from '@/sites/validate'

// A folder of a site relative to its app/ folder (the web root, an app's
// working directory): typed, or chosen among the folders that exist there.
// The browser opens at the typed folder and cannot leave app/; what is
// chosen in it goes into the field.
const model = defineModel<string>({ required: true })
const props = defineProps<{
  id: string
  label: string
  hint: string
  error?: string
  code: string
  /** The site's app/ folder on the server. */
  appDir: string
  placeholder?: string
  disabled?: boolean
}>()

const { t } = useI18n()
const open = ref(false)
const browsing = ref('')
const base = computed<DirBase>(() => ({ label: 'app', path: props.appDir }))

function toggle() {
  if (!open.value) browsing.value = browseStart(model.value)
  open.value = !open.value
}

// While the browser is open it follows what is typed, once that is a path.
watch(model, (value) => {
  const typed = value.trim()
  if (open.value && isRelativePath(typed) && typed !== browsing.value) browsing.value = typed
})
// A folder chosen there goes into the field (opening it at app/ for text
// that is not a path leaves that text as it is).
watch(browsing, (value) => {
  if (open.value && value !== browseStart(model.value)) model.value = value
})
watch(
  () => props.disabled,
  (disabled) => {
    if (disabled) open.value = false
  },
)

async function list(path: string, signal: AbortSignal): Promise<DirListing> {
  const found = await fetchSiteDirs(props.code, path, signal)
  if (found.appMissing) return { dirs: [], note: t('sites.dirs.pickerNoApp') }
  return { dirs: found.dirs, note: found.truncated ? t('sites.dirs.pickerTruncated') : undefined }
}
</script>

<template>
  <FormField :id="id" :label="label" :hint="hint" :error="error">
    <template #default="field">
      <div class="flex min-w-0 flex-col gap-2">
        <div class="flex min-w-0 items-center gap-2">
          <Input
            v-bind="field"
            v-model="model"
            :placeholder="placeholder"
            autocomplete="off"
            spellcheck="false"
            dir="ltr"
            class="min-w-0 flex-1 font-mono"
            :disabled="disabled"
          />
          <Button
            type="button"
            variant="outline"
            class="shrink-0"
            :aria-expanded="open"
            :aria-controls="open ? `${id}-browser` : undefined"
            :disabled="disabled"
            @click="toggle"
          >
            <FolderOpen aria-hidden="true" />
            {{ t('sites.dirs.choose') }}
          </Button>
        </div>
        <DirBrowser
          v-if="open"
          :id="`${id}-browser`"
          v-model:path="browsing"
          :list="list"
          :base="base"
          :label="t('sites.dirs.pickerLabel', { field: label })"
        />
      </div>
    </template>
  </FormField>
</template>
