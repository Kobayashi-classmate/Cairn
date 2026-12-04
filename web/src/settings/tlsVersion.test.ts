// SPDX-License-Identifier: AGPL-3.0-only
//
// The lowest TLS version's warning (tlsVersion.ts), run by `npm test`.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { tlsCutsOff } from './tlsVersion.ts'

test('TLS 1.3 cuts off a browser on 1.2, and nothing else does', () => {
  assert.equal(tlsCutsOff('tls_min_version', '1.3', '1.2'), true)
  assert.equal(tlsCutsOff('tls_min_version', '1.3', '1.3'), false)
  assert.equal(tlsCutsOff('tls_min_version', '1.2', '1.2'), false)
  assert.equal(tlsCutsOff('tls_min_version', '1.3', undefined), false)
  assert.equal(tlsCutsOff('tls_min_version', '1.3', ''), false)
  assert.equal(tlsCutsOff('session_idle', '1.3', '1.2'), false)
})
