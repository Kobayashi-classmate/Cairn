// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-107: the file manager, in a folder of its own under a site
// (site-test/uiacc-files, removed afterwards): new folder and file, upload,
// edit and save; with unsaved changes, closing, Escape, Back and leaving
// the page all ask first; compress and extract; permissions; moving to the
// trash and restoring, also over an entry that is in the way. The
// full-disk access switch: its popover and confirmation (turned off again).
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, tp, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const SITE = 'site-test'
const DIR = 'uiacc-files'
const WORK = `${SITE}/${DIR}`

test.describe.configure({ mode: 'serial' })

let original: string | null = null

async function removeWork() {
  const s = await ApiSession.open()
  await s.elevate()
  const list = await s.call('GET', `/files/list?root=sites&path=${encodeURIComponent(SITE)}`)
  if ((list.body?.entries ?? []).some((e: any) => e.name === DIR)) {
    const r = await s.call('POST', '/files/delete', { root: 'sites', paths: [WORK], permanent: true })
    if (r.body?.job?.id) await s.waitJob(r.body.job.id)
  }
  // Entries this test put in the trash.
  const trash = (await s.call('GET', '/files/trash?root=sites')).body?.entries ?? []
  const ours = trash.filter((e: any) => String(e.path ?? e.from ?? e.originalPath ?? '').includes(DIR)).map((e: any) => e.id)
  if (ours.length > 0) {
    const r = await s.call('POST', '/files/trash/purge', { root: 'sites', ids: ours })
    if (r.body?.job?.id) await s.waitJob(r.body.job.id)
  }
  await s.call('PUT', '/files/settings', { fullDisk: false })
  await s.close()
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  original = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
  await removeWork()
})

test.afterAll(async () => {
  await removeWork()
  if (original) {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale: original })
    await s.close()
  }
})

function entry(page: Page, name: string) {
  return page.getByRole('row').filter({ has: page.getByRole('button', { name, exact: true }) })
}

async function more(page: Page, name: string, action: string) {
  await page.getByRole('button', { name: t(lang, 'files.action.more', { name }), exact: true }).click()
  await page.getByRole('menuitem', { name: t(lang, action), exact: true }).click()
}

async function create(page: Page, kind: 'newFolder' | 'newFile', name: string) {
  await page.getByRole('button', { name: t(lang, 'files.action.new') }).click()
  await page.getByRole('menuitem', { name: t(lang, `files.action.${kind}`) }).click()
  const dialog = page.getByRole('dialog', { name: t(lang, `files.${kind}.title`) })
  await dialog.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(name)
  await dialog.getByRole('button', { name: t(lang, `files.${kind}.submit`) }).click()
  await expect(dialog).toBeHidden()
}

