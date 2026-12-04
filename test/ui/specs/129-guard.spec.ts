// SPDX-License-Identifier: AGPL-3.0-only
//
// Intrusion prevention, the firewall page's "Intrusion prevention" tab:
// the tab opens on its own (it does not depend on the firewall); the
// never-block list holds the browser's address 10.0.2.2, which the
// installer put there (origin "install"); the guard switched off and on
// again (re-authenticated, each after a confirmation); the SSH source's
// failures and window changed in its dialog and kept after a reload; an
// entry of the never-block list added and removed; a documentation
// address (203.0.113.77) blocked by hand and unblocked again; the
// browser's own address refused by the page, and by the server (its
// error code) when asked directly. Everything is put back as it was.
import { expect, test, type Locator, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const BANNED = '203.0.113.77'
const NETWORK = '198.51.100.0/24'
const NOTE = 'g2 spec'

let original: { enabled: boolean; ssh: unknown; panel: unknown } | null = null
let locale: string | null = null

test.beforeAll(async () => {
  const s = await ApiSession.open()
  locale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  const r = await s.call('GET', '/guard')
  expect(r.status, JSON.stringify(r.body)).toBe(200)
  original = { enabled: r.body.enabled, ssh: r.body.ssh, panel: r.body.panel }
  // The installer turned it on and put the browser's address on the list.
  expect(r.body.configured).toBe(true)
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  await s.elevate()
  if (original) await s.call('PUT', '/guard/settings', original)
  await s.call('DELETE', `/guard/allow?address=${encodeURIComponent(NETWORK)}`)
  await s.call('POST', '/guard/unban', { address: BANNED })
  if (locale) await s.call('PUT', '/me/locale', { locale })
  await s.close()
})

function card(page: Page, attr: string): Locator {
  return page.locator(`[${attr}]`)
}

function rowOf(table: Locator, text: string): Locator {
  return table.getByRole('row').filter({ hasText: text })
}

async function rowAction(page: Page, row: Locator, more: string, action: string) {
  await row.getByRole('button', { name: more }).click()
  await page.getByRole('menuitem', { name: action, exact: true }).click()
}

async function confirmDialog(page: Page, title: string, button: string) {
  const dialog = page.getByRole('alertdialog', { name: title })
  await expect(dialog).toBeVisible()
  await dialog.getByRole('button', { name: button, exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 4000 })
  await expect(dialog).toBeHidden()
}

test('intrusion prevention: switch, sources, never-block list, manual block', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/firewall?tab=guard')
  // The tab bar is a row of links (the tab's name may carry the number of blocks).
  const tab = page.getByRole('navigation', { name: t(lang, 'firewall.title'), exact: true }).getByRole('link', { name: t(lang, 'guard.tab') })
  await expect(tab).toHaveAttribute('aria-current', 'page')
  await expect(page.getByText(t(lang, 'guard.intro'), { exact: true })).toBeVisible()
  const state = card(page, 'data-guard-state')
  await expect(state).toBeVisible()
  await expect(page.locator('[data-guard-console]')).toContainText('sudo cairn guard unban --all')

  // The installer's entry: the address the browser comes from.
  const s = await ApiSession.open()
  const clientIp: string = (await s.call('GET', '/guard')).body.clientIp
  expect(clientIp).toBe('10.0.2.2')
  const allow = card(page, 'data-guard-allow')
  const installed = rowOf(allow, '10.0.2.2')
  await expect(installed.locator('[data-guard-origin="install"]')).toHaveText(t(lang, 'guard.allow.origin.install'))
  await page.screenshot({ path: shot('129-guard'), fullPage: true })

  // Off, then on again: each confirmed, re-authenticated.
  const toggle = state.getByRole('switch', { name: t(lang, 'guard.switch') })
  await expect(toggle).toBeChecked()
  await toggle.click()
  await confirmDialog(page, t(lang, 'guard.disable.title'), t(lang, 'guard.disable.submit'))
  await expect(page.getByText(t(lang, 'guard.off'), { exact: true })).toBeVisible()
  await expect(state.getByText(t(lang, 'guard.state.off'), { exact: true })).toBeVisible()
  await expect(toggle).not.toBeChecked()
  expect((await s.call('GET', '/guard')).body.enabled).toBe(false)
  await toggle.click()
  await confirmDialog(page, t(lang, 'guard.enable.title'), t(lang, 'guard.enable.submit'))
  await expect(page.getByText(t(lang, 'guard.on'), { exact: true })).toBeVisible()
  await expect(state.getByText(t(lang, 'guard.state.running'), { exact: true })).toBeVisible({ timeout: 15_000 })
  await expect(toggle).toBeChecked()

  // The SSH source: 7 failures within 15 minutes.
  const ssh = page.locator('[data-guard-source="ssh"]')
  await ssh.getByRole('button', { name: t(lang, 'guard.editSource'), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'guard.editTitle', { source: t(lang, 'guard.sources.ssh.title') }) })
  await expect(sheet).toBeVisible()
  // Harsh values are warned of, with the way back from the console.
  await sheet.getByLabel(t(lang, 'guard.field.failures'), { exact: true }).fill('3')
  await expect(sheet.locator('[data-guard-harsh]')).toHaveText(t(lang, 'guard.field.harsh'))
  await sheet.getByLabel(t(lang, 'guard.field.failures'), { exact: true }).fill('7')
  await expect(sheet.locator('[data-guard-harsh]')).toHaveCount(0)
  await sheet.getByLabel(t(lang, 'guard.field.window'), { exact: true }).fill('15')
  await sheet.getByRole('combobox', { name: t(lang, 'guard.field.unit', { name: t(lang, 'guard.field.window') }) }).click()
  await page.getByRole('option', { name: t(lang, 'settings.security.units.minute'), exact: true }).click()
  await sheet.getByRole('button', { name: t(lang, 'guard.save'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 4000 })
  await expect(sheet).toBeHidden()
  const rule = ssh.locator('[data-guard-rule]')
  await expect(rule).toContainText('7 failures in 15 minutes')
  expect((await page.reload())?.status()).toBe(200)
  await expect(page.locator('[data-guard-source="ssh"] [data-guard-rule]')).toContainText('7 failures in 15 minutes')
  const saved = (await s.call('GET', '/guard')).body
  expect(saved.ssh).toMatchObject({ max_failures: 7, window_seconds: 900 })
  // The panel's source was left as it was.
  expect(saved.panel).toEqual(original!.panel)

  // A network on the never-block list, and off it again.
  await allow.getByRole('button', { name: t(lang, 'guard.allow.add'), exact: true }).click()
  const add = page.getByRole('dialog', { name: t(lang, 'guard.allow.addTitle') })
  await add.getByLabel(t(lang, 'guard.allow.column.address'), { exact: true }).fill(NETWORK)
  await add.getByLabel(t(lang, 'guard.allow.note'), { exact: true }).fill(NOTE)
  await add.getByRole('button', { name: t(lang, 'guard.allow.submit'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 4000 })
  await expect(add).toBeHidden()
  const entry = rowOf(allow, NETWORK)
  await expect(entry).toContainText(NOTE)
  await expect(entry.locator('[data-guard-origin="panel"]')).toBeVisible()
  await rowAction(page, entry, t(lang, 'guard.allow.more', { address: NETWORK }), t(lang, 'guard.allow.delete'))
  await confirmDialog(page, t(lang, 'guard.allow.deleteTitle', { address: NETWORK }), t(lang, 'guard.allow.delete'))
  await expect(rowOf(allow, NETWORK)).toHaveCount(0)

  // A documentation address blocked by hand for an hour, then unblocked.
  const bans = card(page, 'data-guard-bans')
  await bans.getByRole('button', { name: t(lang, 'guard.ban.add'), exact: true }).click()
  let ban = page.getByRole('dialog', { name: t(lang, 'guard.ban.title') })
  await ban.getByLabel(t(lang, 'guard.ban.address'), { exact: true }).fill(BANNED)
  await ban.getByRole('button', { name: t(lang, 'guard.ban.submit'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 4000 })
  await expect(ban).toBeHidden()
  await expect(page.getByText(t(lang, 'guard.ban.done', { address: BANNED }), { exact: true })).toBeVisible()
  const banned = rowOf(bans, BANNED)
  await expect(banned).toContainText(t(lang, 'guard.where.all'))
  await expect(banned).toContainText(t(lang, 'guard.source.manual'))
  await page.screenshot({ path: shot('129-guard-banned'), fullPage: true })
  await rowAction(page, banned, t(lang, 'guard.bans.more', { address: BANNED }), t(lang, 'guard.bans.unban'))
  await confirmDialog(page, t(lang, 'guard.bans.unbanTitle', { address: BANNED }), t(lang, 'guard.bans.unban'))
  await expect(rowOf(bans, BANNED)).toHaveCount(0)

  // The browser's own address: refused by the page before any request...
  await bans.getByRole('button', { name: t(lang, 'guard.ban.add'), exact: true }).click()
  ban = page.getByRole('dialog', { name: t(lang, 'guard.ban.title') })
  await ban.getByLabel(t(lang, 'guard.ban.address'), { exact: true }).fill(clientIp)
  await expect(ban.getByText(t(lang, 'guard.ban.self', { address: clientIp }), { exact: true })).toBeVisible()
  await expect(ban.getByRole('button', { name: t(lang, 'guard.ban.submit'), exact: true })).toBeDisabled()
  await ban.getByRole('button', { name: t(lang, 'common.action.cancel'), exact: true }).click()
  await expect(ban).toBeHidden()
  // ...and by the server.
  await s.elevate()
  const refused = await s.call('POST', '/guard/ban', { address: clientIp, seconds: 3600 })
  expect(refused.status).toBe(400)
  expect(refused.body.error?.code ?? refused.body.code).toBe('guard.self_ban')
  await s.close()

  expect(errors).toEqual([])
})
