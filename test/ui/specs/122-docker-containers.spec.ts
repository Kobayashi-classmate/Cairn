// SPDX-License-Identifier: AGPL-3.0-only
//
// D2: the containers and images tabs of the Docker page, on a VM where
// Docker runs. A container created through the form (environment, a port
// on 127.0.0.1, a volume), found in the list and through the filters, its
// drawer (overview with the environment's values, logs, resources,
// processes), stopped, started and removed; a terminal in it; the images
// tab (the pull dialog's own check, the prune preview, nothing pruned); an
// auditor sees containers without buttons nor environment values; the
// overview counts them. The image comes from the VM (busybox or alpine, or
// test/vm/docker.sh's probe image with this host's /usr mounted), else
// one pull of busybox:1.37; without any, the tests are skipped, saying so.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, tp, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const AUDITOR = { username: 'uiacc-docker-aud2', password: 'ui-acc-password-122' }
const NAME = 'uiacc-web'
/** The named volume the form mounts: removing the container leaves it. */
const VOLUME = 'uiacc-data'
let status: any = null
let locale: string | null = null
/** The image the tests run, and the command and mounts it needs. */
let image: { ref: string; command: string; probe: boolean } | null = null
let skipReason = ''

async function dropAuditor() {
  const s = await ApiSession.open()
  const u = ((await s.call('GET', '/users')).body.users as any[]).find((x) => x.username === AUDITOR.username)
  if (u) {
    await s.elevate()
    await s.call('DELETE', `/users/${u.id}`)
  }
  await s.close()
}

async function dropContainer(s: ApiSession) {
  const list = (await s.call('GET', '/docker/containers')).body?.containers ?? []
  for (const c of list.filter((c: any) => c.name === NAME)) await s.call('DELETE', `/docker/containers/${c.id}?force=1&volumes=1`)
}

test.beforeAll(async () => {
  test.setTimeout(10 * 60_000)
  const s = await ApiSession.open()
  locale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  status = (await s.call('GET', '/docker/status')).body
  if (!status?.reachable || !status?.supported) {
    skipReason = 'Docker does not run on this VM: install and start it first (software page, or test/vm/docker.sh engine)'
  } else {
    const tags: string[] = ((await s.call('GET', '/docker/images')).body.images as any[]).flatMap((i) => i.tags)
    const small = tags.find((tag) => /^(busybox|alpine):/.test(tag))
    if (small) image = { ref: small, command: 'sleep 3600', probe: false }
    else if (tags.includes('cairn-vm/probe:1')) image = { ref: 'cairn-vm/probe:1', command: 'sleep 3600', probe: true }
    else {
      await s.elevate()
      const r = await s.call('POST', '/docker/images/pull', { image: 'busybox:1.37' })
      const job = r.body?.job?.id ? await s.waitJob(r.body.job.id) : null
      if (job?.state === 'succeeded') image = { ref: 'busybox:1.37', command: 'sleep 3600', probe: false }
      else skipReason = `no image to run on this VM and busybox:1.37 could not be pulled (${JSON.stringify(job?.error ?? r.body)})`
    }
    await dropContainer(s)
  }
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  if (status?.reachable) {
    await dropContainer(s)
    await s.call('DELETE', `/docker/volumes/${VOLUME}`)
  }
  if (locale) await s.call('PUT', '/me/locale', { locale })
  await s.close()
  await dropAuditor()
})

function needsImage() {
  test.skip(!image, skipReason)
}

/** The Docker page, on a tab or (without one) on its default tab. */
async function open(page: Page, tab = '') {
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto(tab ? `/docker?tab=${tab}` : '/docker')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'docker.title') })).toBeVisible()
}

/** A tab of the page's tab bar (links, the selected one aria-current). */
const pageTab = (page: Page, key: string) =>
  page.getByRole('navigation', { name: t(lang, 'docker.title'), exact: true }).getByRole('link', { name: t(lang, key), exact: true })

