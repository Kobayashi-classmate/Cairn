// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's security settings on settings › Security (the server's
// registry, GET/PUT /settings/security): the settings of the
// sessions group this spec knows, with their defaults (others may come;
// their number is not checked); the idle timeout changed to 30
// minutes in the group's form (re-authenticated), kept after a reload; a
// value out of range refused by the page before any request, at its
// field; an idle timeout longer than the longest sign-in refused by the
// server, at both fields, and accepted once both change in one save; one
// setting and then the whole group reset to the defaults. The access
// group shows the answer without the entry address (nginx by default)
// with its three choices; nothing is saved there. The proxy group says
// which address the panel sees for the browser, and a network too wide
// to trust is refused at its field (nothing is stored). Every setting is
// put back as it was, also after a failure.
import { expect, test, type Locator, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const IDLE = 'security.session_idle'
const ABSOLUTE = 'security.session_absolute'
const STEP_UP = 'security.step_up_window'
const UNENTERED = 'security.unentered_response'

interface Item {
  key: string
  value: number | boolean | string | string[]
  changed: boolean
}

let original: Item[] | null = null
let locale: string | null = null

// Puts every setting back: the administrator's values as they were, the
// others following the default again. One request, so that settings bound
// to each other never meet half-restored.
async function restore(s: ApiSession, items: Item[]) {
  await s.elevate()
  const values = Object.fromEntries(items.map((i) => [i.key, i.changed ? i.value : null]))
  const r = await s.call('PUT', '/settings/security', { values })
  expect(r.status, JSON.stringify(r.body)).toBe(200)
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  locale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  const r = await s.call('GET', '/settings/security')
  expect(r.status, JSON.stringify(r.body)).toBe(200)
  original = r.body.items
  // Start from the defaults, as a fresh install has them.
  await restore(s, original!.map((i) => ({ ...i, changed: false })))
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  if (original) await restore(s, original)
  if (locale) await s.call('PUT', '/me/locale', { locale })
  await s.close()
})

const label = (name: string) => t(lang, `settings.security.items.${name}.label`)

function groupCard(page: Page, group = 'sessions'): Locator {
  return page
    .locator('section')
    .filter({ has: page.getByRole('heading', { name: t(lang, `settings.security.groups.${group}`), exact: true }) })
}

function row(card: Locator, key: string): Locator {
  return card.locator(`[data-setting="${key}"]`)
}

// Opens the group's form and returns it with its fields.
async function openForm(page: Page, card: Locator, group = 'sessions') {
  await card.getByRole('button', { name: t(lang, 'settings.security.change'), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, `settings.security.groups.${group}`) })
  await expect(sheet).toBeVisible()
  return sheet
}

// Sets a duration field: the amount, then the unit.
async function setDuration(page: Page, sheet: Locator, name: string, amount: string, unit: 'minute' | 'hour' | 'day') {
  await sheet.getByLabel(label(name), { exact: true }).fill(amount)
  await sheet.getByRole('combobox', { name: t(lang, 'settings.security.unit', { name: label(name) }) }).click()
  await page.getByRole('option', { name: t(lang, `settings.security.units.${unit}`), exact: true }).click()
}

