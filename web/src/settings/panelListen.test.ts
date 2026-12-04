// SPDX-License-Identifier: AGPL-3.0-only
//
// Where the panel listens (panelListen.ts), run by `npm test` with Node's
// test runner: the tunnel's command and address, and what the card shows
// while a switch waits.
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import {
  canConfirm,
  commandServer,
  listenPhase,
  loopbackLater,
  shouldPoll,
  secondsLeft,
  sshHost,
  timeLeftShare,
  tunnelAddress,
  tunnelCommand,
  type ListenConnection,
  type ListenPending,
} from './panelListen.ts'

const tunnel: ListenConnection = { peer: '127.0.0.1', tunnel: true, outside: false }
const outside: ListenConnection = { peer: '203.0.113.9', outside: true, tunnel: false }
const proxied: ListenConnection = { peer: '127.0.0.1', tunnel: false, outside: false }

function pending(to: 'all' | 'local', expires = 1120): ListenPending {
  return { id: 'l0123456789abcde', from: to === 'local' ? 'all' : 'local', to, expires }
}

describe('the tunnel', () => {
  test('the command forwards the port to the server itself, through SSH', () => {
    assert.equal(tunnelCommand(28443, '203.0.113.5'), 'ssh -N -L 28443:127.0.0.1:28443 USER@203.0.113.5')
    assert.equal(tunnelCommand(28443, 'panel.example.com', [22, 2222]), 'ssh -N -L 28443:127.0.0.1:28443 USER@panel.example.com')
    assert.equal(tunnelCommand(28443, 'panel.example.com', [2222]), 'ssh -N -L 28443:127.0.0.1:28443 -p 2222 USER@panel.example.com')
  })
  test('IPv6 addresses lose their brackets', () => {
    assert.equal(sshHost('[2001:db8::5]'), '2001:db8::5')
    assert.equal(tunnelCommand(31000, '[2001:db8::5]'), 'ssh -N -L 31000:127.0.0.1:31000 USER@2001:db8::5')
    assert.equal(sshHost('panel.example.com'), 'panel.example.com')
  })
  test('the address to open is localhost, with the entry path', () => {
    assert.equal(tunnelAddress(28443), 'https://localhost:28443/')
    assert.equal(tunnelAddress(28443, 'abcdefghjkmn'), 'https://localhost:28443/abcdefghjkmn')
  })
})

describe('the server in the command', () => {
  test('the host this browser uses, unless it is no address of the server', () => {
    assert.equal(commandServer('203.0.113.5'), '203.0.113.5')
    assert.equal(commandServer('[2001:db8::5]'), '2001:db8::5')
    assert.equal(commandServer('localhost'), null)
    assert.equal(commandServer('127.0.0.1'), null)
    assert.equal(commandServer('[::1]'), null)
    assert.equal(commandServer('panel.example.com', true), null)
    assert.equal(tunnelCommand(28443, null), 'ssh -N -L 28443:127.0.0.1:28443 USER@SERVER')
  })
})

describe('polling', () => {
  const idle = { scope: 'all' as const, pending: null }
  test('while a switch waits, and a while after this page asked for one', () => {
    assert.equal(shouldPoll({ ...idle, pending: pending('local'), connection: outside }, 1000, null), true)
    assert.equal(shouldPoll({ ...idle, connection: outside }, 1000, 990), true)
    assert.equal(shouldPoll({ ...idle, connection: outside }, 1100, 990), false)
  })
  test('a tab opened through the tunnel before the switch keeps looking', () => {
    assert.equal(shouldPoll({ ...idle, connection: tunnel }, 1000, null), true)
    assert.equal(shouldPoll({ ...idle, connection: proxied }, 1000, null), false)
    // Local in force: a page from outside could confirm the way back.
    assert.equal(shouldPoll({ scope: 'local', pending: null, connection: outside }, 1000, null), true)
    assert.equal(shouldPoll({ scope: 'local', pending: null, connection: tunnel }, 1000, null), false)
    assert.equal(shouldPoll(null, 1000, null), false)
  })
  test('loopback served later: a specific listen address', () => {
    assert.equal(loopbackLater({ scope: 'all', effective: { addresses: ['203.0.113.5:28443'], localOnly: false, loopback: false } }), true)
    assert.equal(loopbackLater({ scope: 'all', effective: { addresses: ['[::]:28443'], localOnly: false, loopback: true } }), false)
    assert.equal(loopbackLater({ scope: 'all', effective: null }), false)
  })
})

describe('a waiting switch', () => {
  test('a switch to local is confirmed through the tunnel only', () => {
    assert.equal(canConfirm('local', tunnel), true)
    assert.equal(canConfirm('local', outside), false)
    assert.equal(canConfirm('local', proxied), false)
  })
  test('a switch to all is confirmed from another host only', () => {
    assert.equal(canConfirm('all', outside), true)
    assert.equal(canConfirm('all', tunnel), false)
  })
  test('the phase', () => {
    assert.equal(listenPhase({ pending: null, connection: tunnel }, 1000), 'idle')
    assert.equal(listenPhase({ pending: pending('local'), connection: tunnel }, 1000), 'confirm')
    assert.equal(listenPhase({ pending: pending('local'), connection: outside }, 1000), 'waiting')
    assert.equal(listenPhase({ pending: pending('all'), connection: outside }, 1000), 'confirm')
    // Past its time: nothing to confirm any more, it is going back.
    assert.equal(listenPhase({ pending: pending('local', 999), connection: tunnel }, 1000), 'waiting')
  })
  test('the time left', () => {
    assert.equal(secondsLeft(pending('local'), 1000), 120)
    assert.equal(secondsLeft(pending('local'), 2000), 0)
    assert.equal(timeLeftShare(pending('local'), 1060, 120), 50)
    assert.equal(timeLeftShare(pending('local'), 2000, 120), 0)
    assert.equal(timeLeftShare(pending('local'), 1000, 0), 0)
  })
})
