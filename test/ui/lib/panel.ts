// SPDX-License-Identifier: AGPL-3.0-only
//
// Shared helpers of the browser tests: the UI's own texts (from
// web/src/locales, so that a test finds a button by what it says in either
// language), passing the entry gate, signing in, and the console errors a
// page logged.
import { createHmac } from 'node:crypto'
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { expect, request, test, type APIRequestContext, type Page } from '@playwright/test'

// The account accept.sh sets up (test/vm/accept.sh).
export const ADMIN = { username: 'admin', password: 'vm-test-password-1' }

// The panel's secret entry path, read from the VM's configuration by
// run.sh; empty when the panel has none. Until a visit to /<entry> has set
// its cookie, the panel answers every request with a plain 404.
export const ENTRY = process.env.CAIRN_ENTRY ?? ''

// The entry cookie is per host name: a browser context passes the gate by
// the name it opens the panel with (the page's baseURL).
export async function enter(page: Page, entry = ENTRY): Promise<void> {
  if (!entry) return
  // The path answers 303 to "/", where the panel's page loads.
  const r = await page.goto('/' + entry)
  if (!r || r.status() >= 400) throw new Error(`the entry path /${entry} answered ${r?.status()}`)
}

// The same for a request context of its own (it keeps its cookies).
export async function enterApi(ctx: APIRequestContext, entry = ENTRY): Promise<void> {
  if (!entry) return
  const r = await ctx.get('/' + entry, { maxRedirects: 0 })
  if (r.status() !== 303) throw new Error(`the entry path /${entry} answered ${r.status()}, not 303`)
}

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
// filled from params, and literals such as {'@'} (vue-i18n's way to write
// a character it would otherwise parse) become the character, as the page
// shows them.
export function t(lang: Lang, key: string, params: Record<string, string | number> = {}): string {
  let v: unknown = messages(lang)
  for (const part of key.split('.')) {
    v = v && typeof v === 'object' ? (v as Record<string, unknown>)[part] : undefined
  }
  if (typeof v !== 'string') throw new Error(`no ${lang} text for ${key}`)
  return v.replace(/\{(?:'([^']*)'|(\w+))\}/g, (_, literal: string | undefined, k: string | undefined) => {
    if (literal !== undefined) return literal
    return k! in params ? String(params[k!]) : `{${k}}`
  })
}

// API error codes a page meets in normal use: the browser logs them as a
// failed resource, but the page handles them (a step-up request opens the
// re-authentication dialog, a signed-out probe leads to the sign-in page).
const EXPECTED_CODES = ['auth.step_up_required', 'auth.unauthenticated', 'auth.session_expired']

// Console errors, uncaught exceptions and failed requests of a page, for a
// test to assert none came. "Failed to load resource" console lines are
// replaced by the response they stand for, so that API answers with an
// expected error code (EXPECTED_CODES and `allow`) do not count.
export function watchErrors(page: Page, allow: string[] = []): string[] {
  const errors: string[] = []
  const allowed = new Set([...EXPECTED_CODES, ...allow])
  page.on('console', (msg) => {
    if (msg.type() === 'error' && !msg.text().startsWith('Failed to load resource')) errors.push(msg.text())
  })
  page.on('pageerror', (err) => errors.push(String(err)))
  page.on('response', (r) => {
    if (r.status() < 400) return
    const url = new URL(r.url())
    if (!url.pathname.startsWith('/api/')) {
      errors.push(`${r.status()} ${r.request().method()} ${url.pathname}`)
      return
    }
    void r
      .json()
      .then((body: any) => body?.error?.code ?? '')
      .catch(() => '')
      .then((code: string) => {
        if (!allowed.has(code) && !allowed.has(`${r.status()}`)) {
          errors.push(`${r.status()} ${r.request().method()} ${url.pathname} ${code}`)
        }
      })
  })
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
  await enter(page)
  await page.goto('/login')
  await page.getByLabel(t(lang, 'common.field.username'), { exact: true }).fill(who.username)
  await page.getByLabel(t(lang, 'common.field.password'), { exact: true }).fill(who.password)
  await page.getByRole('button', { name: t(lang, 'auth.login.submit') }).click()
  await expect(page).not.toHaveURL(/\/login/)
}

// ---- Time-based one-time passwords (RFC 6238, SHA-1, 30 s, 6 digits) ----

function base32(secret: string): Buffer {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'
  let bits = ''
  for (const c of secret.replace(/[\s=-]/g, '').toUpperCase()) {
    const v = alphabet.indexOf(c)
    if (v < 0) throw new Error(`not base32: ${c}`)
    bits += v.toString(2).padStart(5, '0')
  }
  const out = Buffer.alloc(Math.floor(bits.length / 8))
  for (let i = 0; i < out.length; i++) out[i] = parseInt(bits.slice(i * 8, i * 8 + 8), 2)
  return out
}