test('security settings: defaults shown, changed in the group form, refused at the field, reset', async ({ page }) => {
  const errors = watchErrors(page, ['settings.security_invalid'])
  const puts: string[] = []
  page.on('request', (r) => {
    if (r.method() === 'PUT' && new URL(r.url()).pathname === '/api/v1/settings/security') puts.push(r.postData() ?? '')
  })
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/security')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'settings.title') })).toBeVisible()

  // The settings this spec knows, with their defaults (not their number);
  // nothing is marked as changed.
  const card = groupCard(page)
  await expect(card).toBeVisible()
  const defaults: [string, string, string][] = [
    [IDLE, 'session_idle', '2 hours'],
    [ABSOLUTE, 'session_absolute', '12 hours'],
    [STEP_UP, 'step_up_window', '10 minutes'],
  ]
  for (const [key, name, value] of defaults) {
    const r = row(card, key)
    await expect(r.getByRole('heading', { name: label(name), exact: true })).toBeVisible()
    await expect(r.getByText(t(lang, `settings.security.items.${name}.hint`))).toBeVisible()
    await expect(r.getByText(t(lang, 'settings.security.default', { value }), { exact: true })).toBeVisible()
    await expect(r.getByText(value, { exact: true })).toBeVisible()
  }
  await expect(card.getByText(t(lang, 'settings.security.custom'), { exact: true })).toHaveCount(0)
  await expect(card.getByRole('button', { name: t(lang, 'settings.security.resetAll'), exact: true })).toHaveCount(0)
  await page.screenshot({ path: shot('128-security-defaults'), fullPage: true })

  // The idle timeout to 30 minutes: the form shows it in hours first, the
  // save re-authenticates, the row shows the answer.
  let sheet = await openForm(page, card)
  await expect(sheet.getByLabel(label('session_idle'), { exact: true })).toHaveValue('2')
  await expect(sheet.getByText(t(lang, 'settings.security.range', { min: '5 minutes', max: '1 day' }), { exact: false })).toBeVisible()
  await setDuration(page, sheet, 'session_idle', '30', 'minute')
  await sheet.getByRole('button', { name: t(lang, 'settings.security.save'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 8000 })
  await expect(page.getByText(t(lang, 'settings.security.saved'))).toBeVisible()
  await expect(sheet).toBeHidden()
  await expect(row(card, IDLE).getByText('30 minutes', { exact: true })).toBeVisible()
  await expect(row(card, IDLE).getByText(t(lang, 'settings.security.custom'), { exact: true })).toBeVisible()
  expect(JSON.parse(puts.at(-1)!)).toEqual({ values: { [IDLE]: 1800 } })
  await page.screenshot({ path: shot('128-security-idle-30m'), fullPage: true })

  // Kept after a reload, and the server says so too.
  expect((await page.reload())?.status()).toBe(200)
  await expect(row(card, IDLE).getByText('30 minutes', { exact: true })).toBeVisible()
  const s = await ApiSession.open()
  const stored = (await s.call('GET', '/settings/security')).body.items.find((i: Item) => i.key === IDLE)
  expect(stored).toMatchObject({ value: 1800, changed: true })

  // Out of range: refused at the field by the page, no request sent.
  sheet = await openForm(page, card)
  await expect(sheet.getByLabel(label('session_idle'), { exact: true })).toHaveValue('30')
  const sent = puts.length
  await setDuration(page, sheet, 'session_idle', '1', 'minute')
  await sheet.getByRole('button', { name: t(lang, 'settings.security.save'), exact: true }).click()
  const outOfRange = t(lang, 'settings.security.invalid.range', { min: '5 minutes', max: '1 day' })
  await expect(sheet.getByText(outOfRange, { exact: true })).toBeVisible()
  await expect(sheet.getByLabel(label('session_idle'), { exact: true })).toHaveAttribute('aria-invalid', 'true')
  expect(puts.length).toBe(sent)

  // Longer than the longest sign-in: the server refuses it, at the field,
  // naming the other setting.
  await setDuration(page, sheet, 'session_idle', '13', 'hour')
  await expect(sheet.getByText(outOfRange, { exact: true })).toHaveCount(0)
  await sheet.getByRole('button', { name: t(lang, 'settings.security.save'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  const conflict = t(lang, 'settings.security.items.session_idle.conflict', { other: label('session_absolute') })
  await expect(sheet.getByText(conflict, { exact: true })).toBeVisible()
  // The other setting is marked too, naming the idle timeout.
  const otherSide = t(lang, 'settings.security.invalid.conflict', { other: label('session_idle') })
  await expect(sheet.getByText(otherSide, { exact: true })).toBeVisible()
  await expect(sheet.getByLabel(label('session_absolute'), { exact: true })).toHaveAttribute('aria-invalid', 'true')
  await expect(sheet).toBeVisible()
  await page.screenshot({ path: shot('128-security-conflict') })

  // Both raised in one save: accepted.
  await setDuration(page, sheet, 'session_absolute', '1', 'day')
  await sheet.getByRole('button', { name: t(lang, 'settings.security.save'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(sheet).toBeHidden()
  expect(JSON.parse(puts.at(-1)!)).toEqual({ values: { [IDLE]: 13 * 3600, [ABSOLUTE]: 86400 } })
  await expect(row(card, IDLE).getByText('13 hours', { exact: true })).toBeVisible()
  await expect(row(card, ABSOLUTE).getByText('1 day', { exact: true })).toBeVisible()

  // One setting back to its default, after a confirmation. The idle
  // timeout alone back to 2 hours goes with the longest sign-in of 1 day.
  await row(card, IDLE).getByRole('button', { name: t(lang, 'settings.security.reset'), exact: true }).click()
  let confirm = page.getByRole('alertdialog', { name: t(lang, 'settings.security.resetTitle', { name: label('session_idle') }) })
  await confirm.getByRole('button', { name: t(lang, 'settings.security.reset'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(confirm).toBeHidden()
  expect(JSON.parse(puts.at(-1)!)).toEqual({ values: { [IDLE]: null } })
  await expect(row(card, IDLE).getByText('2 hours', { exact: true })).toBeVisible()
  await expect(row(card, IDLE).getByText(t(lang, 'settings.security.custom'), { exact: true })).toHaveCount(0)

  // The whole group back to the defaults.
  await card.getByRole('button', { name: t(lang, 'settings.security.resetAll'), exact: true }).click()
  confirm = page.getByRole('alertdialog', {
    name: t(lang, 'settings.security.resetAllTitle', { group: t(lang, 'settings.security.groups.sessions') }),
  })
  await confirm.getByRole('button', { name: t(lang, 'settings.security.resetAll'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(confirm).toBeHidden()
  await expect(row(card, ABSOLUTE).getByText('12 hours', { exact: true })).toBeVisible()
  await expect(card.getByRole('button', { name: t(lang, 'settings.security.resetAll'), exact: true })).toHaveCount(0)
  const after = (await s.call('GET', '/settings/security')).body.items as Item[]
  expect(after.filter((i) => i.changed)).toEqual([])
  await s.close()
  await page.screenshot({ path: shot('128-security-reset'), fullPage: true })

  expect(errors).toEqual([])
})

test('security settings: the answer without the entry address offers its three choices', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/security')
  const card = groupCard(page, 'access')
  await expect(card).toBeVisible()
  const r = row(card, UNENTERED)
  const option = (o: string) => t(lang, `settings.security.items.unentered_response.options.${o}`)
  await expect(r.getByRole('heading', { name: label('unentered_response'), exact: true })).toBeVisible()
  await expect(r.getByText(option('nginx'), { exact: true }).first()).toBeVisible()

  const sheet = await openForm(page, card, 'access')
  await sheet.getByRole('combobox', { name: label('unentered_response'), exact: true }).click()
  await expect(page.getByRole('option')).toHaveCount(3)
  for (const o of ['nginx', 'plain', 'close']) {
    await expect(page.getByRole('option', { name: option(o), exact: true })).toBeVisible()
  }
  await page.screenshot({ path: shot('128-security-unentered'), fullPage: true })
  // Nothing saved: the list of choices, then the form, closed.
  await page.keyboard.press('Escape')
  await page.keyboard.press('Escape')
  await expect(sheet).toBeHidden()
  expect(errors).toEqual([])
})

test('security settings: the proxy group shows the address the panel sees and refuses a network too wide', async ({ page }) => {
  const errors = watchErrors(page, ['settings.security_invalid'])
  await prefer(page, { lang })
  await signIn(page, lang)
  const s = await ApiSession.open()
  const view = (await s.call('GET', '/settings/security')).body
  await s.close()
  await page.goto('/settings/security')
  const card = groupCard(page, 'proxy')
  await expect(card).toBeVisible()
  // The test machine reaches the panel directly: the address is the
  // peer, the same for the page and for this API session.
  const seen = card.locator('[data-proxy-client]')
  await expect(seen.getByText(t(lang, 'settings.security.proxy.seen', { address: view.client.address }))).toBeVisible()
  await expect(row(card, 'security.trusted_proxies').getByText(t(lang, 'settings.security.list.none'), { exact: true })).toBeVisible()

  await card.getByRole('button', { name: t(lang, 'settings.security.change'), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'settings.security.groups.proxy') })
  await expect(sheet).toBeVisible()
  await expect(sheet.getByText(t(lang, 'settings.security.groupNotes.proxy'))).toBeVisible()
  const field = sheet.getByLabel(label('trusted_proxies'), { exact: true })
  await field.fill('0.0.0.0/0')
  await field.press('Enter')
  await sheet.getByRole('button', { name: t(lang, 'settings.security.save'), exact: true }).click()
  await stepUpIfAsked(page, lang, { withinMs: 8000 })
  await expect(sheet.getByText(t(lang, 'settings.security.invalid.tooWide', { item: '0.0.0.0/0' }), { exact: true })).toBeVisible()
  await page.screenshot({ path: shot('128-security-proxy-too-wide') })
  await sheet.getByRole('button', { name: t(lang, 'common.action.cancel'), exact: true }).click()
  await expect(sheet).toBeHidden()

  const after = await ApiSession.open()
  const stored = (await after.call('GET', '/settings/security')).body.items.find((i: Item) => i.key === 'security.trusted_proxies')
  await after.close()
  expect(stored).toMatchObject({ value: [], changed: false })
  expect(errors).toEqual([])
})

test('security settings: the policies (sign-in limits, accounts, API tokens) with their defaults; 0 said in words', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/security')
  const defaults: [string, string, string, string][] = [
    ['signin', 'security.signin_free_failures', 'signin_free_failures', '5'],
    ['signin', 'security.signin_lock_base', 'signin_lock_base', '1 minute'],
    ['signin', 'security.signin_lock_max_address', 'signin_lock_max_address', '1 hour'],
    ['signin', 'security.signin_lock_max_user', 'signin_lock_max_user', '15 minutes'],
    ['accounts', 'security.require_2fa', 'require_2fa', t(lang, 'settings.security.items.require_2fa.options.off')],
    ['accounts', 'security.require_2fa_grace_days', 'require_2fa_grace_days', '7'],
    ['accounts', 'security.password_min_length', 'password_min_length', '12'],
    ['tokens', 'security.token_max_days', 'token_max_days', t(lang, 'settings.security.items.token_max_days.zero')],
    ['tokens', 'security.token_default_days', 'token_default_days', '30'],
    ['tokens', 'security.token_idle_days', 'token_idle_days', t(lang, 'settings.security.items.token_idle_days.zero')],
    ['sessions', 'security.step_up', 'step_up', t(lang, 'common.status.on')],
  ]
  for (const [group, key, name, value] of defaults) {
    const r = row(groupCard(page, group), key)
    await expect(r.getByRole('heading', { name: label(name), exact: true })).toBeVisible()
    await expect(r.getByText(value, { exact: true }).first()).toBeVisible()
  }
  // In the form, 0's meaning is a hint of its own and the range keeps numbers.
  const card = groupCard(page, 'tokens')
  const sheet = await openForm(page, card, 'tokens')
  await expect(sheet.getByLabel(label('token_max_days'), { exact: true })).toHaveValue('0')
  await expect(
    sheet.getByText(t(lang, 'settings.security.zero', { meaning: t(lang, 'settings.security.items.token_max_days.zero') }), { exact: false }).first(),
  ).toBeVisible()
  await page.screenshot({ path: shot('128-security-policies'), fullPage: true })
  await page.keyboard.press('Escape')
  await expect(sheet).toBeHidden()
  expect(errors).toEqual([])
})
