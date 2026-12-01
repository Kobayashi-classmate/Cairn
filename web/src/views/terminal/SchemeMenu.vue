<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
// The web terminal's colour scheme, saved to the account. Each choice shows
// a strip of its colours as they look in the panel's current mode; above
// the list, a sample of terminal output in the scheme of the entry under
// the pointer or the keyboard focus (the chosen one until then). Only the
// Cairn scheme is checked to keep every colour readable, as the note says.
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Palette } from '@lucide/vue'
import type { ITheme } from '@xterm/xterm'
import type { AcceptableValue } from 'reka-ui'
import { toast } from 'vue-sonner'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { errorMessage } from '@/i18n/errors'
import { useSessionStore } from '@/stores/session'
import { useThemeStore } from '@/stores/theme'
import { isTerminalSchemeId, type TerminalSchemeId } from '@/terminal/schemeIds'
import { TERMINAL_SCHEMES, schemeTheme } from '@/terminal/schemes'

const { t } = useI18n()
const session = useSessionStore()
const theme = useThemeStore()

/** The colours that tell schemes apart. */
const SWATCHES = ['red', 'green', 'yellow', 'blue', 'magenta', 'cyan'] as const

/** A piece of the sample: text in a colour, or the cursor. */
interface Segment {
  text: string
  style?: Record<string, string | number | undefined>
  cursor?: boolean
}

/**
 * The sample's lines, terminal output that is not translated. The prompt is
 * the one the panel's terminals get (user and host bold green, directory
 * bold blue), the names are coloured as `ls --color` does (folder bold
 * blue, program bold green, link bold cyan) and the error bold red. Bold
 * text takes the bright colour, as the terminal draws it.
 */
function sampleLines(colors: ITheme): Segment[][] {
  const bold = (color: string | undefined) => ({ color, fontWeight: 700 })
  const prompt: Segment[] = [
    { text: 'admin@web', style: bold(colors.brightGreen) },
    { text: ':' },
    { text: '~', style: bold(colors.brightBlue) },
    { text: '$ ' },
  ]
  return [
    [...prompt, { text: 'ls' }],
    [
      { text: 'www', style: bold(colors.brightBlue) },
      { text: '  ' },
      { text: 'deploy.sh', style: bold(colors.brightGreen) },
      { text: '  ' },
      { text: 'current', style: bold(colors.brightCyan) },
      { text: '  notes.txt' },
    ],
    [{ text: 'error', style: bold(colors.brightRed) }, { text: ': permission denied' }],
    [...prompt, { text: ' ', cursor: true, style: { backgroundColor: colors.cursor ?? colors.foreground } }],
  ]
}

function schemeName(id: TerminalSchemeId): string {
  return id === 'cairn' ? t('terminal.scheme.cairn') : (TERMINAL_SCHEMES.find((scheme) => scheme.id === id)?.name ?? id)
}

const items = computed(() =>
  TERMINAL_SCHEMES.map((scheme) => {
    const colors = schemeTheme(scheme.id, theme.isDark)
    return {
      id: scheme.id,
      name: schemeName(scheme.id),
      darkOnly: !scheme.followsMode,
      background: colors.background,
      swatches: SWATCHES.map((name) => colors[name] ?? ''),
    }
  }),
)

const open = ref(false)
/** The entry under the pointer or the keyboard focus; null for the chosen scheme. */
const previewId = ref<TerminalSchemeId | null>(null)
watch(open, (value) => {
  if (!value) previewId.value = null
})

const preview = computed(() => {
  const id = previewId.value ?? session.terminalScheme
  const colors = schemeTheme(id, theme.isDark)
  return {
    name: schemeName(id),
    box: { backgroundColor: colors.background, color: colors.foreground },
    lines: sampleLines(colors),
  }
})

async function choose(value: AcceptableValue) {
  if (!isTerminalSchemeId(value)) return
  try {
    await session.changeTerminalScheme(value)
  } catch (err) {
    toast.error(t('terminal.scheme.saveFailed'), { description: errorMessage(err) })
  }
}
</script>

<template>
  <DropdownMenu v-model:open="open">
    <DropdownMenuTrigger as-child>
      <Button variant="outline" class="max-md:h-11">
        <Palette aria-hidden="true" />
        {{ t('terminal.scheme.button') }}
      </Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" class="w-80 max-w-[calc(100vw-2rem)]">
      <DropdownMenuLabel>{{ t('terminal.scheme.label') }}</DropdownMenuLabel>
      <!-- A picture of the colours: screen readers hear each scheme's name in the list. -->
      <div class="sticky top-0 z-10 -mx-1 bg-popover px-2 pt-0.5 pb-1.5" aria-hidden="true">
        <p class="m-0 truncate pb-1 text-xs text-muted-foreground">{{ t('terminal.scheme.preview', { name: preview.name }) }}</p>
        <div class="overflow-hidden rounded-sm border px-2.5 py-1.5 font-mono text-xs leading-5" :style="preview.box" dir="ltr">
          <!-- One line each, without white space between the pieces: their spaces are part of the sample. -->
          <div v-for="(line, index) in preview.lines" :key="index" class="overflow-hidden text-ellipsis whitespace-pre"><span
            v-for="(segment, at) in line"
            :key="at"
            :class="segment.cursor ? 'inline-block w-[1ch]' : undefined"
            :style="segment.style"
          >{{ segment.text }}</span></div>
        </div>
      </div>
      <DropdownMenuRadioGroup :model-value="session.terminalScheme" @update:model-value="choose">
        <DropdownMenuRadioItem
          v-for="item in items"
          :key="item.id"
          :value="item.id"
          class="max-md:min-h-11"
          @focus="previewId = item.id"
        >
          <span class="min-w-0 flex-1 truncate">{{ item.name }}</span>
          <span v-if="item.darkOnly" class="shrink-0 text-xs text-muted-foreground">{{ t('terminal.scheme.darkOnly') }}</span>
          <span
            class="flex h-5 shrink-0 items-center gap-0.5 rounded-sm border px-1"
            :style="{ backgroundColor: item.background }"
            aria-hidden="true"
          >
            <span v-for="(color, index) in item.swatches" :key="index" class="size-2 rounded-full" :style="{ backgroundColor: color }" />
          </span>
        </DropdownMenuRadioItem>
      </DropdownMenuRadioGroup>
      <DropdownMenuSeparator />
      <p class="px-2 py-1.5 text-xs text-muted-foreground">{{ t('terminal.scheme.note') }}</p>
    </DropdownMenuContent>
  </DropdownMenu>
</template>
