// SPDX-License-Identifier: AGPL-3.0-only
//
// D1: the engine tab of the Docker page, on a VM where Docker runs
// (installed through the panel or not). The engine's facts; live restore
// switched through the settings form (Docker restarts) and put back; the
// registry login form: its own checks, and a registry that does not answer
// refusing the login, which is not kept; an auditor sees the engine without
// any button. Without Docker on the VM every test is skipped, saying so.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const AUDITOR = { username: 'uiacc-docker-auditor', password: 'ui-acc-password-121' }
let status: any = null
let locale: string | null = null

const SKIP = 'Docker is not installed on this VM (the panel reports no engine): install it first, on the software page or with test/vm/docker.sh'

async function dropAuditor() {
  const s = await ApiSession.open()
  const u = ((await s.call('GET', '/users')).body.users as any[]).find((x) => x.username === AUDITOR.username)
  if (u) {
    await s.elevate()
    await s.call('DELETE', `/users/${u.id}`)
  }
  await s.close()
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  locale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  status = (await s.call('GET', '/docker/status')).body
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  if (status?.reachable) {
    const now = (await s.call('GET', '/docker/status')).body
    if (now.settings.liveRestore !== status.settings.liveRestore) {
      await s.elevate()
      const r = await s.call('PUT', '/docker/settings', status.settings)
      if (r.body?.job?.id) await s.waitJob(r.body.job.id)
    }
  }
  if (locale) await s.call('PUT', '/me/locale', { locale })
  await s.close()
  await dropAuditor()
})

function needsDocker() {
  test.skip(!status || (!status.installed && status.origin === '' && !status.reachable), SKIP)
}

async function open(page: Page) {
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/docker?tab=engine')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'docker.title') })).toBeVisible()
}

test('engine: version, source and facts of the running engine', async ({ page }) => {
  needsDocker()
  test.skip(!status.reachable || !status.supported, 'Docker is installed but not running, or too old for the panel')
  const errors = watchErrors(page)
  await open(page)
  await expect(page.getByRole('heading', { level: 2, name: t(lang, 'docker.engine.status.title') })).toBeVisible()
  await expect(page.getByText(t(lang, 'docker.common.state.ready')).first()).toBeVisible()
  await expect(page.getByText(status.version, { exact: false }).first()).toBeVisible()
  await expect(page.getByText(status.storageDriver, { exact: true }).first()).toBeVisible()
  await expect(page.getByText(status.daemonJson.path, { exact: true }).first()).toBeVisible()
  if (status.origin === 'external') await expect(page.getByText(t(lang, 'docker.engine.notice.external'))).toBeVisible()
  for (const action of ['restart', 'stop']) {
    await expect(page.getByRole('button', { name: t(lang, `docker.engine.service.${action}`), exact: true })).toBeVisible()
  }
  await page.screenshot({ path: shot('121-docker-engine'), fullPage: true })
  expect(errors).toEqual([])
})

test('settings: live restore switched through the form (Docker restarts) and put back', async ({ page }) => {
  needsDocker()
  test.skip(!status.reachable || !status.supported || !!status.daemonJson.invalid, 'the engine does not answer, or its daemon.json cannot be changed')
  const errors = watchErrors(page)
  await open(page)
  const s = await ApiSession.open()
  const live = page.getByRole('switch', { name: t(lang, 'docker.engine.settings.liveRestore') })
  for (const want of [!status.settings.liveRestore, status.settings.liveRestore]) {
    await expect(live).toBeEnabled({ timeout: 60_000 })
    await live.click()
    await expect(live).toHaveAttribute('aria-checked', String(want))
    await page.getByRole('button', { name: t(lang, 'docker.engine.settings.saveRestart') }).click()
    const dialog = page.getByRole('alertdialog', { name: t(lang, 'docker.engine.settings.saveTitle') })
    await dialog.getByRole('button', { name: t(lang, 'docker.engine.settings.saveRestart') }).click()
    await stepUpIfAsked(page, lang, { withinMs: 3000 })
    // The restarted engine answers with the new setting a moment before
    // systemd reports its service as running (until then the page offers
    // Start and a plain Save): wait for both before the page is read again.
    await expect
      .poll(
        async () => {
          const now = (await s.call('GET', '/docker/status')).body
          return `${now.settings.liveRestore} ${now.service}`
        },
        { timeout: 3 * 60_000, intervals: [3000] },
      )
      .toBe(`${want} running`)
    await page.reload()
    await expect(page.getByRole('switch', { name: t(lang, 'docker.engine.settings.liveRestore') })).toHaveAttribute('aria-checked', String(want))
    if (want !== status.settings.liveRestore) await page.screenshot({ path: shot('121-docker-settings'), fullPage: true })
  }
  await s.close()
  expect(errors).toEqual([])
})

test('registries: the form checks its fields; a registry that does not answer refuses the login', async ({ page }) => {
  needsDocker()
  test.skip(!status.reachable || !status.supported, 'Docker must run to check a login')
  const errors = watchErrors(page, ['docker.login_failed'])
  await open(page)
  const s = await ApiSession.open()
  const before = (await s.call('GET', '/docker/registries')).body.registries.length
  await page.getByRole('button', { name: t(lang, 'docker.engine.registries.add'), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'docker.engine.registries.loginTitle') })
  await sheet.getByLabel(t(lang, 'common.field.server'), { exact: true }).fill('https://bad host')
  await sheet.getByLabel(t(lang, 'common.field.username'), { exact: true }).fill('cairn')
  await sheet.getByLabel(t(lang, 'common.field.password'), { exact: true }).fill('not-a-real-password')
  await sheet.getByRole('button', { name: t(lang, 'docker.engine.registries.submit') }).click()
  await expect(sheet.getByText(t(lang, 'errors.validation.rule.host_port', { field: t(lang, 'common.field.server') }))).toBeVisible()

  await sheet.getByLabel(t(lang, 'common.field.server'), { exact: true }).fill('127.0.0.1:5999')
  await sheet.getByRole('button', { name: t(lang, 'docker.engine.registries.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  // "127.0.0.1:5999 refused the login, or could not be reached (500): <the engine's message>"
  const refused = t(lang, 'errors.detailed.docker.login_failed', { server: '127.0.0.1:5999' }).split(' (')[0]!
  await expect(sheet.getByText(refused, { exact: false })).toBeVisible({ timeout: 120_000 })
  await page.screenshot({ path: shot('121-docker-login-refused'), fullPage: true })
  expect((await s.call('GET', '/docker/registries')).body.registries.length).toBe(before)
  await s.close()
  expect(errors).toEqual([])
})

test('auditor: the engine is shown without buttons or registry logins', async ({ page }) => {
  needsDocker()
  await dropAuditor()
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/users', { ...AUDITOR, role: 'auditor' })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  await s.close()
  const a = await ApiSession.open(AUDITOR)
  await a.call('PUT', '/me/locale', { locale: lang })
  await a.close()

  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang, AUDITOR)
  await page.goto('/docker?tab=engine')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'docker.title') })).toBeVisible()
  await expect(page.getByText(t(lang, 'docker.engine.notice.readOnly'))).toBeVisible()
  for (const name of [t(lang, 'docker.engine.service.stop'), t(lang, 'docker.engine.service.start'), t(lang, 'docker.engine.settings.saveRestart'),
    t(lang, 'docker.engine.registries.add')]) {
    await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0)
  }
  await expect(page.getByRole('heading', { name: t(lang, 'docker.engine.registries.title') })).toHaveCount(0)
  await page.screenshot({ path: shot('121-docker-auditor'), fullPage: true })
  expect(errors).toEqual([])
})
