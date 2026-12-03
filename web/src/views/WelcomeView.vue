<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { Check, LoaderCircle } from '@lucide/vue'
import { toast } from 'vue-sonner'
import { isAbortError, isStepUpRequired } from '@/api/client'
import {
  fetchSoftware,
  fetchSuites,
  installSoftwareSet,
  probeSources,
  type InstallSetItem,
  type ProbeResult,
  type SoftwareCatalog,
  type Suite,
} from '@/api/software'
import { fetchEntry, setStepUp, type EntrySettings } from '@/api/settings'
import { fetchSites } from '@/api/sites'
import { saveWizardState, type WizardState } from '@/api/wizard'
import BrandLogo from '@/components/common/BrandLogo.vue'
import ErrorState from '@/components/common/ErrorState.vue'
import LocaleSelect from '@/components/common/LocaleSelect.vue'
import Notice from '@/components/common/Notice.vue'
import StatusPill from '@/components/common/StatusPill.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import ThemeSwitcher from '@/components/common/ThemeSwitcher.vue'
import DownloadEstimate from '@/components/DownloadEstimate.vue'
import JobLogLink from '@/components/jobs/JobLogLink.vue'
import SourceSlots from '@/components/SourceSlots.vue'
import TotpEnrollment from '@/components/TotpEnrollment.vue'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { useJobFollow } from '@/composables/useJobFollow'
import { errorMessage, errorText } from '@/i18n/errors'
import { formatIsoDate, formatPercent } from '@/i18n/format'
import { isFinalState, jobStateLabel } from '@/jobs/labels'
import { jobTone } from '@/views/jobs/labels'
import EntryReminder from '@/views/wizard/EntryReminder.vue'
import FirewallOutcome from '@/views/wizard/FirewallOutcome.vue'
import FirewallPlanList from '@/views/wizard/FirewallPlanList.vue'
import SoftwarePicker from '@/views/wizard/SoftwarePicker.vue'
import { canChoose, offerOf, type PickedLine } from '@/views/wizard/selection'
import { useWizardFirewall } from '@/views/wizard/useWizardFirewall'
import { chosenSource, defaultSelection } from '@/software/sources'
import { homeLocation } from '@/layouts/navigation'
import { useNavStore } from '@/stores/nav'
import { useSessionStore } from '@/stores/session'
import { useSoftwareStore } from '@/stores/software'

/** Log lines shown while the installation runs; the task drawer ("View output") has the rest. */
const LOG_TAIL_LINES = 14

type Step = 'security' | 'software' | 'firewall' | 'confirm' | 'start'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const nav = useNavStore()

/** Opened from the software page, the wizard only installs software. */
const fromSoftwarePage = route.query.step === 'software'

/**
 * The firewall step: on the first run, for users who may manage the
 * firewall while its module is on (its menu entry is listed).
 */
const firewallOffered =
  !fromSoftwarePage && session.can('firewall.manage') && nav.entries.some((entry) => entry.route === 'firewall')
const STEPS: readonly Step[] = firewallOffered
  ? ['security', 'software', 'firewall', 'confirm', 'start']
  : ['security', 'software', 'confirm', 'start']

/** Reports a failed request; a declined re-authentication is not an error. */
function showError(err: unknown) {
  if (isAbortError(err) || isStepUpRequired(err)) return
  toast.error(errorMessage(err))
}

// Opened from the software page, the wizard starts at the software step.
const step = ref<Step>(fromSoftwarePage ? 'software' : 'security')
const stepIndex = computed(() => STEPS.indexOf(step.value) + 1)

const leaving = ref(false)
/** The wizard is finishing: turning the firewall on, then starting the installation. */
const finishing = ref(false)

/** Records how the wizard ended (only users who may change settings can) and leaves it. */
async function leave(state: WizardState | null) {
  leaving.value = true
  try {
    if (state && session.can('settings.manage')) await saveWizardState(state)
  } catch (err) {
    showError(err)
  } finally {
    leaving.value = false
  }
  await router.replace(homeLocation(router))
}

