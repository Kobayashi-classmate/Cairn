// SPDX-License-Identifier: AGPL-3.0-only
//
// How the firewall page names rules, forwards and changes.
import type { FirewallForward, FirewallRule, FirewallView, ForwardRequest, RuleProtocol, RuleRequest } from '@/api/firewall'
import { i18n } from '@/i18n'

export function protocolLabel(protocol: RuleProtocol): string {
  return i18n.global.t(`firewall.protocol.${protocol}`)
}

/** "Allow 80, 443 (TCP)". */
export function describeRule(rule: Pick<FirewallRule, 'action' | 'protocol' | 'ports'>): string {
  const { t } = i18n.global
  return t('firewall.rule.describe', {
    action: t(`firewall.action.${rule.action}`),
    ports: rule.ports.join(', '),
    protocol: protocolLabel(rule.protocol),
  })
}

/** The rule as a request, to put it back or change it. */
export function ruleRequest(rule: FirewallRule): RuleRequest {
  return { action: rule.action, protocol: rule.protocol, ports: [...rule.ports], sources: [...rule.sources], note: rule.note }
}

/** Where a forward leads: "this host, port 80" or "10.0.0.5:80". */
export function forwardTarget(forward: Pick<FirewallForward, 'toAddress' | 'toPort'>): string {
  const { t } = i18n.global
  return forward.toAddress ? `${forward.toAddress}:${forward.toPort}` : t('firewall.forward.thisHostPort', { port: forward.toPort })
}

/** "TCP 8090 to this host, port 80". */
export function describeForward(forward: Pick<FirewallForward, 'protocol' | 'port' | 'toAddress' | 'toPort'>): string {
  return i18n.global.t('firewall.forward.describe', {
    protocol: protocolLabel(forward.protocol),
    port: forward.port,
    target: forwardTarget(forward),
  })
}

/** The forward as a request, to put it back or change it. */
export function forwardRequest(forward: FirewallForward): ForwardRequest {
  const body: ForwardRequest = { protocol: forward.protocol, port: forward.port, toPort: forward.toPort }
  if (forward.toAddress) body.toAddress = forward.toAddress
  if (forward.note) body.note = forward.note
  return body
}

/** A pending change made elsewhere, by its kind ("rule.add", "ping", "enable"). */
export function pendingKindLabel(kind: string): string {
  const { t, te } = i18n.global
  const key = `firewall.pending.kind.${kind}`
  return te(key) ? t(key) : t('firewall.pending.kind.other')
}

type Protected = Pick<FirewallView, 'backend' | 'sshPorts' | 'sshAccess' | 'panelPorts' | 'panelAccess'>

function protectedNames(view: Protected) {
  return {
    backend: view.backend,
    ssh: view.sshPorts.map((port) => `${port}/tcp`).join(', '),
    panel: view.panelPorts.map((port) => `${port}/tcp`).join(', '),
    sshSources: (view.sshAccess.sources ?? []).join(', '),
    panelSources: (view.panelAccess.sources ?? []).join(', '),
  }
}

/**
 * What the firewall always lets in, for the "Always open" row: "SSH 22/tcp ·
 * panel 28443/tcp", with the sources each is limited to and what is closed
 * to other hosts (on the SSH page and in the panel settings).
 */
export function alwaysOpenText(view: Protected): string {
  const { t } = i18n.global
  const named = protectedNames(view)
  const open: string[] = []
  const closed: string[] = []
  const part = (who: 'ssh' | 'panel', mode: string) => {
    if (mode === 'closed') closed.push(who)
    else open.push(t(`firewall.basic.always.${who}${mode === 'sources' ? 'Sources' : ''}`, named))
  }
  part('ssh', view.sshAccess.mode)
  part('panel', view.panelAccess.mode)
  const list = open.length > 0 ? open.join(' · ') : t('firewall.basic.always.none')
  if (closed.length === 0) return list
  const what = closed.length === 2 ? 'both' : (closed[0] as string)
  return t('firewall.basic.always.closed', { list, closed: t(`firewall.basic.always.closedWho.${what}`) })
}

/** The confirmation of switching the firewall on: what stays open, as SSH and panel access are set. */
export function enableText(view: Protected): string {
  const { t } = i18n.global
  const named = protectedNames(view)
  const mode = (m: string) => ({ open: 'Open', sources: 'Sources', closed: 'Closed' })[m] ?? 'Open'
  return [
    t('firewall.enable.lead', named),
    t(`firewall.enable.panel${mode(view.panelAccess.mode)}`, named),
    t(`firewall.enable.ssh${mode(view.sshAccess.mode)}`, named),
  ].join(' ')
}
