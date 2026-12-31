import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { once } from 'node:events'
import { createServer as tcpServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import * as errors from '../lib/errors.js'
import { discoverModels } from '../lib/models.js'
import { NativeOAuthRecovery } from '../lib/pool.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { quotaFromUsageCli } from '../lib/usage.js'

const NATIVE_SPEC = { id: 'native', authMode: 'oauth', keyMode: false, env: null }

async function closedLoopbackPort() {
  const srv = tcpServer()
  srv.listen(0, '127.0.0.1')
  await once(srv, 'listening')
  const { port } = srv.address()
  await new Promise((resolve) => srv.close(resolve))
  return port
}

async function openLoopbackPort(t) {
  const srv = tcpServer((sock) => sock.end())
  srv.listen(0, '127.0.0.1')
  await once(srv, 'listening')
  t.after(() => new Promise((resolve) => srv.close(resolve)))
  return srv.address().port
}

function inMemoryFixture(t, { spec = NATIVE_SPEC, env = {}, recovery = new NativeOAuthRecovery(), handle } = {}) {
  const calls = []
  const logs = []
  const client = new AgyAcpClient({
    channelSpec: spec,
    authRecovery: recovery,
    env,
    log: (text) => logs.push(String(text)),
  })
  client.ensureStarted = async () => {
    if (client.closed) throw new Error('stopped')
    if (!client.proc) {
      client.proc = { stdin: { writable: true } }
      client.nativeLogs.set(client.proc, { directory: '', file: '', id: '' })
    }
    client.authMethods = [{ id: 'oauth-personal' }]
  }
  client._kill = async () => {}
  client._send = (msg) => {
    const child = client.proc
    calls.push(msg)
    if (msg.id === undefined) return
    const reply = (result = {}) => client._onMessage({ id: msg.id, result }, child)
    const reject = (error) => client._onMessage({ id: msg.id, error }, child)
    queueMicrotask(() => handle({ msg, reply, reject, client, child }))
  }
  t.after(() => client.stop())
  return {
    client,
    calls,
    logs,
    count: (method) => calls.filter((c) => c.method === method).length,
  }
}

test('unattended background usage-window refresh never triggers interactive oauth-personal on cold restart', async (t) => {
  const interval = globalThis.setInterval
  const ticks = []
  t.mock.method(globalThis, 'setInterval', (callback, ms, ...args) => {
    if (ms === 10 * 60_000) ticks.push(callback)
    return interval(callback, ms, ...args)
  })

  const root = mkdtempSync(join(tmpdir(), 'agy-bg-usage-no-popup-'))
  const agyDir = join(root, 'agy')
  mkdirSync(agyDir, { recursive: true })
  const eventsPath = join(root, 'events.jsonl')
  writeFileSync(eventsPath, '')
  const fakeScript = join(root, 'fake-agy.mjs')
  writeFileSync(
    fakeScript,
    `
import { appendFileSync } from 'node:fs'
import { createInterface } from 'node:readline'

const eventsPath = process.argv[2]
const record = (ev) => appendFileSync(eventsPath, JSON.stringify(ev) + '\\n')
const send = (obj) => process.stdout.write(JSON.stringify(obj) + '\\n')

if (process.argv.includes('models')) {
  process.stderr.write('Authentication required\\n')
  process.exit(1)
}

createInterface({ input: process.stdin }).on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  record({ method: msg.method, params: msg.params })
  if (msg.method === 'initialize') {
    send({
      jsonrpc: '2.0',
      id: msg.id,
      result: {
        protocolVersion: 1,
        agentInfo: { name: 'agy', version: '1.6.4' },
        authMethods: [{ id: 'oauth-personal' }],
      },
    })
    return
  }
  if (msg.method === 'session/list') {
    // Unsigned-in default channel: refuses session/list before exposing native HTTP port.
    send({
      jsonrpc: '2.0',
      id: msg.id,
      error: { code: -32000, message: 'Authentication required' },
    })
    return
  }
  if (msg.method === 'authenticate') {
    send({ jsonrpc: '2.0', id: msg.id, result: {} })
    return
  }
  send({ jsonrpc: '2.0', id: msg.id, result: {} })
})
`,
  )
  const bin = join(root, 'fake-agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' '${eventsPath}' "$@"\n`)
  chmodSync(bin, 0o700)

  const node = await startFakeNode(t, { features: ['usage_windows'] })
  const logs = []
  const runtime = createAgyRuntime({
    home: root,
    agyDir,
    agyBin: bin,
    personadBin: '/missing',
    socketPath: node.path,
    env: { HOME: root },
    log: (line) => logs.push(String(line)),
  })
  t.after(async () => {
    await runtime.stop()
    rmSync(root, { recursive: true, force: true })
  })

  runtime.start()
  await node.ready
  await until('idle runtime connected', () => node.last('runtime.sessions'))
  await until('usage timer registered', () => ticks.length === 1)

  const readEvents = () =>
    readFileSync(eventsPath, 'utf8')
      .split('\n')
      .filter(Boolean)
      .map(JSON.parse)

  // Fire the unattended background 10-minute usage-window refresh.
  ticks[0]()
  await until('background quota read failed cleanly', () =>
    logs.some((line) => line.includes('agy usage windows:') && /Authentication required/i.test(line)),
  )

  const events = readEvents()
  assert.ok(events.some((e) => e.method === 'session/list'), 'native port discovery ran session/list')
  assert.equal(
    events.filter((e) => e.method === 'authenticate').length,
    0,
    'background usage-window refresh must never trigger interactive authenticate(oauth-personal)',
  )
  assert.equal(node.last('usage.windows'), undefined)
  // A second immediate tick stays in silent backoff without spawning or authenticating.
  const listCountBefore = events.filter((e) => e.method === 'session/list').length
  ticks[0]()
  await new Promise((resolve) => setTimeout(resolve, 60))
  assert.equal(readEvents().filter((e) => e.method === 'session/list').length, listCountBefore)
  assert.equal(readEvents().filter((e) => e.method === 'authenticate').length, 0)
})

test('transient proxy and network errors never trigger interactive oauth-personal or pause recovery', async (t) => {
  // Case A: error payload itself includes proxyconnect / ECONNREFUSED / context deadline exceeded alongside auth text.
  for (const err of [
    { code: -32000, message: 'Authentication required: proxyconnect tcp: dial tcp 127.0.0.1:1082: connect: connection refused' },
    { code: -32000, message: 'Authentication required', data: { detail: 'context deadline exceeded' } },
    { code: 'ECONNREFUSED', message: 'Authentication required' },
  ]) {
    assert.equal(errors.isTransientTransportError?.(err), true)
    assert.equal(errors.isAuthenticationRequired(err), false)
    const recovery = new NativeOAuthRecovery()
    const f = inMemoryFixture(t, { recovery, handle: ({ reject }) => reject(err) })
    await assert.rejects(f.client.call('session/new', {}))
    assert.equal(f.count('authenticate'), 0, `must not authenticate on transient error: ${JSON.stringify(err)}`)
    assert.equal(recovery.paused, false, 'transient transport error must not pause recovery')
  }

  // Case B: bare Authentication required RPC error accompanied by proxyconnect/ECONNREFUSED on child stderr.
  {
    const recovery = new NativeOAuthRecovery()
    const f = inMemoryFixture(t, {
      recovery,
      handle({ msg, reject, client, child }) {
        if (msg.method === 'session/new') {
          client._observeStderrChunk?.(
            child,
            'Post "https://oauth2.googleapis.com/token": proxyconnect tcp: dial tcp 127.0.0.1:1082: connect: connection refused\n',
          )
          reject({ code: -32000, message: 'Authentication required' })
        }
      },
    })
    await assert.rejects(
      f.client.call('session/new', {}),
      (err) => err.code === 'agy_proxy_unavailable' && err.data?.retryable === true && err.transientTransport === true,
    )
    assert.equal(f.count('authenticate'), 0)
    assert.equal(recovery.paused, false)
  }

  // Case C: loopback proxy in env is down (ECONNREFUSED) when ACP returns bare Authentication required.
  {
    const deadPort = await closedLoopbackPort()
    const recovery = new NativeOAuthRecovery()
    const f = inMemoryFixture(t, {
      recovery,
      env: { HTTPS_PROXY: `http://127.0.0.1:${deadPort}` },
      handle({ msg, reject }) {
        if (msg.method === 'session/new') reject({ code: -32000, message: 'Authentication required' })
      },
    })
    await assert.rejects(
      f.client.call('session/new', {}),
      (err) => err.code === 'agy_proxy_unavailable' && err.data?.retryable === true && err.transientTransport === true,
    )
    assert.equal(f.count('authenticate'), 0, 'unreachable loopback proxy must block interactive authenticate')
    assert.equal(recovery.paused, false, 'unreachable loopback proxy must not pause recovery')
  }
})

