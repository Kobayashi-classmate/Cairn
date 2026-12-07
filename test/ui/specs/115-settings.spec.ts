// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-115 (and the page part of ACC-009): saving on the settings pages.
// Appearance (three theme cards, interface language), account (password
// form refuses a wrong current password; admin's password is not changed),
// sessions (signing out another session), API tokens (shown once, refused
// where re-authentication is needed, revoked), general (default language),
// the step-up switch (off: a fresh session is not asked; API tokens still
// are; on again without verifying), updates (check; the card of an
// interrupted update with "Try again", answered by a stubbed status), and
// notifications (a channel's test message, which fails to an unreachable
// address and says so). Everything changed is put back.
import { expect, test, type Page } from '@playwright/test'
import { ADMIN, ApiSession, api, ENTRY, enterApi, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const CHANNEL = 'ui-acc-webhook'
const TOKEN = 'ui-acc-token'

let original: { locale: string; theme: string; defaultLocale: string } | null = null

async function cleanup() {
  const s = await ApiSession.open()
  await s.elevate()
  await s.call('PUT', '/settings/step-up', { enabled: true })
  for (const c of (await s.call('GET', '/notify/channels')).body.channels ?? []) {
    if (c.name === CHANNEL) await s.call('DELETE', `/notify/channels/${c.id}`)
  }
  for (const tok of (await s.call('GET', '/me/tokens')).body.tokens ?? []) {
    if (tok.name === TOKEN) await s.call('DELETE', `/me/tokens/${tok.id}`)
  }
  if (original) {
    if (original.defaultLocale) await s.call('PUT', '/settings/default-locale', { locale: original.defaultLocale })
    await s.call('PUT', '/me/locale', { locale: original.locale })
    await s.call('PUT', '/me/theme', { theme: original.theme })
  }
  await s.close()
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  const me = (await s.call('GET', '/auth/me')).body.user
  const settings = (await s.call('GET', '/settings')).body
  original = { locale: me.locale, theme: me.theme ?? 'system', defaultLocale: settings.defaultLocale }
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
})

test.afterAll(cleanup)

// A language in a language menu, found by its lang attribute.
function langOption(page: Page, code: string) {
  return page.getByRole('option').filter({ has: page.locator(`[lang="${code}"]`) })
}

// A language in the default-language list, whose options are plain names.
function panelLangOption(page: Page, code: string) {
  const options = page.getByRole('option')
  return code === 'en' ? options.filter({ hasText: /^English$/ }) : options.filter({ hasNotText: /English/ }).first()
}

async function open(page: Page, path: string) {
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto(path)
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toBeVisible()
}

test('appearance: theme cards and interface language save to the account', async ({ page }) => {
  const errors = watchErrors(page)
  await open(page, '/settings/appearance')
  const themes = page.getByRole('radiogroup', { name: t(lang, 'common.theme.label') })
  await expect(themes.getByRole('radio')).toHaveCount(3)
  const s = await ApiSession.open()
  for (const mode of ['dark', 'light', 'system'] as const) {
    await themes.getByRole('radio', { name: new RegExp(`^${t(lang, `common.theme.${mode}`)}`) }).click()
    await expect.poll(async () => (await s.call('GET', '/auth/me')).body.user.theme).toBe(mode)
    if (mode !== 'system') {
      await expect.poll(() => page.evaluate(() => document.documentElement.classList.contains('dark'))).toBe(mode === 'dark')
      await page.screenshot({ path: shot(`115-appearance-${mode}`) })
    }
  }
  // The language applies at once and is saved.
  await page.getByLabel(t(lang, 'settings.appearance.language'), { exact: true }).click()
  await langOption(page, 'zh-CN').click()
  await expect(page.getByRole('heading', { level: 1, name: t('zh-CN', 'settings.title') })).toBeVisible()
  await expect.poll(async () => (await s.call('GET', '/auth/me')).body.user.locale).toBe('zh-CN')
  await page.getByLabel(t('zh-CN', 'settings.appearance.language'), { exact: true }).click()
  await langOption(page, 'en').click()
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toBeVisible()
  await expect.poll(async () => (await s.call('GET', '/auth/me')).body.user.locale).toBe('en')
  await s.close()
  expect(errors).toEqual([])
})