// ---- Step 1: two-step verification -------------------------------------

const enrolling = ref(false)
const totpOn = computed(() => session.user?.totpEnabled === true)

/**
 * The panel's step-up switch, offered to whoever may change settings. The
 * setup left this session re-authenticated, so turning it off asks for
 * nothing here; the value being saved shows until the server answers.
 */
const canChangeStepUp = computed(() => session.can('settings.manage'))
const stepUpSaving = ref<boolean | null>(null)
const stepUpOn = computed(() => stepUpSaving.value ?? session.stepUpRequired)

async function chooseStepUp(value: boolean) {
  if (stepUpSaving.value !== null || value === session.stepUpRequired) return
  stepUpSaving.value = value
  try {
    await setStepUp(value)
  } catch (err) {
    if (!isStepUpRequired(err)) showError(err)
  } finally {
    stepUpSaving.value = null
  }
}

// ---- Step 2: software ----------------------------------------------------

const catalog = ref<SoftwareCatalog | null>(null)
const suites = ref<Suite[]>([])
const loadError = ref<unknown>(null)

/** Loads the catalog and the suites; a failure offers to try again. */
async function loadCatalog() {
  loadError.value = null
  try {
    const [software, suiteList] = await Promise.all([fetchSoftware(), fetchSuites()])
    catalog.value = software
    suites.value = suiteList
  } catch (err) {
    loadError.value = err
  }
}

onMounted(loadCatalog)

/** The whole catalog by id. */
const entryById = computed(() => new Map((catalog.value?.software ?? []).map((e) => [e.id, e])))
const names = computed(() => Object.fromEntries((catalog.value?.software ?? []).map((e) => [e.id, e.name])))
const repos = computed(() => new Map((catalog.value?.repos ?? []).map((repo) => [repo.id, repo])))

/** The selection of the software step: one line per software. */
const picked = ref<PickedLine[]>([])

/** What will be installed: the selected lines that can be installed and are not installed yet. */
const items = computed<PickedLine[]>(() =>
  picked.value.filter((item) => {
    const offer = offerOf(entryById.value, item.software, item.line)
    return offer !== undefined && canChoose(offer)
  }),
)

function itemLabel(item: PickedLine): string {
  return `${names.value[item.software] ?? item.software} ${item.line}`
}

/** On from the software step: to the firewall step, or straight to confirming. */
function fromSoftware() {
  if (firewallOffered) toFirewall()
  else toConfirm()
}

/**
 * Nothing to install: the firewall step still comes, or the confirm step
 * with the panel's address, or the wizard is done.
 */
function installNothing() {
  picked.value = []
  if (firewallOffered) toFirewall()
  else if (remindAddress.value) toConfirm()
  else void leave('done')
}

// ---- Step 3: firewall ----------------------------------------------------

/** Sites exist already: their ports stay open (looked up once, where sites may be read). */
const sitesExist = ref(false)
onMounted(async () => {
  if (!firewallOffered || !session.can('sites.read') || !nav.entries.some((entry) => entry.route === 'sites')) return
  try {
    sitesExist.value = (await fetchSites()).sites.length > 0
  } catch {
    // Unknown: the choice of software alone decides.
  }
})

/** 80 and 443 stay open when web software (a web server) is chosen or sites exist. */
const webPorts = computed(
  () => sitesExist.value || items.value.some((item) => entryById.value.get(item.software)?.category === 'web'),
)
const firewall = useWizardFirewall(() => webPorts.value)
const {
  status: firewallStatus,
  plan: firewallPlan,
  loading: firewallLoading,
  loadError: firewallLoadError,
  wanted: firewallWanted,
  state: firewallState,
  unavailableText: firewallUnavailable,
  phase: firewallPhase,
  error: firewallError,
  remaining: firewallRemaining,
} = firewall

function toFirewall() {
  step.value = 'firewall'
  void firewall.load()
}

// Sites found only now: ask again for the plan shown.
watch(webPorts, () => {
  if (step.value === 'firewall') void firewall.load()
})

