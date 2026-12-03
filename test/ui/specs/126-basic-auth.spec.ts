// SPDX-License-Identifier: AGPL-3.0-only
//
// Basic Auth behind the entry path, on the general settings. Its form
// sheet checks the user name and the password's repetition before any
// request; turned on (re-authenticated), this browser stays in and a
// reload asks for nothing. A fresh browser that opened the entry address
// gets the browser's own prompt (a 401 with WWW-Authenticate, whose page
// names nothing); one without the entry's cookie still gets the plain 404
// and no prompt; one with the credentials goes on to the sign-in page,
// one with a wrong password is asked again. When this browser's Basic
// Auth cookie is gone, the page does not take it for an ended session: it
// reloads, and the browser asks. Turned off from a browser that has the
// credentials, a fresh browser goes straight to the sign-in page again.
// Basic Auth is off before and after, also after a failure: the other
// specs pass the gate without it.
import { expect, request, test, type Browser, type BrowserContextOptions } from '@playwright/test'
import { ADMIN, ApiSession, ENTRY, enterApi, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const BASIC = { username: 'ui-gate', password: 'ui-basic-password-1' }
const BASIC_COOKIE = '__Host-cairn_basic'
const REALM = 'Basic realm="Restricted", charset="UTF-8"'
const entryPath = '/' + ENTRY

// Turns Basic Auth off through the API, from a session that sends the
// credentials (harmless while it is off).
async function basicOff(): Promise<void> {
  const ctx = await request.newContext({
    baseURL: process.env.CAIRN_URL ?? 'https://127.0.0.1:28443',
    ignoreHTTPSErrors: true,
    httpCredentials: { ...BASIC, send: 'always' },
  })
  try {
    await enterApi(ctx)
    const login = await ctx.post('/api/v1/auth/login', { headers: { 'X-Cairn-Request': '1' }, data: ADMIN })
    const key = (await login.json().catch(() => ({}))).sessionKey as string | undefined
    if (!key) throw new Error(`sign-in for the clean-up: ${login.status()}`)
    const headers = { 'X-Cairn-Session': key }
    try {
      const state = await (await ctx.get('/api/v1/settings/basic-auth', { headers })).json()
      if (state.enabled) {
        expect((await ctx.post('/api/v1/auth/elevate', { headers, data: { password: ADMIN.password } })).status()).toBe(200)
        const off = await ctx.delete('/api/v1/settings/basic-auth', { headers })
        expect(off.status(), await off.text()).toBe(200)
      }
    } finally {
      await ctx.post('/api/v1/auth/logout', { headers })
    }
  } finally {
    await ctx.dispose()
  }
}

// A browser of its own (no cookies), with the given credentials if any.
async function fresh(browser: Browser, opts: BrowserContextOptions = {}) {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, ...opts })
  const page = await ctx.newPage()
  await prefer(page, { lang })
  return { ctx, page }
}

// The account's language decides the page's once signed in: the spec's
// for its run, the earlier one put back after it.
let locale: string | null = null

test.beforeAll(async () => {
  await basicOff()
  const s = await ApiSession.open()
  locale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
})

test.afterAll(async () => {
  await basicOff()
  if (locale) {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale })
    await s.close()
  }
})