test('account: a wrong current password is refused in the password form', async ({ page }) => {
  const errors = watchErrors(page, ['auth.wrong_password', 'auth.invalid_credentials'])
  await open(page, '/settings/account')
  await page.getByRole('button', { name: t(lang, 'settings.account.passwordSubmit') }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'settings.account.password') })
  await sheet.getByLabel(t(lang, 'common.field.currentPassword'), { exact: true }).fill('not-the-password-1')
  await sheet.getByLabel(t(lang, 'common.field.newPassword'), { exact: true }).fill('ui-acc-never-set-1')
  await sheet.getByLabel(t(lang, 'common.field.passwordConfirm'), { exact: true }).fill('ui-acc-never-set-1')
  await sheet.getByRole('button', { name: t(lang, 'settings.account.passwordSubmit') }).click()
  await expect(sheet.locator('[aria-invalid="true"], [role="alert"]').first()).toBeVisible()
  await page.screenshot({ path: shot('115-account-wrong-password') })
  await page.keyboard.press('Escape')
  // The password is unchanged.
  await (await ApiSession.open()).close()
  expect(errors).toEqual([])
})

test('sessions: another session is listed and signed out from here', async ({ page, browser }) => {
  const other = await browser.newContext({ ignoreHTTPSErrors: true, userAgent: 'UiAccProbe/1.0 (session test)' })
  const theirs = await other.newPage()
  await prefer(theirs, { lang })
  await signIn(theirs, lang)
  const errors = watchErrors(page)
  await open(page, '/settings/sessions')
  const row = page.getByRole('row').filter({ hasText: 'UiAccProbe/1.0' })
  await expect(row).toHaveCount(1)
  await expect(page.getByRole('row').filter({ hasText: t(lang, 'settings.sessions.current') })).toHaveCount(1)
  await row.getByRole('button', { name: t(lang, 'settings.sessions.revoke') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(row).toHaveCount(0)
  await theirs.goto('/cron')
  await expect(theirs).toHaveURL(/\/login/)
  await other.close()
  expect(errors).toEqual([])
})

test('API tokens: the secret shows once, works for reads, is refused where re-authentication is needed, revoked', async ({ page, request }) => {
  const errors = watchErrors(page)
  await open(page, '/settings/tokens')
  await page.getByRole('button', { name: t(lang, 'tokens.create.title') }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'tokens.create.title') })
  await sheet.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(TOKEN)
  await sheet.getByText(t(lang, 'tokens.create.allPermissions')).click()
  await sheet.getByRole('button', { name: t(lang, 'tokens.create.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  const created = page.getByRole('alertdialog', { name: t(lang, 'tokens.created.title', { name: TOKEN }) })
  await expect(created).toBeVisible()
  const secret = (await created.locator('code').innerText()).trim()
  expect(secret.length).toBeGreaterThan(20)
  await created.getByRole('button', { name: t(lang, 'tokens.created.done') }).click()
  await page.reload()
  await expect(page.getByText(TOKEN, { exact: true })).toBeVisible()
  expect(await page.content()).not.toContain(secret)

  // A valid token passes the entry gate without its cookie: `request` has none.
  const base = process.env.CAIRN_URL ?? 'https://127.0.0.1:28443'
  const auth = { Authorization: `Bearer ${secret}` }
  expect((await request.get(`${base}/api/v1/system/overview`, { headers: auth, ignoreHTTPSErrors: true })).status()).toBe(200)
  const sensitive = await request.delete(`${base}/api/v1/users/999999`, { headers: auth, ignoreHTTPSErrors: true })
  expect(sensitive.status()).toBe(403)
  expect((await sensitive.json()).error.code).toBe('auth.step_up_required')

  await page.getByRole('button', { name: t(lang, 'tokens.revokeNamed', { name: TOKEN }) }).click()
  await page
    .getByRole('alertdialog', { name: t(lang, 'tokens.confirmRevoke.title', { name: TOKEN }) })
    .getByRole('button', { name: t(lang, 'tokens.revoke') })
    .click()
  // Exact: the closing confirmation's title names the token too.
  await expect(page.getByText(TOKEN, { exact: true })).toBeHidden()
  // Revoked, the token no longer passes the entry gate (its 404);
  // with the gate's cookie the request reaches the API, which refuses the
  // token itself (401).
  const revoked = () => request.get(`${base}/api/v1/system/overview`, { headers: auth, ignoreHTTPSErrors: true })
  if (ENTRY) {
    expect((await revoked()).status()).toBe(404)
    await enterApi(request)
  }
  expect((await revoked()).status()).toBe(401)
  expect(errors).toEqual([])
})

test('general: the default language is saved and put back', async ({ page }) => {
  const errors = watchErrors(page)
  await open(page, '/settings/panel')
  const select = page.getByLabel(t(lang, 'settings.panel.defaultLocale'), { exact: true })
  const s = await ApiSession.open()
  const before = (await s.call('GET', '/settings')).body.defaultLocale
  const other = { code: before === 'en' ? 'zh-CN' : 'en' }
  await select.click()
  await panelLangOption(page, other.code).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect.poll(async () => (await s.call('GET', '/settings')).body.defaultLocale).toBe(other.code)
  await select.click()
  await panelLangOption(page, before).click()
  await expect.poll(async () => (await s.call('GET', '/settings')).body.defaultLocale).toBe(before)
  await s.close()
  expect(errors).toEqual([])
})

test('step-up switch (settings › Security, sessions group): off needs a recent verification and stops the questions; tokens stay refused; on needs none', async ({ page }) => {
  const errors = watchErrors(page, ['users.not_found', '404'])
  await open(page, '/settings/security')
  const card = page
    .locator('section')
    .filter({ has: page.getByRole('heading', { name: t(lang, 'settings.security.groups.sessions'), exact: true }) })
  const row = card.locator('[data-setting="security.step_up"]')
  const name = t(lang, 'settings.security.items.step_up.label')
  const warning = t(lang, 'settings.security.items.step_up.optionWarnings.off')
  await expect(row.getByText(t(lang, 'common.status.on'), { exact: true })).toBeVisible()
  const change = async (expectAsked: boolean) => {
    await card.getByRole('button', { name: t(lang, 'settings.security.change'), exact: true }).click()
    const sheet = page.getByRole('dialog', { name: t(lang, 'settings.security.groups.sessions') })
    await expect(sheet).toBeVisible()
    await sheet.getByRole('switch', { name }).click()
    await sheet.getByRole('button', { name: t(lang, 'settings.security.save'), exact: true }).click()
    expect(await stepUpIfAsked(page, lang, { withinMs: expectAsked ? 8000 : 3000 })).toBe(expectAsked)
    await expect(sheet).toBeHidden()
  }
  // Turning it off asks to re-authenticate (this session is not verified yet).
  await change(true)
  await expect(row.getByText(t(lang, 'common.status.off'), { exact: true })).toBeVisible()
  await expect(card.getByText(warning)).toBeVisible()
  await page.screenshot({ path: shot('115-step-up-off'), fullPage: true })
  // The old route and field still say so.
  const s = await ApiSession.open()
  expect((await s.call('GET', '/settings')).body.stepUpRequired).toBe(false)
  await s.close()

  // A fresh browser session is not asked: a sensitive request reaches its handler.
  const fresh = await ApiSession.open()
  const probe = await fresh.call('DELETE', '/users/999999')
  expect(probe.body?.error?.code).not.toBe('auth.step_up_required')
  await fresh.close()

  // Back on, without verifying.
  await change(false)
  await expect(row.getByText(t(lang, 'common.status.on'), { exact: true })).toBeVisible()
  await expect(card.getByText(warning)).toBeHidden()
  const again = await ApiSession.open()
  expect((await again.call('DELETE', '/users/999999')).body?.error?.code).toBe('auth.step_up_required')
  await again.close()
  // The General page no longer has the switch (this page is still signed in:
  // the sign-in page would lead straight to the overview).
  await page.goto('/settings/panel')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toBeVisible()
  // Its cards have loaded (one of the last ones).
  await expect(page.locator('[data-panel-listen] [data-listen-scope]')).toBeVisible()
  await expect(page.getByRole('switch', { name: t(lang, 'settings.stepUp.title') })).toHaveCount(0)
  expect(errors).toEqual([])
})

test('updates: check, and the card of an interrupted update with its retry button (ACC-009)', async ({ page }) => {
  const errors = watchErrors(page)
  await open(page, '/settings/updates')
  await page.getByRole('button', { name: t(lang, 'updates.check') }).click()
  await page.screenshot({ path: shot('115-updates'), fullPage: true })

  // An interrupted update, as the server reports it after the unit was killed.
  const real = (await api(page, 'GET', '/updates')).body
  await page.route('**/api/v1/updates', (route) =>
    route.request().method() === 'GET'
      ? route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            ...real,
            job: {
              state: 'interrupted',
              version: '0.3.0',
              startedAt: Math.floor(Date.now() / 1000) - 120,
              finishedAt: Math.floor(Date.now() / 1000) - 60,
              error: 'the update stopped before it finished; check dpkg --audit',
              log: 'Unpacking cairn (0.3.0)...',
            },
          }),
        })
      : route.fallback(),
  )
  await page.reload()
  await expect(page.getByText(t(lang, 'updates.job.interruptedTitle', { version: '0.3.0' }))).toBeVisible()
  await expect(page.getByText(t(lang, 'updates.job.interrupted'))).toBeVisible()
  await expect(page.getByText(/dpkg --audit/)).toBeVisible()
  await expect(page.getByRole('button', { name: t(lang, 'updates.job.retry', { version: '0.3.0' }) })).toBeVisible()
  await page.screenshot({ path: shot('115-updates-interrupted'), fullPage: true })
  expect(errors).toEqual([])
})

