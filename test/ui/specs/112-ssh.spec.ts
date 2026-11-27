// SPDX-License-Identifier: AGPL-3.0-only
//
// ACC-112: the SSH page. Moving SSH to another port shows the banner (both
// ports listening, log in on the new one, old port closed; countdown;
// "Close the old port now", "Cancel the move") and is then cancelled: the
// move is never finished, port 22 stays. Generating a key pair for tester
// shows the private key once (copy, download, passphrase optional and
// checked), and after a reload it is nowhere; the generated keys are
// removed again, tester's own key is left alone.
import { expect, test } from '@playwright/test'
import { accountLocale, ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'zh-CN'
accountLocale(lang)
const NEW_PORT = 2299
const KEY_USER = 'tester'

let originalKeys: string[] = []

test.beforeAll(async () => {
  const s = await ApiSession.open()
  const view = (await s.call('GET', '/ssh')).body
  expect(view.ports).toEqual([22])
  expect(view.pending).toBeNull()
  originalKeys = (await s.call('GET', `/ssh/keys?user=${KEY_USER}`)).body.keys.map((k: any) => k.fingerprint)
  expect(originalKeys.length).toBeGreaterThan(0)
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  await s.elevate()
  // A move left behind is cancelled.
  if ((await s.call('GET', '/ssh')).body.pending) {
    const r = await s.call('POST', '/ssh/port/cancel')
    if (r.body?.job?.id) await s.waitJob(r.body.job.id)
  }
  for (const k of (await s.call('GET', `/ssh/keys?user=${KEY_USER}`)).body.keys) {
    if (!originalKeys.includes(k.fingerprint)) {
      await s.call('DELETE', `/ssh/keys?${new URLSearchParams({ user: KEY_USER, fingerprint: k.fingerprint })}`)
    }
  }
  const after = (await s.call('GET', '/ssh')).body
  await s.close()
  expect(after.ports).toEqual([22])
  expect(after.pending).toBeNull()
})

test('moving the port shows the banner with steps and countdown, and cancelling it keeps port 22', async ({ page }) => {
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/ssh?tab=port')
  await expect(page.getByRole('heading', { level: 1, name: t(lang, 'ssh.title') })).toBeVisible()

  // Invalid input is refused in the form.
  const port = page.getByLabel(t(lang, 'ssh.port.new'), { exact: true })
  await port.fill('22')
  await page.getByRole('button', { name: t(lang, 'ssh.port.submit') }).click()
  await expect(page.getByText(t(lang, 'ssh.port.samePort', { port: 22 }))).toBeVisible()

  await port.fill(String(NEW_PORT))
  await expect(page.getByRole('region', { name: t(lang, 'common.sheet.willDo') })).toContainText(String(NEW_PORT))
  await page.screenshot({ path: shot('112-ssh-port-form'), fullPage: true })
  await page.getByRole('button', { name: t(lang, 'ssh.port.submit') }).click()
  const confirm = page.getByRole('alertdialog', { name: t(lang, 'ssh.port.title', { port: NEW_PORT }) })
  await expect(confirm).toBeVisible()
  await confirm.getByRole('button', { name: t(lang, 'ssh.port.submit') }).click()
  await stepUpIfAsked(page, lang)

  const banner = page.getByRole('region', { name: t(lang, 'ssh.port.pendingTitle', { port: NEW_PORT }) })
  await expect(banner).toBeVisible({ timeout: 120_000 })
  await expect(banner).toContainText(t(lang, 'ssh.port.step.listening'))
  await expect(banner).toContainText(t(lang, 'ssh.port.step.check', { port: NEW_PORT }))
  await expect(banner).toContainText(t(lang, 'ssh.port.step.closed', { old: 22 }))
  await expect(banner.getByRole('button', { name: t(lang, 'ssh.port.finish') })).toBeVisible()
  // Nobody connected from another host: the countdown says the port closes only if reached.
  const countdownPrefix = t(lang, 'ssh.port.closesInIfReached', { time: '\u0000' }).split('\u0000')[0]!
  await expect(banner).toContainText(countdownPrefix)
  // The form is locked while a move is pending.
  await expect(page.getByText(t(lang, 'ssh.port.inProgress'))).toBeVisible()
  await page.screenshot({ path: shot('112-ssh-port-banner'), fullPage: true })

  const s = await ApiSession.open()
  const during = (await s.call('GET', '/ssh')).body
  expect(during.ports).toEqual(expect.arrayContaining([22, NEW_PORT]))

  await banner.getByRole('button', { name: t(lang, 'ssh.port.cancel') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(banner).toBeHidden({ timeout: 120_000 })
  await expect(page.getByText(t(lang, 'ssh.port.inProgress'))).toBeHidden()
  const after = (await s.call('GET', '/ssh')).body
  await s.close()
  expect(after.ports).toEqual([22])
  expect(after.pending).toBeNull()
  expect(errors).toEqual([])
})

test('a generated key pair shows the private key once; copy, download and the optional passphrase work', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/ssh?tab=keys')
  await page.getByLabel(t(lang, 'common.field.user'), { exact: true }).click()
  await page.getByRole('option', { name: new RegExp(`^${KEY_USER}\\b`) }).click()
  await expect(page.getByRole('button', { name: t(lang, 'ssh.generate.action') })).toBeVisible()

  // 1. With a passphrase that does not match its confirmation: refused in the form.
  await page.getByRole('button', { name: t(lang, 'ssh.generate.action') }).first().click()
  const sheet = page.getByRole('dialog', { name: t(lang, 'ssh.generate.title', { user: KEY_USER }) })
  await expect(sheet).toBeVisible()
  await sheet.getByLabel(t(lang, 'common.field.passphrase'), { exact: true }).fill('correct horse 1')
  await sheet.getByLabel(t(lang, 'common.field.passphraseConfirm'), { exact: true }).fill('correct horse 2')
  await sheet.getByRole('button', { name: t(lang, 'ssh.generate.submit') }).click()
  await expect(sheet.locator('[aria-invalid="true"]').first()).toBeVisible()
  await sheet.getByLabel(t(lang, 'common.field.passphraseConfirm'), { exact: true }).fill('correct horse 1')
  await sheet.getByLabel(t(lang, 'ssh.keys.comment'), { exact: true }).fill('ui-acc-encrypted')
  await sheet.getByRole('button', { name: t(lang, 'ssh.generate.submit') }).click()
  await stepUpIfAsked(page, lang)

  const created = page.getByRole('alertdialog', { name: t(lang, 'ssh.generate.created.title', { user: KEY_USER }) })
  await expect(created).toBeVisible({ timeout: 120_000 })
  const privateKey = created.getByRole('textbox', { name: new RegExp(`^${t(lang, 'ssh.generate.created.privateKey')}`) })
  const pem = await privateKey.inputValue()
  expect(pem).toContain('BEGIN OPENSSH PRIVATE KEY')
  await expect(created).toContainText(t(lang, 'ssh.generate.created.encrypted'))
  await expect(created).toContainText(t(lang, 'ssh.generate.created.warning'))
  // Escape does not close it: the key would be lost.
  await page.keyboard.press('Escape')
  await expect(created).toBeVisible()

  await created.getByRole('button', { name: t(lang, 'ssh.generate.created.copyPrivate') }).click()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(pem)
  const downloading = page.waitForEvent('download')
  await created.getByRole('button', { name: t(lang, 'ssh.generate.created.downloadPrivate', { file: 'id_ed25519' }) }).click()
  const download = await downloading
  expect(download.suggestedFilename()).toBe('id_ed25519')
  await page.screenshot({ path: shot('112-ssh-generated-key') })
  await created.getByRole('button', { name: t(lang, 'ssh.generate.created.done') }).click()
  await expect(created).toBeHidden()
  await expect(page.getByText('ui-acc-encrypted')).toBeVisible()

  // 2. Without a passphrase: allowed, and said to be unencrypted.
  await page.getByRole('button', { name: t(lang, 'ssh.generate.action') }).first().click()
  await sheet.getByLabel(t(lang, 'ssh.keys.comment'), { exact: true }).fill('ui-acc-plain')
  await sheet.getByRole('button', { name: t(lang, 'ssh.generate.submit') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(created).toBeVisible({ timeout: 120_000 })
  await expect(created).toContainText(t(lang, 'ssh.generate.created.unencrypted', { user: KEY_USER }))
  await created.getByRole('button', { name: t(lang, 'ssh.generate.created.done') }).click()

  // After a reload the private key is nowhere on the page.
  await page.reload()
  await page.getByLabel(t(lang, 'common.field.user'), { exact: true }).click()
  await page.getByRole('option', { name: new RegExp(`^${KEY_USER}\\b`) }).click()
  await expect(page.getByText('ui-acc-plain')).toBeVisible()
  expect(await page.content()).not.toContain('PRIVATE KEY')

  // Remove one through the page (confirmation), the other in afterAll.
  const s = await ApiSession.open()
  const keys = (await s.call('GET', `/ssh/keys?user=${KEY_USER}`)).body.keys
  await s.close()
  const plain = keys.find((k: any) => k.comment === 'ui-acc-plain')
  await page.getByRole('button', { name: t(lang, 'ssh.keys.deleteOne', { fingerprint: plain.fingerprint }) }).click()
  const ask = page.getByRole('alertdialog', { name: t(lang, 'ssh.keys.deleteTitle', { user: KEY_USER }) })
  await ask.getByRole('button', { name: t(lang, 'ssh.keys.delete') }).click()
  await stepUpIfAsked(page, lang, { withinMs: 3000 })
  await expect(page.getByText('ui-acc-plain')).toBeHidden()
  expect(errors).toEqual([])
})