test('Basic Auth: turned on in its sheet, fresh browsers are asked, the credentials pass, turned off', async ({ page, browser }) => {
  // Answers of Basic Auth met on purpose: the reload once this browser's
  // cookie is gone shows its 401 page.
  const errors = watchErrors(page, ['401'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toBeVisible()
  const card = page.locator('section').filter({ has: page.getByRole('heading', { name: t(lang, 'settings.basicAuth.title'), exact: true }) })
  await expect(card.getByText(t(lang, 'settings.basicAuth.offText'))).toBeVisible()

  // The sheet checks its fields before any request.
  await card.getByRole('button', { name: t(lang, 'settings.basicAuth.turnOn'), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'settings.basicAuth.onTitle') })
  await expect(sheet).toBeVisible()
  const username = sheet.getByLabel(t(lang, 'common.field.username'), { exact: true })
  const password = sheet.getByLabel(t(lang, 'common.field.password'), { exact: true })
  const confirm = sheet.getByLabel(t(lang, 'common.field.passwordConfirm'), { exact: true })
  const submit = sheet.getByRole('button', { name: t(lang, 'settings.basicAuth.onSubmit'), exact: true })
  await username.fill('ui:gate')
  await password.fill(BASIC.password)
  await confirm.fill(BASIC.password + 'x')
  await submit.click()
  await expect(sheet.getByText(t(lang, 'errors.validation.rule.pattern', { field: t(lang, 'common.field.username') }))).toBeVisible()
  await expect(sheet.getByText(t(lang, 'errors.validation.rule.mismatch', { field: t(lang, 'common.field.passwordConfirm') }))).toBeVisible()

  // Saved with a re-authentication: this browser got its cookie with the
  // answer and is not asked, also after a reload.
  await username.fill(BASIC.username)
  await confirm.fill(BASIC.password)
  await submit.click()
  await stepUpIfAsked(page, lang, { withinMs: 8000 })
  await expect(page.getByText(t(lang, 'settings.basicAuth.saved', { username: BASIC.username }))).toBeVisible()
  await expect(card.getByText(t(lang, 'settings.basicAuth.onText', { username: BASIC.username }))).toBeVisible()
  const cookie = (await page.context().cookies()).find((c) => c.name === BASIC_COOKIE)
  expect(cookie, 'the Basic Auth cookie').toBeTruthy()
  expect(cookie!.httpOnly && cookie!.secure && cookie!.sameSite === 'Lax').toBe(true)
  await page.screenshot({ path: shot('126-basic-auth-on'), fullPage: true })
  expect((await page.reload())?.status()).toBe(200)
  await expect(card.getByText(t(lang, 'settings.basicAuth.onText', { username: BASIC.username }))).toBeVisible()

  // A fresh browser past the entry: asked, by a page that names nothing.
  const asked = await fresh(browser)
  try {
    const r = await asked.page.goto(entryPath)
    expect(r?.status()).toBe(401)
    expect(r?.headers()['www-authenticate']).toBe(REALM)
    expect(await asked.page.locator('body').innerText()).not.toMatch(/cairn/i)
    await asked.page.screenshot({ path: shot('126-basic-auth-asked') })
  } finally {
    await asked.ctx.close()
  }
  // Without the entry's cookie: the plain 404, no prompt.
  if (ENTRY) {
    const outside = await fresh(browser, { httpCredentials: BASIC })
    try {
      const r = await outside.page.goto('/login')
      expect(r?.status()).toBe(404)
      expect(r?.headers()['www-authenticate']).toBeUndefined()
    } finally {
      await outside.ctx.close()
    }
  }
  // A wrong password is asked again; the right one leads to the sign-in
  // page.
  const wrong = await fresh(browser, { httpCredentials: { username: BASIC.username, password: 'not-the-password' } })
  try {
    expect((await wrong.page.goto(entryPath))?.status()).toBe(401)
  } finally {
    await wrong.ctx.close()
  }
  const right = await fresh(browser, { httpCredentials: BASIC })
  try {
    await right.page.goto(entryPath)
    await expect(right.page).toHaveURL(/\/login/)
    await expect(right.page.getByRole('button', { name: t(lang, 'auth.login.submit') })).toBeVisible()
    expect((await right.ctx.cookies()).some((c) => c.name === BASIC_COOKIE)).toBe(true)
  } finally {
    await right.ctx.close()
  }

  // This browser's cookie gone, as when its time ran out: the next API
  // request meets Basic Auth, and the page reloads (no sign-in page, no
  // "session expired"); this browser has no credentials to give, so the
  // reload shows Basic Auth's 401.
  const reloaded = page.waitForResponse((r) => r.request().isNavigationRequest() && r.status() === 401)
  await page.context().clearCookies({ name: BASIC_COOKIE })
  await page.getByRole('link', { name: t(lang, 'settings.nav.sessions') }).first().click()
  await reloaded
  await expect(page.locator('body')).toHaveText('401 Unauthorized')
  expect(new URL(page.url()).pathname).not.toBe('/login')
  await page.screenshot({ path: shot('126-basic-auth-reloaded') })

  // Turned off from a browser that has the credentials: re-authenticated,
  // and a fresh browser goes straight to the sign-in page again.
  const admin = await fresh(browser, { httpCredentials: BASIC })
  try {
    await signIn(admin.page, lang)
    await admin.page.goto('/settings/panel')
    const adminCard = admin.page
      .locator('section')
      .filter({ has: admin.page.getByRole('heading', { name: t(lang, 'settings.basicAuth.title'), exact: true }) })
    await adminCard.getByRole('button', { name: t(lang, 'settings.basicAuth.turnOff'), exact: true }).click()
    const dialog = admin.page.getByRole('alertdialog', { name: t(lang, 'settings.basicAuth.offTitle') })
    await dialog.getByRole('button', { name: t(lang, 'settings.basicAuth.turnOff'), exact: true }).click()
    await stepUpIfAsked(admin.page, lang, { withinMs: 8000 })
    await expect(admin.page.getByText(t(lang, 'settings.basicAuth.turnedOff'))).toBeVisible()
    await expect(adminCard.getByText(t(lang, 'settings.basicAuth.offText'))).toBeVisible()
    await admin.page.screenshot({ path: shot('126-basic-auth-off'), fullPage: true })
  } finally {
    await admin.ctx.close()
  }
  const open = await fresh(browser)
  try {
    await open.page.goto(entryPath)
    await expect(open.page).toHaveURL(/\/login/)
  } finally {
    await open.ctx.close()
  }
  // The only page errors: the reload that met Basic Auth, and code the page
  // loaded after the cookie was gone and before the reload (a failed chunk
  // asks the API, which meets Basic Auth and reloads).
  expect(errors.filter((e) => !/^401 GET \/(settings|assets)\//.test(e))).toEqual([])
})