/** The firewall is to be turned on when the wizard finishes, and has not been yet. */
const firewallLeft = computed(() => firewall.willSwitchOn.value && firewallPhase.value === 'idle')

/**
 * On from the firewall step: to confirming the installation or the panel's
 * address, or, with neither, the firewall is turned on here (the outcome
 * shows in this step) or the wizard is done.
 */
function fromFirewall() {
  if (items.value.length > 0 || remindAddress.value) toConfirm()
  else if (firewallLeft.value) void finish()
  else void leave('done')
}

// ---- Step 4: confirm -----------------------------------------------------

/**
 * The panel's secret entry address, on the first run for whoever may read
 * it: after the setup the address bar shows only the server's address, so
 * the confirm step shows the whole address and goes on only once the user
 * ticked that they saved it. With an entry set, the first run always ends
 * in the confirm step, with or without anything to install.
 */
const entryAddress = ref<EntrySettings | null>(null)
const addressSaved = ref(false)
onMounted(async () => {
  if (fromSoftwarePage || !session.can('settings.manage')) return
  try {
    const settings = await fetchEntry()
    if (settings.entry) entryAddress.value = settings
  } catch {
    // Unknown: no reminder here; Settings › General shows the address.
  }
})
const remindAddress = computed(() => entryAddress.value !== null)
/** The reminder waits for its box to be ticked. */
const addressPending = computed(() => remindAddress.value && !addressSaved.value)

const probing = ref(false)
const result = ref<ProbeResult | null>(null)
const probeError = ref<unknown>(null)
/** Chosen candidate per selectable slot id (runtime downloads and the system repositories). */
const sources = ref<Record<string, string>>({})
let probeController: AbortController | null = null

/** Chosen lines past their upstream support: warned about before the installation starts. */
const endedItems = computed(() =>
  items.value.flatMap((item) => {
    const offer = offerOf(entryById.value, item.software, item.line)
    return offer?.endOfLife ? [{ ...item, eol: offer.eol ?? '' }] : []
  }),
)

function endOfLifeText(item: PickedLine & { eol: string }): string {
  const named = { name: names.value[item.software] ?? item.software, line: item.line }
  return item.eol
    ? t('wizard.confirm.endOfLife', { ...named, date: formatIsoDate(item.eol) })
    : t('wizard.confirm.endOfLifeUndated', named)
}

async function probe() {
  probeController?.abort()
  const current = new AbortController()
  probeController = current
  probing.value = true
  probeError.value = null
  try {
    const probed = await probeSources(
      items.value.map(({ software, line }) => ({ software, line })),
      { signal: current.signal },
    )
    result.value = probed
    sources.value = defaultSelection(probed.slots)
  } catch (err) {
    if (isAbortError(err)) return
    probeError.value = err
    result.value = null
  } finally {
    if (probeController === current) {
      probeController = null
      probing.value = false
    }
  }
}

function toConfirm() {
  step.value = 'confirm'
  result.value = null
  sources.value = {}
  if (items.value.length > 0) void probe()
}

function backFromConfirm() {
  probeController?.abort()
  if (firewallOffered) toFirewall()
  else step.value = 'software'
}

/**
 * An item of the install set: runtimes carry their download's chosen
 * source, system packages the one shared system source (one transaction
 * has one main source), vendor lines none. A line past its upstream
 * support is acknowledged: the confirm step warned about it.
 */
function installItem(item: PickedLine): InstallSetItem {
  const offer = offerOf(entryById.value, item.software, item.line)
  const out: InstallSetItem = { software: item.software, line: item.line }
  const source = chosenSource(result.value, sources.value, item.software, item.line, offer?.method)
  if (source) out.source = source
  if (offer?.endOfLife) out.acceptEndOfLife = true
  return out
}

// ---- Last step: start ----------------------------------------------------

const starting = ref(false)
const startError = ref<unknown>(null)
const { job, log, start: followJob } = useJobFollow()
/** Nothing was to install and the firewall was turned on (or tried): the wizard is done. */
const finished = ref(false)

