// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-116: the software install sheet. Only lines this system can install
// are offered; the others are folded under "versions not available" with a
// reason; several sources are offered with the default first; a system
// package's mirror is for this installation only; software with one line at
// a time, or next to a conflicting one, says what to remove first; a line
// past its support asks for "Install anyway". One such line (Python 3.10, a
// small prebuilt download) is installed: it then carries the end-of-life
// badge and its drawer the migration notice; it is uninstalled afterwards.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const EOL = { id: 'nodejs', name: 'Node.js', line: '20' }
// Was offered although the upstream release has no build of it (P2 in NOTES).
const NO_BUILD = { id: 'python', name: 'Python', line: '3.10' }

test.describe.configure({ mode: 'serial' })

let catalog: any[] = []
let original: { locale: Lang; theme: string } | null = null

test.beforeAll(async () => {
  const s = await ApiSession.open()
  const me = (await s.call('GET', '/auth/me')).body.user
  original = { locale: me.locale, theme: me.theme }
  await s.call('PUT', '/me/locale', { locale: lang })
  catalog = (await s.call('GET', '/software')).body.software
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  await s.elevate()
  const py = (await s.call('GET', '/software')).body.software.find((e: any) => e.id === EOL.id)
  if (py?.offers.find((o: any) => o.line === EOL.line)?.installed) {
    const r = await s.call('POST', `/software/${EOL.id}/remove`, { line: EOL.line })
    if (r.body?.job?.id) await s.waitJob(r.body.job.id)
  }
  if (original) await s.call('PUT', '/me/locale', { locale: original.locale })
  await s.close()
})

function entry(id: string) {
  return catalog.find((e) => e.id === id)
}

async function openInstall(page: Page, name: string) {
  await page.getByRole('button', { name: t(lang, 'software.installNamed', { name }), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'software.install.sheetTitle', { name }) })
  await expect(sheet).toBeVisible()
  return sheet
}

test('install sheet: available lines only, the rest folded with reasons, sources with the default first', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/software')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'software.title') })).toBeVisible()

  // nginx: lines nobody builds here are folded, each with its reason.
  const nginx = entry('nginx')
  const notBuilt = nginx.offers.filter((o: any) => !o.installable && !o.installed)
  let sheet = await openInstall(page, 'nginx')
  for (const o of notBuilt) await expect(sheet.getByRole('radio', { name: new RegExp(`^nginx ${o.line.replace('.', '\\.')}\\b`) })).toHaveCount(0)
  const fold = sheet.getByText(new RegExp(t(lang, 'software.install.unavailable').split('|')[1]!.trim().replace('{count}', '\\d+')))
  await expect(fold).toBeVisible()
  await fold.click()
  await expect(sheet.getByText(`nginx ${notBuilt[0].line} · ${t(lang, 'software.reason.not_built')}`)).toBeVisible()
  // nginx has one line at a time and one is installed: the sheet says what to remove first.
  const installedNginx = nginx.offers.find((o: any) => o.installed).line
  await expect(sheet.getByText(t(lang, 'software.install.blockedLine', { name: 'nginx', line: installedNginx }))).toBeVisible()
  await expect(sheet.getByRole('button', { name: t(lang, 'software.action.install'), exact: true })).toBeDisabled()
  await page.screenshot({ path: shot('116-install-nginx-folded') })
  await page.keyboard.press('Escape')
  await expect(sheet).toBeHidden()

  // Valkey next to the installed Redis: refused with the reason.
  sheet = await openInstall(page, 'Valkey')
  await expect(sheet.getByText(t(lang, 'software.install.blockedConflict', { name: 'Valkey', other: 'Redis' }))).toBeVisible()
  await page.keyboard.press('Escape')

  // PostgreSQL 17: from the system or from PGDG, the default first; the system's mirror is for this installation only.
  sheet = await openInstall(page, 'PostgreSQL')
  await sheet.getByRole('radio', { name: /^PostgreSQL 17\b/ }).click()
  const origins = sheet.getByRole('radiogroup', { name: t(lang, 'software.install.origin') })
  await expect(origins.getByRole('radio')).toHaveCount(2)
  await expect(origins.getByRole('radio').first()).toContainText(t(lang, 'software.install.originDefault'))
  await expect(origins.getByRole('radio').first()).toHaveAttribute('aria-checked', 'true')
  await expect(sheet.getByText(t(lang, 'software.probe.thisInstallOnly'))).toBeVisible({ timeout: 120_000 })
  await page.screenshot({ path: shot('116-install-postgresql-sources') })
  await origins.getByRole('radio').nth(1).click()
  await expect(origins.getByRole('radio').nth(1)).toHaveAttribute('aria-checked', 'true')
  await page.keyboard.press('Escape')
  expect(errors).toEqual([])
})

