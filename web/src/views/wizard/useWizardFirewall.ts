// SPDX-License-Identifier: AGPL-3.0-only
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError, isStepUpRequired } from '@/api/client'
import {
  enableFirewall,
  fetchFirewall,
  fetchFirewallPlan,
  type FirewallPlan,
  type FirewallView,
} from '@/api/firewall'
import { fetchJob, type Job } from '@/api/jobs'
import { useFirewallConfirm } from '@/composables/useFirewallConfirm'
import { errorMessage, errorText } from '@/i18n/errors'
import { isFinalState } from '@/jobs/labels'

/** How often the enable job is asked about while it runs. */
const POLL_MS = 1000
/**
 * How long the panel is asked again when it cannot be reached after the
 * job: rules that lock it out are rolled back within a minute.
 */
const UNREACHABLE_MS = 90_000

/**
 * Where the firewall stands for the wizard: already on (the installer
 * switched it on), off and possible to switch on, or off and impossible
 * here (no systemd, no backend, two firewalls, a change waiting).
 */
export type WizardFirewallState = 'on' | 'available' | 'unavailable'

/**
 * Switching it on while the wizard finishes: running the enable job,
 * confirming over a new connection, and how that ended.
 */
export type WizardFirewallPhase = 'idle' | 'enabling' | 'confirming' | 'on' | 'failed' | 'rolledBack'

/**
 * The first-run wizard's firewall step. It shows what switching the
 * firewall on would keep open and close (the helper works it out, as
 * switching on does it; `web` opens 80 and 443 when there are no rules
 * yet) and, when the wizard finishes, switches it on like the firewall
 * page: an enable job, then the change confirmed over a new connection
 * (useFirewallConfirm), or rolled back after a minute. Nothing it does
 * throws but a declined re-authentication: a failure or a rollback is
 * kept in `phase` and `error` to be shown, and the wizard goes on.
 */
export function useWizardFirewall(web: () => boolean) {
  const { t } = useI18n()
  const status = ref<FirewallView | null>(null)
  const plan = ref<FirewallPlan | null>(null)
  const loading = ref(false)
  const loadError = ref<unknown>(null)
  /** Switch the firewall on when the wizard finishes (the default). */
  const wanted = ref(true)
  const phase = ref<WizardFirewallPhase>('idle')
  /** Why switching on failed or was rolled back, when known. */
  const error = ref<string>('')
  const confirmer = useFirewallConfirm(() => {})
  /** The `web` the plan was asked with: switching on does the same. */
  let planWeb = false
  let loadSeq = 0
  let stopped = false
  onBeforeUnmount(() => (stopped = true))

  function stateOf(current: FirewallView): WizardFirewallState {
    if (current.enabled) return 'on'
    if (!current.systemd || !current.backend || current.conflict || current.pending) return 'unavailable'
    return 'available'
  }

  const state = computed<WizardFirewallState | null>(() => (status.value ? stateOf(status.value) : null))

  /** Why it cannot be switched on here. */
  const unavailableText = computed(() => {
    const current = status.value
    if (!current) return ''
    if (!current.systemd) return t('firewall.noSystemd')
    if (!current.backend) return t('firewall.noBackend')
    if (current.conflict) return errorText('firewall.conflict', { conflict: current.conflict }) ?? ''
    if (current.pending) return errorText('firewall.pending') ?? ''
    return ''
  })

  /** The firewall comes on when the wizard finishes. */
  const willSwitchOn = computed(() => state.value === 'available' && wanted.value)
  const busy = computed(() => phase.value === 'enabling' || phase.value === 'confirming')

  /** Loads the status and, while the firewall can be switched on, the plan for the current choice of software. */
  async function load() {
    if (phase.value !== 'idle') return
    const mine = ++loadSeq
    const withWeb = web()
    loading.value = true
    loadError.value = null
    try {
      const current = await fetchFirewall()
      const next = stateOf(current) === 'available' ? await fetchFirewallPlan(withWeb) : null
      if (mine !== loadSeq) return
      status.value = current
      plan.value = next
      planWeb = withWeb
    } catch (err) {
      if (mine === loadSeq) loadError.value = err
    } finally {
      if (mine === loadSeq) loading.value = false
    }
  }

  function sleep(ms: number): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, ms))
  }

  /**
   * Waits for the enable job to end (or the page to go). Trouble reaching
   * the panel meanwhile is waited out: rules that lock it out are rolled
   * back within a minute.
   */
  async function finished(job: Job): Promise<Job> {
    let current = job
    while (!stopped && !isFinalState(current.state)) {
      await sleep(POLL_MS)
      try {
        current = await fetchJob(job.id)
      } catch (err) {
        if (isApiError(err) && (err.status === 401 || err.status === 403 || err.status === 404)) throw err
      }
    }
    return current
  }

  /** The firewall's status after the job, asked again while the panel cannot be reached. */
  async function statusNow(): Promise<FirewallView> {
    const giveUp = Date.now() + UNREACHABLE_MS
    for (;;) {
      try {
        return await fetchFirewall()
      } catch (err) {
        const answered = isApiError(err) && err.status > 0 && err.status < 500
        if (answered || stopped || Date.now() > giveUp) throw err
      }
      await sleep(POLL_MS)
    }
  }

  function fail(err: unknown) {
    phase.value = 'failed'
    error.value = errorMessage(err)
  }

  /**
   * Switches the firewall on as planned and confirms it. Rejects only
   * when the user declined to re-authenticate (nothing was done then);
   * everything else ends in `phase`.
   */
  async function switchOn(): Promise<void> {
    if (!willSwitchOn.value || phase.value !== 'idle') return
    phase.value = 'enabling'
    error.value = ''
    let job: Job
    try {
      job = await enableFirewall({ web: planWeb })
    } catch (err) {
      if (isStepUpRequired(err)) {
        phase.value = 'idle'
        throw err
      }
      fail(err)
      return
    }
    try {
      job = await finished(job)
    } catch (err) {
      fail(err)
      return
    }
    if (stopped) return
    if (job.state !== 'succeeded') {
      phase.value = 'failed'
      error.value = (job.error && errorText(job.error.code, job.error.params)) || t('errors.unknown')
      return
    }
    let current: FirewallView
    try {
      current = await statusNow()
    } catch (err) {
      fail(err)
      return
    }
    if (stopped) return
    status.value = current
    const made = job.params.pending
    const waiting = current.pending
    if (!waiting || waiting.id !== made) {
      // Nothing left to confirm: kept already, rolled back while the panel
      // could not be reached, or changed elsewhere since.
      if (current.enabled) phase.value = 'on'
      else if (current.lastRollback && current.lastRollback.id === made) phase.value = 'rolledBack'
      else fail(null)
      return
    }
    phase.value = 'confirming'
    const kept = await confirmer.confirm(waiting, { summary: t('firewall.summary.enable') })
    if (stopped) return
    phase.value = kept ? 'on' : 'rolledBack'
    // Refused rather than unreachable: say why.
    const why = confirmer.unconfirmed.value
    error.value = !kept && why ? errorMessage(why) : ''
  }

  return {
    status,
    plan,
    loading,
    loadError,
    wanted,
    state,
    unavailableText,
    willSwitchOn,
    phase,
    busy,
    error,
    remaining: confirmer.remaining,
    load,
    switchOn,
  }
}