async function startInstall() {
  starting.value = true
  startError.value = null
  try {
    const started = await installSoftwareSet(items.value.map(installItem))
    step.value = 'start'
    followJob(started.id)
    if (session.can('settings.manage')) {
      await saveWizardState('done').catch((err: unknown) => showError(err))
    }
  } catch (err) {
    if (!isStepUpRequired(err)) startError.value = err
  } finally {
    starting.value = false
  }
}

/**
 * The confirm step's button: starts the installation, or with nothing to
 * install turns the firewall on or ends the wizard. Not before the panel's
 * address was saved.
 */
function confirmFinish() {
  if (addressPending.value) return
  if (items.value.length === 0 && !firewallLeft.value) void leave('done')
  else void finish()
}

/**
 * Finishes the wizard: first the firewall (turned on and confirmed over a
 * new connection, or rolled back), so that the requests after it go to a
 * panel whose firewall is settled; then the installation. A firewall that
 * fails or is rolled back is shown and the rest goes on; declining to
 * re-authenticate stops here, with nothing done.
 */
async function finish() {
  if (finishing.value) return
  finishing.value = true
  try {
    if (firewallLeft.value) {
      try {
        await firewall.switchOn()
      } catch {
        return
      }
    }
    if (items.value.length > 0) {
      await startInstall()
    } else {
      finished.value = true
      if (session.can('settings.manage')) await saveWizardState('done').catch((err: unknown) => showError(err))
    }
  } finally {
    finishing.value = false
  }
}

const stepLabels = computed(() => STEPS.map((id) => ({ id, label: t(`wizard.steps.${id}`) })))
const progressPercent = computed(() =>
  job.value?.progress != null ? Math.round(job.value.progress * 100) : null,
)

const logTail = computed(() => log.value.split('\n').filter(Boolean).slice(-LOG_TAIL_LINES).join('\n'))
const jobFinal = computed(() => (job.value ? isFinalState(job.value.state) : false))
// What is installed changed: source checks made before are out of date.
const softwareStore = useSoftwareStore()
watch(jobFinal, (done) => {
  if (done) softwareStore.invalidateProbes()
})
const jobErrorText = computed(() => {
  const error = job.value?.error
  return error ? (errorText(error.code, error.params) ?? error.code) : ''
})
</script>

