// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-091 (page part): an operator's logs page. The tab is "Service logs",
// the unit list has no ssh.service or cairn-helper.service, and opening
// ?unit=ssh.service says only administrators can read it. The operator
// (uiacc-operator) is deleted afterwards.
import { expect, test } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const OPERATOR = { username: 'uiacc-operator', password: 'ui-acc-password-3' }

async function drop() {
  const s = await ApiSession.open()
  const u = ((await s.call('GET', '/users')).body.users as any[]).find((x) => x.username === OPERATOR.username)
  if (u) {
    await s.elevate()
    await s.call('DELETE', `/users/${u.id}`)
  }
  await s.close()
}

test.beforeAll(async () => {
  await drop()
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/users', { ...OPERATOR, role: 'operator' })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  await s.close()
  const o = await ApiSession.open(OPERATOR)
  await o.call('PUT', '/me/locale', { locale: lang })
  await o.close()
})

test.afterAll(drop)

test('operator: "Service logs", no system units offered, ssh.service refused with the reason', async ({ page }) => {
  const errors = watchErrors(page, ['log.unit_not_allowed', 'auth.forbidden'])
  await prefer(page, { lang })
  await signIn(page, lang, OPERATOR)
  await page.goto('/logs')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'logs.title') })).toBeVisible()
  await expect(page.getByRole('link', { name: t(lang, 'logs.tabs.services') }).first()).toBeVisible()
  await expect(page.getByRole('link', { name: t(lang, 'logs.tabs.system') })).toHaveCount(0)

  const o = await ApiSession.open(OPERATOR)
  const units = JSON.stringify((await o.call('GET', '/logs/units')).body)
  expect(units).not.toContain('ssh.service')
  expect(units).not.toContain('cairn-helper.service')
  await o.close()

  await page.goto('/logs?unit=ssh.service')
  await expect(
    page.getByText(t(lang, 'errors.detailed.log.unit_not_allowed', { unit: 'ssh.service' })).or(page.getByText(t(lang, 'errors.log.unit_not_allowed'))).first(),
  ).toBeVisible()
  await page.screenshot({ path: shot('091-logs-operator-ssh-refused'), fullPage: true })
  test.info().annotations.push({ type: 'errors seen', description: errors.join('\n') })
})
