// SPDX-License-Identifier: AGPL-3.0-only
//
// The secret entry path on the general settings. First the hours a
// browser keeps access: values out of range are refused on the page; a new
// value is saved (re-authenticated) and this browser's entry cookie is
// given anew for it (its expiry follows). Then the entry cookie is taken
// away, as when its time runs out: the next request meets the gate and the
// whole page says to open the entry address again, without naming it (nor
// keeping it in the page's storage); opening the address again leads back
// to the panel, still signed in. The hours are put back afterwards.
//
// Then the card shows the panel's address masked until "Show". A generated path opens the
// confirmation with the whole new address, whose confirm button waits for
// the "I saved it" box, and Cancel changes nothing. A custom value that is
// not a valid path, or names a page of the panel, is refused before any
// dialog. Then a real change to a custom path: confirmed (and
// re-authenticated), the page goes to the new address and lands on the
// overview, which shows no "entry path off" notice; the old path answers
// 404 to a fresh browser, the new one leads to the sign-in page, and the
// old path's cookie no longer passes. The original path is put back
// afterwards, also after a failure: the other specs and later runs pass
// the gate with CAIRN_ENTRY.
import { expect, test } from '@playwright/test'
import { ADMIN, ApiSession, ENTRY, enter, prefer, settle, shot, signIn, stepUpIfAsked, t, tp, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
// A fixed custom path, so that every run does the same.
const NEW_ENTRY = 'uiacc-entry-1'
const ENTRY_COOKIE = '__Host-cairn_entry'

let originalLocale: string | null = null
let originalHours: number | null = null

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

// An error text as a pattern: a placeholder ({field}) stands for any text.
function textPattern(text: string): RegExp {
  return new RegExp(escapeRe(text).replace(/\\\{\w+\\\}/g, '.+'))
}

test.beforeAll(async () => {
  if (!ENTRY) return
  const s = await ApiSession.open()
  originalLocale = (await s.call('GET', '/auth/me')).body.user.locale
  originalHours = (await s.call('GET', '/settings/entry')).body.hours
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
})

test.afterAll(async () => {
  if (!ENTRY) return
  // Signed in by whichever path is in force: the new one after the change,
  // the original when the test stopped before it.
  let s: ApiSession | null = null
  const tried: string[] = []
  for (const entry of [NEW_ENTRY, ENTRY]) {
    try {
      s = await ApiSession.open(ADMIN, undefined, entry)
      break
    } catch (e) {
      tried.push(String(e))
    }
  }
  if (!s) throw new Error(`no entry path lets the original back in:\n${tried.join('\n')}`)
  try {
    const now = (await s.call('GET', '/settings/entry')).body
    if (now?.entry !== ENTRY) {
      await s.elevate()
      const r = await s.call('PUT', '/settings/entry', { entry: ENTRY })
      expect(r.status, JSON.stringify(r.body)).toBe(200)
    }
    if (originalHours && now?.hours !== originalHours) {
      await s.elevate()
      const r = await s.call('PUT', '/settings/entry-hours', { hours: originalHours })
      expect(r.status, JSON.stringify(r.body)).toBe(200)
    }
    if (originalLocale) await s.call('PUT', '/me/locale', { locale: originalLocale })
  } finally {
    await s.close()
  }
  // What the rest of the run relies on: CAIRN_ENTRY opens the panel again.
  await (await ApiSession.open()).close()
})

test('entry hours: set with a re-authentication, the cookie follows; an ended entry shows its own page', async ({ page }) => {
  test.skip(!ENTRY, 'the panel has no entry path (CAIRN_ENTRY is empty)')
  // The request after the cookie is gone meets the gate's 404 on purpose.
  const errors = watchErrors(page, ['404'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toBeVisible()
  const s = await ApiSession.open()
  try {
    const before = (await s.call('GET', '/settings/entry')).body.hours as number
    const next = before === 24 ? 36 : 24
    const field = page.getByLabel(t(lang, 'settings.entry.hoursTitle'), { exact: true })
    const save = page.getByRole('button', { name: t(lang, 'settings.entry.hoursSave'), exact: true })
    await expect(field).toHaveValue(String(before))
    await expect(page.getByText(t(lang, 'settings.entry.hoursDescription'))).toBeVisible()

    // Not a whole number from 1 to 720: refused before any request.
    const outOfRange = t(lang, 'errors.validation.rule.range', { field: t(lang, 'common.field.hours'), min: 1, max: 720 })
    for (const bad of ['0', '721', 'x', '1.5']) {
      await field.fill(bad)
      await save.click()
      await expect(page.getByText(outOfRange)).toBeVisible()
    }
    expect((await s.call('GET', '/settings/entry')).body.hours).toBe(before)

    // A new time: re-authenticated, saved; this browser's entry cookie is
    // given anew in the answer and runs out after the new time.
    await field.fill(String(next))
    await save.click()
    await stepUpIfAsked(page, lang, { withinMs: 8000 })
    await expect(page.getByText(tp(lang, 'settings.entry.hoursSaved', next, { hours: next }))).toBeVisible()
    await expect(field).toHaveValue(String(next))
    expect((await s.call('GET', '/settings/entry')).body.hours).toBe(next)
    const cookie = (await page.context().cookies()).find((c) => c.name === ENTRY_COOKIE)
    expect(cookie, 'the entry cookie').toBeTruthy()
    const left = cookie!.expires - Date.now() / 1000
    expect(left).toBeGreaterThan(next * 3600 - 600)
    expect(left).toBeLessThan(next * 3600 + 600)
    await page.screenshot({ path: shot('118-entry-hours'), fullPage: true })

    // The entry cookie gone, as when its time ran out: the next request
    // (saving the hours again) meets the gate, and the whole page says to
    // open the entry address again. It names neither the address nor keeps
    // it in the page's storage.
    await page.context().clearCookies({ name: ENTRY_COOKIE })
    await field.fill(String(before))
    await save.click()
    await expect(page.getByRole('heading', { level: 1, name: t(lang, 'common.entryExpired.title') })).toBeVisible()
    await expect(page.getByText(t(lang, 'common.entryExpired.text'))).toBeVisible()
    await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toHaveCount(0)
    expect(await page.locator('body').innerText()).not.toContain(ENTRY)
    const stored = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]))
    expect(stored).not.toContain(ENTRY)
    expect((await s.call('GET', '/settings/entry')).body.hours).toBe(next)
    await page.screenshot({ path: shot('118-entry-expired'), fullPage: true })

    // Opening the entry address again: back to the panel, still signed in.
    await enter(page)
    await expect(page.getByRole('heading', { level: 1, name: t(lang, 'dashboard.title'), exact: true })).toBeVisible()
    await expect(page.getByText(t(lang, 'common.entryExpired.title'))).toHaveCount(0)
  } finally {
    // The hours as they were, for the test below and the other specs.
    if (originalHours && (await s.call('GET', '/settings/entry')).body.hours !== originalHours) {
      await s.elevate()
      await s.call('PUT', '/settings/entry-hours', { hours: originalHours })
    }
    await s.close()
  }
  expect(errors).toEqual([])
})

