// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-105: one-time tickets for what the browser fetches by itself. The
// terminal's WebSocket address carries ?ticket= (never the session key),
// and a connection lost for a few seconds (offline, then dropped) comes
// back with a new ticket. Downloads are buttons, not links, and fetch with
// a ticket; outside the site directories the download first asks to
// re-authenticate. An image preview loads with a ticket. Uploads carry
// X-Cairn-Session on every request. Files made here are removed.
import { expect, test, type Page, type WebSocketRoute } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const SITE_DIR = 'site-test'
const TXT = 'uiacc-ticket.txt'
const PNG = 'uiacc-ticket.png'
const BIG = 'uiacc-ticket-big.bin'
// A 1x1 transparent PNG.
const PNG_BYTES = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==',
  'base64',
)

let original: string | null = null

async function cleanup() {
  const s = await ApiSession.open()
  await s.elevate()
  for (const [root, dir] of [
    ['sites', SITE_DIR],
    ['backups', ''],
  ]) {
    const list = (await s.call('GET', `/files/list?root=${root}&path=${encodeURIComponent(dir!)}`)).body?.entries ?? []
    const paths = list.filter((e: any) => [TXT, PNG, BIG].includes(e.name)).map((e: any) => e.path)
    if (paths.length > 0) {
      const r = await s.call('POST', '/files/delete', { root, paths, permanent: true })
      if (r.body?.job?.id) await s.waitJob(r.body.job.id)
    }
  }
  await s.close()
}

test.describe.configure({ mode: 'serial' })

test.beforeAll(async () => {
  const s = await ApiSession.open()
  original = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
  await cleanup()
  const w = await ApiSession.open()
  await w.elevate()
  for (const root of ['sites', 'backups']) {
    const dir = root === 'sites' ? SITE_DIR : ''
    expect((await w.call('POST', '/files/touch', { root, dir, name: TXT })).status).toBeLessThan(300)
    const path = dir ? `${dir}/${TXT}` : TXT
    const stat = (await w.call('GET', `/files/content?root=${root}&path=${encodeURIComponent(path)}`)).body
    await w.call('PUT', '/files/content', { root, path, content: 'ticket test\n', etag: stat.etag })
  }
  await w.close()
})

test.afterAll(async () => {
  await cleanup()
  if (original) {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale: original })
    await s.close()
  }
})

async function sessionKey(page: Page) {
  return page.evaluate(() => sessionStorage.getItem('cairn.session-key') ?? '')
}

test('terminal: the WebSocket takes a one-time ticket and a new one after the connection was lost', async ({ page, context }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  const routes: WebSocketRoute[] = []
  await page.routeWebSocket(/\/terminal\/sessions\/.*\/ws/, (ws) => {
    routes.push(ws)
    ws.connectToServer()
  })
  await page.goto('/terminal')
  await page.getByRole('button', { name: t(lang, 'terminal.new.button') }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'terminal.new.title') })
  await sheet.getByRole('radio', { name: /^tester\b/ }).click()
  await sheet.getByRole('button', { name: t(lang, 'terminal.new.submit') }).click()
  await stepUpIfAsked(page, lang)
  await expect(page.getByText(t(lang, 'terminal.state.open')).first()).toBeVisible({ timeout: 60_000 })
  expect(routes.length).toBe(1)
  const key = await sessionKey(page)
  const first = new URL(routes[0]!.url())
  expect(first.searchParams.get('ticket')).toBeTruthy()
  expect(routes[0]!.url()).not.toContain(key)

  // Type a command and see its output.
  await page.locator('.xterm-helper-textarea').first().focus()
  await page.keyboard.type('echo uiacc-$((6*7))\n')
  await expect(page.locator('.xterm-rows').first()).toContainText('uiacc-42', { timeout: 30_000 })

  // Offline for a few seconds, the connection drops, back online: it reconnects with a new ticket.
  await context.setOffline(true)
  await routes[0]!.close({ code: 4000, reason: 'test: connection lost' })
  await expect(page.getByText(t(lang, 'terminal.state.reconnecting')).first()).toBeVisible()
  await page.waitForTimeout(4000)
  await context.setOffline(false)
  await expect.poll(() => routes.length, { timeout: 90_000 }).toBeGreaterThan(1)
  await expect(page.getByText(t(lang, 'terminal.state.open')).first()).toBeVisible({ timeout: 60_000 })
  const second = new URL(routes.at(-1)!.url())
  expect(second.searchParams.get('ticket')).toBeTruthy()
  expect(second.searchParams.get('ticket')).not.toBe(first.searchParams.get('ticket'))
  await page.screenshot({ path: shot('105-terminal-reconnected') })

  // Close the terminal again.
  await page.getByRole('button', { name: new RegExp(`^${t(lang, 'terminal.close.named', { name: '.*' }).replace('.*', '')}`) }).first().click()
  const ask = page.getByRole('alertdialog')
  if (await ask.isVisible().catch(() => false)) await ask.getByRole('button', { name: t(lang, 'terminal.close.submit') }).click()
  expect(errors).toEqual([])
})

