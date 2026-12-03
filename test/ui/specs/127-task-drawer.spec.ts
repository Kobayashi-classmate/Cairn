// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-126: tasks and their logs from any page, and categories. A scheduled
// task of its own (ui-acc-sleeper, run by hand from an API session, that
// is "another browser", deleted afterwards) runs for a while and prints a
// line. The running-tasks entry in the sidebar counts it and lists it; its
// item opens the task drawer over the page (?job=), Back closes it. Over a
// page's own drawer (a reload with both in the address) the task drawer
// is the one on top and Escape closes only it. The old addresses
// (/jobs/<id>, /jobs?open=job:<id>) still open the drawer. The tasks page
// filters by category, and offers the kinds of the category. The system
// journal filters by category (groups of services the server defines).
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const TASK = 'ui-acc-sleeper'
const MARK = 'uiacc-sleeper'

let taskId = ''
let original: string | null = null

async function dropTask(s: ApiSession) {
  for (const task of (await s.call('GET', '/cron')).body.tasks ?? []) {
    if (task.name === TASK) {
      const d = await s.call('DELETE', `/cron/${task.id}`)
      if (d.body?.job?.id) await s.waitJob(d.body.job.id)
    }
  }
}

/** Runs the task from the API session; returns the run's job id. */
// A job that runs for a while: the system's update check (apt-get update or
// dnf check-update on a VM, seconds at least under QEMU). A scheduled
// task's run is no use here: its job only starts the task's unit and ends
// at once, the output goes to the task's history.
async function startCheck(): Promise<string> {
  const s = await ApiSession.open()
  try {
    await s.elevate()
    const r = await s.call('POST', '/host/updates/check')
    expect(r.status, JSON.stringify(r.body)).toBeLessThan(300)
    return r.body.job.id as string
  } finally {
    await s.close()
  }
}

async function startRun(): Promise<string> {
  const s = await ApiSession.open()
  try {
    await s.elevate()
    const r = await s.call('POST', `/cron/${taskId}/run`)
    expect(r.status, JSON.stringify(r.body)).toBeLessThan(300)
    return r.body.job.id as string
  } finally {
    await s.close()
  }
}

async function waitRun(id: string) {
  const s = await ApiSession.open()
  try {
    const job = await s.waitJob(id)
    expect(job.state, JSON.stringify(job.error ?? null)).toBe('succeeded')
  } finally {
    await s.close()
  }
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  await s.elevate()
  original = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  await dropTask(s)
  const made = await s.call('POST', '/cron', {
    name: TASK,
    type: 'shell',
    schedule: 'yearly',
    user: 'tester',
    script: `echo ${MARK}`,
    enabled: false,
  })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  const created = await s.waitJob(made.body.job.id)
  expect(created.state, JSON.stringify(created.error ?? null)).toBe('succeeded')
  taskId = ((await s.call('GET', '/cron')).body.tasks as any[]).find((x) => x.name === TASK).id
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  await s.elevate()
  await dropTask(s)
  if (original) await s.call('PUT', '/me/locale', { locale: original })
  await s.close()
})

const entry = (page: Page) => page.locator('[data-running-jobs]:visible')
const drawer = (page: Page) => page.getByRole('dialog')

test('the running-tasks entry lists a task started elsewhere; its log opens over the page and Back closes it', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  const jobId = await startCheck()
  // A page loaded now asks for the running tasks at once.
  await page.goto('/')

  // Counted and listed, though started in another session.
  await expect(entry(page)).toBeVisible({ timeout: 30_000 })
  await entry(page).click()
  // In the list (the overview's recent tasks link to it as well).
  const item = page.locator('[data-slot="popover-content"]').locator(`a[href*="job=${jobId}"]`)
  await expect(item).toBeVisible()
  await expect(item).toContainText(t(lang, 'jobs.kind.host.updates_check'))
  await page.screenshot({ path: shot('127-running-tasks'), fullPage: true })

  // Its log opens over the overview, which stays where it is; the list closes.
  await item.click()
  await expect(page.locator('[data-slot="popover-content"]')).toHaveCount(0)
  await expect(page).toHaveURL(new RegExp(`^[^?]*/\\?(.*&)?job=${jobId}(&|$)`))
  await expect(page).toHaveURL(/[?&]jobSection=log(&|$)/)
  await expect(drawer(page)).toBeVisible()
  await expect(drawer(page).getByRole('heading', { level: 2, name: t(lang, 'jobs.drawer.log') })).toBeVisible()
  await page.screenshot({ path: shot('127-task-drawer-over-overview'), fullPage: true })
  await page.goBack()
  await expect(drawer(page)).toHaveCount(0)
  await expect(page).not.toHaveURL(/[?&]job=/)
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'dashboard.title') })).toBeVisible()

  // Once it ends, the entry goes away.
  await waitRun(jobId)
  await expect(entry(page)).toHaveCount(0, { timeout: 60_000 })
  expect(errors).toEqual([])
})

