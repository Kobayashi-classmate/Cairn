// SPDX-License-Identifier: AGPL-3.0-only
//
// D3: the Compose tab of the Docker page, on a VM where Docker runs. A
// project made through the new-project sheet (its name checked first),
// its files in the drawer's editors, an edit saved (a step-up) and kept as
// a version, compared and restored; the project deployed through the
// deploy dialog (busybox:stable is pulled from Docker Hub, so the VM needs
// to reach it), its logs followed on the logs tab, stopped and deleted
// after its name is typed; an auditor sees the projects without buttons
// and without .env. Without Docker on the VM every test is skipped, saying
// so.
import { expect, test, type Locator, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, tp, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const NAME = 'uiacc-compose'
const AUDITOR = { username: 'uiacc-compose-auditor', password: 'ui-acc-password-123' }
let status: any = null
let locale: string | null = null

const SKIP = 'Docker is not installed or not running on this VM: install it first, on the software page or with test/vm/docker.sh'
const LOGGING = 'services:\n  app:\n    image: busybox:stable\n    command: ["sh", "-c", "while :; do echo cairn-ui-$${WORD}; sleep 2; done"]\n    environment:\n      WORD: ${WORD}\n'

async function dropProject() {
  const s = await ApiSession.open()
  const list = (await s.call('GET', '/docker/compose')).body
  if (list?.projects?.some((p: any) => p.name === NAME && p.panel)) {
    const r = await s.call('DELETE', `/docker/compose/${NAME}?volumes=true`)
    if (r.body?.job?.id) await s.waitJob(r.body.job.id)
  }
  await s.close()
}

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
  if (status?.reachable) await dropProject()
})

test.afterAll(async () => {
  if (status?.reachable) await dropProject()
  const s = await ApiSession.open()
  if (locale) await s.call('PUT', '/me/locale', { locale })
  await s.close()
  await dropAuditor()
})

function needsDocker() {
  test.skip(!status || !status.reachable || !status.supported, SKIP)
}

async function open(page: Page, query = '') {
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto(`/docker?tab=compose${query}`)
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'docker.title') })).toBeVisible()
}

/** The drawer of the project, on one of its sections. */
async function drawer(page: Page, section: string) {
  await page.goto(`/docker?tab=compose&open=compose:${NAME}&section=${section}`)
  const d = page.getByRole('dialog', { name: NAME })
  await expect(d).toBeVisible()
  return d
}

/** The switch between the drawer's two files (compose.yaml, .env). */
const fileButton = (d: Locator, file: string) =>
  d.getByRole('group', { name: t(lang, 'docker.compose.files.which'), exact: true }).getByRole('button', { name: file, exact: true })

async function project(s: ApiSession): Promise<any> {
  return ((await s.call('GET', '/docker/compose')).body.projects as any[]).find((p) => p.name === NAME)
}

test.describe.configure({ mode: 'serial' })

