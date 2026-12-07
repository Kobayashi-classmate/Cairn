// SPDX-License-Identifier: AGPL-3.0-only
//
// Listening on this machine only (settings › Panel) and the lowest TLS
// version (settings › Security), the states that need no real tunnel and
// change nothing on the server: the card's instructions (the tunnel's
// command through the address this browser uses, the localhost address
// with the entry path, the switch only once "the tunnel is open" is
// ticked); a switch waiting, as the server would describe it (answers
// rewritten in the browser): the countdown, no confirm button on a page
// that did not come through the tunnel, the button on one that did; the
// card in local scope; the firewall page's note in local scope; the TLS
// version of this connection on the security page, and the warning that
// choosing TLS 1.3 cuts off a browser on TLS 1.2. Nothing is saved. The
// tunnel address carries the secret entry path: masked until asked for.
// The pages are looked at in English (admin's account language is set
// for this file and put back after it).
import { expect, test, type Page, type Route } from '@playwright/test'
import { ENTRY, accountLocale, api, prefer, shot, signIn, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'

accountLocale(lang)

// rewrite answers GET path with the server's answer changed by edit.
async function rewrite(page: Page, path: string, edit: (body: any) => void) {
  await page.route(`**/api/v1${path}`, async (route: Route) => {
    if (route.request().method() !== 'GET') return route.fallback()
    const res = await route.fetch()
    const body = await res.json()
    edit(body)
    await route.fulfill({ response: res, json: body })
  })
}

function listenCard(page: Page) {
  return page.locator('[data-panel-listen]')
}

test('listen on this machine only: the instructions, and the switch only once the tunnel is open', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  const card = listenCard(page)
  await expect(card.getByRole('heading', { name: t(lang, 'settings.panelListen.title'), exact: true })).toBeVisible()
  await expect(card.locator('[data-listen-scope]')).toHaveText(t(lang, 'settings.panelListen.scopeAll'))
  const url = new URL(page.url())
  // The panel's own port, which the command and the address name: in this
  // harness the browser reaches it through a forwarded port of its own.
  const listen = await api<{ port: number }>(page, 'GET', '/settings/panel-listen')
  expect(listen.status).toBe(200)
  const port = listen.body.port
  const host = url.hostname.replace(/^\[(.*)\]$/, '$1')
  const server = /^(localhost|127(\.\d+){3}|::1)$/.test(host) ? 'SERVER' : host.replace(/\./g, '\\.')
  await expect(card.locator('[data-listen-command]')).toHaveText(new RegExp(`^ssh -N -L ${port}:127\\.0\\.0\\.1:${port}( -p \\d+)? USER@${server}$`))
  const address = card.locator('[data-listen-address]')
  if (ENTRY) {
    // Masked like the entry card's address, until asked for.
    await expect(address).toContainText(`https://localhost:${port}/••••`)
    await expect(address).not.toContainText(ENTRY)
    const toggle = card.getByRole('button', { name: t(lang, 'settings.panelListen.showAddress'), exact: true })
    await toggle.click()
    await expect(card.getByRole('button', { name: t(lang, 'settings.panelListen.hideAddress'), exact: true })).toHaveAttribute('aria-pressed', 'true')
  }
  await expect(address).toHaveText(`https://localhost:${port}/${ENTRY}`)
  const button = card.locator('[data-listen-switch]')
  await expect(button).toBeDisabled()
  await card.locator('[data-listen-ready]').click()
  await expect(button).toBeEnabled()
  await card.scrollIntoViewIfNeeded()
  await page.screenshot({ path: shot('131-listen-instructions'), fullPage: true })
  expect(errors).toEqual([])
})

