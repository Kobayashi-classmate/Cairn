// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-109: the terminal page. Open and close a terminal (as tester), run
// `ls --color=always /` (coloured output), wide characters (Chinese and an
// emoji, typed as text, which is not an input method); saved commands:
// add, run a two-line command, change, delete; Escape then Tab leaves the
// terminal; the colour scheme menu (Cairn and nine others) saves to the
// account, and a failed save puts the old scheme back. Root terminals are
// off on this VM, so the root prompt is not looked at.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const SNIPPET = 'ui-acc-two-lines'
// "Chinese" in Chinese characters and a smiling face, as escapes.
const WIDE = '\u4e2d\u6587 \u{1F600}'

let original: { locale: string; scheme: string } | null = null

test.beforeAll(async () => {
  const s = await ApiSession.open()
  const me = (await s.call('GET', '/auth/me')).body.user
  original = { locale: me.locale, scheme: me.terminalScheme ?? 'cairn' }
  await s.call('PUT', '/me/locale', { locale: lang })
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  if (original) {
    await s.call('PUT', '/me/locale', { locale: original.locale })
    await s.call('PUT', '/me/terminal-scheme', { scheme: original.scheme })
  }
  for (const snip of (await s.call('GET', '/terminal/snippets')).body?.snippets ?? []) {
    if (String(snip.name).startsWith('ui-acc')) await s.call('DELETE', `/terminal/snippets/${snip.id}`)
  }
  // Terminals left open by a failed run.
  for (const sess of (await s.call('GET', '/terminal/sessions')).body?.sessions ?? []) {
    await s.call('DELETE', `/terminal/sessions/${sess.id}`)
  }
  await s.close()
})

async function openTerminal(page: Page) {
  await page.goto('/terminal')
  await page.getByRole('button', { name: t(lang, 'terminal.new.button') }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'terminal.new.title') })
  await sheet.getByRole('radio', { name: /^tester\b/ }).click()
  await sheet.getByRole('button', { name: t(lang, 'terminal.new.submit') }).click()
  await stepUpIfAsked(page, lang)
  await expect(page.getByText(t(lang, 'terminal.state.open')).first()).toBeVisible({ timeout: 60_000 })
}

const screen = (page: Page) => page.locator('.xterm-rows').first()

// Enter waits for the echo of the line: pressed at once, it now and then
// reached the shell before the text did, and the command stayed on the
// prompt line.
async function type(page: Page, text: string) {
  await page.locator('.xterm-helper-textarea').first().focus()
  await page.keyboard.insertText(text)
  await expect(screen(page)).toContainText(text)
  await page.keyboard.press('Enter')
}

test('a terminal opens, shows coloured output and wide characters, and closes', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await openTerminal(page)
  await type(page, 'ls --color=always /')
  await expect(screen(page)).toContainText('usr', { timeout: 30_000 })
  // Coloured: some cell of the output has a foreground colour of its own.
  const coloured = await screen(page).locator('span[class*="xterm-fg-"], span[style*="color"]').count()
  expect(coloured).toBeGreaterThan(0)
  await type(page, `echo "${WIDE}|end"`)
  await expect(screen(page)).toContainText('|end', { timeout: 30_000 })
  await page.screenshot({ path: shot('109-terminal-colours-wide') })

  // Escape, then Tab, moves the focus out of the terminal.
  await page.locator('.xterm-helper-textarea').first().focus()
  await page.keyboard.press('Escape')
  await page.keyboard.press('Tab')
  expect(await page.evaluate(() => document.activeElement?.classList.contains('xterm-helper-textarea'))).toBe(false)

  await page.getByRole('button', { name: new RegExp(`^${t(lang, 'terminal.close.named', { name: '' }).trim()}`) }).first().click()
  const ask = page.getByRole('alertdialog')
  await ask.getByRole('button', { name: t(lang, 'terminal.close.submit') }).click()
  await expect(page.getByText(t(lang, 'terminal.empty.title'))).toBeVisible({ timeout: 30_000 })
  expect(errors).toEqual([])
})

