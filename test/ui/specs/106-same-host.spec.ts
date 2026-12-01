// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-106: warnings about the panel and a website sharing a host name. The
// browser opens the panel by a host name (panel.ui.test, mapped to the
// VM by Chromium's host resolver): a new site with that domain gets the
// yellow warning under the domain field and can still be saved (it is
// deleted again). On the general settings, choosing a certificate whose
// name is a website's domain shows the warning; the panel certificate is
// not changed.
import { expect, test } from '@playwright/test'
import { accountLocale, ApiSession, prefer, shot, signIn, stepUpIfAsked, t, tp, watchErrors, type Lang } from '../lib/panel'

const HOST = 'panel.ui.test'
const CODE = 'uiacchost'
const lang: Lang = 'zh-CN'
accountLocale(lang)

const port = new URL(process.env.CAIRN_URL ?? 'https://127.0.0.1:28443').port || '443'
// signIn passes the entry gate by this name (its cookie is per host name);
// ApiSession keeps to CAIRN_URL and passes it there.
test.use({
  baseURL: `https://${HOST}:${port}`,
  launchOptions: { args: [`--host-resolver-rules=MAP ${HOST} 127.0.0.1`] },
})

async function dropSite() {
  const s = await ApiSession.open()
  const sites = (await s.call('GET', '/sites')).body.sites as any[]
  if (sites.some((x) => x.code === CODE)) {
    await s.elevate()
    const r = await s.call('DELETE', `/sites/${CODE}?deleteFiles=true`)
    if (r.body?.job?.id) await s.waitJob(r.body.job.id)
  }
  await s.close()
}

test.beforeAll(dropSite)
test.afterAll(dropSite)

test('a site on the panel host name shows the warning and can still be saved', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/sites')
  await page.getByRole('button', { name: t(lang, 'sites.create.title') }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'sites.create.title') })
  await sheet.getByRole('radio', { name: new RegExp(`^${t(lang, 'sites.type.static.name')}`) }).click()
  const domains = sheet.getByLabel(t(lang, 'common.field.domains'), { exact: true })
  await domains.fill(HOST)
  await domains.press('Enter')
  const warning = sheet.getByText(tp(lang, 'sites.domains.panelHost', 1, { domains: HOST }))
  await expect(warning).toBeVisible()
  await sheet.getByLabel(t(lang, 'common.field.siteCode'), { exact: true }).fill(CODE)
  await page.screenshot({ path: shot('106-site-on-panel-host') })
  await sheet.getByRole('button', { name: t(lang, 'sites.create.submit') }).click()
  await stepUpIfAsked(page, lang)
  const s = await ApiSession.open()
  await expect
    .poll(async () => ((await s.call('GET', '/sites')).body.sites as any[]).some((x) => x.code === CODE), { timeout: 120_000 })
    .toBe(true)
  await s.close()
  expect(errors).toEqual([])
})

test('choosing a panel certificate named like a website shows the warning', async ({ page }) => {
  const s = await ApiSession.open()
  const certs = (await s.call('GET', '/certs')).body
  const sites = (await s.call('GET', '/sites')).body.sites as any[]
  await s.close()
  const siteDomains = new Set(sites.flatMap((x) => x.domains as string[]))
  const cert = (certs.certs as any[]).find((c) => c.id !== certs.panel && (c.domains as string[]).some((d) => siteDomains.has(d)))
  test.skip(!cert, 'no certificate named like a website')
  const shared = (cert.domains as string[]).filter((d) => siteDomains.has(d))

  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  const select = page.getByLabel(t(lang, 'settings.panelCert.choose'), { exact: true })
  await select.click()
  await page.getByRole('option', { name: `${cert.name} (${cert.domains.join(', ')})` }).click()
  const warning = page.getByText(tp(lang, 'settings.panelCert.siteHost', shared.length, { domains: shared.join(', ') }))
  await expect(warning).toBeVisible()
  await page.screenshot({ path: shot('106-panel-cert-site-host'), fullPage: true })
  // Not applied: the panel keeps its certificate.
  const after = await ApiSession.open()
  expect((await after.call('GET', '/certs')).body.panel).toBe(certs.panel)
  await after.close()
  expect(errors).toEqual([])
})