test('listen on this machine only: a waiting switch counts down, confirmed only on the page that came the new way', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  let tunnel = false
  await rewrite(page, '/settings/panel-listen', (body) => {
    body.pending = { id: 'l0123456789abcde', from: 'all', to: 'local', expires: Math.floor(Date.now() / 1000) + 100, user: 'admin' }
    body.connection = { peer: tunnel ? '127.0.0.1' : '203.0.113.9', tunnel, outside: !tunnel }
  })
  await page.goto('/settings/panel')
  const card = listenCard(page)
  const banner = card.locator('[data-listen-pending]')
  await expect(banner).toBeVisible()
  await expect(banner.getByText(t(lang, 'settings.panelListen.pendingLocal'), { exact: true })).toBeVisible()
  await expect(banner).toContainText(/\(\d+ s\)/)
  await expect(card.locator('[data-listen-confirm]')).toHaveCount(0)
  await expect(card.locator('[data-listen-switch]')).toHaveCount(0)
  await card.scrollIntoViewIfNeeded()
  await page.screenshot({ path: shot('131-listen-waiting'), fullPage: true })

  tunnel = true
  await page.reload()
  await expect(card.locator('[data-listen-confirm]')).toBeVisible()
  await expect(card.getByText(t(lang, 'settings.panelListen.confirmHere'), { exact: true })).toBeVisible()
  await page.screenshot({ path: shot('131-listen-confirm'), fullPage: true })
  expect(errors).toEqual([])
})

test('listen on this machine only: a tab opened through the tunnel before the switch shows Confirm without a reload', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  let switched = false
  await rewrite(page, '/settings/panel-listen', (body) => {
    body.pending = switched
      ? { id: 'l0123456789abcde', from: 'all', to: 'local', expires: Math.floor(Date.now() / 1000) + 100, user: 'admin' }
      : null
    body.connection = { peer: '127.0.0.1', tunnel: true, outside: false }
  })
  await page.goto('/settings/panel')
  const card = listenCard(page)
  await expect(card.locator('[data-listen-scope]')).toBeVisible()
  await expect(card.locator('[data-listen-confirm]')).toHaveCount(0)
  // The switch is made in another tab.
  switched = true
  await expect(card.locator('[data-listen-confirm]')).toBeVisible({ timeout: 15_000 })
  expect(errors).toEqual([])
})

test('listen on this machine only: in force, the card offers the way back and the firewall says panel access does not apply', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await rewrite(page, '/settings/panel-listen', (body) => {
    body.scope = 'local'
    body.pending = null
  })
  await rewrite(page, '/firewall', (body) => {
    body.panelLocal = true
  })
  await page.goto('/settings/panel')
  const card = listenCard(page)
  await expect(card.locator('[data-listen-scope]')).toHaveText(t(lang, 'settings.panelListen.scopeLocal'))
  await expect(card.locator('[data-listen-switch]')).toHaveText(t(lang, 'settings.panelListen.toAll'))
  await expect(card.locator('[data-listen-ready]')).toHaveCount(0)
  await page.goto('/firewall')
  await expect(page.locator('[data-panel-local]')).toBeVisible()
  expect(errors).toEqual([])
})

test('lowest TLS version: this connection is shown, and TLS 1.3 warns a browser on 1.2 that it is cut off', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/security')
  const access = page
    .locator('section')
    .filter({ has: page.getByRole('heading', { name: t(lang, 'settings.security.groups.access'), exact: true }) })
  await expect(access.locator('[data-tls-connection]')).toHaveText(t(lang, 'settings.security.tls.connection', { version: '1.3' }))

  // As a browser on TLS 1.2 would hear it.
  await rewrite(page, '/settings/security', (body) => {
    body.client.tls = '1.2'
  })
  await page.reload()
  await expect(access.locator('[data-tls-connection]')).toHaveText(t(lang, 'settings.security.tls.connection', { version: '1.2' }))
  await access.getByRole('button', { name: t(lang, 'settings.security.change'), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'settings.security.groups.access') })
  await expect(sheet).toBeVisible()
  const label = t(lang, 'settings.security.items.tls_min_version.label')
  await sheet.getByRole('combobox', { name: label, exact: true }).click()
  await page.getByRole('option', { name: t(lang, 'settings.security.items.tls_min_version.options.1.3'), exact: true }).click()
  await expect(sheet.locator('[data-tls-cut-off]')).toBeVisible()
  await expect(sheet.getByText(t(lang, 'settings.security.items.tls_min_version.optionWarnings.1.3'), { exact: true })).toBeVisible()
  await page.screenshot({ path: shot('131-tls-cut-off'), fullPage: true })
  // Nothing saved.
  await page.keyboard.press('Escape')
  await expect(sheet).toBeHidden()
  expect(errors).toEqual([])
})
