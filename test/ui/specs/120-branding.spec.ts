// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's branding on the general settings: the sidebar title, the
// browser tab's title (empty: it follows the sidebar title), the logo
// (also the tab's icon; a small PNG chosen in the file chooser) and what
// the sidebar's server card shows (by default the address only, masked).
// The sign-in page shows the title and the logo before anyone signs in,
// and cairn-web writes the tab title (HTML-escaped) and the icon into the
// page it serves. "Use default" and empty titles bring the defaults back;
// whatever happens, they are put back at the end.
import { createHash } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, api, enter, prefer, shot, signIn, t, watchErrors, type Lang } from '../lib/panel'

test.describe.configure({ mode: 'serial' })

const lang: Lang = 'en'
const TITLE = 'UI Acc Panel'
// Characters that have to be escaped in the page cairn-web serves.
const TAB = 'UI Acc <Tab> & Co'
const DEFAULT_CARD = { hostname: false, address: true, os: false }
// A 2×2 PNG in the panel's accent colour: the same bytes every run.
const PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAYAAABytg0kAAAAEUlEQVR42mPgL8v7D8IMMAYAQIoHyUTQhN4AAAAASUVORK5CYII=',
  'base64',
)
const LOGO_URL = `/api/v1/branding/logo?v=${createHash('sha256').update(PNG).digest('hex').slice(0, 16)}`

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
// Every page has a title of its own: the tab reads "<page> · <name>".
const tabOf = (name: string) => new RegExp(` · ${escapeRe(name)}$`)

let originalLocale: string | null = null

async function restoreDefaults() {
  const s = await ApiSession.open()
  try {
    expect((await s.call('PUT', '/settings/branding', { title: '', tabTitle: '', card: DEFAULT_CARD })).status).toBe(200)
    expect((await s.call('DELETE', '/settings/branding/logo')).status).toBe(200)
  } finally {
    await s.close()
  }
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  originalLocale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
  // An earlier run that stopped halfway leaves nothing behind.
  await restoreDefaults()
})

test.afterAll(async () => {
  await restoreDefaults()
  if (originalLocale) {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale: originalLocale })
    await s.close()
  }
})

// The sidebar is the page's banner (the phone's top bar is hidden at this width).
const sidebar = (page: Page) => page.getByRole('banner')
const serverCard = (page: Page) => sidebar(page).getByRole('region', { name: t(lang, 'shell.server') })

async function host(page: Page): Promise<{ hostname: string; os: string; addresses: string[] }> {
  const r = await api(page, 'GET', '/system/host')
  expect(r.status).toBe(200)
  return r.body
}

test('defaults: Cairn in the sidebar and the tab, the default icon, a card with the masked address only', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/')
  await expect(sidebar(page).getByRole('link', { name: 'Cairn', exact: true })).toBeVisible()
  await expect(page).toHaveTitle(tabOf('Cairn'))
  await expect(page.locator('link[rel="icon"]')).toHaveAttribute('href', '/favicon.svg')
  const served = await (await page.request.get('/')).text()
  expect(served).toContain('<title>Cairn</title>')
  expect(served).toContain('href="/favicon.svg"')

  const h = await host(page)
  if (h.addresses.length === 0) {
    // Nothing to show: no card.
    await expect(serverCard(page)).toHaveCount(0)
  } else {
    const card = serverCard(page)
    await expect(card).toBeVisible()
    await expect(card.getByRole('button', { name: t(lang, 'shell.showAddress') })).toBeVisible()
    await expect(card).not.toContainText(h.hostname)
    if (h.os) await expect(card).not.toContainText(h.os)
  }
  await page.screenshot({ path: shot('120-defaults') })
  expect(errors).toEqual([])
})

