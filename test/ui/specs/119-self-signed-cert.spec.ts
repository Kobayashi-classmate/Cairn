// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel's self-signed certificate on the general settings: the card
// shows its name and SHA-256 fingerprint. "Regenerate" opens a name field;
// a name with a control character (a tab) is refused before any dialog.
// A valid name is confirmed in a dialog that warns browsers will warn
// again, and re-authenticated: the panel serves a new certificate with
// that name at once, and the card shows its fingerprint. Afterwards the
// certificate is made again with the name it had (usually none: the host
// name). Skipped while the panel serves a certificate from the
// certificates page.
import { expect, test } from '@playwright/test'
import { ApiSession, prefer, shot, signIn, stepUpIfAsked, t, watchErrors, type Lang } from '../lib/panel'

const lang: Lang = 'en'
// A fixed name, so that every run does the same; a host name, so the
// certificate covers it too.
const NAME = 'ui-acc-panel.example'

let originalLocale: string | null = null
let originalName: string | null = null

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

// An error text as a pattern: a placeholder ({field}) stands for any text.
function textPattern(text: string): RegExp {
  return new RegExp(escapeRe(text).replace(/\\\{\w+\\\}/g, '.+'))
}

// A fingerprint as the card shows it: "AB:CD:...".
const colon = (hex: string) => (hex.toUpperCase().match(/.{2}/g) ?? []).join(':')

test.beforeAll(async () => {
  const s = await ApiSession.open()
  originalLocale = (await s.call('GET', '/auth/me')).body.user.locale
  await s.call('PUT', '/me/locale', { locale: lang })
  const self = (await s.call('GET', '/certs')).body.selfSigned
  if (self?.inUse) originalName = self.customName ?? ''
  await s.close()
})

test.afterAll(async () => {
  const s = await ApiSession.open()
  try {
    const self = (await s.call('GET', '/certs')).body.selfSigned
    if (originalName !== null && self?.inUse && self.customName !== originalName) {
      await s.elevate()
      const r = await s.call('POST', '/certs/panel/self-signed', { name: originalName })
      expect(r.status, JSON.stringify(r.body)).toBe(200)
    }
    if (originalLocale) await s.call('PUT', '/me/locale', { locale: originalLocale })
  } finally {
    await s.close()
  }
})

test('self-signed certificate: regenerated with a name of one\'s own', async ({ page }) => {
  test.skip(originalName === null, 'the panel serves a certificate from the certificates page')
  const errors = watchErrors(page)
  await prefer(page, { lang })
  await signIn(page, lang)
  await page.goto('/settings/panel')
  const s = await ApiSession.open()
  try {
    const before = (await s.call('GET', '/certs')).body.selfSigned
    await expect(page.getByText(t(lang, 'settings.panelCert.fingerprint', { fingerprint: colon(before.fingerprint) }), { exact: true })).toBeVisible()

    await page.getByRole('button', { name: t(lang, 'settings.panelCert.renew'), exact: true }).click()
    const field = page.getByLabel(t(lang, 'settings.panelCert.renewName'), { exact: true })
    await expect(field).toBeFocused()
    await expect(field).toHaveAttribute('placeholder', before.hostName)
    // Filled in with the name chosen before, or else the address the page
    // was opened at: the certificate covers no other address of the server.
    await expect(field).toHaveValue(before.customName || new URL(page.url()).hostname)
    const submit = page.getByRole('button', { name: t(lang, 'settings.panelCert.renewConfirm'), exact: true })

    // A control character: refused here, no dialog, nothing changed.
    await field.fill('tab\there')
    await submit.click()
    await expect(page.getByText(textPattern(t(lang, 'errors.validation.rule.printable'))).first()).toBeVisible()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    expect((await s.call('GET', '/certs')).body.selfSigned.fingerprint).toBe(before.fingerprint)

    // A valid name: the dialog names it and warns; confirmed, the panel
    // serves the new certificate.
    await field.fill(NAME)
    await submit.click()
    const confirm = page.getByRole('alertdialog', { name: t(lang, 'settings.panelCert.renewTitle') })
    await expect(confirm).toBeVisible()
    await expect(confirm.locator('code').first()).toHaveText(NAME)
    await expect(confirm.getByText(t(lang, 'settings.panelCert.renewWarning'))).toBeVisible()
    await page.screenshot({ path: shot('119-self-signed-confirm') })
    await confirm.getByRole('button', { name: t(lang, 'settings.panelCert.renewConfirm'), exact: true }).click()
    await stepUpIfAsked(page, lang, { withinMs: 8000 })
    await expect(confirm).toBeHidden({ timeout: 30_000 })

    await expect
      .poll(async () => (await s.call('GET', '/certs')).body.selfSigned?.name, { timeout: 15_000 })
      .toBe(NAME)
    const after = (await s.call('GET', '/certs')).body.selfSigned
    expect(after.customName).toBe(NAME)
    expect(after.fingerprint).not.toBe(before.fingerprint)
    await expect(page.getByText(t(lang, 'settings.panelCert.fingerprint', { fingerprint: colon(after.fingerprint) }), { exact: true })).toBeVisible()
    await page.screenshot({ path: shot('119-self-signed-renewed'), fullPage: true })
  } finally {
    await s.close()
  }
  expect(errors).toEqual([])
})