test('files: downloads are buttons with a ticket; outside the sites they ask first; previews and uploads', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  const key = await sessionKey(page)
  const urls: string[] = []
  page.on('request', (r) => urls.push(r.url()))
  const uploads: { method: string; session: string | undefined }[] = []
  page.on('request', async (r) => {
    if (r.url().includes('/files/uploads')) uploads.push({ method: r.method(), session: (await r.allHeaders())['x-cairn-session'] })
  })

  // Site directory: no question, a ticket in the address, no key.
  await page.goto(`/files?tab=sites&path=${SITE_DIR}`)
  await page.getByRole('button', { name: t(lang, 'files.action.more', { name: TXT }) }).click()
  const item = page.getByRole('menuitem', { name: t(lang, 'files.action.download') })
  await expect(item).toBeVisible()
  expect(await item.evaluate((el) => el.tagName)).not.toBe('A')
  const downloading = page.waitForEvent('download')
  await item.click()
  const download = await downloading
  expect(download.suggestedFilename()).toBe(TXT)
  expect(download.url()).toContain('ticket=')
  expect(download.url()).not.toContain(key)

  // Upload a picture and a larger file: every upload request carries the session header.
  const chooser = page.waitForEvent('filechooser')
  await page.getByRole('button', { name: t(lang, 'files.action.upload') }).click()
  await (await chooser).setFiles([
    { name: PNG, mimeType: 'image/png', buffer: PNG_BYTES },
    { name: BIG, mimeType: 'application/octet-stream', buffer: Buffer.alloc(6 * 1024 * 1024, 7) },
  ])
  await expect(page.getByRole('button', { name: BIG, exact: true })).toBeVisible({ timeout: 120_000 })
  await expect(page.getByRole('button', { name: PNG, exact: true })).toBeVisible()
  expect(uploads.length).toBeGreaterThan(1)
  for (const u of uploads) expect(u.session, u.method).toBe(key)

  // The preview loads the image with a ticket.
  await page.getByRole('button', { name: PNG, exact: true }).click()
  const img = page.getByRole('dialog').locator('img').first()
  await expect(img).toBeVisible()
  expect(await img.getAttribute('src')).toContain('ticket=')
  await page.keyboard.press('Escape')

  // Backup directory: the download asks to re-authenticate first.
  await page.goto('/files?tab=backups')
  await page.getByRole('button', { name: t(lang, 'files.action.more', { name: TXT }) }).click()
  const outside = page.waitForEvent('download', { timeout: 60_000 })
  await page.getByRole('menuitem', { name: t(lang, 'files.action.download') }).click()
  expect(await stepUpIfAsked(page, lang, { withinMs: 10_000 })).toBe(true)
  expect((await outside).url()).toContain('ticket=')
  for (const u of urls) expect(u).not.toContain(key)
  expect(errors).toEqual([])
})
