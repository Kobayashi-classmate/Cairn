// SPDX-License-Identifier: AGPL-3.0-only
//
// D4: the networks, volumes and cleanup tabs of the Docker page, on a VM
// where Docker runs. A network created with a subnet through its sheet, an
// overlapping subnet pointed out by the form, the network removed after a
// confirmation; a volume created and removed with its name typed; the
// cleanup's disk usage and preview, volumes unticked by default and a
// warning once ticked (the cleanup itself is not run: other specs keep
// containers and images on this VM); an auditor sees all three without a
// button. Without a running Docker every test is skipped, saying so.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const NET = 'uiacc-net124'
const SUBNET = '172.31.124.0/24'
const VOL = 'uiacc-vol124'
const AUDITOR = { username: 'uiacc-docker-auditor124', password: 'ui-acc-password-124' }
let status: any = null
let locale: string | null = null

const SKIP = 'Docker does not run on this VM (or is too old for the panel): install and start it first, on the software page or with test/vm/docker.sh'

async function dropLeftovers() {
  const s = await ApiSession.open()
  if (status?.reachable && status?.supported) {
    await s.call('DELETE', `/docker/networks/${NET}`)
    await s.call('DELETE', `/docker/volumes/${VOL}`)
  }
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
  await dropLeftovers()
})

test.afterAll(async () => {
  await dropLeftovers()
  const s = await ApiSession.open()
  if (locale) await s.call('PUT', '/me/locale', { locale })
  await s.close()
})

function needsDocker() {
  test.skip(!status?.reachable || !status?.supported, SKIP)
}

async function open(page: Page, tab: string, who?: { username: string; password: string }) {
  await prefer(page, { lang })
  await signIn(page, lang, who)
  await page.goto(`/docker?tab=${tab}`)
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'docker.title') })).toBeVisible()
}

/** The row of the engine's default network: built in, named bridge (its driver is bridge too). */
function bridgeRow(page: Page) {
  return page
    .getByRole('table', { name: t(lang, 'docker.networks.label') })
    .getByRole('row')
    .filter({ hasText: /^\s*bridge/ })
    .filter({ hasText: t(lang, 'docker.networks.builtin') })
}

test('networks: created with a subnet, an overlap pointed out, removed', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page)
  await open(page, 'networks')
  const table = page.getByRole('table', { name: t(lang, 'docker.networks.label') })
  await expect(bridgeRow(page)).toBeVisible()

  await page.getByRole('button', { name: t(lang, 'docker.networks.create'), exact: true }).click()
  let sheet = page.getByRole('dialog', { name: t(lang, 'docker.networks.createTitle') })
  await sheet.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(NET)
  await sheet.getByLabel(t(lang, 'common.field.subnet'), { exact: true }).fill('172.31.124.1/24')
  await sheet.getByRole('button', { name: t(lang, 'docker.networks.createSubmit') }).click()
  await expect(sheet.getByText(t(lang, 'docker.networks.form.subnetInvalid'))).toBeVisible()
  await sheet.getByLabel(t(lang, 'common.field.subnet'), { exact: true }).fill(SUBNET)
  await sheet.getByLabel(t(lang, 'common.field.gateway'), { exact: true }).fill('172.31.124.254')
  await sheet.getByRole('button', { name: t(lang, 'docker.networks.createSubmit') }).click()
  await expect(sheet).toBeHidden()
  await expect(page.getByText(t(lang, 'docker.networks.created', { name: NET }))).toBeVisible()
  await expect(table.getByText(NET, { exact: true })).toBeVisible()
  await expect(table.getByText(SUBNET, { exact: false })).toBeVisible()
  await page.screenshot({ path: shot('124-docker-networks'), fullPage: true })

  // The form knows the networks: an overlapping subnet is pointed out
  // before the server is asked.
  await page.getByRole('button', { name: t(lang, 'docker.networks.create'), exact: true }).click()
  sheet = page.getByRole('dialog', { name: t(lang, 'docker.networks.createTitle') })
  await sheet.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(`${NET}-b`)
  await sheet.getByLabel(t(lang, 'common.field.subnet'), { exact: true }).fill('172.31.124.128/25')
  await sheet.getByRole('button', { name: t(lang, 'docker.networks.createSubmit') }).click()
  await expect(sheet.getByText(t(lang, 'docker.networks.form.subnetOverlap', { network: NET, subnet: SUBNET }))).toBeVisible()
  await sheet.getByRole('button', { name: t(lang, 'common.action.cancel') }).click()

  const s = await ApiSession.open()
  const created = ((await s.call('GET', '/docker/networks')).body.networks as any[]).find((n) => n.name === NET)
  expect(created?.ipam?.[0]).toEqual({ subnet: SUBNET, gateway: '172.31.124.254' })
  expect(((await s.call('GET', '/docker/networks')).body.networks as any[]).some((n) => n.name === `${NET}-b`)).toBe(false)

  await page.getByRole('button', { name: t(lang, 'docker.networks.actionsFor', { name: NET }) }).click()
  await page.getByRole('menuitem', { name: t(lang, 'docker.networks.remove'), exact: true }).click()
  const dialog = page.getByRole('alertdialog', { name: t(lang, 'docker.networks.removeTitle', { name: NET }) })
  await dialog.getByRole('button', { name: t(lang, 'docker.networks.remove'), exact: true }).click()
  await expect(table.getByText(NET, { exact: true })).toHaveCount(0)
  // The table follows the removal; the engine's list may take a moment longer.
  await expect
    .poll(async () => ((await s.call('GET', '/docker/networks')).body.networks as any[]).some((n) => n.name === NET), { timeout: 15_000 })
    .toBe(false)
  await s.close()
  expect(errors).toEqual([])
})