test('settings: sidebar title, tab title, logo and server card change at once', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  await expect(page.getByRole('heading', { name: t(lang, 'settings.branding.title'), exact: true })).toBeVisible()
  const s = await ApiSession.open()
  try {
    // The sidebar title; the tab follows it while its own title is empty.
    const title = page.getByLabel(t(lang, 'settings.branding.sidebarTitle'), { exact: true })
    await expect(title).toHaveAttribute('placeholder', 'Cairn')
    await title.fill('two\tlines')
    await page.getByRole('button', { name: t(lang, 'settings.branding.saveTitle'), exact: true }).click()
    await expect(page.getByText(t(lang, 'errors.validation.rule.printable', { field: t(lang, 'common.field.title') }))).toBeVisible()
    expect((await s.call('GET', '/settings/branding')).body.title).toBe('')
    await title.fill(TITLE)
    await page.getByRole('button', { name: t(lang, 'settings.branding.saveTitle'), exact: true }).click()
    await expect(sidebar(page).getByRole('link', { name: TITLE, exact: true })).toBeVisible()
    await expect(page).toHaveTitle(tabOf(TITLE))

    // The tab's own title.
    const tab = page.getByLabel(t(lang, 'settings.branding.tabTitle'), { exact: true })
    await expect(tab).toHaveAttribute('placeholder', TITLE)
    await tab.fill(TAB)
    await page.getByRole('button', { name: t(lang, 'settings.branding.saveTabTitle'), exact: true }).click()
    await expect(page).toHaveTitle(tabOf(TAB))
    await expect(sidebar(page).getByRole('link', { name: TITLE, exact: true })).toBeVisible()

    // The logo, from the file chooser: the sidebar and the tab's icon show it.
    const chooser = page.waitForEvent('filechooser')
    await page.getByRole('button', { name: t(lang, 'settings.branding.upload'), exact: true }).click()
    await (await chooser).setFiles({ name: 'logo.png', mimeType: 'image/png', buffer: PNG })
    await expect(page.getByRole('img', { name: t(lang, 'settings.branding.logoPreview') })).toHaveAttribute('src', LOGO_URL)
    await expect(sidebar(page).locator('img')).toHaveAttribute('src', LOGO_URL)
    await expect(page.locator('link[rel="icon"]')).toHaveAttribute('href', LOGO_URL)
    await expect(page.getByRole('button', { name: t(lang, 'settings.branding.useDefault'), exact: true })).toBeVisible()
    const logo = await page.request.get(LOGO_URL)
    expect(logo.status()).toBe(200)
    expect(logo.headers()['content-type']).toBe('image/png')
    expect(logo.headers()['x-content-type-options']).toBe('nosniff')
    expect(Buffer.compare(await logo.body(), PNG)).toBe(0)

    // The server card: host name and operating system, no address.
    const h = await host(page)
    const field = (name: 'hostname' | 'address' | 'os') =>
      page.getByRole('switch', { name: t(lang, `settings.branding.cardField.${name}`), exact: true })
    await expect(field('address')).toBeChecked()
    await field('hostname').click()
    await expect(field('hostname')).toBeChecked()
    await field('os').click()
    await expect(field('os')).toBeChecked()
    await field('address').click()
    await expect(field('address')).not.toBeChecked()
    const card = serverCard(page)
    await expect(card).toContainText(h.hostname)
    if (h.os) await expect(card).toContainText(h.os)
    await expect(card.getByRole('button', { name: t(lang, 'shell.showAddress') })).toHaveCount(0)
    await expect(card.getByRole('button', { name: t(lang, 'shell.hideAddress') })).toHaveCount(0)
    await page.screenshot({ path: shot('120-settings-changed'), fullPage: true })

    // All off: no card, as the help text says.
    await expect(page.getByText(t(lang, 'settings.branding.cardHint'))).toBeVisible()
    await field('hostname').click()
    await expect(field('hostname')).not.toBeChecked()
    await field('os').click()
    await expect(field('os')).not.toBeChecked()
    await expect(serverCard(page)).toHaveCount(0)
    // The address again: the default card.
    await field('address').click()
    await expect(field('address')).toBeChecked()
    if (h.addresses.length > 0) await expect(serverCard(page)).toBeVisible()

    const stored = (await s.call('GET', '/settings/branding')).body
    expect(stored.title).toBe(TITLE)
    expect(stored.tabTitle).toBe(TAB)
    expect(stored.card).toEqual(DEFAULT_CARD)
    expect(stored.logo?.url).toBe(LOGO_URL)
    expect(stored.logo?.type).toBe('image/png')
  } finally {
    await s.close()
  }
  expect(errors).toEqual([])
})