test('create, upload, edit and save; unsaved changes ask before closing, Escape, Back and leaving', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto(`/files?tab=sites&path=${SITE}`)
  await create(page, 'newFolder', DIR)
  await entry(page, DIR).getByRole('button', { name: DIR, exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`path=${SITE}(%2F|/)${DIR}`))

  // A new file opens in the editor at once.
  await create(page, 'newFile', 'note.txt')
  // Edit and save with Ctrl+S.
  const editor = page.getByRole('dialog', { name: 'note.txt' })
  await expect(editor).toBeVisible()
  const text = editor.getByRole('textbox').first()
  await text.click()
  await page.keyboard.type('hello from the UI test')
  await expect(editor.getByText(t(lang, 'files.editor.modified'))).toBeVisible()
  await page.keyboard.press('Control+s')
  await expect(editor.getByText(t(lang, 'files.editor.modified'))).toBeHidden()

  // Unsaved again: Close, Escape and Back each ask; "Cancel" keeps the editor.
  await text.click()
  await page.keyboard.type(' more')
  const discard = page.getByRole('alertdialog', { name: t(lang, 'files.editor.discardTitle', { name: 'note.txt' }) })
  await editor.getByRole('button', { name: t(lang, 'common.action.close') }).click()
  await expect(discard).toBeVisible()
  await discard.getByRole('button', { name: t(lang, 'common.action.cancel') }).click()
  await expect(editor).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(discard).toBeVisible()
  await discard.getByRole('button', { name: t(lang, 'common.action.cancel') }).click()
  await page.goBack()
  await expect(discard).toBeVisible()
  await discard.getByRole('button', { name: t(lang, 'common.action.cancel') }).click()
  await expect(editor).toBeVisible()
  await page.screenshot({ path: shot('107-files-editor-dirty') })

  // Leaving the page (reload) asks through the browser.
  let asked = ''
  page.once('dialog', (d) => {
    asked = d.type()
    void d.dismiss()
  })
  await page.reload({ timeout: 5000 }).catch(() => undefined)
  expect(asked).toBe('beforeunload')
  await expect(editor).toBeVisible()

  // Discard for real.
  await editor.getByRole('button', { name: t(lang, 'common.action.close') }).click()
  await discard.getByRole('button', { name: t(lang, 'files.editor.discard') }).click()
  await expect(editor).toBeHidden()
  await expect(entry(page, 'note.txt')).toBeVisible()

  // Upload a second file.
  const chooser = page.waitForEvent('filechooser')
  await page.getByRole('button', { name: t(lang, 'files.action.upload') }).click()
  await (await chooser).setFiles({ name: 'upload.txt', mimeType: 'text/plain', buffer: Buffer.from('uploaded by the UI test\n') })
  await expect(entry(page, 'upload.txt')).toBeVisible({ timeout: 60_000 })
  const s = await ApiSession.open()
  const content = (await s.call('GET', `/files/content?root=sites&path=${encodeURIComponent(`${WORK}/note.txt`)}`)).body
  await s.close()
  expect(content.content).toBe('hello from the UI test')
  expect(errors).toEqual([])
})