export function totpAt(secret: string, counter: number): string {
  const msg = Buffer.alloc(8)
  msg.writeBigUInt64BE(BigInt(counter))
  const h = createHmac('sha1', base32(secret)).update(msg).digest()
  const o = h[h.length - 1]! & 0xf
  return String((h.readUInt32BE(o) & 0x7fffffff) % 1_000_000).padStart(6, '0')
}

// The last time step used per secret: the server takes each code once, so
// the next code waits for the next step.
const usedStep = new Map<string, number>()

export async function freshTotp(secret: string): Promise<string> {
  for (;;) {
    const step = Math.floor(Date.now() / 30_000)
    if (step > (usedStep.get(secret) ?? -1)) {
      usedStep.set(secret, step)
      return totpAt(secret, step)
    }
    await new Promise((r) => setTimeout(r, 1000))
  }
}

// ---- API calls ----

export interface ApiAnswer<T = any> {
  status: number
  body: T
}

// A call of the panel's API from the signed-in page, with its session key.
export async function api<T = any>(page: Page, method: string, path: string, body?: unknown): Promise<ApiAnswer<T>> {
  return page.evaluate(
    async ([method, path, body]) => {
      const headers: Record<string, string> = { Accept: 'application/json' }
      const key = sessionStorage.getItem('cairn.session-key')
      if (key) headers['X-Cairn-Session'] = key
      else if (method !== 'GET') headers['X-Cairn-Request'] = '1'
      if (body !== undefined) headers['Content-Type'] = 'application/json'
      const r = await fetch('/api/v1' + path, {
        method,
        headers,
        body: body === undefined ? undefined : JSON.stringify(body),
        credentials: 'same-origin',
      })
      const text = await r.text()
      let parsed: unknown = text
      try {
        parsed = text ? JSON.parse(text) : null
      } catch {
        // Not JSON: the text itself.
      }
      return { status: r.status, body: parsed as any }
    },
    [method, path, body] as const,
  )
}

// A session of its own, outside any page: for preparing and cleaning up
// what a test changes, also after the page failed. It passes the entry
// gate (`entry`, ENTRY by default) before it signs in.
export class ApiSession {
  private constructor(
    private readonly ctx: APIRequestContext,
    private readonly key: string,
  ) {}

  static async open(who = ADMIN, totpSecret?: string, entry = ENTRY): Promise<ApiSession> {
    const ctx = await request.newContext({
      baseURL: process.env.CAIRN_URL ?? 'https://127.0.0.1:28443',
      ignoreHTTPSErrors: true,
    })
    try {
      await enterApi(ctx, entry)
      const headers = { 'X-Cairn-Request': '1' }
      let r = await ctx.post('/api/v1/auth/login', { headers, data: { username: who.username, password: who.password } })
      let body = await r.json()
      if (body.mfaRequired) {
        if (!totpSecret) throw new Error(`${who.username} needs a TOTP code`)
        r = await ctx.post('/api/v1/auth/login/mfa', { headers, data: { mfaToken: body.mfaToken, code: await freshTotp(totpSecret) } })
        body = await r.json()
      }
      if (!r.ok() || !body.sessionKey) throw new Error(`sign-in of ${who.username} failed: ${r.status()} ${JSON.stringify(body)}`)
      return new ApiSession(ctx, body.sessionKey)
    } catch (e) {
      await ctx.dispose()
      throw e
    }
  }

  // Passes the gate of another entry path with this session's cookies (the
  // session stays signed in; only the entry cookie is new).
  async enter(entry: string): Promise<void> {
    await enterApi(this.ctx, entry)
  }

  async call<T = any>(method: string, path: string, data?: unknown): Promise<ApiAnswer<T>> {
    const r = await this.ctx.fetch('/api/v1' + path, {
      method,
      headers: { 'X-Cairn-Session': this.key, Accept: 'application/json' },
      data,
    })
    const text = await r.text()
    let body: any = text
    try {
      body = text ? JSON.parse(text) : null
    } catch {
      // Not JSON.
    }
    return { status: r.status(), body }
  }

  // Re-authenticates: with the TOTP code when the account has two-step
  // sign-in (totpSecret given), with the password otherwise.
  async elevate(password = ADMIN.password, totpSecret?: string): Promise<void> {
    const data = totpSecret ? { code: await freshTotp(totpSecret) } : { password }
    const r = await this.call('POST', '/auth/elevate', data)
    if (r.status !== 200) throw new Error(`elevate: ${r.status} ${JSON.stringify(r.body)}`)
  }

