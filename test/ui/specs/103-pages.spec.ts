// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-103: every page renders in a real browser. The full matrix (light and
// dark, Chinese and English, 1440/1024/768/390 wide, every page) is too big
// for an emulated VM, so this runs a subset:
//
//   1440 light en   every page and every tab of a page's tab bar
//   1440 dark  zh   every page
//   1024 light zh   every page
//    768 dark  en   every page
//    390 light zh   every page
//
// On each: no console error or failed request, no sideways scrolling, the
// page heading shows; a full-page screenshot is kept. Then the error states:
// with the page's own API reads answering 503 helper.unavailable (as with a
// stopped helper) or failing on the network, every page still shows its
// heading and an error with "Retry" instead of a blank or broken page.
//
// The account's language is set through the API (the UI follows it after a
// sign-in) and put back; dark and light come from the system colour scheme
// (the account theme stays "system").
import { expect, test, type Page } from '@playwright/test'
import { ADMIN, ApiSession, api, prefer, scrollsSideways, setAccountLook, settle, snap, signIn, t, watchErrors, type Lang } from '../lib/panel'

interface PageDef {
  path: string
  title: string // i18n key of the page heading
  name: string // for screenshots
  // Shows nothing loaded of its own (only the session's data): no error state to see.
  noReads?: boolean
}

const PAGES: PageDef[] = [
  { path: '/', title: 'dashboard.title', name: 'overview' },
  { path: '/sites', title: 'sites.title', name: 'sites' },
  { path: '/certs', title: 'certs.title', name: 'certs' },
  { path: '/databases', title: 'databases.title', name: 'databases' },
  { path: '/docker', title: 'docker.title', name: 'docker' },
  { path: '/files', title: 'files.title', name: 'files' },
  { path: '/terminal', title: 'terminal.title', name: 'terminal' },
  { path: '/cron', title: 'cron.title', name: 'cron' },
  { path: '/backups', title: 'backups.title', name: 'backups' },
  { path: '/logs', title: 'logs.title', name: 'logs' },
  { path: '/firewall', title: 'firewall.title', name: 'firewall' },
  { path: '/ssh', title: 'ssh.title', name: 'ssh' },
  { path: '/host', title: 'host.title', name: 'host' },
  { path: '/software', title: 'software.title', name: 'software' },
  { path: '/jobs', title: 'jobs.title', name: 'jobs' },
  { path: '/users', title: 'users.title', name: 'users' },
  { path: '/messages', title: 'messages.title', name: 'messages' },
  { path: '/audit', title: 'audit.title', name: 'audit' },
  { path: '/settings/account', title: 'settings.title', name: 'settings-account', noReads: true },
  { path: '/settings/appearance', title: 'settings.title', name: 'settings-appearance', noReads: true },
  { path: '/settings/security', title: 'settings.title', name: 'settings-security', noReads: true },
  { path: '/settings/sessions', title: 'settings.title', name: 'settings-sessions' },
  { path: '/settings/tokens', title: 'settings.title', name: 'settings-tokens' },
  { path: '/settings/panel', title: 'settings.title', name: 'settings-panel' },
  { path: '/settings/updates', title: 'settings.title', name: 'settings-updates' },
  { path: '/settings/cloud', title: 'settings.title', name: 'settings-cloud' },
  { path: '/settings/modules', title: 'settings.title', name: 'settings-modules' },
  { path: '/settings/notifications', title: 'settings.title', name: 'settings-notifications' },
  { path: '/settings/api', title: 'settings.title', name: 'settings-api' },
  { path: '/welcome?step=software', title: 'wizard.title', name: 'welcome' },
]

interface Look {
  width: number
  height: number
  scheme: 'light' | 'dark'
  lang: Lang
  tabs?: boolean
}

const LOOKS: Look[] = [
  { width: 1440, height: 900, scheme: 'light', lang: 'en', tabs: true },
  { width: 768, height: 1024, scheme: 'dark', lang: 'en' },
  { width: 1440, height: 900, scheme: 'dark', lang: 'zh-CN' },
  { width: 1024, height: 768, scheme: 'light', lang: 'zh-CN' },
  { width: 390, height: 844, scheme: 'light', lang: 'zh-CN' },
]