/** Creates the test container through the API (for the tests that do not test the form). */
async function createByApi(): Promise<string> {
  const s = await ApiSession.open()
  await dropContainer(s)
  await s.elevate()
  const mounts = image!.probe
    ? [{ type: 'bind', source: '/usr', target: '/usr', readOnly: true }, { type: 'bind', source: '/etc/ld.so.cache', target: '/etc/ld.so.cache', readOnly: true }]
    : []
  const r = await s.call('POST', '/docker/containers', { image: image!.ref, name: NAME, command: image!.command.split(' '), env: ['UI_SECRET=ui-secret-122'], mounts, start: true })
  expect(r.status, JSON.stringify(r.body)).toBe(202)
  const job = await s.waitJob(r.body.job.id)
  expect(job.state, JSON.stringify(job)).toBe('succeeded')
  const id = ((await s.call('GET', '/docker/containers')).body.containers as any[]).find((c) => c.name === NAME).id
  await s.close()
  return id
}

test('containers: created through the form, listed and filtered; its drawer; stopped, started and removed', async ({ page }) => {
  needsImage()
  test.setTimeout(5 * 60_000)
  const errors = watchErrors(page)
  // The containers are the page's default tab.
  await open(page)
  await expect(pageTab(page, 'docker.tabs.containers')).toHaveAttribute('aria-current', 'page')

  // The form, in tabs: image, name, command; a variable; a port on this
  // host; a volume.
  await page.getByRole('button', { name: t(lang, 'docker.containers.create.title') }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'docker.containers.create.title') })
  const tab = (key: string) => sheet.getByRole('tab', { name: t(lang, key) })
  // Submitted from another tab without an image: the first tab comes back, marked, with the error.
  await tab('common.field.network').click()
  await sheet.getByRole('button', { name: t(lang, 'docker.containers.create.submit') }).click()
  await expect(tab('common.sheet.general')).toHaveAttribute('aria-selected', 'true')
  await expect(tab('common.sheet.general')).toContainText(t(lang, 'common.sheet.tabInvalid'))
  await expect(sheet.getByText(t(lang, 'docker.containers.create.error.imageRequired'))).toBeVisible()
  await sheet.getByLabel(t(lang, 'docker.containers.create.image'), { exact: true }).fill(image!.ref)
  await expect(tab('common.sheet.general')).not.toContainText(t(lang, 'common.sheet.tabInvalid'))
  await sheet.getByLabel(t(lang, 'common.field.name'), { exact: true }).fill(NAME)
  await sheet.getByLabel(t(lang, 'common.field.command'), { exact: true }).fill(image!.command)
  await tab('docker.containers.create.env').click()
  await sheet.getByRole('button', { name: t(lang, 'docker.containers.create.addEnv') }).click()
  await sheet.getByLabel(t(lang, 'docker.containers.create.envName', { n: 1 })).fill('UI_SECRET')
  await sheet.getByLabel(t(lang, 'docker.containers.create.envValue', { n: 1 })).fill('ui-secret-122')
  await tab('common.field.network').click()
  await sheet.getByRole('button', { name: t(lang, 'docker.containers.create.addPort') }).click()
  await sheet.getByLabel(t(lang, 'docker.containers.create.hostPort', { n: 1 })).fill('18122')
  await sheet.getByLabel(t(lang, 'docker.containers.create.containerPort', { n: 1 })).fill('80')
  // "Open in the firewall" is offered for ports on all addresses only.
  await expect(sheet.getByText(t(lang, 'docker.containers.create.openFirewall'))).toHaveCount(0)
  const mounts = image!.probe ? [['bind', '/usr', '/usr'], ['bind', '/etc/ld.so.cache', '/etc/ld.so.cache']] : []
  mounts.push(['volume', VOLUME, '/data'])
  await tab('docker.containers.create.mountsTab').click()
  for (const [i, [kind, source, target]] of mounts.entries()) {
    await sheet.getByRole('button', { name: t(lang, 'docker.containers.create.addMount') }).click()
    if (kind === 'bind') {
      await sheet.getByRole('combobox', { name: t(lang, 'docker.containers.create.mountType', { n: i + 1 }) }).click()
      await page.getByRole('option', { name: t(lang, 'docker.containers.mountType.bind') }).click()
    }
    await sheet.getByLabel(t(lang, 'docker.containers.create.mountSource', { n: i + 1 })).fill(source!)
    await sheet.getByLabel(t(lang, 'docker.containers.create.mountTarget', { n: i + 1 })).fill(target!)
  }
  await page.screenshot({ path: shot('122-docker-create'), fullPage: true })
  await sheet.getByRole('button', { name: t(lang, 'docker.containers.create.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(sheet).toBeHidden({ timeout: 30_000 })

  const row = page.getByRole('row').filter({ hasText: NAME })
  await expect(row).toBeVisible({ timeout: 3 * 60_000 })
  await expect(row.getByText(t(lang, 'docker.containers.state.running'))).toBeVisible({ timeout: 60_000 })
  await expect(row.getByText('127.0.0.1:18122→80/tcp')).toBeVisible()

  // The state filter.
  await page.getByRole('combobox', { name: t(lang, 'docker.containers.filter.state') }).click()
  await page.getByRole('option', { name: t(lang, 'docker.containers.filter.stopped') }).click()
  await expect(row).toHaveCount(0)
  await page.getByRole('combobox', { name: t(lang, 'docker.containers.filter.state') }).click()
  await page.getByRole('option', { name: t(lang, 'docker.containers.filter.allStates') }).click()
  await expect(row).toBeVisible()

  // The drawer: the environment's values for an administrator, the logs,
  // resources and processes.
  await row.getByRole('button', { name: NAME, exact: true }).click()
  const drawer = page.getByRole('dialog', { name: NAME })
  await expect(drawer.getByText('UI_SECRET=ui-secret-122')).toBeVisible()
  await expect(drawer.getByText(image!.ref).first()).toBeVisible()
  await page.screenshot({ path: shot('122-docker-drawer'), fullPage: true })
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.drawer.logs') }).click()
  await expect(drawer.getByRole('switch', { name: t(lang, 'docker.containers.logs.follow') })).toBeVisible()
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.drawer.stats') }).click()
  await expect(drawer.getByText(t(lang, 'docker.containers.stats.cpu'), { exact: true })).toBeVisible({ timeout: 30_000 })
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.drawer.processes') }).click()
  await expect(drawer.getByText('sleep').first()).toBeVisible({ timeout: 30_000 })

  // Stopped from the drawer's header, started again.
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.action.stop'), exact: true }).click()
  const confirm = page.getByRole('alertdialog', { name: t(lang, 'docker.containers.action.confirm.stopTitle', { name: NAME }) })
  await confirm.getByRole('button', { name: t(lang, 'docker.containers.action.stop'), exact: true }).click()
  await expect(drawer.getByText(t(lang, 'docker.containers.state.exited')).first()).toBeVisible({ timeout: 60_000 })
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.action.start'), exact: true }).click()
  await expect(drawer.getByText(t(lang, 'docker.containers.state.running')).first()).toBeVisible({ timeout: 60_000 })

  // Removed: the drawer closes, the row goes.
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.remove.confirm') }).click()
  const remove = page.getByRole('alertdialog', { name: t(lang, 'docker.containers.remove.title', { name: NAME }) })
  await remove.getByRole('checkbox').click()
  await remove.getByRole('button', { name: t(lang, 'docker.containers.remove.confirm') }).click()
  await expect(drawer).toBeHidden({ timeout: 60_000 })
  await expect(row).toHaveCount(0, { timeout: 30_000 })
  expect(errors).toEqual([])
})

test('terminal: a shell in the container, after a re-authentication', async ({ page }) => {
  needsImage()
  test.setTimeout(3 * 60_000)
  const id = await createByApi()
  const errors = watchErrors(page)
  await open(page)
  await page.goto(`/docker?tab=containers&open=container:${id}&section=terminal`)
  const drawer = page.getByRole('dialog', { name: NAME })
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.terminal.open') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  const screen = page.locator('.xterm-rows').first()
  await expect(screen).toBeVisible({ timeout: 30_000 })
  await expect(drawer.getByText(t(lang, 'docker.containers.terminal.connection.open'))).toBeVisible({ timeout: 30_000 })
  await page.locator('.xterm-helper-textarea').first().focus()
  await page.keyboard.insertText('echo "ui-$((6*7))-$UI_SECRET"')
  await page.keyboard.press('Enter')
  await expect(screen).toContainText('ui-42-ui-secret-122', { timeout: 30_000 })
  await page.screenshot({ path: shot('122-docker-terminal'), fullPage: true })
  await drawer.getByRole('button', { name: t(lang, 'docker.containers.terminal.close', { n: 1 }) }).click()
  await expect(screen).toHaveCount(0, { timeout: 30_000 })
  expect(errors).toEqual([])
})

test('images: listed; the pull dialog checks the reference; the prune preview, nothing pruned', async ({ page }) => {
  needsImage()
  const errors = watchErrors(page)
  await open(page, 'images')
  await expect(page.getByRole('row').filter({ hasText: image!.ref }).first()).toBeVisible({ timeout: 30_000 })
  await page.getByRole('button', { name: t(lang, 'docker.images.pull.action') }).click()
  const dialog = page.getByRole('dialog', { name: t(lang, 'docker.images.pull.title') })
  await dialog.getByLabel(t(lang, 'docker.images.pull.image'), { exact: true }).fill('Not An Image')
  await dialog.getByRole('button', { name: t(lang, 'docker.images.pull.submit') }).click()
  await expect(dialog.getByText(t(lang, 'docker.containers.create.error.image'))).toBeVisible()
  await dialog.getByRole('button', { name: t(lang, 'common.action.cancel') }).click()

  const s = await ApiSession.open()
  const before = (await s.call('GET', '/docker/images')).body.images.length
  await page.getByRole('button', { name: t(lang, 'docker.images.prune.action') }).click()
  const prune = page.getByRole('alertdialog', { name: t(lang, 'docker.images.prune.title') })
  await expect(prune).toBeVisible()
  await page.screenshot({ path: shot('122-docker-prune'), fullPage: true })
  await prune.getByRole('button', { name: t(lang, 'common.action.cancel') }).click()
  expect((await s.call('GET', '/docker/images')).body.images.length).toBe(before)
  await s.close()
  expect(errors).toEqual([])
})

test('auditor: the drawer of a container opened by name, without buttons nor environment values; the overview counts them', async ({ page }) => {
  needsImage()
  await createByApi()
  await dropAuditor()
  const s = await ApiSession.open()
  await s.elevate()
  const made = await s.call('POST', '/users', { ...AUDITOR, role: 'auditor' })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  const counts = (await s.call('GET', '/docker/status')).body.containers
  await s.close()
  const a = await ApiSession.open(AUDITOR)
  await a.call('PUT', '/me/locale', { locale: lang })
  await a.close()

  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang, AUDITOR)
  // By name, as the Compose tab links to a project's containers.
  await page.goto(`/docker?tab=containers&open=container:${NAME}`)
  const drawer = page.getByRole('dialog', { name: NAME })
  await expect(drawer.getByText(t(lang, 'docker.containers.overview.envHidden'))).toBeVisible({ timeout: 30_000 })
  await expect(drawer.getByText('UI_SECRET', { exact: true })).toBeVisible()
  await expect(drawer.getByText('ui-secret-122')).toHaveCount(0)
  for (const name of [t(lang, 'docker.containers.action.stop'), t(lang, 'docker.containers.rename.action'), t(lang, 'docker.containers.drawer.terminal')]) {
    await expect(drawer.getByRole('button', { name, exact: true })).toHaveCount(0)
  }
  await page.keyboard.press('Escape')
  await expect(page.getByRole('button', { name: t(lang, 'docker.containers.create.title') })).toHaveCount(0)
  await page.screenshot({ path: shot('122-docker-auditor'), fullPage: true })

  await page.goto('/')
  const text = tp(lang, 'overview.count.docker.containers', counts.total, { running: counts.running, count: counts.total })
  await expect(page.getByText(text)).toBeVisible({ timeout: 90_000 })
  expect(errors).toEqual([])
})