  // Waits until a job is final and returns it.
  async waitJob(id: string, timeoutMs = 10 * 60_000): Promise<any> {
    const end = Date.now() + timeoutMs
    for (;;) {
      const r = await this.call('GET', `/jobs/${id}`)
      const job = r.body?.job
      if (job && ['succeeded', 'failed', 'canceled', 'cancelled', 'interrupted'].includes(job.state)) return job
      if (Date.now() > end) throw new Error(`job ${id} still ${job?.state}`)
      await new Promise((res) => setTimeout(res, 3000))
    }
  }

  async close(): Promise<void> {
    await this.call('POST', '/auth/logout').catch(() => undefined)
    await this.ctx.dispose()
  }
}

// The re-authentication dialog, when an action asks for it: fills in the
// code when two-step verification is on (totpSecret given), the password
// otherwise, and confirms. Waits up to `withinMs` for the dialog; returns
// whether it came.
export async function stepUpIfAsked(
  page: Page,
  lang: Lang,
  opts: { password?: string; totpSecret?: string; withinMs?: number } = {},
): Promise<boolean> {
  const dialog = page.getByRole('alertdialog', { name: t(lang, 'auth.stepUp.title') })
  try {
    await dialog.waitFor({ state: 'visible', timeout: opts.withinMs ?? 5000 })
  } catch {
    return false
  }
  if (opts.totpSecret) {
    // Only the code: the password is not asked for.
    await expect(dialog.getByLabel(t(lang, 'common.field.password'), { exact: true })).toHaveCount(0)
    await dialog.getByLabel(t(lang, 'auth.mfa.digit', { position: 1, count: 6 })).click()
    await page.keyboard.type(await freshTotp(opts.totpSecret))
  } else {
    await dialog.getByLabel(t(lang, 'common.field.password'), { exact: true }).fill(opts.password ?? ADMIN.password)
  }
  // A complete code submits the form by itself.
  const confirm = dialog.getByRole('button', { name: t(lang, 'common.action.confirm') })
  if (await confirm.isVisible().catch(() => false)) await confirm.click().catch(() => undefined)
  await expect(dialog).toBeHidden()
  return true
}

// Sets the signed-in account's language and theme (and returns the old
// ones), so that a test can look at the UI in a given language.
export async function setAccountLook(
  s: ApiSession,
  look: { locale?: Lang; theme?: 'light' | 'dark' | 'system' },
): Promise<{ locale: Lang; theme: 'light' | 'dark' | 'system' }> {
  const me = (await s.call('GET', '/auth/me')).body.user
  if (look.locale) expect((await s.call('PUT', '/me/locale', { locale: look.locale })).status).toBeLessThan(300)
  if (look.theme) expect((await s.call('PUT', '/me/theme', { theme: look.theme })).status).toBeLessThan(300)
  return { locale: me.locale, theme: me.theme ?? 'system' }
}

// True when the page scrolls sideways (a layout wider than the window).
export async function scrollsSideways(page: Page): Promise<boolean> {
  return page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)
}

export function shot(name: string): string {
  return `out/shots/${name.replace(/[^\w.-]+/g, '-')}.png`
}

// Waits until the page stopped loading: no skeletons left (or 20 s).
export async function settle(page: Page) {
  await page.waitForLoadState('networkidle', { timeout: 8000 }).catch(() => undefined)
  await expect(page.locator('[data-slot="skeleton"]')).toHaveCount(0, { timeout: 20_000 }).catch(() => undefined)
}

// A screenshot of the whole page, or of the window when the page is too
// tall for one image (the API reference).
export async function snap(page: Page, name: string) {
  const tall = await page.evaluate(() => document.documentElement.scrollHeight > 12_000).catch(() => true)
  await page.screenshot({ path: shot(name), fullPage: !tall })
}

// A text with plural forms ("one | many", or "none | one | many"), chosen
// as vue-i18n does for English and Chinese.
export function tp(lang: Lang, key: string, count: number, params: Record<string, string | number> = {}): string {
  const forms = t(lang, key, { count, ...params }).split(' | ')
  if (forms.length === 1) return forms[0]!
  if (forms.length === 2) return forms[count === 1 ? 0 : 1]!
  return forms[Math.min(count, 2)]!
}

// The language admin has on this VM (accept.sh): put back after a spec.
export const BASE_LOCALE: Lang = 'zh-CN'

// Runs a spec file with admin's account in the given language (the UI
// follows the account after a sign-in) and puts BASE_LOCALE back after it.
export function accountLocale(lang: Lang) {
  test.beforeAll(async () => {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale: lang })
    await s.close()
  })
  test.afterAll(async () => {
    const s = await ApiSession.open()
    await s.call('PUT', '/me/locale', { locale: BASE_LOCALE })
    await s.close()
  })
}
