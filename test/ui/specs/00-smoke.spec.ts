// SPDX-License-Identifier: AGPL-3.0-only
//
// The panel answers and signs in from a sign-in page in either language
// (after it the account's own language applies). It leaves the first-run
// wizard alone.
import { expect, test } from '@playwright/test'
import { prefer, signIn, watchErrors, type Lang } from '../lib/panel'

for (const lang of ['en', 'zh-CN'] as Lang[]) {
  test(`sign in (${lang})`, async ({ page }) => {
    const errors = watchErrors(page)
    await prefer(page, { lang })
    await signIn(page, lang)
    await expect(page.getByRole('main')).toBeVisible()
    await page.screenshot({ path: `out/shots/smoke-signed-in-${lang}.png`, fullPage: true })
    expect(errors).toEqual([])
  })
}
