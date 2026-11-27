// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-110: the logs page. A scheduled task of its own (ui-acc-colours, run
// by hand, deleted afterwards) writes coloured output, an error line, a
// warning line and a very long line to the journal. On the journal: the
// ANSI colours show, error and warning lines are coloured by level, the
// time column is muted, the long line is not shown empty; copying gives
// plain text; following shows a new run without reloading; on a phone the
// filters fold into the "Filters" button.
import { expect, test, type Page } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
const TASK = 'ui-acc-colours'
const MARK = 'uiacc-log'
const SCRIPT = [
  `printf '\\033[31m${MARK}-red\\033[0m \\033[1;32m${MARK}-green\\033[0m\\n'`,
  `logger -p user.err ${MARK}-error-line`,
  `logger -p user.warning ${MARK}-warning-line`,
  `echo "${MARK}-long-$(head -c 6000 /dev/zero | tr '\\0' x)"`,
  `ls --color=always / | head -3`,
].join('\n')

let taskId = ''
let original: string | null = null

async function run(s: ApiSession) {
  const r = await s.call('POST', `/cron/${taskId}/run`)
  const job = await s.waitJob(r.body.job.id)
  expect(job.state, JSON.stringify(job.error ?? null)).toBe('succeeded')
}

test.beforeAll(async () => {
  const s = await ApiSession.open()
  await s.elevate()
  original = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  for (const task of (await s.call('GET', '/cron')).body.tasks ?? []) {
    if (task.name === TASK) {
      const d = await s.call('DELETE', `/cron/${task.id}`)
      if (d.body?.job?.id) await s.waitJob(d.body.job.id)
    }
  }
  const made = await s.call('POST', '/cron', { name: TASK, type: 'shell', schedule: 'yearly', user: 'tester', script: SCRIPT, enabled: false })
  expect(made.status, JSON.stringify(made.body)).toBeLessThan(300)
  const createdJob = await s.waitJob(made.body.job.id)
  expect(createdJob.state, JSON.stringify(createdJob.error ?? null)).toBe('succeeded')
  taskId = ((await s.call('GET', '/cron')).body.tasks as any[]).find((x) => x.name === TASK).id
  await run(s)
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  await s.elevate()
  if (taskId) {
    const d = await s.call('DELETE', `/cron/${taskId}`)
    if (d.body?.job?.id) await s.waitJob(d.body.job.id)
  }
  if (original) await s.call('PUT', '/me/locale', { locale: original })
  await s.close()
})

async function openJournal(page: Page) {
  await page.goto(`/logs?tab=system&grep=${MARK}&since=-1h`)
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'logs.title') })).toBeVisible()
}

const line = (page: Page, text: string) => page.getByRole('listitem').filter({ hasText: text }).first()

test('colours, levels, muted times, long lines, plain-text copy and following', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await openJournal(page)

  // ANSI colours of the program's output: coloured spans, no escape codes shown.
  const red = line(page, `${MARK}-red`)
  await expect(red).toBeVisible({ timeout: 60_000 })
  await expect(red.locator('span[style*="--ansi-"]').first()).toBeVisible()
  expect(await red.innerText()).not.toContain('[31m')
  // The time is muted; error and warning lines carry their level's colour.
  await expect(red.locator('span').first()).toHaveClass(/text-muted-foreground/)
  const err = line(page, `${MARK}-error-line`)
  await expect(err).toBeVisible()
  await expect(err.locator('span').nth(1)).toHaveText(t(lang, 'logs.priorityShort.3'))
  expect(await err.locator('span').nth(1).getAttribute('class')).toMatch(/destructive|error|red/)
  const warn = line(page, `${MARK}-warning-line`)
  await expect(warn.locator('span').nth(1)).toHaveText(t(lang, 'logs.priorityShort.4'))
  // The very long message is shown, not an empty line.
  await expect(line(page, `${MARK}-long-xxxx`)).toBeVisible()
  await page.screenshot({ path: shot('110-logs-journal'), fullPage: true })

  // Copy: plain text without escape codes.
  await page.getByRole('button', { name: t(lang, 'common.log.copy'), exact: true }).first().click()
  const copied = await page.evaluate(() => navigator.clipboard.readText())
  expect(copied).toContain(`${MARK}-red`)
  expect(copied).not.toContain('\u001b[')

  // Following: a new run shows up without reloading.
  const before = await page.getByRole('listitem').filter({ hasText: `${MARK}-red` }).count()
  await page.getByRole('switch', { name: t(lang, 'logs.follow') }).first().click()
  const s = await ApiSession.open()
  await s.elevate()
  await run(s)
  await s.close()
  // While following with a search term, the polls (after the last entry's
  // cursor) find the new run's lines and fail on nothing (P3, P6 in NOTES).
  await expect(page.getByRole('listitem').filter({ hasText: `${MARK}-red` })).not.toHaveCount(before, { timeout: 90_000 })
  await expect(page.getByText(t(lang, 'common.state.refreshFailed'))).toBeHidden()
  expect(errors).toEqual([])
})

test('on a phone the filters fold into the Filters button', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await openJournal(page)
  const filters = page.getByRole('button', { name: t(lang, 'logs.filters') })
  await expect(filters).toBeVisible()
  await expect(page.getByLabel(t(lang, 'logs.grep'), { exact: true })).toBeHidden()
  await filters.click()
  await expect(page.getByLabel(t(lang, 'logs.grep'), { exact: true })).toBeVisible()
  await page.screenshot({ path: shot('110-logs-phone-filters'), fullPage: true })
  expect(errors).toEqual([])
})

test('a text search that matches nothing says "No entries match" (P3)', async ({ page }) => {
  // Fixed on the product branch (P3, see NOTES): journalctl --grep exits 1
  // when nothing matches; that is an empty result, not a failure. Fails on
  // builds without the fix.
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/logs?tab=system&grep=uiacc-no-such-text-anywhere')
  await expect(page.getByText(t(lang, 'logs.empty'))).toBeVisible({ timeout: 30_000 })
  await expect(page.getByText(t(lang, 'common.state.loadFailed'))).toBeHidden()
  expect(errors).toEqual([])
})
