// SPDX-License-Identifier: AGPL-3.0-only
//
// The secret entry path on the general settings. The card shows the
// panel's address masked until "Show". A generated path opens the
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
import { ADMIN, ApiSession, ENTRY, prefer, settle, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
// A fixed custom path, so that every run does the same.
const NEW_ENTRY = 'uiacc-entry-1'

let originalLocale: string | null = null

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

// An error text as a pattern: a placeholder ({field}) stands for any text.
function textPattern(text: string): RegExp {
  return new RegExp(escapeRe(text).replace(/\\\{\w+\\\}/g, '.+'))
}

test.beforeAll(async () => {
  if (!ENTRY) return
  const s = await ApiSession.open()
  originalLocale = (await s.call('GET', '/auth/me')).body.user.locale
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
    if ((await s.call('GET', '/settings/entry')).body?.entry !== ENTRY) {
      await s.elevate()
      const r = await s.call('PUT', '/settings/entry', { entry: ENTRY })
      expect(r.status, JSON.stringify(r.body)).toBe(200)
    }
    if (originalLocale) await s.call('PUT', '/me/locale', { locale: originalLocale })
  } finally {
    await s.close()
  }
  // What the rest of the run relies on: CAIRN_ENTRY opens the panel again.
  await (await ApiSession.open()).close()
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
