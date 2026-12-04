// SPDX-License-Identifier: AGPL-3.0-only
//
// The gate's answers told apart from the API's (gateAnswers.ts), run by
// `npm test` with Node's test runner.
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import { isBasicGateAnswer, isEntryGateAnswer } from './gateAnswers.ts'

// internal/entry: NginxNotFound, byte for byte.
const nginxPage =
  '<html>\r\n<head><title>404 Not Found</title></head>\r\n<body>\r\n' +
  '<center><h1>404 Not Found</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n'

describe('isEntryGateAnswer', () => {
  test('the styles that answer', () => {
    assert.equal(isEntryGateAnswer(404, 'text/html', nginxPage), true)
    assert.equal(isEntryGateAnswer(404, 'text/plain; charset=utf-8', '404 page not found\n'), true)
  })
  test('the API and others', () => {
    assert.equal(isEntryGateAnswer(404, 'application/json', '{"error":{"code":"not_found"}}'), false)
    assert.equal(isEntryGateAnswer(200, 'text/html', nginxPage), false)
    assert.equal(isEntryGateAnswer(404, 'text/plain', nginxPage), false)
    assert.equal(isEntryGateAnswer(404, 'text/html', '404 page not found'), false)
    assert.equal(isEntryGateAnswer(404, 'text/html', nginxPage.replace('nginx', 'nginx/1.27.0')), false)
    assert.equal(isEntryGateAnswer(404, null, nginxPage), false)
    assert.equal(isEntryGateAnswer(0, null, ''), false)
  })
})

describe('isBasicGateAnswer', () => {
  test('Basic Auth and the API', () => {
    assert.equal(isBasicGateAnswer(401, 'text/plain; charset=utf-8', '401 Unauthorized\n'), true)
    assert.equal(isBasicGateAnswer(401, 'application/json', '{"error":{"code":"auth.required"}}'), false)
    assert.equal(isBasicGateAnswer(404, 'text/plain', '401 Unauthorized'), false)
  })
})