test('a line the upstream no longer builds is not offered (P2: Python 3.10)', async ({ page }) => {
  // Fixed on the product branch (P2, see NOTES): Python 3.10 left the
  // catalog. Fails on builds without the fix.
  expect(entry(NO_BUILD.id).offers.some((o: any) => o.line === NO_BUILD.line)).toBe(false)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/software')
  const sheet = await openInstall(page, NO_BUILD.name)
  await expect(sheet.getByRole('radio', { name: new RegExp(`^${NO_BUILD.name} ${NO_BUILD.line.replace('.', '\\.')}\\b`) })).toHaveCount(0)
  await expect(sheet.getByText(`${NO_BUILD.name} ${NO_BUILD.line}`)).toHaveCount(0)
  await page.screenshot({ path: shot('116-install-no-build') })
})

test('a line past its support: "Install anyway", then the end-of-life badge and the migration notice', async ({ page }) => {
  test.skip(entry(EOL.id).offers.find((o: any) => o.line === EOL.line)?.installed, `${EOL.name} ${EOL.line} is already installed`)
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/software')
  const sheet = await openInstall(page, EOL.name)
  await sheet.getByRole('radio', { name: new RegExp(`^${EOL.name.replace('.', '\\.')} ${EOL.line}\\b`) }).click()
  const anyway = sheet.getByRole('button', { name: t(lang, 'software.install.installAnyway') })
  await expect(anyway).toBeVisible()
  await expect(sheet.getByText(/support .* ended/i).first()).toBeVisible()
  await expect(sheet.getByText(t(lang, 'software.install.probing'))).toBeHidden({ timeout: 120_000 })
  await page.screenshot({ path: shot('116-install-eol-anyway') })
  const started = page.waitForResponse((r) => r.url().includes(`/software/${EOL.id}/install`) && r.request().method() === 'POST')
  await anyway.click()
  await stepUpIfAsked(page, lang)
  const job = (await (await started).json()).job
  await expect(sheet).toBeHidden({ timeout: 60_000 })

  // Wait for the installation, then look at the table and the drawer.
  const s = await ApiSession.open()
  const done = await s.waitJob(job.id)
  await s.close()
  expect(done.state, JSON.stringify(done.error ?? null)).toBe('succeeded')
  await page.reload()
  // The pill names the release installed, which starts with the line (20.19.6 of 20).
  const lineButton = page.getByRole('button', { name: new RegExp(`^${EOL.name.replace('.', '\\.')} ${EOL.line}(\\.[\\d.]+)?, .*`) })
  await expect(lineButton).toBeVisible()
  await expect(lineButton).toContainText(t(lang, 'software.endOfLife.badge'))
  await lineButton.click()
  const drawer = page.getByRole('dialog')
  await expect(drawer).toBeVisible()
  await expect(drawer.getByText(/no longer gets security updates/)).toBeVisible()
  await page.screenshot({ path: shot('116-drawer-eol-notice') })
  expect(errors).toEqual([])
})
