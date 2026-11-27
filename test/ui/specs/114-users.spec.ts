// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-114: user management. On a user of its own (uiacc-user): create,
// change the role, set a new password, reset two-step verification,
// disable and enable, delete (typed name and re-authentication). Admin's
// own row offers only "Your settings". Disabling a user with an open
// terminal ends that terminal.
import { expect, test, type Page } from '@playwright/test'
import { accountLocale, ADMIN, ApiSession, freshTotp, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'zh-CN'
accountLocale(lang)
const USER = { username: 'uiacc-user', password: 'ui-acc-password-1' }
const NEW_PASSWORD = 'ui-acc-password-2'

async function removeUser(s: ApiSession) {
  const users = (await s.call('GET', '/users')).body.users as any[]
  const u = users.find((x) => x.username === USER.username)
  if (u) {
    await s.elevate()
    await s.call('DELETE', `/users/${u.id}`)
  }
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  await removeUser(s)
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  await removeUser(s)
  await s.close()
})

function row(page: Page, username: string) {
  return page.getByRole('row').filter({ has: page.getByText(username, { exact: true }) })
}

async function rowAction(page: Page, username: string, action: string) {
  await page.getByRole('button', { name: t(lang, 'users.action.more', { username }) }).click()
  await page.getByRole('menuitem', { name: t(lang, action) }).click()
}

