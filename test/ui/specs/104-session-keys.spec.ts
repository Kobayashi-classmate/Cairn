// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-104: the session key in the browser. After a sign-in the tab keeps
// cairn.session-key in sessionStorage and the browser cairn.device-key in
// localStorage; API requests carry X-Cairn-Session and no X-Cairn-Request;
// no address carries a key; a reload stays signed in; a new tab borrows the
// key from an open one (BroadcastChannel) and goes straight to the panel; a
// tab opened after all were closed gets the sign-in page; signing out drops
// the session key and keeps the device key; signing out in one tab sends the
// other tab to the sign-in page on its next action.
import { expect, test, type Page, type Request } from '@playwright/test'
import { accountLocale, prefer, signIn, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'zh-CN'
accountLocale(lang) // the account's language

async function keys(page: Page) {
  return page.evaluate(() => ({
    session: sessionStorage.getItem('cairn.session-key') ?? '',
    device: localStorage.getItem('cairn.device-key') ?? '',
  }))
}

function recordApi(page: Page): Request[] {
  const seen: Request[] = []
  page.on('request', (r) => {
    const path = new URL(r.url()).pathname
    // An uploaded logo (the page's images and tab icon) is public: the
    // browser loads it without the key, as it should.
    if (path.startsWith('/api/') && path !== '/api/v1/branding/logo') seen.push(r)
  })
  return seen
}

test('after sign-in: keys in web storage, requests carry the session header, no key in any address', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  const requests = recordApi(page)
  const visited: string[] = []
  page.on('framenavigated', (f) => visited.push(f.url()))
  await signIn(page, lang)
  await expect(page.getByRole('main')).toBeVisible()
  const k = await keys(page)
  expect(k.session).not.toBe('')
  expect(k.device).not.toBe('')

  // Every API request after the sign-in carries the key in its header only.
  const signedInAt = requests.findIndex((r) => r.url().includes('/auth/login'))
  expect(signedInAt).toBeGreaterThanOrEqual(0)
  await page.goto('/sites')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'sites.title') })).toBeVisible()
  const after = requests.slice(signedInAt + 1)
  expect(after.length).toBeGreaterThan(3)
  for (const r of after) {
    const h = await r.allHeaders()
    expect(h['x-cairn-session'], r.url()).toBe(k.session)
    expect(h['x-cairn-request'], r.url()).toBeUndefined()
  }
  for (const url of [...requests.map((r) => r.url()), ...visited, page.url()]) {
    expect(url).not.toContain(k.session)
    expect(url).not.toContain(k.device)
  }

  // A reload keeps the tab signed in.
  await page.reload()
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'sites.title') })).toBeVisible()
  await expect(page).toHaveURL(/\/sites/)
  expect(errors).toEqual([])
})

test('a new tab borrows the session; after all tabs closed a new one signs in again', async ({ page, context }) => {
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/cron')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'cron.title') })).toBeVisible()
  const k = await keys(page)

  // "Copy the address into a new tab": the new tab asks the open one.
  const second = await context.newPage()
  const started = Date.now()
  await second.goto('/cron')
  await expect(second.getByRole('heading', { level: 1, name: t(lang, 'cron.title') })).toBeVisible()
  const took = Date.now() - started
  await expect(second).toHaveURL(/\/cron/)
  expect((await keys(second)).session).toBe(k.session)
  test.info().annotations.push({ type: 'borrow', description: `new tab showed the page after ${took} ms` })

  // Close every tab of the panel, then open one: there is nobody to borrow from.
  await second.close()
  await page.close()
  const third = await context.newPage()
  await third.goto('/cron')
  await expect(third).toHaveURL(/\/login/)
  await expect(third.getByRole('button', { name: t(lang, 'auth.login.submit') })).toBeVisible()
  // The device key outlives the tabs.
  expect((await keys(third)).device).toBe(k.device)
})

test('signing out drops the session key, keeps the device key, and ends the other tab on its next action', async ({ page, context }) => {
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/jobs')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'jobs.title') })).toBeVisible()
  const k = await keys(page)

  const other = await context.newPage()
  await other.goto('/cron')
  await expect(other.getByRole('heading', { level: 1, name: t(lang, 'cron.title') })).toBeVisible()

  await page.getByRole('button', { name: t(lang, 'common.action.signOut') }).click()
  await expect(page).toHaveURL(/\/login/)
  const after = await keys(page)
  expect(after.session).toBe('')
  expect(after.device).toBe(k.device)

  // The other tab still shows its page; its next action leads to the sign-in page.
  await expect(other.getByRole('heading', { level: 1, name: t(lang, 'cron.title') })).toBeVisible()
  await other.getByRole('link', { name: t(lang, 'common.nav.sites'), exact: true }).first().click()
  await expect(other).toHaveURL(/\/login/)
})
