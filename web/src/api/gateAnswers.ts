// SPDX-License-Identifier: AGPL-3.0-only
//
// The answers of the panel's gate in front of the API (internal/entry),
// told apart from the API's own, which are JSON. Kept free of imports so
// that `npm test` runs it with Node's test runner.

/**
 * The bodies of the entry gate's 404 in the styles of the setting
 * security.unentered_response that answer at all: nginx's 404 page
 * (internal/entry: NginxNotFound) and Go's 404 text (PlainNotFound). The
 * third style, "close", answers nothing: the page sees a network error.
 */
const ENTRY_GATE_NGINX =
  '<html>\r\n<head><title>404 Not Found</title></head>\r\n<body>\r\n' +
  '<center><h1>404 Not Found</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>'
const ENTRY_GATE_PLAIN = '404 page not found'

function mediaType(contentType: string | null): string {
  return (contentType ?? '').split(';', 1).join('').trim().toLowerCase()
}

/**
 * Whether an error answer to an API request is the entry gate's rather
 * than the API's: the API answers its own 404s in JSON, the gate every
 * request that has not come through the panel's secret entry address (or
 * whose access through it ran out) with nginx's 404 page or Go's 404 text.
 */
export function isEntryGateAnswer(status: number, contentType: string | null, body: string): boolean {
  if (status !== 404) return false
  const type = mediaType(contentType)
  return (
    (type === 'text/html' && body.trim() === ENTRY_GATE_NGINX) ||
    (type === 'text/plain' && body.trim() === ENTRY_GATE_PLAIN)
  )
}

/** The plain answer of the panel's Basic Auth (internal/entry: Unauthorized). */
const BASIC_GATE_BODY = '401 Unauthorized'

/**
 * Whether an error answer is Basic Auth's rather than the API's: the API
 * answers its own 401s in JSON, Basic Auth (behind the entry address,
 * before the panel's sign-in) with plain text, which also tells the browser
 * to ask for its user name and password.
 */
export function isBasicGateAnswer(status: number, contentType: string | null, body: string): boolean {
  return status === 401 && mediaType(contentType) === 'text/plain' && body.trim() === BASIC_GATE_BODY
}
