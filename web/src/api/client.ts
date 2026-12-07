// SPDX-License-Identifier: AGPL-3.0-only
import { sessionKey } from './credentials'
import { isBasicGateAnswer, isEntryGateAnswer } from './gateAnswers'
import { createRequestGate } from './requestGate'

export { isBasicGateAnswer, isEntryGateAnswer }

/** Base path of the Cairn HTTP API. */
export const API_BASE = '/api/v1'

/** Parameters attached to an error code, used to fill in the translated message. */
export type ErrorParams = Record<string, string | number | boolean>

/**
 * Error codes produced by this client rather than by the server. The server
 * never uses the `client.` prefix.
 */
export const ClientErrorCode = {
  /** The request did not reach the server (offline, DNS, TLS, connection reset). */
  network: 'client.network_error',
  /** The server answered with an error status but without a Cairn error body. */
  http: 'client.http_error',
  /** A successful response body could not be decoded. */
  badResponse: 'client.bad_response',
  /**
   * The panel's entry gate turned the request away: this browser's access
   * through the secret entry address ran out, or the address changed.
   */
  entryExpired: 'client.entry_expired',
  /**
   * The panel's Basic Auth turned the request away: this browser's access
   * through it ran out, or its user name or password changed. The page
   * reloads, so that the browser asks for them.
   */
  basicAuth: 'client.basic_auth',
} as const

/** A failed API call, normalized from the server's `{"error":{"code","params"}}` body. */
export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly params: ErrorParams

  constructor(status: number, code: string, params: ErrorParams = {}) {
    super(`${code} (HTTP ${status})`)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.params = params
  }
}

export function isApiError(err: unknown): err is ApiError {
  return err instanceof ApiError
}

/** True when the entry gate turned a request away (the page then shows only that). */
export function isEntryExpired(err: unknown): boolean {
  return err instanceof ApiError && err.code === ClientErrorCode.entryExpired
}

/** True when a request was cancelled through its AbortSignal. */
export function isAbortError(err: unknown): boolean {
  return err instanceof DOMException && err.name === 'AbortError'
}

export interface RequestOptions {
  signal?: AbortSignal
  /**
   * Do not run the global 401 handler for this request. Used by calls where
   * 401 is an expected answer (login, session probe, logout).
   */
  skipAuthRedirect?: boolean
  /**
   * Do not offer re-authentication when the server answers
   * `auth.step_up_required`. Used by the re-authentication call itself.
   */
  skipStepUp?: boolean
  /** Further request headers (the device key of a sign-in). */
  headers?: Record<string, string>
}

/**
 * Header carrying the session key. The server takes the session cookie only
 * together with it: the browser sends the cookie to every port of the
 * panel's host name, the key is sent by this page alone.
 */
export const SESSION_HEADER = 'X-Cairn-Session'

/**
 * Header (value "1") of the state-changing requests made before there is a
 * session (setup, sign-in). Like the session key it is a custom header,
 * which another site cannot make a browser send here.
 */
export const CSRF_HEADER = 'X-Cairn-Request'

/**
 * The headers that make a request this page's own: the session key, or
 * before there is one the CSRF guard on requests that change something.
 * For requests made outside this client too (uploads with progress).
 */
export function authHeaders(method: string): Record<string, string> {
  const key = sessionKey()
  if (key) return { [SESSION_HEADER]: key }
  return method === 'GET' ? {} : { [CSRF_HEADER]: '1' }
}

/** Error code of a 403 response asking the user to confirm their identity again. */
export const STEP_UP_REQUIRED = 'auth.step_up_required'

/** True when an error is a step-up request the user declined (or that could not be offered). */
export function isStepUpRequired(err: unknown): boolean {
  return err instanceof ApiError && err.code === STEP_UP_REQUIRED
}

type UnauthorizedHandler = (error: ApiError) => void

/**
 * Asks the user to re-authenticate. Resolves once the session is elevated;
 * rejects (with the given error) when the user cancels.
 */
type StepUpHandler = (error: ApiError) => Promise<void>

let unauthorizedHandler: UnauthorizedHandler | null = null
let stepUpHandler: StepUpHandler | null = null
let entryExpiredHandler: (() => void) | null = null
let unreachableHandler: (() => void) | null = null
let basicAuthHandler: (() => void) | null = null
let secondFactorHandler: ((error: ApiError) => void) | null = null

/** Registers the callback invoked when an authenticated request returns 401. */
export function setUnauthorizedHandler(handler: UnauthorizedHandler | null): void {
  unauthorizedHandler = handler
}