test('compress and extract, permissions, trash and restore over an entry in the way', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  const startedAt = Math.floor(Date.now() / 1000) - 5
  await page.goto(`/files?tab=sites&path=${WORK}`)
  await expect(entry(page, 'note.txt')).toBeVisible()

  // Compress note.txt, then extract the archive into a new folder.
  await more(page, 'note.txt', 'files.action.compress')
  let sheet = page.getByRole('dialog', { name: tp(lang, 'files.compress.title', 1) })
  await sheet.getByRole('button', { name: t(lang, 'files.compress.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  const archive = page.getByRole('row').filter({ hasText: /note\.txt\.(zip|tar\.gz|tgz|tar\.zst|7z)/ }).first()
  await expect(archive).toBeVisible({ timeout: 60_000 })
  const archiveName = ((await archive.innerText()).match(/note\.txt\.[\w.]+/) ?? [''])[0]
  await more(page, archiveName, 'files.action.extract')
  sheet = page.getByRole('dialog', { name: t(lang, 'files.extract.title', { name: archiveName }) })
  // Into this folder, where note.txt exists: without "replace" the task
  // fails with file.exists, so replace it.
  await sheet.getByText(t(lang, 'files.extract.overwrite')).click()
  await sheet.getByRole('button', { name: t(lang, 'files.extract.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(sheet).toBeHidden({ timeout: 60_000 })
  // The extraction ran as a task and finished (where it went depends on the destination field).
  const s = await ApiSession.open()
  await expect
    .poll(
      async () =>
        ((await s.call('GET', '/jobs?limit=10')).body.jobs as any[]).find((j) => j.kind === 'file.extract' && j.createdAt >= startedAt)?.state,
      { timeout: 60_000 },
    )
    .toBe('succeeded')

  // Permissions: 640 in octal.
  await more(page, 'note.txt', 'files.action.chmod')
  sheet = page.getByRole('dialog', { name: t(lang, 'files.chmod.title', { name: 'note.txt' }) })
  await sheet.getByLabel(t(lang, 'files.chmod.octal'), { exact: true }).fill('640')
  await sheet.getByRole('button', { name: t(lang, 'files.chmod.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(entry(page, 'note.txt')).toContainText('640', { timeout: 60_000 })

  // Owner sheet opens with its fields (not changed).
  await more(page, 'note.txt', 'files.action.chown')
  sheet = page.getByRole('dialog', { name: t(lang, 'files.chown.title', { name: 'note.txt' }) })
  await expect(sheet.getByRole('button', { name: t(lang, 'files.chown.submit') })).toBeVisible()
  await page.keyboard.press('Escape')

  // Trash, then a new note.txt is in the way of restoring it.
  await more(page, 'note.txt', 'files.action.delete')
  await page.getByRole('alertdialog').getByRole('button', { name: t(lang, 'files.delete.submit') }).click()
  await expect(entry(page, 'note.txt')).toHaveCount(0, { timeout: 60_000 })
  await create(page, 'newFile', 'note.txt')
  await page.keyboard.press('Escape')
  await page.goto('/files?tab=trash&root=sites')
  // The trash lists the name and the folder it came from.
  const trashed = page.getByRole('row').filter({ hasText: `/${WORK}` }).filter({ hasText: 'note.txt' }).first()
  await expect(trashed).toBeVisible()
  await trashed.getByRole('button', { name: t(lang, 'files.action.more', { name: 'note.txt' }), exact: true }).click()
  await page.getByRole('menuitem', { name: t(lang, 'files.trash.restore'), exact: true }).click()
  const inTheWay = page.getByRole('alertdialog', { name: tp(lang, 'files.trash.existsTitle', 1) })
  await expect(inTheWay).toBeVisible({ timeout: 60_000 })
  await page.screenshot({ path: shot('107-files-restore-conflict') })
  await inTheWay.getByRole('button', { name: t(lang, 'files.trash.replace') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect
    .poll(async () => (await s.call('GET', `/files/content?root=sites&path=${encodeURIComponent(`${WORK}/note.txt`)}`)).body?.content, { timeout: 60_000 })
    .toBe('hello from the UI test')
  await s.close()
  expect(errors).toEqual([])
})

test('full-disk access: the switch, its confirmation and re-authentication, off again', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/files?tab=sites')
  await page.getByRole('button', { name: new RegExp(t(lang, 'files.fullDisk.label')) }).click()
  const toggle = page.getByRole('switch', { name: new RegExp(t(lang, 'files.fullDisk.label')) })
  await expect(toggle).toBeVisible()
  await page.screenshot({ path: shot('107-files-full-disk-popover') })
  if (await toggle.isDisabled()) {
    await expect(page.getByText(t(lang, 'files.fullDisk.locked'))).toBeVisible()
    test.info().annotations.push({ type: 'full-disk', description: 'locked by the server configuration' })
    return
  }
  await toggle.click()
  const ask = page.getByRole('alertdialog', { name: t(lang, 'files.fullDisk.enableTitle') })
  await expect(ask).toBeVisible()
  await ask.getByRole('button', { name: t(lang, 'files.fullDisk.enable') }).click()
  expect(await stepUpIfAsked(page, lang)).toBe(true)
  // On: the "Whole disk" tab appears in the page's tab bar, and the server has it on.
  await expect(page.getByRole('link', { name: new RegExp(`^${t(lang, 'files.tabs.system')}`) })).toBeVisible()
  const on = await ApiSession.open()
  expect((await on.call('GET', '/files/roots')).body.settings.fullDisk).toBe(true)
  await on.close()
  await page.screenshot({ path: shot('107-files-full-disk-on') })
  // Off again (the popover may still be open).
  const again = page.getByRole('switch', { name: new RegExp(t(lang, 'files.fullDisk.label')) })
  if (!(await again.isVisible())) await page.getByRole('button', { name: new RegExp(t(lang, 'files.fullDisk.label')) }).click()
  await again.click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  const s = await ApiSession.open()
  await expect.poll(async () => (await s.call('GET', '/files/roots')).body.settings.fullDisk).toBe(false)
  await s.close()
  expect(errors).toEqual([])
})
