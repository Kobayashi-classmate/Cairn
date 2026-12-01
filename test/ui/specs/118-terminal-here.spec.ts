// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-118: "Open terminal here" (Q-022). From the file manager, the
// toolbar of a site's folder (site-test/app) and the "more" menu of a
// folder open a terminal on the Terminal page as the site's owner
// (cw-site-test), started in that folder; the folder leaves the address.
// Another folder (an administrator's): the new terminal sheet asks whom,
// with site owners not on offer, and the shell starts there (/tmp); one
// the user may not enter (/root for tester) is refused with the reason.
// An operator (uiacc-terminal-here, deleted afterwards) gets the action in
// a site's folder only, and its terminal runs as the site's owner.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const SITE = 'site-test'
const OWNER = `cw-${SITE}`
const FOLDER = `/srv/www/${SITE}/app`
const OPERATOR = { username: 'uiacc-terminal-here', password: 'ui-acc-password-118' }

test.describe.configure({ mode: 'serial' })

let original: string | null = null

async function dropOperator() {
  const s = await ApiSession.open()
  const u = ((await s.call('GET', '/users')).body.users as any[]).find((x) => x.username === OPERATOR.username)
  if (u) {
    await s.elevate()
    await s.call('DELETE', `/users/${u.id}`)
  }
  await s.close()
}

/** Closes the administrator's terminals, so that each test has its own only. */
async function closeTerminals() {
  const s = await ApiSession.open()
  for (const sess of (await s.call('GET', '/terminal/sessions')).body?.sessions ?? []) {
    await s.call('DELETE', `/terminal/sessions/${sess.id}`)
  }
  await s.close()
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  original = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
  await dropOperator()
})

test.beforeEach(closeTerminals)

test.afterAll(async () => {
  await closeTerminals()
  await dropOperator()
  if (original) {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale: original })
    await s.close()
  }
})

const screen = (page: Page) => page.locator('.xterm-rows').first()

async function type(page: Page, text: string) {
  await page.locator('.xterm-helper-textarea').first().focus()
  await page.keyboard.insertText(text)
  await page.keyboard.press('Enter')
}

/** The terminal opened, is connected, and the folder left the address. */
async function connected(page: Page) {
  await expect(page.getByText(t(lang, 'terminal.state.open')).first()).toBeVisible({ timeout: 60_000 })
  await expect.poll(() => new URL(page.url()).pathname).toBe('/terminal')
  expect(new URL(page.url()).searchParams.has('dir')).toBe(false)
}

/** The shell runs as `user` in `dir`. */
async function runsAs(page: Page, user: string, dir: string) {
  await type(page, 'echo "at:$(pwd) as:$(id -un)"')
  await expect(screen(page)).toContainText(`at:${dir} as:${user}`, { timeout: 30_000 })
}

test('toolbar: a site folder opens a terminal as its owner, there', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto(`/files?tab=sites&path=${SITE}/app`)
  await page.getByRole('button', { name: t(lang, 'files.action.terminalHere'), exact: true }).click()
  await stepUpIfAsked(page, lang)
  await connected(page)
  // The bar above the terminal shows where it started.
  await expect(page.getByText(FOLDER, { exact: true }).first()).toBeVisible()
  await runsAs(page, OWNER, FOLDER)
  await page.screenshot({ path: shot('118-terminal-here-toolbar') })
  // A reload does not open another.
  await page.reload()
  await expect(page.locator('[id^="term-tab-"]')).toHaveCount(1, { timeout: 30_000 })
  expect(errors).toEqual([])
})

test('row menu: a folder opens a terminal there', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto(`/files?tab=sites&path=${SITE}`)
  await page.getByRole('button', { name: t(lang, 'files.action.more', { name: 'app' }), exact: true }).click()
  await page.getByRole('menuitem', { name: t(lang, 'files.action.terminalHere'), exact: true }).click()
  await stepUpIfAsked(page, lang)
  await connected(page)
  await runsAs(page, OWNER, FOLDER)
  expect(errors).toEqual([])
})

test('another folder: the sheet asks whom, without site owners; a folder the user may not enter is refused', async ({ page }) => {
  const errors = watchErrors(page, ['term.dir_denied'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/terminal?dir=/tmp')
  let sheet = page.getByRole('dialog', { name: t(lang, 'terminal.new.title') })
  await expect(sheet).toBeVisible({ timeout: 30_000 })
  await expect(sheet.getByRole('radio', { name: new RegExp(`^${OWNER}\\b`) })).toBeDisabled()
  await sheet.getByRole('radio', { name: /^tester\b/ }).click()
  await expect(sheet.getByText(t(lang, 'terminal.new.stepDir', { user: 'tester', dir: '/tmp' }))).toBeVisible()
  await page.screenshot({ path: shot('118-terminal-here-sheet') })
  await sheet.getByRole('button', { name: t(lang, 'terminal.new.submit') }).click()
  await stepUpIfAsked(page, lang)
  await connected(page)
  await runsAs(page, 'tester', '/tmp')

  // /root is closed to everyone but root.
  await page.goto('/terminal?dir=/root')
  sheet = page.getByRole('dialog', { name: t(lang, 'terminal.new.title') })
  await sheet.getByRole('radio', { name: /^tester\b/ }).click()
  await sheet.getByRole('button', { name: t(lang, 'terminal.new.submit') }).click()
  await stepUpIfAsked(page, lang)
  await expect(sheet.getByText(t(lang, 'errors.detailed.term.dir_denied', { user: 'tester', dir: '/root' }))).toBeVisible({ timeout: 30_000 })
  await page.screenshot({ path: shot('118-terminal-here-denied') })
  expect(errors).toEqual([])
})

test('operator: offered in a site folder only, runs as the site owner', async ({ page }) => {
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/users', { ...OPERATOR, role: 'operator' })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  await s.close()
  const o = await ApiSession.open(OPERATOR)
  await o.call('PUT', '/me/locale', { locale: lang })
  await o.close()

  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang, OPERATOR)
  const here = page.getByRole('button', { name: t(lang, 'files.action.terminalHere'), exact: true })
  // The sites root itself is no site's folder.
  await page.goto('/files?tab=sites')
  await expect(page.getByRole('button', { name: t(lang, 'files.action.more', { name: SITE }), exact: true })).toBeVisible({ timeout: 30_000 })
  await expect(here).toHaveCount(0)
  await page.goto(`/files?tab=sites&path=${SITE}/app`)
  await here.click()
  await stepUpIfAsked(page, lang, { password: OPERATOR.password })
  await connected(page)
  await runsAs(page, OWNER, FOLDER)
  expect(errors).toEqual([])
})