test('notifications: a test message to an unreachable webhook reports the failure; the channel is switched and deleted', async ({ page }) => {
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/notify/channels', {
    type: 'webhook',
    name: CHANNEL,
    locale: 'en',
    enabled: true,
    events: ['system.'],
    minLevel: 'info',
    config: { url: 'https://cairn-ui-acc.invalid/hook' },
  })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  await s.close()

  const errors = watchErrors(page, ['notify.send_failed', 'notify.test_failed', '502', '500', '400', '422'])
  await open(page, '/settings/notifications')
  // The channel's row (the deliveries table below names the channel too).
  const row = page.getByRole('row').filter({ has: page.getByRole('switch', { name: t(lang, 'notify.channel.enableNamed', { name: CHANNEL }) }) })
  await row.getByRole('button', { name: t(lang, 'notify.test.send') }).click()
  await expect(page.getByText(new RegExp(t(lang, 'notify.test.failed', { name: CHANNEL }).replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))).toBeVisible({ timeout: 60_000 })
  await page.screenshot({ path: shot('115-notify-test-failed'), fullPage: true })

  const enabled = row.getByRole('switch', { name: t(lang, 'notify.channel.enableNamed', { name: CHANNEL }) })
  await enabled.click()
  await stepUpIfAsked(page, lang, { withinMs: 5000 })
  await expect(enabled).not.toBeChecked()
  await row.getByRole('button', { name: t(lang, 'notify.channel.more', { name: CHANNEL }) }).click()
  await page.getByRole('menuitem', { name: t(lang, 'notify.channel.delete') }).click()
  await page
    .getByRole('alertdialog', { name: t(lang, 'notify.channel.confirmDelete.title', { name: CHANNEL }) })
    .getByRole('button', { name: t(lang, 'notify.channel.delete') })
    .click()
  // Deleting a channel asks to re-authenticate; the dialog opens after the refused request.
  await stepUpIfAsked(page, lang, { withinMs: 10_000 })
  await expect(row).toHaveCount(0)
  test.info().annotations.push({ type: 'errors seen', description: errors.join('\n') })
})

test('cloud and modules pages render their settings (not changed)', async ({ page }) => {
  const errors = watchErrors(page)
  await open(page, '/settings/cloud')
  await expect(page.getByText(t(lang, 'updates.cloud.enabled'))).toBeVisible()
  await page.screenshot({ path: shot('115-cloud'), fullPage: true })
  await page.goto('/settings/modules')
  await expect(page.getByRole('switch').first()).toBeVisible()
  await page.screenshot({ path: shot('115-modules'), fullPage: true })
  expect(errors).toEqual([])
})

test.afterAll(async () => {
  // Admin can still sign in with the usual password.
  const s = await ApiSession.open(ADMIN)
  await s.close()
})