<template>
  <div class="min-h-dvh bg-background text-foreground">
    <header class="flex flex-wrap items-center gap-2.5 px-4 py-3 sm:px-6">
      <span class="flex items-center gap-2.5">
        <BrandLogo />
        <span class="text-base font-bold tracking-tight" dir="auto">{{ session.branding.title }}</span>
      </span>
      <span class="flex-1" />
      <LocaleSelect size="sm" />
      <ThemeSwitcher icon-only />
      <Button v-if="step !== 'start' && !finished" variant="ghost" size="sm" :disabled="leaving || finishing" @click="leave('skipped')">
        {{ t('wizard.skip') }}
      </Button>
    </header>

    <main class="mx-auto w-full max-w-[960px] px-4 pt-4 pb-12 sm:px-6">
      <h1 class="m-0 text-page-title">{{ t('wizard.title') }}</h1>
      <p class="mt-1 mb-6 text-muted-foreground">{{ t('wizard.intro') }}</p>

      <ol class="m-0 mb-6 flex list-none flex-wrap gap-x-6 gap-y-2 p-0">
        <li
          v-for="(item, index) in stepLabels"
          :key="item.id"
          class="flex items-center gap-2 text-detail"
          :aria-current="index + 1 === stepIndex ? 'step' : undefined"
        >
          <span
            class="flex size-6 shrink-0 items-center justify-center rounded-full border text-caption tabular-nums"
            :class="
              index + 1 < stepIndex
                ? 'border-primary bg-primary text-primary-foreground'
                : index + 1 === stepIndex
                  ? 'border-primary text-primary'
                  : 'border-border text-muted-foreground'
            "
            aria-hidden="true"
          >
            <Check v-if="index + 1 < stepIndex" class="size-3.5" />
            <template v-else>{{ index + 1 }}</template>
          </span>
          <span :class="index + 1 === stepIndex ? 'font-semibold' : 'text-muted-foreground'">{{ item.label }}</span>
        </li>
      </ol>

      <!-- Step 1: two-step verification -->
      <section v-if="step === 'security'" class="rounded-lg border border-border bg-card p-5">
        <h2 class="m-0 mb-3 text-section">{{ t('wizard.security.title') }}</h2>
        <Notice v-if="totpOn && !enrolling" tone="success" class="mb-3">{{ t('wizard.security.on') }}</Notice>
        <template v-else-if="!totpOn">
          <p class="m-0 mb-3">{{ t('wizard.security.why') }}</p>
          <p class="m-0 mb-3 text-muted-foreground">{{ t('wizard.security.how') }}</p>
        </template>
        <!-- Mounted by `enrolling` alone: confirming turns totpOn on before the recovery codes are shown. -->
        <TotpEnrollment v-if="enrolling" @done="enrolling = false" @cancel="enrolling = false" />
        <div v-if="!enrolling && canChangeStepUp" class="mt-4 flex flex-col gap-3 border-t border-border pt-4">
          <SwitchField
            :model-value="stepUpOn"
            :label="t('settings.stepUp.title')"
            :hint="t('settings.stepUp.description')"
            :disabled="stepUpSaving !== null"
            @update:model-value="chooseStepUp"
          />
          <Notice v-if="!stepUpOn" tone="warning">{{ t('settings.stepUp.offWarning') }}</Notice>
        </div>
        <div v-if="!enrolling" class="mt-4 flex flex-wrap items-center gap-2">
          <Button v-if="!totpOn" @click="enrolling = true">{{ t('wizard.security.setUp') }}</Button>
          <Button v-if="!totpOn" variant="outline" @click="step = 'software'">{{ t('wizard.security.later') }}</Button>
          <Button v-else @click="step = 'software'">{{ t('wizard.continue') }}</Button>
        </div>
      </section>

      <!-- Step 2: software -->
      <template v-else-if="step === 'software'">
        <template v-if="loadError">
          <ErrorState :error="loadError" @retry="loadCatalog" />
          <div class="mt-6 flex flex-wrap items-center gap-2">
            <Button v-if="route.query.step !== 'software'" variant="outline" @click="step = 'security'">
              {{ t('wizard.back') }}
            </Button>
            <span class="flex-1" />
            <Button variant="outline" :disabled="leaving" @click="installNothing">{{ t('wizard.software.nothing') }}</Button>
          </div>
        </template>
        <div v-else-if="!catalog" class="grid gap-4 sm:grid-cols-2" role="status">
          <span class="sr-only">{{ t('common.boot.loading') }}</span>
          <Skeleton v-for="n in 2" :key="n" class="h-36 rounded-lg" />
        </div>
        <template v-else-if="catalog">
          <p class="m-0 mb-4 text-muted-foreground">{{ t('wizard.software.intro') }}</p>
          <SoftwarePicker v-model:picked="picked" :catalog="catalog" :suites="suites" />
          <div class="mt-6 flex flex-wrap items-center gap-2">
            <Button v-if="route.query.step !== 'software'" variant="outline" @click="step = 'security'">
              {{ t('wizard.back') }}
            </Button>
            <span class="flex-1" />
            <Button variant="outline" :disabled="leaving" @click="installNothing">{{ t('wizard.software.nothing') }}</Button>
            <Button :disabled="items.length === 0" @click="fromSoftware">{{ t('wizard.continue') }}</Button>
          </div>
        </template>
      </template>

      <!-- Step 3: firewall (first run only) -->
      <section v-else-if="step === 'firewall'" class="rounded-lg border border-border bg-card p-5">
        <h2 class="m-0 mb-3 text-section">{{ t('wizard.firewall.title') }}</h2>
        <ErrorState v-if="firewallLoadError" :error="firewallLoadError" @retry="firewall.load" />
        <div v-else-if="!firewallState || (firewallState === 'available' && !firewallPlan)" class="flex flex-col gap-2" role="status">
          <span class="sr-only">{{ t('common.boot.loading') }}</span>
          <Skeleton class="h-5 w-2/3" />
          <Skeleton class="h-24" />
        </div>
        <Notice v-else-if="firewallState === 'on'" tone="success">
          {{ t('wizard.firewall.alreadyOn', { backend: firewallStatus?.backend ?? '' }) }}
        </Notice>
        <Notice v-else-if="firewallState === 'unavailable'" tone="warning">
          {{ t('wizard.firewall.unavailable', { reason: firewallUnavailable }) }}
        </Notice>
        <template v-else-if="firewallPlan">
          <p class="m-0 mb-4">{{ t('wizard.firewall.why') }}</p>
          <SwitchField
            v-model="firewallWanted"
            :label="t('wizard.firewall.switch')"
            :hint="t('wizard.firewall.switchHint')"
            :disabled="finishing || firewallPhase !== 'idle'"
          />
          <FirewallPlanList v-if="firewallWanted" :plan="firewallPlan" class="mt-4 border-t border-border pt-4" />
          <Notice v-else tone="warning" class="mt-4">{{ t('wizard.firewall.off') }}</Notice>
        </template>
        <FirewallOutcome
          v-if="firewallPhase !== 'idle'"
          :phase="firewallPhase"
          :remaining="firewallRemaining"
          :error="firewallError"
          class="mt-4"
        />
        <div class="mt-6 flex flex-wrap items-center gap-2">
          <template v-if="finished">
            <span class="flex-1" />
            <Button @click="router.replace(homeLocation(router))">{{ t('wizard.start.overview') }}</Button>
          </template>
          <template v-else>
            <Button variant="outline" :disabled="finishing" @click="step = 'software'">{{ t('wizard.back') }}</Button>
            <span class="flex-1" />
            <Button :disabled="finishing || leaving || firewallLoading" @click="fromFirewall">
              <LoaderCircle v-if="finishing" class="animate-spin" aria-hidden="true" />
              {{ items.length > 0 || remindAddress ? t('wizard.continue') : firewallLeft ? t('wizard.firewall.finish') : t('wizard.finish') }}
            </Button>
          </template>
        </div>
      </section>

      <!-- Step 4: confirm -->
      <section v-else-if="step === 'confirm'" class="rounded-lg border border-border bg-card p-5">
        <h2 class="m-0 mb-3 text-section">{{ items.length > 0 ? t('wizard.confirm.title') : t('wizard.confirm.titleFinish') }}</h2>
        <div v-if="items.length > 0" class="mb-4 flex flex-wrap gap-1.5">
          <Badge v-for="item in items" :key="item.software" variant="secondary">{{ itemLabel(item) }}</Badge>
        </div>
        <Notice v-for="item in endedItems" :key="`eol-${item.software}`" tone="warning" class="mb-3">
          {{ endOfLifeText(item) }}
        </Notice>
        <Notice v-if="firewallLeft && items.length > 0" tone="info" class="mb-3">{{ t('wizard.confirm.firewall') }}</Notice>
        <FirewallOutcome
          v-if="firewallPhase !== 'idle'"
          :phase="firewallPhase"
          :remaining="firewallRemaining"
          :error="firewallError"
          class="mb-3"
        />

        <div v-if="probing" class="flex items-center gap-2.5 py-5 text-muted-foreground" role="status">
          <LoaderCircle class="size-4 animate-spin" aria-hidden="true" />
          <span>{{ t('software.install.probing') }}</span>
        </div>
        <div v-else-if="result">
          <SourceSlots v-model:selection="sources" :slots="result.slots" :repos="repos" :names="names" />
          <h3 class="mt-4 mb-2 text-section">{{ t('wizard.confirm.estimate') }}</h3>
          <DownloadEstimate :result="result" :selection="sources" :repos="repos" class="mb-3" />
        </div>
        <Notice v-if="probeError && !probing" tone="warning" class="mb-3">
          {{ t('software.install.probeFailed') }} {{ errorMessage(probeError) }}
        </Notice>
        <Notice v-if="startError" tone="destructive" class="mb-3">{{ errorMessage(startError) }}</Notice>
        <EntryReminder
          v-if="entryAddress"
          v-model:saved="addressSaved"
          :entry="entryAddress.entry"
          :hours="entryAddress.hours"
          class="mt-4"
        />

        <div class="mt-4 flex flex-wrap items-center gap-2">
          <template v-if="finished">
            <span class="flex-1" />
            <Button @click="router.replace(homeLocation(router))">{{ t('wizard.start.overview') }}</Button>
          </template>
          <template v-else>
            <Button variant="outline" :disabled="starting || finishing" @click="backFromConfirm">{{ t('wizard.back') }}</Button>
            <Button v-if="items.length > 0" variant="outline" :disabled="probing || starting || finishing" @click="probe">
              {{ t('software.install.checkAgain') }}
            </Button>
            <span class="flex-1" />
            <Button :disabled="starting || probing || finishing || leaving || addressPending" @click="confirmFinish">
              <LoaderCircle v-if="starting || finishing" class="animate-spin" aria-hidden="true" />
              {{ items.length > 0 ? t('wizard.confirm.start') : firewallLeft ? t('wizard.firewall.finish') : t('wizard.finish') }}
            </Button>
          </template>
        </div>
      </section>

      <!-- Last step: started -->
      <section v-else class="rounded-lg border border-border bg-card p-5">
        <h2 class="m-0 mb-3 text-section">{{ t('wizard.start.title') }}</h2>
        <FirewallOutcome
          v-if="firewallPhase !== 'idle'"
          :phase="firewallPhase"
          :remaining="firewallRemaining"
          :error="firewallError"
          class="mb-3"
        />
        <p class="m-0 mb-3">{{ t('wizard.start.background') }}</p>
        <template v-if="job">
          <div class="mb-3 flex items-center gap-3">
            <StatusPill :tone="jobTone(job.state)" dot>{{ jobStateLabel(job.state) }}</StatusPill>
            <JobLogLink :job="job.id" section="log" class="text-link underline-offset-2 hover:underline">
              {{ t('software.viewOutput') }}
            </JobLogLink>
          </div>
          <div
            v-if="progressPercent !== null && !jobFinal"
            class="mb-3 flex items-center gap-3"
          >
            <div
              class="h-2 flex-1 overflow-hidden rounded-full bg-track"
              role="progressbar"
              :aria-valuenow="progressPercent"
              aria-valuemin="0"
              aria-valuemax="100"
              :aria-label="t('wizard.start.title')"
            >
              <div class="h-full rounded-full bg-primary transition-[width]" :style="{ width: `${progressPercent}%` }" />
            </div>
            <span class="text-detail tabular-nums">{{ formatPercent(progressPercent, 0) }}</span>
          </div>
          <Notice v-if="job.state === 'succeeded'" tone="success" class="mb-3">{{ t('wizard.start.done') }}</Notice>
          <Notice v-else-if="jobFinal && jobErrorText" tone="destructive" class="mb-3">{{ jobErrorText }}</Notice>
          <pre
            v-if="logTail"
            tabindex="0"
            class="m-0 max-h-80 overflow-auto rounded-md bg-muted px-3 py-2.5 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap"
            dir="ltr"
          >{{ logTail }}</pre>
        </template>
        <div v-else class="flex items-center gap-2.5 text-muted-foreground" role="status">
          <LoaderCircle class="size-4 animate-spin" aria-hidden="true" />
          <span class="sr-only">{{ t('common.boot.loading') }}</span>
        </div>
        <div class="mt-4 flex flex-wrap items-center gap-2">
          <span class="flex-1" />
          <Button @click="router.replace(homeLocation(router))">{{ t('wizard.start.overview') }}</Button>
        </div>
      </section>
    </main>
  </div>
</template>