test('user actions: create, role, password, two-step reset, disable and enable, delete', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/users')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'users.title') })).toBeVisible()

  // Admin's own row: "Your settings" only.
  const own = row(page, ADMIN.username)
  await expect(own.getByRole('link', { name: t(lang, 'users.ownSettings') })).toBeVisible()
  await expect(page.getByRole('button', { name: t(lang, 'users.action.more', { username: ADMIN.username }) })).toHaveCount(0)

  // Create, with the form's checks first.
  await page.getByRole('button', { name: t(lang, 'users.create.title') }).click()
  const create = page.getByRole('dialog', { name: t(lang, 'users.create.title') })
  await create.getByLabel(t(lang, 'common.field.username'), { exact: true }).fill('Bad Name')
  await create.getByLabel(t(lang, 'common.field.password'), { exact: true }).fill('short')
  await create.getByRole('button', { name: t(lang, 'users.create.submit') }).click()
  expect(await create.locator('[aria-invalid="true"]').count()).toBeGreaterThanOrEqual(2)
  await create.getByLabel(t(lang, 'common.field.username'), { exact: true }).fill(USER.username)
  await create.getByRole('radio', { name: new RegExp(`^${t(lang, 'common.role.operator')}`) }).click()
  await create.getByLabel(t(lang, 'common.field.password'), { exact: true }).fill(USER.password)
  await create.getByLabel(t(lang, 'common.field.passwordConfirm'), { exact: true }).fill(USER.password)
  await create.getByRole('button', { name: t(lang, 'users.create.submit') }).click()
  await stepUpIfAsked(page, lang)
  await expect(create).toBeHidden()
  await expect(row(page, USER.username)).toContainText(t(lang, 'common.role.operator'))

  // Change the role.
  await rowAction(page, USER.username, 'users.action.changeRole')
  const role = page.getByRole('dialog', { name: t(lang, 'users.role.title', { username: USER.username }) })
  await role.getByRole('radio', { name: new RegExp(`^${t(lang, 'common.role.auditor')}`) }).click()
  await role.getByRole('button', { name: t(lang, 'users.role.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(role).toBeHidden()
  await expect(row(page, USER.username)).toContainText(t(lang, 'common.role.auditor'))

  // Set a new password: the new one signs in.
  await rowAction(page, USER.username, 'users.action.resetPassword')
  const pw = page.getByRole('dialog', { name: t(lang, 'users.password.title', { username: USER.username }) })
  await pw.getByLabel(t(lang, 'common.field.newPassword'), { exact: true }).fill(NEW_PASSWORD)
  await pw.getByLabel(t(lang, 'common.field.passwordConfirm'), { exact: true }).fill(NEW_PASSWORD)
  await pw.getByRole('button', { name: t(lang, 'users.password.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(pw).toBeHidden()

  // The user turns on two-step verification (through the API), the admin resets it.
  const u = await ApiSession.open({ username: USER.username, password: NEW_PASSWORD })
  await u.elevate(NEW_PASSWORD)
  const begin = (await u.call('POST', '/me/totp/begin')).body
  const confirmed = await u.call('POST', '/me/totp/confirm', { code: await freshTotp(begin.secret) })
  expect(confirmed.status, JSON.stringify(confirmed.body)).toBe(200)
  await u.close()
  await page.reload()
  await expect(row(page, USER.username)).toContainText(t(lang, 'users.totp.on'))
  await rowAction(page, USER.username, 'users.action.resetTotp')
  let ask = page.getByRole('alertdialog', { name: t(lang, 'users.confirm.resetTotp.title', { username: USER.username }) })
  await ask.getByRole('button', { name: t(lang, 'users.action.resetTotp') }).or(ask.getByRole('button', { name: t(lang, 'common.action.confirm') })).first().click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(row(page, USER.username)).toContainText(t(lang, 'users.totp.off'))

  // Disable: the user cannot sign in; enable: they can.
  await rowAction(page, USER.username, 'users.action.disable')
  ask = page.getByRole('alertdialog', { name: t(lang, 'users.confirm.disable.title', { username: USER.username }) })
  await ask.getByRole('button', { name: t(lang, 'users.action.disable') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(row(page, USER.username)).toContainText(t(lang, 'users.status.disabled'))
  await expect(ApiSession.open({ username: USER.username, password: NEW_PASSWORD })).rejects.toThrow()
  await page.screenshot({ path: shot('114-users-disabled'), fullPage: true })
  await rowAction(page, USER.username, 'users.action.enable')
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(row(page, USER.username)).toContainText(t(lang, 'users.status.active'))
  await (await ApiSession.open({ username: USER.username, password: NEW_PASSWORD })).close()

  // Delete: the confirm button waits for the typed name.
  await rowAction(page, USER.username, 'users.action.delete')
  ask = page.getByRole('alertdialog', { name: t(lang, 'users.confirm.delete.title', { username: USER.username }) })
  const del = ask.getByRole('button', { name: t(lang, 'users.confirm.delete.confirm') })
  await expect(del).toBeDisabled()
  await ask.getByRole('textbox').fill('wrong-name')
  await expect(del).toBeDisabled()
  await ask.getByRole('textbox').fill(USER.username)
  await expect(del).toBeEnabled()
  await page.screenshot({ path: shot('114-users-delete-confirm') })
  await del.click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(row(page, USER.username)).toHaveCount(0)
  expect(errors).toEqual([])
})

test('disabling a user closes the terminal they have open', async ({ page, browser }) => {
  // An administrator of its own, with a terminal open in another browser.
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/users', { username: USER.username, password: USER.password, role: 'admin' })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  await s.close()

  const other = await browser.newContext({ ignoreHTTPSErrors: true })
  const theirs = await other.newPage()
  await prefer(theirs, { lang })
  await signIn(theirs, lang, USER)
  await theirs.goto('/terminal')
  const sockets: { url: string; closed: boolean }[] = []
  theirs.on('websocket', (ws) => {
    const entry = { url: ws.url(), closed: false }
    sockets.push(entry)
    ws.on('close', () => (entry.closed = true))
  })
  await theirs.getByRole('button', { name: t(lang, 'terminal.new.button') }).first().click()
  const sheet = theirs.getByRole('dialog', { name: t(lang, 'terminal.new.title') })
  await sheet.getByRole('radio', { name: /^tester\b/ }).click()
  await sheet.getByRole('button', { name: t(lang, 'terminal.new.submit') }).click()
  await stepUpIfAsked(theirs, lang, USER)
  await expect.poll(() => sockets.filter((w) => w.url.includes('/terminal')).length, { timeout: 60_000 }).toBeGreaterThan(0)
  await expect(theirs.getByText(t(lang, 'terminal.state.open')).first()).toBeVisible({ timeout: 60_000 })

  // The admin disables the user.
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/users')
  await rowAction(page, USER.username, 'users.action.disable')
  await page
    .getByRole('alertdialog', { name: t(lang, 'users.confirm.disable.title', { username: USER.username }) })
    .getByRole('button', { name: t(lang, 'users.action.disable') })
    .click()
  await stepUpIfAsked(page, lang, { withinMs: 5000 })
  await expect(row(page, USER.username)).toContainText(t(lang, 'users.status.disabled'))

  // Their terminal's connection ends.
  await expect.poll(() => sockets.filter((w) => w.url.includes('/terminal')).every((w) => w.closed), { timeout: 30_000 }).toBe(true)
  await theirs.screenshot({ path: shot('114-users-terminal-after-disable') })
  await other.close()
})