test('volumes: created, removed after typing its name', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page)
  await open(page, 'volumes')
  await page.getByRole('button', { name: t(lang, 'docker.volumes.create'), exact: true }).click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'docker.volumes.createTitle') })
  await sheet.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(VOL)
  await sheet.getByLabel(t(lang, 'common.field.labels'), { exact: true }).fill('com.docker.compose.project=x')
  await sheet.getByRole('button', { name: t(lang, 'docker.volumes.createSubmit') }).click()
  await expect(sheet.getByText(t(lang, 'docker.common.labels.reserved', { line: 1 }))).toBeVisible()
  await sheet.getByLabel(t(lang, 'common.field.labels'), { exact: true }).fill('com.example.spec=124')
  await sheet.getByRole('button', { name: t(lang, 'docker.volumes.createSubmit') }).click()
  await expect(sheet).toBeHidden()
  const table = page.getByRole('table', { name: t(lang, 'docker.volumes.label') })
  await expect(table.getByText(VOL, { exact: true })).toBeVisible()
  await expect(table.getByText(t(lang, 'docker.volumes.unused')).first()).toBeVisible()
  await page.screenshot({ path: shot('124-docker-volumes'), fullPage: true })

  await page.getByRole('button', { name: t(lang, 'docker.volumes.removeOne', { name: VOL }) }).click()
  const dialog = page.getByRole('alertdialog', { name: t(lang, 'docker.volumes.removeTitle', { name: VOL }) })
  const confirm = dialog.getByRole('button', { name: t(lang, 'docker.volumes.remove'), exact: true })
  await expect(confirm).toBeDisabled()
  await dialog.getByLabel(t(lang, 'common.confirm.typeToConfirm', { text: VOL })).fill(VOL)
  await confirm.click()
  await expect(table.getByText(VOL, { exact: true })).toHaveCount(0)
  const s = await ApiSession.open()
  expect(((await s.call('GET', '/docker/volumes')).body.volumes as any[]).some((v) => v.name === VOL)).toBe(false)
  await s.close()
  expect(errors).toEqual([])
})

test('cleanup: disk usage and preview; volumes unticked by default, a warning once ticked', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page)
  await open(page, 'cleanup')
  for (const kind of ['containers', 'images', 'volumes', 'buildCache']) {
    await expect(page.getByRole('heading', { name: t(lang, `docker.cleanup.usage.${kind}`), exact: true })).toBeVisible()
  }
  const volumes = page.getByRole('checkbox', { name: new RegExp(t(lang, 'docker.cleanup.volumes.title')) })
  await expect(volumes).toHaveAttribute('aria-checked', 'false')
  await expect(page.getByText(t(lang, 'docker.cleanup.volumes.warning'))).toHaveCount(0)
  await volumes.click()
  await expect(page.getByText(t(lang, 'docker.cleanup.volumes.warning'))).toBeVisible()
  await expect(page.getByRole('radio', { name: new RegExp(t(lang, 'docker.cleanup.volumes.anonymous')) })).toHaveAttribute('aria-checked', 'true')
  await page.screenshot({ path: shot('124-docker-cleanup'), fullPage: true })

  // The confirmation names what goes; cancelled here.
  await page.getByRole('button', { name: t(lang, 'docker.cleanup.run'), exact: true }).click()
  const dialog = page.getByRole('alertdialog', { name: t(lang, 'docker.cleanup.confirmTitle') })
  await expect(dialog.getByText(t(lang, 'docker.cleanup.confirmVolumes'))).toBeVisible()
  await expect(dialog.getByText(t(lang, 'docker.cleanup.what.volumes.anonymous'), { exact: false })).toBeVisible()
  await dialog.getByRole('button', { name: t(lang, 'common.action.cancel') }).click()
  await expect(dialog).toBeHidden()
  expect(errors).toEqual([])
})

test('auditor: networks, volumes and disk usage without buttons', async ({ page }) => {
  needsDocker()
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/users', { ...AUDITOR, role: 'auditor' })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  await s.close()
  const a = await ApiSession.open(AUDITOR)
  await a.call('PUT', '/me/locale', { locale: lang })
  await a.close()

  const errors = watchErrors(page)
  await open(page, 'networks', AUDITOR)
  await expect(bridgeRow(page)).toBeVisible()
  await expect(page.getByRole('button', { name: t(lang, 'docker.networks.create'), exact: true })).toHaveCount(0)
  await page.goto('/docker?tab=volumes')
  await expect(page.getByRole('table', { name: t(lang, 'docker.volumes.label') })).toBeVisible()
  await expect(page.getByRole('button', { name: t(lang, 'docker.volumes.create'), exact: true })).toHaveCount(0)
  await page.goto('/docker?tab=cleanup')
  await expect(page.getByText(t(lang, 'docker.cleanup.readOnly'))).toBeVisible()
  await expect(page.getByRole('button', { name: t(lang, 'docker.cleanup.run'), exact: true })).toHaveCount(0)
  await page.screenshot({ path: shot('124-docker-auditor'), fullPage: true })
  expect(errors).toEqual([])
})