test("over a page's drawer the task drawer is on top; Escape closes only it; old addresses still open it", async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  const jobId = await startRun()
  await waitRun(jobId)

  // A reload of an address with both: the scheduled task's drawer, and the
  // run's on top of it (the other one is hidden from the accessibility tree).
  await page.goto(`/cron?open=task:${taskId}&job=${jobId}&jobSection=log`)
  await expect(drawer(page)).toHaveCount(1)
  await expect(drawer(page).getByRole('heading', { level: 2, name: t(lang, 'jobs.drawer.log') })).toBeVisible()
  // The run's job log: the unit started, the output in the task's history.
  await expect(drawer(page).getByText(/systemctl start --no-block cairn-cron-/)).toBeVisible({ timeout: 30_000 })
  await page.screenshot({ path: shot('127-task-drawer-over-cron-drawer'), fullPage: true })
  await page.keyboard.press('Escape')
  await expect(page).not.toHaveURL(/[?&]job=/)
  await expect(page).toHaveURL(new RegExp(`[?&]open=task(:|%3A)${taskId}`))
  await expect(drawer(page)).toHaveCount(1)
  await expect(drawer(page).getByText(TASK).first()).toBeVisible()

  // Old addresses of a task.
  await page.goto(`/jobs/${jobId}`)
  await expect(page).toHaveURL(new RegExp(`/jobs\\?(.*&)?job=${jobId}(&|$)`))
  await expect(drawer(page)).toBeVisible()
  await page.goto(`/jobs?open=job:${jobId}&section=log`)
  await expect(page).toHaveURL(new RegExp(`/jobs\\?(.*&)?job=${jobId}(&|$)`))
  await expect(page).toHaveURL(/[?&]jobSection=log(&|$)/)
  await expect(page).not.toHaveURL(/[?&]open=/)
  await expect(drawer(page).getByRole('heading', { level: 2, name: t(lang, 'jobs.drawer.log') })).toBeVisible()
  expect(errors).toEqual([])
})

test('the tasks page filters by category and offers the kinds of the category', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/jobs')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'jobs.title') })).toBeVisible()
  // No kind filter until a category is chosen.
  await expect(page.getByRole('combobox', { name: t(lang, 'jobs.filter.kind') })).toHaveCount(0)
  await page.getByRole('combobox', { name: t(lang, 'jobs.filter.category') }).click()
  await page.getByRole('option', { name: t(lang, 'audit.category.cron'), exact: true }).click()
  await expect(page).toHaveURL(/[?&]category=cron(&|$)/)
  await expect(page.getByText(t(lang, 'jobs.kind.cron.run', { name: TASK })).first()).toBeVisible()
  await expect(page.getByText(t(lang, 'jobs.kind.cron.create', { name: TASK })).first()).toBeVisible()

  // The kinds offered are the category's, also those not in the list.
  await page.getByRole('combobox', { name: t(lang, 'jobs.filter.kind') }).click()
  for (const kind of ['create', 'update', 'delete', 'run']) {
    await expect(page.getByRole('option', { name: t(lang, `jobs.kindName.cron.${kind}`), exact: true })).toBeVisible()
  }
  await expect(page.getByRole('option', { name: t(lang, 'jobs.kindName.software.install'), exact: true })).toHaveCount(0)
  await page.getByRole('option', { name: t(lang, 'jobs.kindName.cron.run'), exact: true }).click()
  await expect(page).toHaveURL(/[?&]kind=cron\.run(&|$)/)
  await expect(page.getByText(t(lang, 'jobs.kind.cron.create', { name: TASK }))).toHaveCount(0)
  await page.screenshot({ path: shot('127-tasks-category'), fullPage: true })

  // An older address with a kind alone shows its category.
  await page.goto('/jobs?kind=cron.run')
  await expect(page.getByRole('combobox', { name: t(lang, 'jobs.filter.category') })).toContainText(t(lang, 'audit.category.cron'))
  expect(errors).toEqual([])
})

test('the system journal filters by category, which the server defines', async ({ page }) => {
  const s = await ApiSession.open()
  let groups: { id: string; labelKey: string; units: string[] }[] = []
  try {
    const units = await s.call('GET', '/logs/units')
    groups = units.body.groups
    expect(groups.map((g) => g.id)).toContain('panel')
    expect(groups.find((g) => g.id === 'panel')!.labelKey).toBe('logs.group.panel')
    expect(groups.find((g) => g.id === 'panel')!.units).toContain('cairn-web.service')
    // The panel's entries only: no SSH server among them.
    const panel = await s.call('GET', '/logs/journal?group=panel&limit=200')
    expect(panel.status, JSON.stringify(panel.body)).toBe(200)
    for (const e of panel.body.entries) expect(['ssh.service', 'sshd.service']).not.toContain(e.unit)
    expect((await s.call('GET', '/logs/journal?group=nope')).status).toBe(400)
  } finally {
    await s.close()
  }

  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/logs?tab=system&since=-1h')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'logs.title') })).toBeVisible()
  await page.getByLabel(t(lang, 'logs.category'), { exact: true }).click()
  // The categories are the server's, named by the keys it gives.
  for (const g of groups) await expect(page.getByRole('option', { name: t(lang, g.labelKey), exact: true })).toBeVisible()
  await page.getByRole('option', { name: t(lang, 'logs.group.panel'), exact: true }).click()
  await expect(page).toHaveURL(/[?&]group=panel(&|$)/)
  await expect(page.getByText(t(lang, 'common.state.loadFailed'))).toBeHidden()
  await page.screenshot({ path: shot('127-journal-category'), fullPage: true })
  expect(errors).toEqual([])
})
