// SPDX-License-Identifier: AGPL-3.0-only
//
// Shared helpers of the browser tests: the UI's own texts (from
// web/src/locales, so that a test finds a button by what it says in either
// language), signing in, and the console errors a page logged.
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { expect, type Page } from '@playwright/test'

// The account accept.sh sets up (test/vm/accept.sh).
export const ADMIN = { username: 'admin', password: 'vm-test-password-1' }

export type Lang = 'en' | 'zh-CN'

const localesDir = process.env.LOCALES_DIR ?? join(import.meta.dirname, '../../../web/src/locales')
const cache = new Map<Lang, Record<string, unknown>>()

function messages(lang: Lang): Record<string, unknown> {
  let m = cache.get(lang)
  if (!m) {
    m = {}
    for (const f of readdirSync(join(localesDir, lang))) {
      if (f.endsWith('.json')) m[f.slice(0, -5)] = JSON.parse(readFileSync(join(localesDir, lang, f), 'utf8'))
    }
    cache.set(lang, m)
  }
  return m
}

// t('en', 'auth.login.submit') is "Sign in"; {name} placeholders are
// filled from params.
export function t(lang: Lang, key: string, params: Record<string, string | number> = {}): string {
  let v: unknown = messages(lang)
  for (const part of key.split('.')) {
    v = v && typeof v === 'object' ? (v as Record<string, unknown>)[part] : undefined
  }
  if (typeof v !== 'string') throw new Error(`no ${lang} text for ${key}`)
  return v.replace(/\{(\w+)\}/g, (_, k: string) => (k in params ? String(params[k]) : `{${k}}`))
}

// Console errors and uncaught exceptions of a page, for a test to assert
// none came.
export function watchErrors(page: Page): string[] {
  const errors: string[] = []
  page.on('console', (msg) => {
    if (msg.type() === 'error') errors.push(msg.text())
  })
  page.on('pageerror', (err) => errors.push(String(err)))
  return errors
}

// The language and theme a page starts with, before its scripts run.
export async function prefer(page: Page, opts: { lang?: Lang; theme?: 'light' | 'dark' | 'system' } = {}) {
  await page.addInitScript(
    ([lang, theme]) => {
      try {
        if (lang) localStorage.setItem('cairn.locale', lang)
        if (theme) localStorage.setItem('cairn.theme', theme)
      } catch {
        // A page without storage keeps its defaults.
      }
    },
    [opts.lang ?? '', opts.theme ?? ''],
  )
}

export async function signIn(page: Page, lang: Lang = 'en', who = ADMIN) {
  await page.goto('/login')
  await page.getByLabel(t(lang, 'common.field.username'), { exact: true }).fill(who.username)
  await page.getByLabel(t(lang, 'common.field.password'), { exact: true }).fill(who.password)
  await page.getByRole('button', { name: t(lang, 'auth.login.submit') }).click()
  await expect(page).not.toHaveURL(/\/login/)
}