test('the sign-in page shows the title and the logo; the page served carries the tab title and icon', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await enter(page)
  const served = await (await page.request.get('/login')).text()
  expect(served).toContain('<title>UI Acc &lt;Tab&gt; &amp; Co</title>')
  expect(served).toContain(`href="${LOGO_URL}"`)
  expect(served).not.toContain('<Tab>')

  await page.goto('/login')
  await expect(page.getByRole('button', { name: t(lang, 'auth.login.submit') })).toBeVisible()
  const card = page.getByRole('main')
  await expect(card.getByText(TITLE, { exact: true })).toBeVisible()
  await expect(card.locator('img').first()).toHaveAttribute('src', LOGO_URL)
  await expect(page).toHaveTitle(tabOf(TAB))
  await expect(page.locator('link[rel="icon"]')).toHaveAttribute('href', LOGO_URL)
  // With a title of its own, nothing on the page names the software or its
  // version, the password hint included.
  await expect(page.locator('body')).not.toContainText('Cairn')
  const { version } = (await (await page.request.get('/api/v1/meta')).json()) as { version: string }
  await expect(page.locator('body')).not.toContainText(version)
  await page.screenshot({ path: shot('120-sign-in') })
  expect(errors).toEqual([])
})

test('the account menu tells the version and links to its source', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  const version = (await (await page.request.get('/api/v1/meta')).json()).version as string
  // getByRole leaves out the hidden copy of the menu (phones have their own).
  await page.getByRole('button', { name: new RegExp(`^${t(lang, 'shell.accountMenu')}`) }).first().click()
  const menu = page.getByRole('menu')
  await expect(menu.getByText(t(lang, 'shell.version', { version }), { exact: true })).toBeVisible()
  const source = menu.getByRole('menuitem', { name: t(lang, 'shell.source') })
  const release = /^\d+\.\d+\.\d+(-(alpha|beta|rc)\.\d+)?$/.test(version)
  await expect(source).toHaveAttribute('href', release
    ? `https://github.com/Kobayashi-classmate/Cairn/tree/v${version}`
    : 'https://github.com/Kobayashi-classmate/Cairn')
  await expect(source).toHaveAttribute('target', '_blank')
  await page.keyboard.press('Escape')
  expect(errors).toEqual([])
})

test('use default and empty titles bring Cairn back', async ({ page }) => {
  // A browser may still ask for the removed logo once.
  const errors = watchErrors(page, ['request.not_found'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  await page.getByRole('button', { name: t(lang, 'settings.branding.useDefault'), exact: true }).click()
  const dialog = page.getByRole('alertdialog', { name: t(lang, 'settings.branding.resetTitle') })
  await dialog.getByRole('button', { name: t(lang, 'settings.branding.resetConfirm') }).click()
  await expect(dialog).toBeHidden()
  await expect(page.locator('link[rel="icon"]')).toHaveAttribute('href', '/favicon.svg')
  await expect(sidebar(page).locator('img')).toHaveCount(0)
  await expect(page.getByRole('button', { name: t(lang, 'settings.branding.useDefault'), exact: true })).toHaveCount(0)

  await page.getByLabel(t(lang, 'settings.branding.tabTitle'), { exact: true }).fill('')
  await page.getByRole('button', { name: t(lang, 'settings.branding.saveTabTitle'), exact: true }).click()
  await expect(page).toHaveTitle(tabOf(TITLE))
  await page.getByLabel(t(lang, 'settings.branding.sidebarTitle'), { exact: true }).fill('')
  await page.getByRole('button', { name: t(lang, 'settings.branding.saveTitle'), exact: true }).click()
  await expect(sidebar(page).getByRole('link', { name: 'Cairn', exact: true })).toBeVisible()
  await expect(page).toHaveTitle(tabOf('Cairn'))

  const served = await (await page.request.get('/')).text()
  expect(served).toContain('<title>Cairn</title>')
  expect(served).toContain('href="/favicon.svg"')
  expect((await page.request.get(LOGO_URL)).status()).toBe(404)
  test.info().annotations.push({ type: 'errors seen', description: errors.join('\n') })
  expect(errors).toEqual([])
})
