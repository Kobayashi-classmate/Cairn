// SPDX-License-Identifier: AGPL-3.0-only
//
// D5: the containers' published ports on the firewall page, on a VM where
// Docker runs and the firewall is on. The containers tab lists the
// published ports with what the firewall does with each; a port published
// on every address and closed to other hosts is opened from the page,
// confirmed over a new connection like every other change, shown as open
// by its container's rule, and closed again; an auditor sees the ports
// without the buttons. When no container publishes a closed port on every
// address (test/vm/docker.sh's firewall section leaves some only while its
// parts run), the spec starts one of its own (an image the VM has, as 122
// picks it, else one pull of busybox:1.37) and removes it after. Without
// Docker, or without an image, the tests are skipped, saying so.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const AUDITOR = { username: 'uiacc-dockerfw-auditor', password: 'ui-acc-password-125' }
/** The container this spec starts when there is no closed port to open. */
const NAME = 'uiacc-fw125'
const PORT = 18125
let ports: any = null
let firewall: any = null
let locale: string | null = null
/** Why the spec could not start its container (shown when a test skips). */
let noContainer = ''
/** The port this test opened, to close again should it fail half way. */
let opened: { container: string; port: number; protocol: string } | null = null

async function settled(s: ApiSession) {
  await expect.poll(async () => (await s.call('GET', '/firewall')).body.pending, { timeout: 120_000, intervals: [2000] }).toBeNull()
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

async function dropContainer(s: ApiSession) {
  const list = (await s.call('GET', '/docker/containers')).body?.containers ?? []
  for (const c of list.filter((c: any) => c.name === NAME)) await s.call('DELETE', `/docker/containers/${c.id}?force=1`)
}

/** An image to run: one the VM has, else busybox:1.37 pulled (s elevated). */
async function smallImage(s: ApiSession): Promise<{ ref: string; mounts: unknown[] } | null> {
  const tags: string[] = ((await s.call('GET', '/docker/images')).body?.images ?? []).flatMap((i: any) => i.tags)
  const small = tags.find((tag) => /^(busybox|alpine):/.test(tag))
  if (small) return { ref: small, mounts: [] }
  if (tags.includes('cairn-vm/probe:1')) {
    const ro = (path: string) => ({ type: 'bind', source: path, target: path, readOnly: true })
    return { ref: 'cairn-vm/probe:1', mounts: [ro('/usr'), ro('/etc/ld.so.cache')] }
  }
  const r = await s.call('POST', '/docker/images/pull', { image: 'busybox:1.37' })
  const job = r.body?.job?.id ? await s.waitJob(r.body.job.id) : null
  return job?.state === 'succeeded' ? { ref: 'busybox:1.37', mounts: [] } : null
}

/** Starts NAME, publishing PORT on every address without opening it. */
async function startContainer(s: ApiSession): Promise<string> {
  await s.elevate()
  await dropContainer(s)
  const image = await smallImage(s)
  if (!image) return 'no image to run on this VM and busybox:1.37 could not be pulled'
  const r = await s.call('POST', '/docker/containers', {
    image: image.ref,
    name: NAME,
    command: ['sleep', '3600'],
    mounts: image.mounts,
    ports: [{ hostIp: '', hostPort: PORT, containerPort: 80, protocol: 'tcp' }],
    start: true,
  })
  const job = r.body?.job?.id ? await s.waitJob(r.body.job.id) : null
  return job?.state === 'succeeded' ? '' : `the container could not be started: ${JSON.stringify(job ?? r.body)}`
}

test.beforeAll(async () => {
  test.setTimeout(10 * 60_000)
  const s = await ApiSession.open()
  locale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  firewall = (await s.call('GET', '/firewall')).body
  ports = (await s.call('GET', '/firewall/docker')).body
  if (firewall?.dockerGuard?.docker && firewall.enabled && !closedPort()) {
    noContainer = await startContainer(s)
    if (!noContainer) {
      await expect.poll(async () => {
        ports = (await s.call('GET', '/firewall/docker')).body
        return closedPort()?.container ?? null
      }, { timeout: 60_000, intervals: [2000] }).toBe(NAME)
    }
  }
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  if (opened) {
    await s.elevate()
    await settled(s)
    const now = ((await s.call('GET', '/firewall/docker')).body.ports as any[]).find(
      (p) => p.container === opened!.container && p.hostPort === opened!.port && p.managed,
    )
    if (now) {
      const r = await s.call('POST', '/firewall/docker/close', opened)
      for (let i = 0; r.body?.pending?.id && i < 15; i++) {
        const c = await s.call('POST', '/firewall/confirm', { id: r.body.pending.id })
        if (c.status < 300) break
        await new Promise((res) => setTimeout(res, 2000))
      }
    }
  }
  if (firewall?.dockerGuard?.docker) await dropContainer(s)
  if (locale) await s.call('PUT', '/me/locale', { locale })
  await s.close()
  await dropAuditor()
})

function needsDocker() {
  test.skip(!firewall?.dockerGuard?.docker, 'Docker is not on this VM: install it first (test/vm/docker.sh, or the software page)')
}

/** A port published on every address that no rule opens. */
function closedPort(): any {
  return (ports?.ports ?? []).find((p: any) => p.exposure === 'closed' && p.hostIp === '0.0.0.0')
}

async function open(page: Page) {
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/firewall?tab=docker')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'firewall.title') })).toBeVisible()
  await expect(page.getByText(t(lang, 'firewall.docker.intro'))).toBeVisible()
}

const label = (key: string, p: any) => t(lang, key, { port: p.hostPort, protocol: String(p.protocol).toUpperCase(), container: p.container })

/** "0.0.0.0:8095", "[::]:8095", as the page writes it. */
const address = (p: any) => (String(p.hostIp).includes(':') ? `[${p.hostIp}]:${p.hostPort}` : `${p.hostIp || '0.0.0.0'}:${p.hostPort}`)

const row = (page: Page, p: any) => page.getByRole('row').filter({ hasText: p.container }).filter({ hasText: address(p) })

test('containers tab: the published ports and what the firewall does with each', async ({ page }) => {
  needsDocker()
  const errors = watchErrors(page)
  await open(page)
  // The tab bar is a row of links; the containers tab is the selected one.
  const tab = page.getByRole('navigation', { name: t(lang, 'firewall.title'), exact: true }).getByRole('link', { name: t(lang, 'firewall.tabs.docker'), exact: true })
  await expect(tab).toHaveAttribute('aria-current', 'page')
  if (!firewall.enabled) await expect(page.getByText(t(lang, 'firewall.docker.firewallOff'))).toBeVisible()
  for (const p of (ports.ports as any[]).slice(0, 5)) {
    await expect(row(page, p)).toContainText(t(lang, `firewall.docker.exposure.${p.exposure}`))
  }
  if ((ports.ports as any[]).length === 0) {
    await expect(page.getByText(t(lang, 'firewall.docker.empty'))).toBeVisible()
  }
  await page.screenshot({ path: shot('125-docker-firewall'), fullPage: true })
  expect(errors).toEqual([])
})

test('a closed published port is opened from the page, confirmed, and closed again', async ({ page }) => {
  needsDocker()
  test.skip(!firewall.enabled, 'the firewall is off: every published port is open anyway')
  const p = closedPort()
  test.skip(!p, `no container publishes a port on every address that the firewall keeps closed (${noContainer})`)
  const errors = watchErrors(page, ['firewall.confirm_retry'])
  await open(page)
  const r = row(page, p)
  await expect(r).toContainText(t(lang, 'firewall.docker.exposure.closed'))
  await r.getByRole('button', { name: label('firewall.docker.openLabel', p), exact: true }).click()
  const ask = page.getByRole('alertdialog', { name: t(lang, 'firewall.docker.openTitle', { port: p.hostPort, protocol: 'TCP' }) })
  await ask.getByRole('button', { name: t(lang, 'firewall.docker.open') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  opened = { container: p.container, port: p.hostPort, protocol: p.protocol }
  const kept = page.getByRole('region', { name: t(lang, 'firewall.pending.keptTitle') })
  await expect(kept).toBeVisible({ timeout: 60_000 })
  await expect(row(page, p)).toContainText(t(lang, 'firewall.docker.exposure.open'), { timeout: 30_000 })
  await expect(row(page, p)).toContainText(t(lang, 'firewall.docker.managed'))
  await page.screenshot({ path: shot('125-docker-firewall-open'), fullPage: true })

  // The container's rule is on the rules tab, as another feature's.
  const s = await ApiSession.open()
  const rules = (await s.call('GET', '/firewall')).body.rules as any[]
  expect(rules.some((x) => x.owner === p.owner && (x.ports as string[]).includes(String(p.hostPort)))).toBe(true)
  await settled(s)
  await s.close()

  await page.reload()
  await row(page, p).getByRole('button', { name: label('firewall.docker.closeLabel', p), exact: true }).click()
  const askClose = page.getByRole('alertdialog', { name: t(lang, 'firewall.docker.closeTitle', { port: p.hostPort, protocol: 'TCP' }) })
  await askClose.getByRole('button', { name: t(lang, 'firewall.docker.close') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(page.getByRole('region', { name: t(lang, 'firewall.pending.keptTitle') })).toBeVisible({ timeout: 60_000 })
  await expect(row(page, p)).toContainText(t(lang, 'firewall.docker.exposure.closed'), { timeout: 30_000 })
  opened = null
  expect(errors).toEqual([])
})

test('auditor: the published ports are shown without the buttons', async ({ page }) => {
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
  await page.goto('/firewall?tab=docker')
  await expect(page.getByText(t(lang, 'firewall.docker.intro'))).toBeVisible()
  for (const p of (ports.ports as any[]).slice(0, 4)) {
    await expect(row(page, p)).toBeVisible()
    for (const key of ['firewall.docker.openLabel', 'firewall.docker.closeLabel']) {
      await expect(page.getByRole('button', { name: label(key, p), exact: true })).toHaveCount(0)
    }
  }
  await page.screenshot({ path: shot('125-docker-firewall-auditor'), fullPage: true })
  expect(errors).toEqual([])
})