test('saved commands: add, run two lines, change, delete', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await openTerminal(page)
  const panel = page.getByRole('region', { name: t(lang, 'terminal.snippets.title') })
  // The panel's state is remembered in the browser: open it unless it is.
  const toggle = page.getByRole('button', { name: t(lang, 'terminal.snippets.title'), exact: true })
  await expect(toggle).toBeVisible()
  if ((await toggle.getAttribute('aria-pressed')) !== 'true') await toggle.click()
  await expect(panel).toBeVisible()
  await panel.getByRole('button', { name: t(lang, 'terminal.snippets.add') }).first().click()
  let sheet = page.getByRole('dialog', { name: t(lang, 'terminal.snippets.addTitle') })
  await sheet.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(SNIPPET)
  await sheet.getByLabel(t(lang, 'common.field.command'), { exact: true }).fill('echo uiacc-one\necho uiacc-two')
  await sheet.getByRole('button', { name: t(lang, 'terminal.snippets.add') }).click()
  await expect(sheet).toBeHidden()
  const card = panel.getByRole('listitem').filter({ hasText: SNIPPET })
  await expect(card).toBeVisible()
  await card.getByRole('button', { name: t(lang, 'terminal.snippets.run') }).click()
  const unbracketed = page.getByRole('alertdialog', { name: t(lang, 'terminal.snippets.unbracketedTitle') })
  if (await unbracketed.isVisible().catch(() => false)) {
    await unbracketed.getByRole('button', { name: t(lang, 'terminal.snippets.pasteAnyway') }).click()
  }
  await expect(screen(page)).toContainText('uiacc-two', { timeout: 30_000 })
  await expect(screen(page)).toContainText('uiacc-one')
  await page.screenshot({ path: shot('109-terminal-snippet-run') })

  await card.getByRole('button', { name: t(lang, 'terminal.snippets.editNamed', { name: SNIPPET }) }).click()
  sheet = page.getByRole('dialog', { name: t(lang, 'terminal.snippets.editTitle', { name: SNIPPET }) })
  await sheet.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(`${SNIPPET}-changed`)
  await sheet.getByRole('button', { name: t(lang, 'common.action.save') }).click()
  const changed = panel.getByRole('listitem').filter({ hasText: `${SNIPPET}-changed` })
  await expect(changed).toBeVisible()
  await changed.getByRole('button', { name: t(lang, 'terminal.snippets.deleteNamed', { name: `${SNIPPET}-changed` }) }).click()
  await page
    .getByRole('alertdialog', { name: t(lang, 'terminal.snippets.deleteTitle', { name: `${SNIPPET}-changed` }) })
    .getByRole('button', { name: t(lang, 'terminal.snippets.delete') })
    .click()
  await expect(changed).toHaveCount(0)
  expect(errors).toEqual([])
})

test('colour schemes: ten to choose from, saved to the account, a failed save puts the old one back', async ({ page }) => {
  const errors = watchErrors(page, ['500', 'internal.error'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await openTerminal(page)
  const s = await ApiSession.open()
  await page.getByRole('button', { name: t(lang, 'terminal.scheme.button') }).click()
  const items = page.getByRole('menuitemradio')
  await expect(items).toHaveCount(10)
  await expect(items.first()).toContainText(t(lang, 'terminal.scheme.cairn'))
  await page.screenshot({ path: shot('109-terminal-scheme-menu') })
  const second = (await items.nth(1).innerText()).split('\n')[0]!.trim()
  await items.nth(1).click()
  await expect.poll(async () => (await s.call('GET', '/auth/me')).body.user.terminalScheme).not.toBe('cairn')
  const saved = (await s.call('GET', '/auth/me')).body.user.terminalScheme

  // A save that fails: the menu shows the saved scheme again and says so.
  await page.route('**/api/v1/me/terminal-scheme', (route) =>
    route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: { code: 'internal.error' } }) }),
  )
  await page.getByRole('button', { name: t(lang, 'terminal.scheme.button') }).click()
  await items.nth(2).click()
  await expect(page.getByText(t(lang, 'terminal.scheme.saveFailed'))).toBeVisible()
  await page.getByRole('button', { name: t(lang, 'terminal.scheme.button') }).click()
  await expect(page.getByRole('menuitemradio', { name: new RegExp(`^${second}`) })).toHaveAttribute('aria-checked', 'true')
  await page.keyboard.press('Escape')
  expect((await s.call('GET', '/auth/me')).body.user.terminalScheme).toBe(saved)
  await page.unroute('**/api/v1/me/terminal-scheme')
  await s.close()
  test.info().annotations.push({ type: 'errors seen', description: errors.join('\n') })
})
