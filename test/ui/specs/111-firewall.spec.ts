// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-111: the firewall's confirmation banner. A new port rule is applied,
// confirmed over a new connection and saved; within the undo time "Undo"
// takes it back. With the confirmation held up (its request fails, the
// browser clock five minutes fast), the countdown still runs on the
// server's clock and "Roll back now" rolls the change back. A change made
// elsewhere (through the API) waits for confirmation: one is kept from the
// page, one rolled back. The port rule, address and forward forms show
// what they will do. Every rule this test adds is removed again; the
// firewall stays on.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const PORTS = ['39101', '39102', '39103']

let original: string | null = null

// Waits until no change is pending (the server rolls back within a minute).
async function settled(s: ApiSession) {
  await expect.poll(async () => (await s.call('GET', '/firewall')).body.pending, { timeout: 120_000, intervals: [2000] }).toBeNull()
}

async function cleanup() {
  const s = await ApiSession.open()
  await s.elevate()
  await settled(s)
  for (const rule of (await s.call('GET', '/firewall')).body.rules ?? []) {
    if ((rule.ports as string[]).some((p) => PORTS.includes(p))) {
      const r = await s.call('DELETE', `/firewall/rules/${rule.id}`)
      // The server asks to confirm again (409 firewall.confirm_retry) until
      // it has checked the new rules; keep confirming for a while.
      for (let i = 0; r.body?.pending?.id && i < 15; i++) {
        const c = await s.call('POST', '/firewall/confirm', { id: r.body.pending.id })
        if (c.status < 300) break
        await new Promise((res) => setTimeout(res, 2000))
      }
      await settled(s)
    }
  }
  const view = (await s.call('GET', '/firewall')).body
  await s.close()
  expect(view.enabled).toBe(true)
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

async function addRule(page: Page, port: string) {
  await page.getByRole('button', { name: t(lang, 'firewall.rule.add') }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'firewall.rule.createTitle') })
  const ports = sheet.getByLabel(t(lang, 'common.field.ports'), { exact: true })
  await ports.fill(port)
  await ports.press('Enter')
  await expect(sheet.getByRole('region', { name: t(lang, 'common.sheet.willDo') })).toContainText(port)
  await sheet.getByRole('button', { name: t(lang, 'firewall.rule.add') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(sheet).toBeHidden()
}

const banner = (page: Page, key: string) => page.getByRole('region', { name: t(lang, key) })

test('a new rule is applied, confirmed over a new connection, saved, and undone', async ({ page }) => {
  const errors = watchErrors(page, ['firewall.confirm_retry'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/firewall')
  await addRule(page, PORTS[0]!)
  const kept = banner(page, 'firewall.pending.keptTitle')
  await expect(kept).toBeVisible({ timeout: 60_000 })
  await expect(kept).toContainText(t(lang, 'firewall.pending.step.applied'))
  await expect(kept).toContainText(t(lang, 'firewall.pending.step.saved'))
  await page.screenshot({ path: shot('111-firewall-kept'), fullPage: true })
  await expect(page.getByRole('row').filter({ hasText: PORTS[0]! })).toHaveCount(1)

  await kept.getByRole('button', { name: t(lang, 'firewall.pending.undo') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(page.getByRole('row').filter({ hasText: PORTS[0]! })).toHaveCount(0, { timeout: 60_000 })
  expect(errors).toEqual([])
})

test('held up: the countdown runs on the server clock (browser 5 min fast), and "Roll back now" rolls back', async ({ page }) => {
  const errors = watchErrors(page, ['firewall.confirm_retry'])
  await page.clock.install({ time: new Date(Date.now() + 5 * 60_000) })
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.route('**/api/v1/firewall/confirm', (route) => route.abort('connectionfailed'))
  await page.goto('/firewall')
  await addRule(page, PORTS[1]!)
  const checking = banner(page, 'firewall.pending.checkingTitle')
  await expect(checking).toBeVisible()
  const text = await checking.innerText()
  const seconds = Number(/(\d+)\s*s/.exec(text.split('\n').find((l) => l.includes(' s ')) ?? text)?.[1] ?? NaN)
  test.info().annotations.push({ type: 'countdown', description: `${seconds} s left` })
  expect(seconds).toBeGreaterThan(20)
  // The page knows the server's clock to about a second (the Date header
  // has whole seconds) and rounds up: 61 at the very start is that, while
  // the browser's 5 minutes would show as 0 or 360.
  expect(seconds).toBeLessThanOrEqual(61)
  await page.screenshot({ path: shot('111-firewall-checking'), fullPage: true })
  await checking.getByRole('button', { name: t(lang, 'firewall.pending.rollBack') }).click()
  const s = await ApiSession.open()
  await settled(s)
  const rules = (await s.call('GET', '/firewall')).body.rules as any[]
  await s.close()
  expect(rules.some((r) => r.ports.includes(PORTS[1]))).toBe(false)
  expect(errors).toEqual([])
})

test('a change made elsewhere waits: one is kept from the page, one rolled back', async ({ page }) => {
  const errors = watchErrors(page, ['firewall.confirm_retry'])
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/firewall/rules', { action: 'allow', protocol: 'tcp', ports: [PORTS[2]], sources: [], note: 'ui-acc' })
  expect(made.body?.pending?.id, JSON.stringify(made.body)).toBeTruthy()

  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/firewall')
  const foreign = banner(page, 'firewall.pending.foreignTitle')
  await expect(foreign).toBeVisible()
  await expect(foreign).toContainText(t(lang, 'firewall.pending.kind.rule.add'))
  await page.screenshot({ path: shot('111-firewall-foreign'), fullPage: true })
  await foreign.getByRole('button', { name: t(lang, 'firewall.pending.keep') }).click()
  await expect(banner(page, 'firewall.pending.keptTitle')).toBeVisible({ timeout: 60_000 })
  await settled(s)
  expect(((await s.call('GET', '/firewall')).body.rules as any[]).some((r) => r.ports.includes(PORTS[2]))).toBe(true)

  // Deleting it elsewhere, then rolling that back from the page: the rule stays.
  const rule = ((await s.call('GET', '/firewall')).body.rules as any[]).find((r) => r.ports.includes(PORTS[2]))
  const del = await s.call('DELETE', `/firewall/rules/${rule.id}`)
  expect(del.body?.pending?.id).toBeTruthy()
  await page.reload()
  await expect(foreign).toBeVisible()
  await expect(foreign).toContainText(t(lang, 'firewall.pending.kind.rule.delete'))
  await foreign.getByRole('button', { name: t(lang, 'firewall.pending.rollBack') }).click()
  await settled(s)
  expect(((await s.call('GET', '/firewall')).body.rules as any[]).some((r) => r.ports.includes(PORTS[2]))).toBe(true)
  await s.close()
  expect(errors).toEqual([])
})

test('address and forward forms say what they will do (not saved)', async ({ page }) => {
  const errors = watchErrors(page, ['firewall.confirm_retry'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/firewall?tab=addresses')
  await page.getByRole('button', { name: t(lang, 'firewall.address.add') }).first().click()
  let sheet = page.getByRole('dialog', { name: t(lang, 'firewall.address.createTitle') })
  await sheet.getByLabel(t(lang, 'common.field.address'), { exact: true }).fill('203.0.113.77')
  await expect(sheet.getByRole('region', { name: t(lang, 'common.sheet.willDo') })).toContainText('203.0.113.77')
  await page.screenshot({ path: shot('111-firewall-address-form') })
  await page.keyboard.press('Escape')
  await expect(sheet).toBeHidden()

  await page.goto('/firewall?tab=forwards')
  await page.getByRole('button', { name: t(lang, 'firewall.forward.add') }).first().click()
  sheet = page.getByRole('dialog', { name: t(lang, 'firewall.forward.createTitle') })
  await sheet.getByLabel(t(lang, 'firewall.forward.port'), { exact: true }).fill('39104')
  await sheet.getByLabel(t(lang, 'common.field.toPort'), { exact: true }).fill('39105')
  await expect(sheet.getByRole('region', { name: t(lang, 'common.sheet.willDo') })).toContainText('39104')
  await page.screenshot({ path: shot('111-firewall-forward-form') })
  await page.keyboard.press('Escape')
  expect(errors).toEqual([])
})