// The main area scrolls sideways (beyond the scroll boxes made for wide tables).
async function mainScrollsSideways(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const main = document.querySelector('main')
    return !!main && main.scrollWidth > main.clientWidth + 1 && getComputedStyle(main).overflowX !== 'visible'
  })
}

test.describe.configure({ mode: 'serial' })

let original: { locale: Lang; theme: 'light' | 'dark' | 'system' } | null = null

test.beforeAll(async () => {
  const s = await ApiSession.open()
  original = await setAccountLook(s, {})
  await s.close()
})

test.afterAll(async () => {
  if (!original) return
  const s = await ApiSession.open()
  await setAccountLook(s, { locale: original.locale, theme: original.theme })
  await s.close()
})

for (const look of LOOKS) {
  const id = `${look.width}-${look.scheme}-${look.lang}`
  test(`every page renders at ${look.width} ${look.scheme} ${look.lang}: heading, no errors, no sideways scroll`, async ({ page }) => {
    const s = await ApiSession.open()
    await setAccountLook(s, { locale: look.lang, theme: 'system' })
    await s.close()
    await page.setViewportSize({ width: look.width, height: look.height })
    await page.emulateMedia({ colorScheme: look.scheme })
    const errors = watchErrors(page)
    await prefer(page, { lang: look.lang })
    await signIn(page, look.lang)
    // Elevated, so no page stops at the re-authentication dialog.
    expect((await api(page, 'POST', '/auth/elevate', { password: ADMIN.password })).status).toBe(200)

    const problems: string[] = []
    for (const def of PAGES) {
      await test.step(def.path, async () => {
        const before = errors.length
        await page.goto(def.path)
        await settle(page)
        const heading = page.getByRole('heading', { level: 1, name: t(look.lang, def.title), exact: true })
        if (!(await heading.isVisible())) problems.push(`${def.path}: heading "${t(look.lang, def.title)}" not visible`)
        const dark = await page.evaluate(() => document.documentElement.classList.contains('dark'))
        if (dark !== (look.scheme === 'dark')) problems.push(`${def.path}: dark class is ${dark}`)
        if (await scrollsSideways(page)) problems.push(`${def.path}: the page scrolls sideways`)
        if (await mainScrollsSideways(page)) problems.push(`${def.path}: the main area scrolls sideways`)
        await snap(page, `103-${id}-${def.name}`)
        for (const e of errors.slice(before)) problems.push(`${def.path}: ${e}`)

        if (look.tabs) {
          const tabs = page.getByRole('navigation', { name: t(look.lang, def.title), exact: true }).getByRole('link')
          const count = await tabs.count()
          for (let i = 1; i < count; i++) {
            const tab = tabs.nth(i)
            const label = (await tab.innerText()).trim()
            const mark = errors.length
            await tab.click()
            await settle(page)
            if (!(await heading.isVisible())) problems.push(`${def.path} tab ${label}: heading not visible`)
            if (await scrollsSideways(page)) problems.push(`${def.path} tab ${label}: the page scrolls sideways`)
            await snap(page, `103-${id}-${def.name}-tab${i}`)
            for (const e of errors.slice(mark)) problems.push(`${def.path} tab ${label}: ${e}`)
          }
        }
      })
    }
    expect(problems).toEqual([])
  })
}

// The reads every page makes before its own: they keep working so that the
// shell renders and the page's own reads are the ones that fail.
const SHELL = ['/api/v1/auth/', '/api/v1/meta', '/api/v1/ui/nav', '/api/v1/setup/wizard', '/api/v1/announcements']

