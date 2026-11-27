// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-108: writing outside the site directories asks to re-authenticate.
// With a fresh (not verified) session: a new file in the backup directory
// opens the dialog and is created once verified; an upload there asks
// first and then uploads; in a site directory neither asks. The files made
// here are removed afterwards.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, signIn, shot, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const SITE_DIR = 'site-test'
const NAMES = ['uiacc-step-new.txt', 'uiacc-step-upload.txt']

let original: string | null = null

async function cleanup() {
  const s = await ApiSession.open()
  await s.elevate()
  for (const [root, dir] of [
    ['backups', ''],
    ['sites', SITE_DIR],
  ]) {
    const list = (await s.call('GET', `/files/list?root=${root}&path=${encodeURIComponent(dir!)}`)).body?.entries ?? []
    const paths = list.filter((e: any) => NAMES.includes(e.name)).map((e: any) => e.path)
    if (paths.length > 0) {
      const r = await s.call('POST', '/files/delete', { root, paths, permanent: true })
      if (r.body?.job?.id) await s.waitJob(r.body.job.id)
    }
  }
  await s.close()
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  original = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
  await cleanup()
})

test.afterAll(async () => {
  await cleanup()
  if (original) {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale: original })
    await s.close()
  }
})

async function newFile(page: Page, name: string) {
  await page.getByRole('button', { name: t(lang, 'files.action.new') }).click()
  await page.getByRole('menuitem', { name: t(lang, 'files.action.newFile') }).click()
  const dialog = page.getByRole('dialog', { name: t(lang, 'files.newFile.title') })
  await dialog.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(name)
  await dialog.getByRole('button', { name: t(lang, 'files.newFile.submit') }).click()
}

async function upload(page: Page, name: string) {
  const chooser = page.waitForEvent('filechooser')
  await page.getByRole('button', { name: t(lang, 'files.action.upload') }).click()
  await (await chooser).setFiles({ name, mimeType: 'text/plain', buffer: Buffer.from('step-up test\n') })
}

const row = (page: Page, name: string) => page.getByRole('button', { name, exact: true })

// A new file opens in the editor: it was created; close the editor.
async function created(page: Page, name: string) {
  const editor = page.getByRole('dialog', { name })
  await expect(editor).toBeVisible({ timeout: 60_000 })
  await page.keyboard.press('Escape')
  await expect(editor).toBeHidden()
  await expect(row(page, name)).toBeVisible()
}

test('backup directory: a new file and an upload ask to re-authenticate, then finish by themselves', async ({ page, browser }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/files?tab=backups')
  await newFile(page, NAMES[0]!)
  expect(await stepUpIfAsked(page, lang, { withinMs: 10_000 })).toBe(true)
  await created(page, NAMES[0]!)

  // A new session for the upload: not verified either.
  const other = await browser.newContext({ ignoreHTTPSErrors: true })
  const second = await other.newPage()
  await prefer(second, { lang })
  await signIn(second, lang)
  await second.goto('/files?tab=backups')
  const sent: string[] = []
  second.on('request', (r) => {
    if (r.url().includes('/files/uploads')) sent.push(r.method())
  })
  await upload(second, NAMES[1]!)
  const dialog = second.getByRole('alertdialog', { name: t(lang, 'auth.stepUp.title') })
  await expect(dialog).toBeVisible({ timeout: 10_000 })
  // Nothing was sent before verifying.
  expect(sent).toEqual([])
  await second.screenshot({ path: shot('108-upload-asks-first') })
  await stepUpIfAsked(second, lang)
  await expect(row(second, NAMES[1]!)).toBeVisible({ timeout: 60_000 })
  await other.close()
  expect(errors).toEqual([])
})

test('site directory: a new file and an upload do not ask', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto(`/files?tab=sites&path=${SITE_DIR}`)
  await newFile(page, NAMES[0]!)
  expect(await stepUpIfAsked(page, lang, { withinMs: 4000 })).toBe(false)
  await created(page, NAMES[0]!)
  await upload(page, NAMES[1]!)
  expect(await stepUpIfAsked(page, lang, { withinMs: 4000 })).toBe(false)
  await expect(row(page, NAMES[1]!)).toBeVisible({ timeout: 60_000 })
  expect(errors).toEqual([])
})
