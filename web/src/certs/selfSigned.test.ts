// SPDX-License-Identifier: AGPL-3.0-only
//
// The name of the panel's self-signed certificate (selfSigned.ts), checked
// by the page as the server does (internal/tlsutil: CheckName); run by
// `npm test` with Node's test runner.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SELF_SIGNED_NAME_MAX, colonFingerprint, selfSignedNameRule } from './selfSigned.ts'

test('names a certificate can cover', () => {
  for (const name of ['', 'panel.example.com', ' Panel.Example.COM ', 'intranet', 'localhost', '203.0.113.7', '2001:db8::7']) {
    assert.equal(selfSignedNameRule(name), null, name)
  }
})

test('names refused', () => {
  for (const name of ['My server', 'my_host', '1.2.3', '256.1.1.1', '-x.example', 'a..b', '\u9762\u677f']) {
    assert.equal(selfSignedNameRule(name), 'cert_name', name)
  }
  assert.equal(selfSignedNameRule('two\nlines'), 'printable')
  assert.equal(selfSignedNameRule('a'.repeat(SELF_SIGNED_NAME_MAX + 1)), 'max_length')
})

test('fingerprints as browsers show them', () => {
  assert.equal(colonFingerprint('abcd01'), 'AB:CD:01')
})