for (const failure of ['helper', 'network'] as const) {
  test(`every page shows an error with Retry when its reads fail (${failure})`, async ({ page }) => {
    const lang: Lang = 'en'
    const s = await ApiSession.open()
    await setAccountLook(s, { locale: lang })
    await s.close()
    const errors: string[] = []
    page.on('pageerror', (err) => errors.push(String(err)))
    await prefer(page, { lang })
    await signIn(page, lang)
    expect((await api(page, 'POST', '/auth/elevate', { password: ADMIN.password })).status).toBe(200)

    await page.route('**/api/v1/**', async (route) => {
      const url = new URL(route.request().url())
      // The messages page shows the announcements the shell reads.
      const shell = page.url().includes('/messages') ? SHELL.filter((p) => !p.includes('announcements')) : SHELL
      if (route.request().method() !== 'GET' || shell.some((p) => url.pathname.startsWith(p))) {
        return route.fallback()
      }
      if (failure === 'network') return route.abort('connectionfailed')
      return route.fulfill({
        status: 503,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'helper.unavailable' } }),
      })
    })

    const problems: string[] = []
    const message = failure === 'helper' ? t(lang, 'errors.helper.unavailable') : t(lang, 'errors.client.network_error')
    // The wizard is checked on its own below (a known problem).
    for (const def of PAGES.filter((d) => !d.noReads && d.name !== 'welcome')) {
      await test.step(def.path, async () => {
        const mark = errors.length
        await page.goto(def.path, { waitUntil: 'domcontentloaded' })
        const heading = page.getByRole('heading', { level: 1, name: t(lang, def.title), exact: true })
        await heading.waitFor({ timeout: 30_000 }).catch(() => undefined)
        const error = page.getByText(message).first()
        await error.waitFor({ timeout: 15_000 }).catch(() => undefined)
        if (!(await heading.isVisible())) problems.push(`${def.path}: heading not visible`)
        const shown = await error.isVisible().catch(() => false)
        const retry = await page.getByRole('button', { name: t(lang, 'common.action.retry') }).first().isVisible().catch(() => false)
        if (!shown) problems.push(`${def.path}: no error shown`)
        else if (!retry) problems.push(`${def.path}: error without Retry`)
        await snap(page, `103-error-${failure}-${def.name}`)
        for (const e of errors.slice(mark)) problems.push(`${def.path}: ${e}`)
      })
    }
    // Written down for the notes, then checked.
    test.info().annotations.push({ type: 'problems', description: problems.join('\n') })
    expect(problems).toEqual([])
  })
}

test('the wizard software step offers Retry, Back and "Nothing for now" when the catalog fails to load (P1)', async ({ page }) => {
  // Fixed on the product branch (P1, see NOTES); fails on builds without the fix.
  const lang: Lang = 'en'
  const s = await ApiSession.open()
  await setAccountLook(s, { locale: lang })
  await s.close()
  await prefer(page, { lang })
  await signIn(page, lang)
  let reads = 0
  let failing = true
  await page.route('**/api/v1/software**', (route) => {
    if (route.request().method() === 'GET') reads++
    if (!failing) return route.fallback()
    return route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'helper.unavailable' } }) })
  })
  // From the first step, so that the software step has its Back button.
  await page.goto('/welcome')
  await page.getByRole('button', { name: t(lang, 'wizard.security.later') }).click()
  await expect(page.getByText(t(lang, 'errors.helper.unavailable')).first()).toBeVisible()
  await snap(page, '103-error-wizard-software')
  const retry = page.getByRole('button', { name: t(lang, 'common.action.retry') })
  await expect(retry).toBeVisible({ timeout: 5000 })
  await expect(page.getByRole('button', { name: t(lang, 'wizard.back') })).toBeVisible()
  await expect(page.getByRole('button', { name: t(lang, 'wizard.software.nothing') })).toBeVisible()
  // Retry reads the catalog again; now it loads.
  const before = reads
  failing = false
  await retry.click()
  await expect.poll(() => reads).toBeGreaterThan(before)
  await expect(page.getByRole('heading', { name: t(lang, 'wizard.selection.title') })).toBeVisible()
  await expect(page.getByText(t(lang, 'errors.helper.unavailable'))).toBeHidden()
})
