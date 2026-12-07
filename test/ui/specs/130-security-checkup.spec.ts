// SPDX-License-Identifier: AGPL-3.0-only
//
// The outward security check-up and the two-step verification policy
// (P2 plan 4.6, batch S4).
//
// The check-up at the top of settings › Security: one row per finding that
// needs attention, with a link to where it is dealt with, the ones in order
// folded into a count that opens; the same findings as the API's; the
// overview's security card has one line for it, linking to it.
//
// The policy: with two-step verification required of everyone and a
// grace period of 7 days, a user without it (uiacc-2fa, an operator) is
// shown a standing banner with the days left; its link leads to the
// enrolment page, which says the deadline and lets the user go on for now;
// setting it up there ends the banner. The blocked case (grace period
// over, every page but the enrolment refused) is not run here: it would
// need the administrator of this run to have two-step verification as
// well, or every other spec would be locked out; the Go tests
// (internal/modules TestSecondFactorRequirement) and the page's unit tests
// (auth/secondFactor.test.ts) cover it. Everything is put back. The
// pages are looked at in English: admin's account language is set for
// this file and put back after it (accountLocale), the test user's is set
// when it is made.
import { expect, test } from '@playwright/test'
import { ApiSession, accountLocale, freshTotp, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const USER = { username: 'uiacc-2fa', password: 'ui-acc-password-2fa' }
const REQUIRE = 'security.require_2fa'
const GRACE = 'security.require_2fa_grace_days'

accountLocale(lang)

async function removeUser(s: ApiSession) {
  const users = (await s.call('GET', '/users')).body.users as { id: number; username: string }[]
  const u = users.find((x) => x.username === USER.username)
  if (u) {
    await s.elevate()
    await s.call('DELETE', `/users/${u.id}`)
  }
}

async function policy(s: ApiSession, values: Record<string, unknown>) {
  await s.elevate()
  const r = await s.call('PUT', '/settings/security', { values })
  expect(r.status, JSON.stringify(r.body)).toBe(200)
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  await removeUser(s)
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  await policy(s, { [REQUIRE]: null, [GRACE]: null })
  await removeUser(s)
  await s.close()
})

test('security check-up: the findings that need attention with their links, the rest folded; one line on the overview', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  const s = await ApiSession.open()
  const findings = (await s.call('GET', '/security/checkup')).body.findings as { id: string; status: string }[]
  await s.close()
  expect(findings.map((f) => f.id).sort()).toEqual(
    ['admins_without_2fa', 'basic_auth', 'entry_path', 'guard', 'panel_certificate', 'panel_exposure', 'proxy', 'ssh', 'step_up', 'tokens'],
  )
  const attention = findings.filter((f) => f.status === 'warn' || f.status === 'bad')
  const inOrder = findings.filter((f) => f.status === 'ok')

  await page.goto('/settings/security')
  const card = page.locator('#security-checkup')
  await expect(card.getByRole('heading', { name: t(lang, 'settings.checkup.title'), exact: true })).toBeVisible()
  await expect(card.getByTestId('checkup-summary')).toBeVisible()
  for (const f of attention) {
    await expect(card.locator(`[data-finding="${f.id}"][data-status="${f.status}"]`)).toBeVisible()
    await expect(card.locator(`[data-finding="${f.id}"]`).getByText(t(lang, `settings.checkup.items.${f.id}.title`))).toBeVisible()
  }
  await page.screenshot({ path: shot('130-checkup'), fullPage: true })
  if (inOrder.length > 0) {
    const fold = card.locator('button[aria-controls="security-checkup-ok"]')
    await expect(fold).toContainText(String(inOrder.length))
    await expect(fold).toHaveAttribute('aria-expanded', 'false')
    await expect(card.locator(`[data-finding="${inOrder[0]!.id}"][data-status="ok"]`)).toBeHidden()
    await fold.click()
    await expect(fold).toHaveAttribute('aria-expanded', 'true')
    await expect(card.locator(`[data-finding="${inOrder[0]!.id}"][data-status="ok"]`)).toBeVisible()
  }
  // A finding with a link leads there.
  const withLink = card.locator('[data-finding] a').first()
  if ((await withLink.count()) > 0) {
    await withLink.click()
    await expect(page).not.toHaveURL(/\/settings\/security$/)
    await page.goBack()
  }

  // The overview's security card: one line, linking to the check-up.
  await page.goto('/')
  const line = page.getByRole('link', { name: new RegExp(t(lang, 'overview.area.security')) })
  await expect(line).toBeVisible()
  await line.click()
  await expect(page).toHaveURL(/\/settings\/security#security-checkup$/)
  expect(errors).toEqual([])
})

test('two-step verification required: a standing banner with the days left, the enrolment page, set up there', async ({ page }) => {
  const errors = watchErrors(page)
  const s = await ApiSession.open()
  await s.elevate()
  const created = await s.call('POST', '/users', { ...USER, role: 'operator' })
  expect(created.status, JSON.stringify(created.body)).toBe(201)
  // The new account starts in the panel's default language.
  const u0 = await ApiSession.open(USER)
  expect((await u0.call('PUT', '/me/locale', { locale: lang })).status).toBeLessThan(300)
  await u0.close()
  await policy(s, { [REQUIRE]: 'all', [GRACE]: 7 })
  await s.close()

  await prefer(page, { lang })
  // Signing in leads to the enrolment page, which says the deadline and
  // lets the user go on for now.
  await signIn(page, lang, USER)
  await expect(page).toHaveURL(/\/second-factor$/)
  await expect(page.getByText(t(lang, 'auth.secondFactor.intro'))).toBeVisible()
  await page.screenshot({ path: shot('130-2fa-enrol'), fullPage: true })
  await page.getByRole('button', { name: t(lang, 'auth.secondFactor.later') }).click()
  await expect(page).not.toHaveURL(/\/second-factor$/)
  // Until it is set up, a standing banner says the days left.
  const banner = page.getByTestId('second-factor-banner')
  await expect(banner).toBeVisible()
  await expect(banner).toContainText(/7/)
  await page.screenshot({ path: shot('130-2fa-banner'), fullPage: true })

  // Set up from the enrolment page: the banner goes.
  await banner.getByRole('link', { name: t(lang, 'auth.secondFactor.setUp') }).click()
  await page.getByRole('button', { name: t(lang, 'settings.security.enable') }).click()
  await stepUpIfAsked(page, lang, { password: USER.password, withinMs: 8000 })
  const code = page.locator('code').filter({ hasText: /^[\sA-Z2-7]+$/ }).first()
  const secret = (await code.innerText()).replace(/\s+/g, '')
  await page.getByLabel(t(lang, 'auth.mfa.digit', { position: 1, count: 6 })).click()
  await page.keyboard.type(await freshTotp(secret))
  await page.getByRole('button', { name: t(lang, 'settings.recoveryCodes.saved') }).click()
  await expect(page).not.toHaveURL(/\/second-factor$/)
  await expect(banner).toBeHidden()
  // Turning it off is refused while it is required.
  const u = await ApiSession.open(USER, secret)
  await u.elevate(USER.password, secret)
  const off = await u.call('DELETE', '/me/totp')
  expect(off.body?.error?.code).toBe('auth.second_factor_enforced')
  await u.close()
  expect(errors).toEqual([])
})