/** Registers the re-authentication prompt used for `auth.step_up_required`. */
export function setStepUpHandler(handler: StepUpHandler | null): void {
  stepUpHandler = handler
}

/** Registers the callback invoked when the entry gate turns an API request away. */
export function setEntryExpiredHandler(handler: (() => void) | null): void {
  entryExpiredHandler = handler
}

/** Error code of a 403 response refusing everything until two-step verification is set up. */
export const SECOND_FACTOR_REQUIRED = 'auth.second_factor_required'

/** Registers the callback invoked when a request is refused until two-step verification is set up. */
export function setSecondFactorHandler(handler: ((error: ApiError) => void) | null): void {
  secondFactorHandler = handler
}

/**
 * Registers the callback invoked when the page stops asking because the
 * server has not answered for a while (requestGate.ts: STOP_AFTER).
 */
export function setUnreachableHandler(handler: (() => void) | null): void {
  unreachableHandler = handler
}

/** Registers the callback invoked when the panel's Basic Auth turns an API request away. */
export function setBasicAuthHandler(handler: (() => void) | null): void {
  basicAuthHandler = handler
}

// The server's clock, estimated from the Date header of API responses.
// Pages compare the server's timestamps (expiry times, deadlines) with it
// rather than with this browser's clock, which may be off by minutes.
/** How many recent estimates the offset is the median of. */
const CLOCK_SAMPLES = 5
/** Recent estimates of the server's clock minus the browser's, in milliseconds. */
const clockSamples: number[] = []

function noteServerDate(response: Response, sent: number): void {
  const date = Date.parse(response.headers.get('Date') ?? '')
  if (!Number.isFinite(date)) return
  const received = Date.now()
  // The header has whole seconds: the server's time was within the second
  // after it, at about the middle of the request.
  clockSamples.push(date + 500 - (sent + received) / 2)
  if (clockSamples.length > CLOCK_SAMPLES) clockSamples.shift()
}

/** The server's clock minus this browser's, in milliseconds (0 before the first response). */
export function serverClockOffset(): number {
  if (clockSamples.length === 0) return 0
  const sorted = [...clockSamples].sort((a, b) => a - b)
  return sorted[Math.floor(sorted.length / 2)] ?? 0
}

/** The server's time now, in milliseconds since the epoch (to about a second). */
export function serverNow(): number {
  return Date.now() + serverClockOffset()
}

type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

/**
 * What leaves the page (requestGate.ts): nothing once the entry gate
 * answered, and requests spaced out while the server does not answer at
 * all, so that a page whose entry access ran out cannot get its own
 * address blocked by intrusion prevention through polling.
 */
const requestGate = createRequestGate()

// What the user does leaves at once (requestGate.ts: userAction). Capture
// phase, so that the window is open before the click's own handler sends
// its request.
if (typeof document !== 'undefined') {
  const user = () => requestGate.userAction()
  document.addEventListener('pointerdown', user, { capture: true, passive: true })
  document.addEventListener('click', user, { capture: true, passive: true })
  document.addEventListener('keydown', user, { capture: true, passive: true })
}

/**
 * Resolves after ms ("timer"), or earlier when the gate says waiting reads
 * should look again ("release"); rejects as fetch does when the signal
 * aborts.
 */
function waitFor(ms: number, signal?: AbortSignal): Promise<'timer' | 'release'> {
  return new Promise((resolve, reject) => {
    const done = () => {
      clearTimeout(timer)
      off()
      signal?.removeEventListener('abort', abort)
    }
    const abort = () => {
      done()
      reject(new DOMException('The request was aborted', 'AbortError'))
    }
    const timer = setTimeout(() => {
      done()
      resolve('timer')
    }, ms)
    const off = requestGate.onRelease(() => {
      done()
      resolve('release')
    })
    if (signal?.aborted) abort()
    else signal?.addEventListener('abort', abort, { once: true })
  })
}

/** Waits for the gate to let a request out, or throws the error it ends with. */
async function admit(method: Method, signal?: AbortSignal): Promise<void> {
  for (;;) {
    const pass = requestGate.before(method)
    if (pass.action === 'refuse') {
      throw pass.stop === 'entry' ? new ApiError(404, ClientErrorCode.entryExpired) : new ApiError(0, ClientErrorCode.network)
    }
    if (pass.action === 'fail') throw new ApiError(0, ClientErrorCode.network)
    if (pass.waitMs <= 0 || (await waitFor(pass.waitMs, signal)) === 'timer') return
  }
}