test('usage CLI and model discovery classify transient proxy errors without blacklisting or marking signed out', async (t) => {
  // quotaFromUsageCli must not mark proxyconnect / ECONNREFUSED / context deadline exceeded as unsupported (24h blacklist).
  for (const stderr of [
    'Post "https://example.invalid": proxyconnect tcp: dial tcp 127.0.0.1:1082: connect: connection refused\n',
    'error: context deadline exceeded\n',
    'connect ECONNREFUSED 127.0.0.1:1082\n',
  ]) {
    assert.throws(
      () => quotaFromUsageCli({ code: 1, stdout: '', stderr }),
      (err) => err.unsupported === false && err.transientTransport === true,
    )
  }

  // discoverModels fails fast on an unreachable loopback proxy without spawning agy models.
  const dir = mkdtempSync(join(tmpdir(), 'agy-models-proxy-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const marker = join(dir, 'spawned')
  const bin = join(dir, 'agy')
  writeFileSync(bin, `#!/bin/sh\necho ran > '${marker}'\nexit 0\n`)
  chmodSync(bin, 0o700)
  const deadPort = await closedLoopbackPort()
  await assert.rejects(
    discoverModels(bin, { env: { HTTPS_PROXY: `http://127.0.0.1:${deadPort}` } }),
    (err) => err.transientTransport === true && err.authRequired !== true,
  )
  let spawned = false
  try {
    readFileSync(marker, 'utf8')
    spawned = true
  } catch {}
  assert.equal(spawned, false, 'dead loopback proxy must fail fast before spawning agy models')

  // discoverModels with stderr containing both auth text and proxyconnect must not set authRequired.
  const errBin = join(dir, 'agy-err')
  writeFileSync(
    errBin,
    `#!/bin/sh\necho 'Authentication required: proxyconnect tcp: dial tcp 127.0.0.1:1082: connect: connection refused' >&2\nexit 1\n`,
  )
  chmodSync(errBin, 0o700)
  await assert.rejects(
    discoverModels(errBin, { env: { HOME: dir } }),
    (err) => err.transientTransport === true && err.authRequired !== true,
  )
})

test('managed profile agy@ultra stays healthy while default channel background quota fails without login popups', async (t) => {
  const interval = globalThis.setInterval
  const ticks = []
  t.mock.method(globalThis, 'setInterval', (callback, ms, ...args) => {
    if (ms === 10 * 60_000) ticks.push(callback)
    return interval(callback, ms, ...args)
  })

  const root = mkdtempSync(join(tmpdir(), 'agy-ultra-isolated-'))
  const agyDir = join(root, '.gemini', 'antigravity-cli')
  const profileHome = join(root, '.persona', 'agy-profiles', 'ultra', 'home')
  const profileDir = join(profileHome, '.gemini', 'antigravity-cli')
  for (const res of ['brain', 'mcp', 'persona-supervision']) {
    mkdirSync(join(agyDir, res), { recursive: true })
  }
  mkdirSync(profileDir, { recursive: true })
  for (const res of ['brain', 'mcp', 'persona-supervision']) {
    symlinkSync(join(agyDir, res), join(profileDir, res), 'dir')
  }
  writeFileSync(
    join(profileDir, 'antigravity-oauth-token'),
    JSON.stringify({ id_token_email: 'ultra@example.com', refresh_token: 'ultra-refresh-tok' }),
  )

  const trace = join(root, 'trace.jsonl')
  writeFileSync(trace, '')
  const fakeScript = join(root, 'fake-agy.mjs')
  writeFileSync(
    fakeScript,
    `
import { randomUUID } from 'node:crypto'
import { appendFileSync, mkdirSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const trace = process.argv[2]
const profile = process.env.PERSONA_AGY_PROFILE || 'native'
const record = (ev) => appendFileSync(trace, JSON.stringify({ profile, ...ev }) + '\\n')
const send = (obj) => process.stdout.write(JSON.stringify(obj) + '\\n')

if (process.argv.includes('models')) {
  if (profile === 'native') {
    process.stderr.write('Authentication required\\n')
    process.exit(1)
  }
  console.log('ultra-model\\tUltra Model')
  process.exit(0)
}

const logPath = process.argv[process.argv.indexOf('--log-file') + 1]
if (profile !== 'native') {
  const srv = createServer((req, res) => {
    res.end(JSON.stringify({ response: { buckets: [{ bucketId: '3p-5h', window: '18000s', remainingFraction: 0.8, resetTime: '2099-01-01T00:00:00Z' }] } }))
  })
  await new Promise((r) => srv.listen(0, '127.0.0.1', r))
  writeFileSync(logPath, 'Language server listening on random port at ' + srv.address().port + ' for HTTP\\n')
  process.stdin.on('end', () => srv.close(() => process.exit(0)))
}

createInterface({ input: process.stdin }).on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  record({ method: msg.method })
  if (msg.method === 'initialize') {
    send({
      jsonrpc: '2.0',
      id: msg.id,
      result: { protocolVersion: 1, agentInfo: { name: 'agy', version: '1.6.4' }, authMethods: [{ id: 'oauth-personal' }] },
    })
    return
  }
  if (msg.method === 'session/list' && profile === 'native') {
    send({ jsonrpc: '2.0', id: msg.id, error: { code: -32000, message: 'Authentication required' } })
    return
  }
  if (msg.method === 'session/new') {
    const sid = randomUUID()
    send({ jsonrpc: '2.0', id: msg.id, result: { sessionId: sid, models: { currentModelId: 'ultra-model', availableModels: [{ modelId: 'ultra-model', name: 'Ultra Model' }] } } })
    return
  }
  if (msg.method === 'session/prompt') {
    const dir = join(process.env.ANTIGRAVITY_CLI_CONFIG_DIR, 'brain', msg.params.sessionId, '.system_generated', 'logs')
    mkdirSync(dir, { recursive: true })
    writeFileSync(join(dir, 'transcript_full.jsonl'), JSON.stringify({ step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', content: 'ultra ok' }) + '\\n')
    send({ jsonrpc: '2.0', method: 'session/update', params: { sessionId: msg.params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'ultra ok' } } } })
    send({ jsonrpc: '2.0', id: msg.id, result: { stopReason: 'end_turn' } })
    return
  }
  send({ jsonrpc: '2.0', id: msg.id, result: {} })
})
`,
  )
  const bin = join(root, 'fake-agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' '${trace}' "$@"\n`)
  chmodSync(bin, 0o700)

  const node = await startFakeNode(t, { features: ['usage_windows'] })
  const logs = []
  const runtime = createAgyRuntime({
    home: root,
    agyDir,
    agyBin: bin,
    personadBin: '/missing',
    socketPath: node.path,
    env: { HOME: root },
    credentialCheckMs: 0,
    coldStartGateMs: 0,
    log: (line) => logs.push(String(line)),
  })
  t.after(async () => {
    await runtime.stop()
    rmSync(root, { recursive: true, force: true })
  })

  runtime.start()
  await node.ready
  await until('idle runtime connected', () => node.last('runtime.sessions'))
  await until('usage timer registered', () => ticks.length === 1)

  const readTrace = () =>
    readFileSync(trace, 'utf8')
      .split('\n')
      .filter(Boolean)
      .map(JSON.parse)

  // Fire unattended background default-channel usage check.
  ticks[0]()
  await until('default channel quota failed silently', () =>
    logs.some((line) => line.includes('agy usage windows:') && /Authentication required/i.test(line)),
  )
  assert.equal(readTrace().filter((e) => e.method === 'authenticate').length, 0)

  // Managed profile agy@ultra session and availability/quota check work cleanly without interruption.
  const ultraChannel = {
    id: 'agy@ultra',
    auth_mode: 'oauth',
    env: {
      HOME: profileHome,
      ANTIGRAVITY_CLI_CONFIG_DIR: profileDir,
      PERSONA_AGY_PROFILE: 'ultra',
      AGY_CLI_FORCE_FILE_TOKEN_STORAGE: '1',
    },
  }
  const started = await node.peer.call('session.start', { cwd: root, channel: ultraChannel })
  assert.ok(started.session.session_id.startsWith('agy-'))
  const check = await node.peer.call('launchers.check', {
    cwd: root,
    channel: ultraChannel,
    prompt: 'Reply with OK',
    refresh_quota: true,
  })
  assert.equal(check.ok, true)
  assert.equal(check.quota_refreshed, true)
  assert.equal(readTrace().filter((e) => e.method === 'authenticate').length, 0)
})

test('explicit user-initiated session sign-in recovery still succeeds when loopback proxy is reachable', async (t) => {
  const healthyPort = await openLoopbackPort(t)
  let authed = false
  const recovery = new NativeOAuthRecovery()
  const f = inMemoryFixture(t, {
    recovery,
    env: { HTTPS_PROXY: `http://127.0.0.1:${healthyPort}` },
    handle({ msg, reply, reject }) {
      if (msg.method === 'authenticate') {
        assert.deepEqual(msg.params, { methodId: 'oauth-personal' })
        authed = true
        reply()
      } else if (!authed) {
        reject({ code: -32000, message: 'Authentication required' })
      } else {
        reply({ sessionId: 'user-session-ok' })
      }
    },
  })

  const res = await f.client.call('session/new', {})
  assert.equal(res.sessionId, 'user-session-ok')
  assert.equal(f.count('authenticate'), 1, 'explicit user session with healthy proxy still triggers interactive sign-in once')
  assert.equal(recovery.paused, false)
})