test('new project: the name is checked; the starter files are made and shown in the drawer', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page)
  await open(page)
  await page.getByRole('button', { name: t(lang, 'docker.compose.create'), exact: true }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'docker.compose.new.title') })
  const name = sheet.getByLabel(t(lang, 'docker.compose.new.name'), { exact: true })
  await name.fill('Bad Name')
  await expect(sheet.getByText(t(lang, 'docker.compose.new.nameInvalid'))).toBeVisible()
  await expect(sheet.getByRole('button', { name: t(lang, 'docker.compose.new.submit') })).toBeDisabled()
  await name.fill(NAME)
  await sheet.getByRole('radio', { name: t(lang, 'docker.compose.new.starter.blank') }).click()
  await expect(sheet.getByText(`/srv/docker/${NAME}`, { exact: false })).toBeVisible()
  await sheet.getByRole('button', { name: t(lang, 'docker.compose.new.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(sheet).toBeHidden({ timeout: 60_000 })

  // The drawer opens on the files: compose.yaml in the editor, .env too.
  const d = page.getByRole('dialog', { name: NAME })
  await expect(d).toBeVisible()
  await expect(d.locator('.cm-content').first()).toContainText('busybox:stable')
  // The files switch is a row of toggle buttons; compose.yaml's editor
  // stays in the page, hidden, while .env's shows.
  const envButton = fileButton(d, '.env')
  await envButton.click()
  await expect(envButton).toHaveAttribute('aria-pressed', 'true')
  await expect(d.getByText(`/srv/docker/${NAME}/.env`, { exact: true })).toBeVisible()
  await expect(d.locator('.cm-content:visible')).toHaveCount(1)
  await page.screenshot({ path: shot('123-compose-files'), fullPage: true })

  const s = await ApiSession.open()
  const p = await project(s)
  expect(p?.panel).toBe(true)
  expect(p?.state).toBe('none')
  await s.close()
  expect(errors).toEqual([])
})

test('files: an edit is checked and saved, the previous files kept as a version, compared and restored', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page, ['docker.compose_invalid'])
  await open(page)
  let d = await drawer(page, 'files')
  // A broken file is refused with Compose's words; nothing is saved.
  const editor = d.locator('.cm-content').first()
  await editor.click()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.type('services:\n  app: [\n')
  await d.getByRole('button', { name: t(lang, 'docker.compose.files.save') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(d.getByText(t(lang, 'errors.docker.compose_invalid').split(';')[0]!, { exact: false })).toBeVisible({ timeout: 60_000 })

  // The file of a project that logs, saved.
  await editor.click()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.press('Delete')
  await page.keyboard.insertText(LOGGING)
  await fileButton(d, '.env').click()
  const env = d.locator('.cm-content:visible')
  await env.click()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.insertText('WORD=tick\n')
  await d.getByRole('button', { name: t(lang, 'docker.compose.files.save') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(page.getByText(t(lang, 'docker.compose.files.saved', { name: NAME }))).toBeVisible({ timeout: 60_000 })

  // One version: the starter's files; compared with the files now.
  d = await drawer(page, 'versions')
  await d.getByRole('button', { name: t(lang, 'docker.compose.versions.view') }).first().click()
  await expect(d.getByText(t(lang, 'docker.compose.versions.compare'))).toBeVisible()
  await expect(d.getByText('cairn-ui-', { exact: false }).first()).toBeVisible()
  await page.screenshot({ path: shot('123-compose-versions'), fullPage: true })
  expect(errors).toEqual([])

  // Restoring puts the starter back; saving the logging file again (by the
  // API) leaves a second version.
  await d.getByRole('button', { name: t(lang, 'docker.compose.versions.restore') }).first().click()
  const confirm = page.getByRole('alertdialog', { name: t(lang, 'docker.compose.versions.restoreTitle') })
  await confirm.getByRole('button', { name: t(lang, 'docker.compose.versions.restore') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(page.getByText(t(lang, 'docker.compose.versions.restored', { name: NAME }))).toBeVisible({ timeout: 60_000 })
  const s = await ApiSession.open()
  await s.elevate()
  const now = (await s.call('GET', `/docker/compose/${NAME}`)).body
  expect(now.compose).toContain('sleep')
  expect(now.versions.length).toBe(2)
  const saved = await s.call('PUT', `/docker/compose/${NAME}`, { compose: LOGGING, env: 'WORD=tick\n', base: now.hash })
  expect(saved.status, JSON.stringify(saved.body)).toBe(200)
  await s.close()
})

test('deploy: through the dialog; the logs on the logs tab; stopped and started', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page)
  await open(page)
  const row = page.getByRole('row').filter({ hasText: NAME })
  await row.getByRole('button', { name: t(lang, 'docker.compose.action.deploy') }).click()
  const dialog = page.getByRole('alertdialog', { name: t(lang, 'docker.compose.deploy.title', { name: NAME }) })
  await expect(dialog.getByRole('checkbox', { name: t(lang, 'docker.compose.deploy.pull') })).toBeChecked()
  await page.screenshot({ path: shot('123-compose-deploy'), fullPage: true })
  await dialog.getByRole('button', { name: t(lang, 'docker.compose.action.deploy') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  const s = await ApiSession.open()
  await expect.poll(async () => (await project(s))?.state, { timeout: 5 * 60_000, intervals: [3000] }).toBe('running')
  await expect(row.getByText(tp(lang, 'docker.compose.count', 1, { running: 1, total: 1 }))).toBeVisible({ timeout: 30_000 })

  const d = await drawer(page, 'logs')
  await expect(d.getByText('cairn-ui-tick').first()).toBeVisible({ timeout: 60_000 })
  await d.getByRole('switch', { name: t(lang, 'docker.compose.logs.follow') }).click()
  await page.screenshot({ path: shot('123-compose-logs'), fullPage: true })

  await d.getByRole('button', { name: t(lang, 'docker.compose.action.stop'), exact: true }).click()
  const stop = page.getByRole('alertdialog', { name: t(lang, 'docker.compose.stop.title', { name: NAME }) })
  await stop.getByRole('button', { name: t(lang, 'docker.compose.action.stop') }).click()
  await expect.poll(async () => (await project(s))?.state, { timeout: 2 * 60_000, intervals: [3000] }).toBe('stopped')
  await d.getByRole('button', { name: t(lang, 'docker.compose.action.start'), exact: true }).click()
  await expect.poll(async () => (await project(s))?.state, { timeout: 2 * 60_000, intervals: [3000] }).toBe('running')
  await s.close()
  expect(errors).toEqual([])
})

test('auditor: the projects without buttons, the files read-only, .env hidden', async ({ page }) => {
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
  await page.goto('/docker?tab=compose')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'docker.title') })).toBeVisible()
  await expect(page.getByRole('row').filter({ hasText: NAME })).toBeVisible()
  for (const name of [t(lang, 'docker.compose.create'), t(lang, 'docker.compose.action.deploy')]) {
    await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0)
  }
  const d = await drawer(page, 'files')
  await expect(d.getByText(t(lang, 'docker.compose.files.readOnly'))).toBeVisible()
  await fileButton(d, '.env').click()
  await expect(d.getByText(t(lang, 'docker.compose.files.envHidden'))).toBeVisible()
  await expect(d.getByText('WORD=tick')).toHaveCount(0)
  await page.screenshot({ path: shot('123-compose-auditor'), fullPage: true })
  expect(errors).toEqual([])
})

test('delete: after the name is typed, the project and its directory go', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page)
  await open(page)
  const d = await drawer(page, 'overview')
  await d.getByRole('button', { name: t(lang, 'docker.compose.action.delete') }).click()
  const dialog = page.getByRole('alertdialog', { name: t(lang, 'docker.compose.delete.title', { name: NAME }) })
  const confirm = dialog.getByRole('button', { name: t(lang, 'docker.compose.delete.confirm') })
  await expect(confirm).toBeDisabled()
  await dialog.getByLabel(t(lang, 'common.confirm.typeToConfirm', { text: NAME })).fill(NAME)
  await confirm.click()
  const s = await ApiSession.open()
  await expect.poll(async () => (await project(s)) ?? null, { timeout: 2 * 60_000, intervals: [3000] }).toBeNull()
  await s.close()
  await expect(page.getByRole('row').filter({ hasText: NAME })).toHaveCount(0, { timeout: 30_000 })
  expect(errors).toEqual([])
})