async function request<T>(
  method: Method,
  path: string,
  body: unknown,
  options: RequestOptions = {},
): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json', ...authHeaders(method), ...options.headers }
  let payload: string | Blob | undefined
  if (body instanceof Blob) {
    // A file sent as it is (an upload); the server tells what it is from its content.
    headers['Content-Type'] = 'application/octet-stream'
    payload = body
  } else if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    payload = JSON.stringify(body)
  }

  await admit(method, options.signal)

  let response: Response
  const sent = Date.now()
  const ticket = requestGate.leaving()
  try {
    response = await fetch(API_BASE + path, {
      method,
      headers,
      body: payload,
      credentials: 'same-origin',
      cache: 'no-store',
      signal: options.signal,
    })
  } catch (err) {
    if (isAbortError(err)) throw err
    requestGate.failed(ticket)
    if (requestGate.stopped() === 'unreachable') unreachableHandler?.()
    throw new ApiError(0, ClientErrorCode.network)
  }
  requestGate.answered()
  noteServerDate(response, sent)

  if (response.ok) {
    if (response.status === 204) return undefined as T
    try {
      return (await response.json()) as T
    } catch (err) {
      if (isAbortError(err)) throw err
      throw new ApiError(response.status, ClientErrorCode.badResponse)
    }
  }

  const error = await readError(response)
  if (response.status === 401 && !options.skipAuthRedirect) {
    reportUnauthorized(error)
  }
  if (response.status === 403 && error.code === SECOND_FACTOR_REQUIRED) {
    secondFactorHandler?.(error)
  }
  if (response.status === 403 && error.code === STEP_UP_REQUIRED && !options.skipStepUp) {
    if (stepUpHandler) {
      // Rejects when the user cancels, which fails the original call.
      await stepUpHandler(error)
      // Retry exactly once; a second step-up request is returned as an error.
      return request<T>(method, path, body, { ...options, skipStepUp: true })
    }
  }
  throw error
}

async function readError(response: Response): Promise<ApiError> {
  let body = ''
  try {
    body = await response.text()
  } catch {
    // Unreadable: an error without a Cairn body.
  }
  return apiErrorFromBody(response.status, body, response.headers.get('Content-Type'))
}

/**
 * Turns an error response body (already read as text) into an ApiError, the
 * way JSON requests do; also for callers that cannot use fetch, such as
 * uploads with progress through XMLHttpRequest. The entry gate's answer
 * (see isEntryGateAnswer, with the response's Content-Type) also tells the
 * page that its access through the entry address has ended, and Basic
 * Auth's (isBasicGateAnswer) that the browser has to give its user name
 * and password again.
 */
export function apiErrorFromBody(status: number, body: string, contentType: string | null = null): ApiError {
  if (isEntryGateAnswer(status, contentType, body)) {
    // No request leaves the page from now on: each would be another
    // probe of the entry address for intrusion prevention.
    requestGate.entryGate()
    entryExpiredHandler?.()
    return new ApiError(status, ClientErrorCode.entryExpired)
  }
  if (isBasicGateAnswer(status, contentType, body)) {
    basicAuthHandler?.()
    return new ApiError(status, ClientErrorCode.basicAuth)
  }
  try {
    const data: unknown = JSON.parse(body)
    if (isObject(data) && isObject(data.error) && typeof data.error.code === 'string') {
      return new ApiError(status, data.error.code, sanitizeParams(data.error.params))
    }
  } catch {
    // Not JSON; handled below.
  }
  return status === 0 ? new ApiError(0, ClientErrorCode.network) : new ApiError(status, ClientErrorCode.http, { status })
}

/**
 * Runs the global 401 handling (also for a request made outside this
 * client). Basic Auth's 401 is not a session that ended: its handler
 * reloads the page instead.
 */
export function reportUnauthorized(error: ApiError): void {
  if (error.code === ClientErrorCode.basicAuth) return
  unauthorizedHandler?.(error)
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

/** Keeps only scalar parameters; anything else cannot be interpolated into a message. */
function sanitizeParams(raw: unknown): ErrorParams {
  const params: ErrorParams = {}
  if (!isObject(raw)) return params
  for (const [key, value] of Object.entries(raw)) {
    if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') {
      params[key] = value
    }
  }
  return params
}

export const api = {
  get: <T>(path: string, options?: RequestOptions) => request<T>('GET', path, undefined, options),
  post: <T>(path: string, body?: unknown, options?: RequestOptions) =>
    request<T>('POST', path, body, options),
  put: <T>(path: string, body?: unknown, options?: RequestOptions) =>
    request<T>('PUT', path, body, options),
  patch: <T>(path: string, body?: unknown, options?: RequestOptions) =>
    request<T>('PATCH', path, body, options),
  delete: <T>(path: string, options?: RequestOptions) =>
    request<T>('DELETE', path, undefined, options),
}