test('entry path: masked address, a generated and a custom path confirmed, the change moves the panel', async ({ page, browser }) => {
  test.skip(!ENTRY, 'the panel has no entry path (CAIRN_ENTRY is empty)')
  // A request in flight while the path changes still carries the old
  // cookie and meets the gate's 404; a refused custom value may come back
  // from the server too.
  const errors = watchErrors(page, ['validation.invalid', '404'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toBeVisible()
  const origin = new URL(page.url()).origin
  const s = await ApiSession.open()
  try {
    expect((await s.call('GET', '/settings/entry')).body.entry).toBe(ENTRY)

    // The card: the address masked until "Show".
    await expect(page.getByText(t(lang, 'settings.entry.title'), { exact: true }).first()).toBeVisible()
    await expect(page.getByText('••••').first()).toBeVisible()
    await expect(page.getByText(ENTRY)).toHaveCount(0)
    await page.getByRole('button', { name: t(lang, 'settings.entry.show'), exact: true }).click()
    await expect(page.getByText(`${origin}/${ENTRY}`).first()).toBeVisible()
    await expect(page.getByRole('button', { name: t(lang, 'settings.entry.hide'), exact: true })).toBeVisible()
    await page.screenshot({ path: shot('118-entry-shown'), fullPage: true })

    // A generated path: the whole new address, the confirm button waits for
    // the box; Cancel changes nothing.
    const confirm = page.getByRole('alertdialog', { name: t(lang, 'settings.entry.confirmTitle') })
    const saved = confirm.getByRole('checkbox', { name: t(lang, 'settings.entry.confirmSaved') })
    const go = confirm.getByRole('button', { name: t(lang, 'settings.entry.confirmLabel'), exact: true })
    await page.getByRole('button', { name: t(lang, 'settings.entry.generate'), exact: true }).click()
    await expect(confirm).toBeVisible()
    const generated = (await confirm.locator('code').first().innerText()).trim()
    expect(generated).toMatch(new RegExp(`^${escapeRe(origin)}/[A-Za-z0-9_-]{6,64}$`))
    expect(generated).not.toBe(`${origin}/${ENTRY}`)
    await expect(go).toBeDisabled()
    await saved.check()
    await expect(go).toBeEnabled()
    await page.screenshot({ path: shot('118-entry-confirm-generated') })
    await confirm.getByRole('button', { name: t(lang, 'common.action.cancel'), exact: true }).click()
    await expect(confirm).toBeHidden()
    expect((await s.call('GET', '/settings/entry')).body.entry).toBe(ENTRY)

    // A custom value that is no valid path, or a page of the panel: an
    // error, no dialog, nothing changed.
    await page.getByRole('button', { name: t(lang, 'settings.entry.custom'), exact: true }).click()
    const input = page.getByLabel(t(lang, 'settings.entry.customLabel'), { exact: true })
    const save = page.getByRole('button', { name: t(lang, 'settings.entry.save'), exact: true })
    for (const [value, rule] of [
      ['settings', 'entry_reserved'],
      ['ab', 'entry'],
    ] as const) {
      await input.fill(value)
      await save.click()
      await expect(page.getByText(textPattern(t(lang, `errors.validation.rule.${rule}`))).first()).toBeVisible()
      await expect(page.getByRole('alertdialog')).toHaveCount(0)
    }
    expect((await s.call('GET', '/settings/entry')).body.entry).toBe(ENTRY)

    // A valid one, confirmed: the page goes to the new address, which
    // leads to the overview.
    await input.fill(NEW_ENTRY)
    await save.click()
    await expect(confirm).toBeVisible()
    await expect(confirm.locator('code').first()).toHaveText(`${origin}/${NEW_ENTRY}`)
    await expect(go).toBeDisabled()
    await saved.check()
    const overview = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/overview' && r.request().method() === 'GET', {
      timeout: 120_000,
    })
    await go.click()
    await stepUpIfAsked(page, lang, { withinMs: 8000 })
    await expect(page).toHaveURL(new RegExp(`^${escapeRe(origin)}/(\\?.*)?$`), { timeout: 60_000 })
    await expect(page.getByRole('heading', { level: 1, name: t(lang, 'dashboard.title'), exact: true })).toBeVisible()
    // With a path set, no notice that the panel has none.
    const notices = ((await (await overview).json()).notices ?? []) as { code: string }[]
    expect(notices.map((n) => n.code)).not.toContain('panel.entry_off')
    await settle(page)
    await expect(page.getByText(t(lang, 'overview.notice.panel.entry_off'))).toHaveCount(0)
    await page.screenshot({ path: shot('118-entry-changed-overview'), fullPage: true })

    // A fresh browser: the old path is a 404 that does not name the panel,
    // the new one leads to the sign-in page.
    const fresh = await browser.newContext({ ignoreHTTPSErrors: true })
    try {
      const other = await fresh.newPage()
      await prefer(other, { lang })
      await expect.poll(async () => (await other.goto('/' + ENTRY))?.status(), { timeout: 15_000 }).toBe(404)
      expect(await other.locator('body').innerText()).not.toMatch(/cairn/i)
      await other.goto('/' + NEW_ENTRY)
      await expect(other).toHaveURL(/\/login/)
      await expect(other.getByRole('button', { name: t(lang, 'auth.login.submit') })).toBeVisible()
    } finally {
      await fresh.close()
    }

    // The old path's cookie no longer passes; the session goes on once it
    // passed by the new path.
    await expect.poll(async () => (await s.call('GET', '/settings/entry')).status, { timeout: 15_000 }).toBe(404)
    await s.enter(NEW_ENTRY)
    expect((await s.call('GET', '/settings/entry')).body.entry).toBe(NEW_ENTRY)
  } finally {
    await s.close()
  }
  expect(errors).toEqual([])
})
