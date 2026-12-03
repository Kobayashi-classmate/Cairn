// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-117: the first-login wizard, walked once on a panel nobody finished
// or skipped it on. Two-step verification is turned on in the wizard (the
// recovery codes must show), the step-up switch is turned off and on again
// (re-authenticating with the code alone), software is picked freely (one
// line per software, installed lines not selectable, a preset adds to the
// selection), the firewall step says the firewall is on already (or, on a
// panel where it is off, it is turned on by default with what stays open
// listed, and confirmed over a new connection), the confirm step shows the
// panel's whole entry address with how long this browser keeps access and
// waits for "I have saved the panel address" (on a panel with an entry
// path; without one there is no such block), and one light runtime is
// installed: its task state shows and "View output" opens the task drawer.
// Afterwards two-step verification of admin is turned off again.
//
// The wizard can be walked only once: when it is no longer pending (a
// rerun), the test is skipped.
import { expect, test } from '@playwright/test'
import { ADMIN, ApiSession, ENTRY, freshTotp, prefer, shot, signIn, stepUpIfAsked, t, tp, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'zh-CN' // admin's own language: the UI switches to it after the sign-in
// The light runtime the wizard installs (a standalone download).
const PICK = { software: 'python', name: 'Python', line: '3.13' }

test.describe.configure({ mode: 'serial' })

let secret = ''

test.afterAll(async () => {
  // Leave admin as it was: no two-step verification, step-up on.
  if (!secret) return
  const s = await ApiSession.open(ADMIN, secret)
  try {
    await s.elevate(ADMIN.password, secret)
    const off = await s.call('DELETE', '/me/totp')
    expect(off.status, JSON.stringify(off.body)).toBeLessThan(300)
    await s.call('PUT', '/settings/step-up', { enabled: true })
  } finally {
    await s.close()
  }
})

test('first-login wizard: TOTP with recovery codes, free software choice, task state and drawer', async ({ page }) => {
  const pre = await ApiSession.open()
  const state = (await pre.call('GET', '/setup/wizard')).body.state
  const python = (await pre.call('GET', '/software')).body.software.find((e: any) => e.id === PICK.software)
  const firewall = (await pre.call('GET', '/firewall')).body
  const entry = (await pre.call('GET', '/settings/entry')).body
  await pre.close()
  test.skip(state !== 'pending', `wizard already ${state}: it can be walked only once`)
  expect(entry.entry).toBe(ENTRY)
  expect(python.offers.find((o: any) => o.line === PICK.line)?.installed).toBeFalsy()

  // Confirming the firewall over a new connection may first be told to try again.
  const errors = watchErrors(page, ['firewall.confirm_retry'])
  await prefer(page, { lang })
  await signIn(page, lang)
  await expect(page).toHaveURL(/\/welcome/)
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'wizard.title') })).toBeVisible()
  await expect(page.locator('[aria-current="step"]')).toContainText(t(lang, 'wizard.steps.security'))
  await page.screenshot({ path: shot('117-wizard-1-security'), fullPage: true })

  // ---- Step 1: two-step verification, recovery codes ----
  await page.getByRole('button', { name: t(lang, 'wizard.security.setUp') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 8000 })
  await expect(page.getByText(t(lang, 'settings.security.enroll.scan'))).toBeVisible()
  await expect(page.getByRole('img', { name: t(lang, 'settings.security.enroll.qrLabel') })).toBeVisible()
  const code = page.locator('code').filter({ hasText: /^[\sA-Z2-7]+$/ }).first()
  secret = (await code.innerText()).replace(/\s+/g, '')
  expect(secret).toMatch(/^[A-Z2-7]{16,}$/)
  await page.getByLabel(t(lang, 'auth.mfa.digit', { position: 1, count: 6 })).click()
  await page.keyboard.type(await freshTotp(secret))
  const codes = page.getByRole('list', { name: t(lang, 'settings.recoveryCodes.listLabel') })
  await expect(codes).toBeVisible()
  expect(await codes.getByRole('listitem').count()).toBeGreaterThanOrEqual(8)
  await expect(page.getByText(t(lang, 'settings.recoveryCodes.warningTitle'))).toBeVisible()
  await page.screenshot({ path: shot('117-wizard-2-recovery-codes'), fullPage: true })
  await page.getByRole('button', { name: t(lang, 'settings.recoveryCodes.saved') }).click()
  await expect(page.getByText(t(lang, 'wizard.security.on'))).toBeVisible()

  // The step-up switch: off shows the warning, on again hides it.
  const stepUp = page.getByRole('switch', { name: t(lang, 'settings.stepUp.title') })
  await expect(stepUp).toBeChecked()
  await stepUp.click()
  await stepUpIfAsked(page, lang, { totpSecret: secret, withinMs: 4000 })
  await expect(stepUp).not.toBeChecked()
  await expect(page.getByText(t(lang, 'settings.stepUp.offWarning'))).toBeVisible()
  await stepUp.click()
  await expect(stepUp).toBeChecked()
  await expect(page.getByText(t(lang, 'settings.stepUp.offWarning'))).toBeHidden()

  await page.getByRole('button', { name: t(lang, 'wizard.continue') }).click()

  // ---- Step 2: software ----
  await expect(page.locator('[aria-current="step"]')).toContainText(t(lang, 'wizard.steps.software'))
  await expect(page.getByRole('heading', { name: t(lang, 'wizard.preset.title') })).toBeVisible()
  await expect(page.getByText(t(lang, 'wizard.selection.empty'))).toBeVisible()
  await page.screenshot({ path: shot('117-wizard-3-software'), fullPage: true })

  // A preset adds its missing software to the selection; "Remove all" empties it.
  const addPreset = page.getByRole('button', { name: t(lang, 'wizard.preset.add') })
  if ((await addPreset.count()) > 0) {
    await addPreset.first().click()
    await expect(page.getByText(t(lang, 'wizard.selection.empty'))).toBeHidden()
    await page.getByRole('button', { name: t(lang, 'wizard.selection.clear') }).click()
    await expect(page.getByText(t(lang, 'wizard.selection.empty'))).toBeVisible()
  }

  // Installed lines show but cannot be chosen (one line per software): Node.js 26 is installed.
  await page.getByRole('checkbox', { name: 'Node.js', exact: true }).click()
  await page.getByRole('combobox', { name: t(lang, 'wizard.software.lineOf', { name: 'Node.js' }) }).click()
  const installedOption = page.getByRole('option', { name: t(lang, 'wizard.software.installedLine', { line: '26' }) })
  await expect(installedOption).toBeVisible()
  await expect(installedOption).toHaveAttribute('aria-disabled', 'true')
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: t(lang, 'wizard.selection.remove', { name: 'Node.js' }) }).click()

  // One line of the picked software: changing the line changes the row, it adds none.
  await page.getByRole('checkbox', { name: PICK.name, exact: true }).click()
  const lineSelect = page.getByRole('combobox', { name: t(lang, 'wizard.software.lineOf', { name: PICK.name }) })
  await expect(lineSelect).toBeVisible()
  await lineSelect.click()
  await page.getByRole('option', { name: PICK.line, exact: true }).click()
  await expect(lineSelect).toContainText(PICK.line)
  await expect(page.getByText(t(lang, 'wizard.software.count', { count: 1, max: 16 }))).toBeVisible()
  await expect(page.getByRole('checkbox', { name: PICK.name, exact: true })).toBeChecked()
  await page.screenshot({ path: shot('117-wizard-4-selection'), fullPage: true })
  await page.getByRole('button', { name: t(lang, 'wizard.continue') }).click()

  // ---- Step 3: firewall ----
  await expect(page.locator('[aria-current="step"]')).toContainText(t(lang, 'wizard.steps.firewall'))
  await expect(page.getByRole('heading', { name: t(lang, 'wizard.firewall.title') })).toBeVisible()
  const fwSwitch = page.getByRole('switch', { name: t(lang, 'wizard.firewall.switch') })
  if (firewall.enabled) {
    // On already (the installer turned it on): said so, nothing to choose.
    await expect(page.getByText(t(lang, 'wizard.firewall.alreadyOn', { backend: firewall.backend }))).toBeVisible()
    await expect(fwSwitch).toHaveCount(0)
  } else {
    // Off: on by default, with what stays open (SSH, the panel) and what closes.
    await expect(fwSwitch).toBeChecked()
    const open = page.getByRole('list', { name: t(lang, 'wizard.firewall.open') })
    await expect(open).toContainText(String(firewall.panelPort))
    for (const port of firewall.sshPorts as number[]) await expect(open).toContainText(String(port))
    // Unchecked, it stays off; checked again for the rest of the test.
    await fwSwitch.click()
    await expect(page.getByText(t(lang, 'wizard.firewall.off'))).toBeVisible()
    await fwSwitch.click()
    await expect(fwSwitch).toBeChecked()
  }
  await page.screenshot({ path: shot('117-wizard-5-firewall'), fullPage: true })
  await page.getByRole('button', { name: t(lang, 'wizard.continue') }).click()

  // ---- Step 4: confirm (sources, estimate) ----
  await expect(page.getByRole('heading', { name: t(lang, 'wizard.confirm.title') })).toBeVisible()
  await expect(page.getByText(`${PICK.name} ${PICK.line}`, { exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { name: t(lang, 'wizard.confirm.estimate') })).toBeVisible({ timeout: 120_000 })
  const sources = page.getByRole('radiogroup')
  if ((await sources.count()) > 0) {
    // One usable source is chosen: the default one, unless the probe found it
    // unreachable (then it is listed but disabled, and the best mirror is).
    const chosen = sources.first().getByRole('radio', { checked: true })
    await expect(chosen).toHaveCount(1)
    await expect(chosen).toBeEnabled()
  }
  if (!firewall.enabled) await expect(page.getByText(t(lang, 'wizard.confirm.firewall'))).toBeVisible()
  // The panel's address: in full, with a copy button and how long this
  // browser keeps access; the installation waits for the box.
  const start = page.getByRole('button', { name: t(lang, 'wizard.confirm.start') })
  const reminder = page.getByRole('region', { name: t(lang, 'wizard.address.title') })
  if (ENTRY) {
    const origin = new URL(page.url()).origin
    await expect(reminder).toBeVisible()
    await expect(reminder.locator('code')).toHaveText(`${origin}/${ENTRY}`)
    await expect(reminder.getByRole('button', { name: t(lang, 'settings.entry.copy') })).toBeVisible()
    await expect(reminder.getByText(tp(lang, 'wizard.address.hours', entry.hours, { hours: entry.hours }))).toBeVisible()
    const saved = reminder.getByRole('checkbox', { name: t(lang, 'wizard.address.saved') })
    await expect(saved).not.toBeChecked()
    await expect(start).toBeDisabled()
    await page.screenshot({ path: shot('117-wizard-6-confirm'), fullPage: true })
    await saved.check()
    await expect(start).toBeEnabled()
  } else {
    await expect(reminder).toHaveCount(0)
    await page.screenshot({ path: shot('117-wizard-6-confirm'), fullPage: true })
  }
  await start.click()
  await stepUpIfAsked(page, lang, { totpSecret: secret, withinMs: 4000 })

  // ---- Step 5: started: the firewall's outcome, task state, "View output" opens the task drawer over the wizard ----
  await expect(page.getByRole('heading', { name: t(lang, 'wizard.start.title') })).toBeVisible({ timeout: 180_000 })
  if (!firewall.enabled) await expect(page.getByText(t(lang, 'wizard.firewall.done'))).toBeVisible()
  const viewOutput = page.getByRole('link', { name: t(lang, 'software.viewOutput') })
  await expect(viewOutput).toBeVisible()
  await page.screenshot({ path: shot('117-wizard-7-started'), fullPage: true })
  const href = (await viewOutput.getAttribute('href')) ?? ''
  const jobId = /[?&]job=(\w+)/.exec(href)?.[1] ?? ''
  expect(jobId, href).not.toBe('')

  const s = await ApiSession.open(ADMIN, secret)
  try {
    expect((await s.call('GET', '/setup/wizard')).body.state).toBe('done')
    await viewOutput.click()
    // The wizard stays where it is; the task's output opens over it.
    await expect(page).toHaveURL(new RegExp(`/welcome\\?(.*&)?job=${jobId}(&|$)`))
    await expect(page).toHaveURL(/[?&]jobSection=log(&|$)/)
    const drawer = page.getByRole('dialog')
    await expect(drawer).toBeVisible()
    await expect(drawer.getByRole('navigation', { name: /./ })).toBeVisible()
    await expect(drawer.getByRole('heading', { level: 2, name: t(lang, 'jobs.drawer.log') })).toBeVisible()
    await page.screenshot({ path: shot('117-wizard-8-task-drawer'), fullPage: true })
    const job = await s.waitJob(jobId)
    await page.screenshot({ path: shot('117-wizard-9-task-final'), fullPage: true })
    // Closing it goes back to the wizard's last step.
    await page.keyboard.press('Escape')
    await expect(drawer).toHaveCount(0)
    await expect(page).toHaveURL(/\/welcome(\?(?!.*job=).*)?$/)
    await expect(page.getByRole('heading', { name: t(lang, 'wizard.start.title') })).toBeVisible()
    expect(job.state, JSON.stringify(job.error ?? null)).toBe('succeeded')
    // The firewall is on, and no change of it waits.
    const after = (await s.call('GET', '/firewall')).body
    expect(after.enabled).toBe(true)
    expect(after.pending).toBeNull()
  } finally {
    await s.close()
  }
  expect(errors).toEqual([])
})
