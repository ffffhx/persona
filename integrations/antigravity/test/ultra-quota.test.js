import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import fs, { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createAgyRuntime } from '../lib/runtime.js'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'

async function setupUltra(t, { precreateDir = true } = {}) {
  const home = mkdtempSync('/tmp/agy-ultra-quota-')
  const root = join(home, '.config/herdr-app/data/antigravity-profiles/ultra/home/.gemini/antigravity-cli')
  if (precreateDir) mkdirSync(root, { recursive: true })
  const fake = fileURLToPath(new URL('./fake-acp-slots.mjs', import.meta.url))
  const bin = join(home, 'agy')
  writeFileSync(bin, `#!/bin/sh\nprintf '%s\\n' "$*" >> "${join(home, 'ultra-argv.log')}"\nexec "${process.execPath}" "${fake}" "$@"\n`, { mode: 0o700 })
  const read = file => existsSync(join(root, file)) ? readFileSync(join(root, file), 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse) : []
  const f = {
    home,
    root,
    bin,
    calls: () => read('calls'),
    jobs: () => read('jobs'),
    argvLog: () => existsSync(join(home, 'ultra-argv.log')) ? readFileSync(join(home, 'ultra-argv.log'), 'utf8').trim().split('\n').filter(Boolean) : [],
  }
  f.connect = async () => {
    const node = await startFakeNode(t, { hub: false })
    const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: node.path, log() {} })
    await runtime.start()
    await node.ready
    Object.assign(f, { node, runtime })
  }
  await f.connect()
  t.after(async () => { await f.runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  f.start = (prompt = '', request) => f.node.peer.call('session.start', {
    launcher: 'agy-ultra', cwd: home, prompt, ...(request ? { session_id: request } : {}),
  }).then(r => r.session.session_id)
  f.send = (id, text, request) => f.node.peer.call('session.send', { session_id: id, text, client_msg_id: request })
  return f
}

test('Ultra runs single-instance flock ACP with --process-per-session=false and answers quota RPC without Pro SQLite ledger or gate', async t => {
  const f = await setupUltra(t)
  const fixture = join(f.root, 'quota-fixture.json')
  const reset = new Date(Date.now() + 7200_000).toISOString()
  const buckets = [
    { bucketId: '3p-5h', remainingFraction: 0.9, resetTime: reset },
    { bucketId: 'gemini-5h', remainingFraction: 0.72, resetTime: reset },
    { bucketId: 'gemini-weekly', remainingFraction: 0.85, resetTime: reset },
  ]
  const api = (status, body) => writeFileSync(fixture, JSON.stringify({ status, body }))
  api(200, { response: { groups: [{ buckets }] } })

  // Start an Ultra session so the resident Ultra ACP starts under flock.
  const sessionId = await f.start('ultra-a 120')
  await until('first ultra job ends', () => f.jobs().some(j => j.id === 'ultra-a' && j.event === 'end'))
  assert.ok(f.argvLog().every(line => line.includes('--process-per-session=false')), 'Ultra ACP must launch with --process-per-session=false')
  assert.equal(existsSync(join(f.root, '.persona-agy.lock')), true)
  assert.equal(existsSync(join(f.root, '.persona-pro-sessions.sqlite')), false)
  assert.equal(existsSync(join(f.root, '.persona-pro-slots.json')), false)
  assert.equal(existsSync(join(f.root, '.persona-pro-runtime.json')), false)

  const snapshot = () => {
    try { return JSON.parse(readFileSync(join(f.root, '.persona-ultra-runtime.json'), 'utf8')) } catch { return {} }
  }
  await until('resident Ultra runtime snapshot published', () => Number.isInteger(snapshot().pid))
  const acpPid = snapshot().pid
  assert.deepEqual([...new Set(f.calls().map(c => c.pid))], [acpPid])

  // Kernel flock rejects a second companion on the same physical Ultra store before native initialization.
  const otherNode = await startFakeNode(t, { hub: false })
  const other = createAgyRuntime({ home: f.home, agyBin: f.bin, socketPath: otherNode.path, log() {} })
  await other.start()
  await otherNode.ready
  t.after(() => other.stop())
  await assert.rejects(otherNode.peer.call('session.start', { launcher: 'agy-ultra', cwd: f.home }), /所有权|占用/)
  assert.deepEqual([...new Set(f.calls().map(c => c.pid))], [acpPid])

  // Send a quota request ("递纸条") to Ultra's independent request file.
  const requestFile = join(f.root, '.persona-ultra-quota-request.json')
  const sendRequest = (id = randomUUID()) => {
    writeFileSync(requestFile, JSON.stringify({ id, expires_at: Date.now() + 20_000 }))
    return id
  }
  const received = id => until('Ultra snapshot updated for requested round', () => snapshot().quota?.round_id === id)
  const rpcCalls = () => f.calls().filter(c => c.path)

  const start = Date.now()
  const round1 = sendRequest()
  await received(round1)
  const good = snapshot()
  assert.equal(good.pid, acpPid)
  assert.ok(Date.parse(good.quota.sampled_at) >= start)
  assert.equal(good.last_quota_sampled_at, good.quota.sampled_at)
  assert.deepEqual(good.quota.windows, [
    { minutes: 300, used_percent: 28, resets_at: reset },
    { minutes: 10080, used_percent: 15, resets_at: reset },
  ])
  assert.deepEqual(rpcCalls().map(({ path, params }) => ({ path, params })), [{
    path: '/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary',
    params: { request: {}, forceRefresh: true },
  }])

  // Rewriting the same round_id does not trigger a duplicate RPC.
  sendRequest(round1)
  await f.send(sessionId, 'ultra-b 80', 'msg-b')
  await until('second ultra job ends', () => f.jobs().some(j => j.id === 'ultra-b' && j.event === 'end'))
  assert.deepEqual(snapshot().quota, good.quota)
  assert.equal(rpcCalls().length, 1)
  assert.deepEqual([...new Set(f.calls().map(c => c.pid))], [acpPid])

  // Upstream errors are reported structurally without leaking private error bodies and preserve last_quota_sampled_at.
  for (const [status, body, expected] of [
    [200, { response: { buckets: buckets.slice(1, 2) } }, 'INCOMPLETE_QUOTA'],
    [503, { message: 'secret upstream diagnostic' }, 'HTTP_503'],
  ]) {
    api(status, body)
    await received(sendRequest())
    const snap = snapshot()
    assert.equal(snap.quota.error, expected)
    assert.ok(snap.quota.attempted_at)
    assert.deepEqual(snap.quota.windows, good.quota.windows)
    assert.equal(snap.quota.sampled_at, good.quota.sampled_at)
    assert.equal(snap.last_quota_sampled_at, good.quota.sampled_at)
    assert.doesNotMatch(JSON.stringify(snap.quota), /secret/)
  }
  assert.equal(rpcCalls().length, 3)

  // Still zero Pro ledger files in Ultra, and Pro directory was never touched.
  assert.equal(existsSync(join(f.root, '.persona-pro-sessions.sqlite')), false)
  assert.equal(existsSync(join(f.home, '.config/herdr-app/data/antigravity-profiles/pro')), false)

  // Stopping the first companion releases the flock so the second companion can take over.
  await f.runtime.stop()
  await otherNode.peer.call('session.start', { launcher: 'agy-ultra', cwd: f.home })
  assert.equal(new Set(f.calls().map(c => c.pid)).size, 2)
})

test('Ultra crash does NOT trigger Pro recovery gate or freeze sessions', async t => {
  const f = await setupUltra(t)
  const id = await f.start('before-crash 1200')
  await until('ultra job started', () => f.jobs().some(j => j.id === 'before-crash' && j.event === 'begin'))
  const oldPid = f.calls()[0].pid
  process.kill(oldPid, 'SIGKILL')
  await until('killed Ultra ACP exited', () => {
    try { process.kill(oldPid, 0); return false } catch (err) { return err.code === 'ESRCH' }
  })
  await new Promise(resolve => setTimeout(resolve, 100))

  // Immediately able to start a new session and send a follow-up on the original session without Pro admit() freeze.
  const freshId = await f.start('after-crash 40')
  assert.notEqual(freshId, id)
  await f.send(id, 'resume-after-crash 40')
  await until('post-crash turns finish', () =>
    f.jobs().some(j => j.id === 'after-crash' && j.event === 'end') &&
    f.jobs().some(j => j.id === 'resume-after-crash' && j.event === 'end'), 8000)

  const rows = f.node.last('runtime.sessions')?.sessions || []
  assert.equal(rows.some(r => r.turn_error_code === 'agy_recovery_required'), false)
  assert.equal(existsSync(join(f.root, '.persona-pro-sessions.sqlite')), false)
})

test('Cold Ultra companion without resident ACP does NOT spawn a competing agy process on quota request', async t => {
  const f = await setupUltra(t)
  writeFileSync(join(f.root, '.persona-ultra-quota-request.json'), JSON.stringify({
    id: randomUUID(),
    expires_at: Date.now() + 20_000,
  }))
  await new Promise(resolve => setTimeout(resolve, 650))
  assert.equal(f.calls().length, 0)
  assert.equal(f.argvLog().length, 0)
  assert.equal(existsSync(join(f.root, '.persona-ultra-runtime.json')), false)
  assert.equal(existsSync(join(f.root, '.persona-pro-sessions.sqlite')), false)
})

test('Ultra stays immune to an existing 0-byte .persona-pro-sessions.sqlite file', async t => {
  const f = await setupUltra(t)
  const zeroSqlite = join(f.root, '.persona-pro-sessions.sqlite')
  writeFileSync(zeroSqlite, '')
  const reset = new Date(Date.now() + 7200_000).toISOString()
  writeFileSync(join(f.root, 'quota-fixture.json'), JSON.stringify({
    status: 200,
    body: {
      response: {
        buckets: [
          { bucketId: 'gemini-5h', remainingFraction: 0.9, resetTime: reset },
          { bucketId: 'gemini-weekly', remainingFraction: 0.8, resetTime: reset },
        ],
      },
    },
  }))
  await f.start('immune 40')
  await until('job ends', () => f.jobs().some(j => j.id === 'immune' && j.event === 'end'))
  const id = randomUUID()
  writeFileSync(join(f.root, '.persona-ultra-quota-request.json'), JSON.stringify({ id, expires_at: Date.now() + 20_000 }))
  await until('Ultra quota written despite 0-byte sqlite', () => {
    try { return JSON.parse(readFileSync(join(f.root, '.persona-ultra-runtime.json'), 'utf8')).quota?.round_id === id } catch { return false }
  })
  assert.equal(statSync(zeroSqlite).size, 0, 'Ultra must never open or write to .persona-pro-sessions.sqlite')
})

test('Ultra enforces credential isolation and reports EMFILE watcher fault without breaking sessions', async t => {
  const original = fs.watch
  const mocked = t.mock.method(fs, 'watch', (dir, ...args) => {
    if (String(dir).includes('/ultra/') && String(dir).endsWith('antigravity-cli')) {
      throw Object.assign(new Error('fixture'), { code: 'EMFILE' })
    }
    return original(dir, ...args)
  })
  syncBuiltinESMExports()
  t.after(() => { mocked.mock.restore(); syncBuiltinESMExports() })

  const f = await setupUltra(t)
  await f.start('healthy-emfile 40')
  await until('session finishes despite watcher EMFILE', () => f.jobs().some(j => j.id === 'healthy-emfile' && j.event === 'end'))
  const id = randomUUID()
  writeFileSync(join(f.root, '.persona-ultra-quota-request.json'), JSON.stringify({ id, expires_at: Date.now() + 20_000 }))
  await until('watcher failure reported in Ultra runtime snapshot', () => {
    try { return JSON.parse(readFileSync(join(f.root, '.persona-ultra-runtime.json'), 'utf8')).quota?.error === 'WATCH_EMFILE' } catch { return false }
  })
  assert.equal(f.calls().filter(c => c.path).length, 0)

  // Cross-profile token symlink fails closed with PROFILE_PROTECTED.
  mocked.mock.restore()
  syncBuiltinESMExports()
  const f2 = await setupUltra(t)
  await f2.start('iso 30')
  await until('iso job ends', () => f2.jobs().some(j => j.id === 'iso' && j.event === 'end'))
  const proDir = join(f2.home, '.config/herdr-app/data/antigravity-profiles/pro/home/.gemini/antigravity-cli')
  mkdirSync(proDir, { recursive: true })
  writeFileSync(join(proDir, 'test-oauth-token'), '')
  symlinkSync(join(proDir, 'test-oauth-token'), join(f2.root, 'test-oauth-token'))
  const id2 = randomUUID()
  writeFileSync(join(f2.root, '.persona-ultra-quota-request.json'), JSON.stringify({ id: id2, expires_at: Date.now() + 20_000 }))
  await until('cross-profile token rejected', () => {
    try { return JSON.parse(readFileSync(join(f2.root, '.persona-ultra-runtime.json'), 'utf8')).quota?.round_id === id2 } catch { return false }
  })
  assert.equal(JSON.parse(readFileSync(join(f2.root, '.persona-ultra-runtime.json'), 'utf8')).quota.error, 'PROFILE_PROTECTED')
  assert.equal(f2.calls().filter(c => c.path).length, 0)
})

test('P1-2 regression: resident Ultra ACP never spawns unlocked agy models on refresh or unknownModel', async t => {
  const home = mkdtempSync('/tmp/agy-ultra-models-guard-')
  const root = join(home, '.config/herdr-app/data/antigravity-profiles/ultra/home/.gemini/antigravity-cli')
  mkdirSync(root, { recursive: true })
  const modelsLog = join(home, 'models-spawns.log')
  const acpCalls = join(root, 'acp-calls.jsonl')
  const fakeScript = join(home, 'fake-ultra.mjs')
  writeFileSync(fakeScript, `
import { appendFileSync } from 'node:fs'
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) {
  appendFileSync(${JSON.stringify(modelsLog)}, process.pid + '\\n')
  console.log('missing-model\\tMissing Model')
  console.log('ultra-v1\\tUltra v1')
  process.exit(0)
}
const id = '11111111-2222-3333-4444-555555555555'
const reply = (reqId, payload) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: reqId, ...payload }) + '\\n')
createInterface({ input: process.stdin }).on('line', line => {
  const req = JSON.parse(line)
  if (!req.method) return
  appendFileSync(${JSON.stringify(acpCalls)}, JSON.stringify({ pid: process.pid, method: req.method, params: req.params }) + '\\n')
  if (req.method === 'initialize') return reply(req.id, { result: { protocolVersion: 1, agentCapabilities: { loadSession: true } } })
  if (req.method === 'session/new' || req.method === 'session/load') {
    return reply(req.id, { result: { sessionId: id, models: { availableModels: [{ modelId: 'ultra-v1', name: 'Ultra v1' }], currentModelId: 'ultra-v1' } } })
  }
  if (req.method === 'session/set_model' && req.params.modelId === 'missing-model') {
    return reply(req.id, { error: { code: -32602, message: 'unknown model: missing-model' } })
  }
  if (req.id !== undefined) reply(req.id, { result: {} })
})
`)
  const bin = join(home, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec "${process.execPath}" "${fakeScript}" "$@"\n`, { mode: 0o700 })
  const node = await startFakeNode(t, { hub: false })
  const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: node.path, log() {} })
  await runtime.start()
  await node.ready
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })

  // Start resident Ultra ACP; its session/new populates catalog with ultra-v1.
  const { session } = await node.peer.call('session.start', { launcher: 'agy-ultra', cwd: home })
  const readCalls = () => readFileSync(acpCalls, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const initialPid = readCalls()[0].pid

  // 1) models({ launcher: 'agy-ultra', refresh: true }) must return resident catalog with 0 `agy models` spawns.
  const catalog = await node.peer.call('launchers.models', { launcher: 'agy-ultra', refresh: true })
  assert.deepEqual(catalog.models.map(m => m.id), ['ultra-v1'])
  assert.equal(existsSync(modelsLog), false, 'must NOT spawn unlocked `agy models` while resident Ultra ACP holds flock')

  // 2) unknown model error must NOT trigger recycleForModel (`agy models` spawn or ACP replacement).
  await assert.rejects(
    node.peer.call('session.modes', { session_id: session.session_id, model: 'missing-model' }),
    /unknown model/i,
  )
  assert.equal(existsSync(modelsLog), false, 'unknownModel on resident Ultra must NOT spawn `agy models`')
  assert.deepEqual([...new Set(readCalls().map(c => c.pid))], [initialPid], 'resident Ultra ACP must NOT be recycled')
})

test('P2-1 regression: watchUltraQuotaRequests guard aborts before nativeRequest if ACP owner dies during lease wait', async t => {
  const { watchUltraQuotaRequests } = await import('../lib/pro-quota.js')
  const dir = mkdtempSync('/tmp/agy-ultra-p2-1-')
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  let liveOwner = { pid: 12345, token: 'tok-1' }
  let nativeCalls = 0
  let releaseLease
  const leaseWait = new Promise(resolve => { releaseLease = resolve })
  let enteredFetch
  const fetchEntered = new Promise(resolve => { enteredFetch = resolve })

  const watcher = watchUltraQuotaRequests(dir, {
    checkDirectory() {},
    isReady: () => Boolean(liveOwner),
    currentOwner: () => liveOwner,
    async prepare() { return liveOwner },
    async fetchQuota(guard) {
      enteredFetch()
      await leaseWait
      // Mirrors runtime.js withAcp callback: synchronous guard() before acp.nativeRequest()
      guard()
      nativeCalls += 1
      return { response: { buckets: [] } }
    },
    publish() { return true },
    log() {},
  })
  t.after(() => watcher.stop())

  writeFileSync(join(dir, '.persona-ultra-quota-request.json'), JSON.stringify({
    id: randomUUID(),
    expires_at: Date.now() + 20_000,
  }))
  watcher.observe()
  await fetchEntered
  // Simulate Ultra ACP dying while fetchQuota waited for recycling/lease.
  liveOwner = null
  releaseLease()
  await new Promise(resolve => setTimeout(resolve, 100))
  assert.equal(nativeCalls, 0, 'guard() inside withAcp must abort before calling nativeRequest/ensureStarted')
})

test('Fix #2 regression: Ultra timeout and RPC errors preserve prior 5h/7d windows and sampled_at in .persona-ultra-runtime.json', async t => {
  const f = await setupUltra(t)
  const reset = new Date(Date.now() + 7200_000).toISOString()
  writeFileSync(join(f.root, 'quota-fixture.json'), JSON.stringify({
    status: 200,
    body: {
      response: {
        buckets: [
          { bucketId: 'gemini-5h', remainingFraction: 0.72, resetTime: reset },
          { bucketId: 'gemini-weekly', remainingFraction: 0.85, resetTime: reset },
        ],
      },
    },
  }))
  await f.start('win-keep 40')
  await until('job finishes', () => f.jobs().some(j => j.id === 'win-keep' && j.event === 'end'))
  const snapshot = () => {
    try { return JSON.parse(readFileSync(join(f.root, '.persona-ultra-runtime.json'), 'utf8')) } catch { return {} }
  }
  const reqFile = join(f.root, '.persona-ultra-quota-request.json')
  const round1 = randomUUID()
  writeFileSync(reqFile, JSON.stringify({ id: round1, expires_at: Date.now() + 20_000 }))
  await until('round 1 succeeds', () => snapshot().quota?.round_id === round1)
  const good = snapshot()
  assert.equal(good.quota.windows.length, 2)

  // Round 2: timeout must preserve prior 5h/7d windows and sampled_at.
  const round2 = randomUUID()
  writeFileSync(reqFile, JSON.stringify({ id: round2, status: 'timeout', expires_at: Date.now() - 1000 }))
  await until('round 2 timeout recorded', () => snapshot().quota?.round_id === round2)
  const afterTimeout = snapshot()
  assert.equal(afterTimeout.quota.error, 'TIMEOUT')
  assert.deepEqual(afterTimeout.quota.windows, good.quota.windows)
  assert.equal(afterTimeout.quota.sampled_at, good.quota.sampled_at)
  assert.equal(afterTimeout.last_quota_sampled_at, good.quota.sampled_at)

  // Round 3: subsequent HTTP_503 must STILL preserve prior 5h/7d windows and sampled_at.
  writeFileSync(join(f.root, 'quota-fixture.json'), JSON.stringify({ status: 503, body: { message: 'boom' } }))
  const round3 = randomUUID()
  writeFileSync(reqFile, JSON.stringify({ id: round3, expires_at: Date.now() + 20_000 }))
  await until('round 3 error recorded', () => snapshot().quota?.round_id === round3)
  const afterError = snapshot()
  assert.equal(afterError.quota.error, 'HTTP_503')
  assert.deepEqual(afterError.quota.windows, good.quota.windows)
  assert.equal(afterError.quota.sampled_at, good.quota.sampled_at)
})

test('Fix #3 regression: cross-companion Ultra flock blocks unlocked agy models in a second companion', async t => {
  const home = mkdtempSync('/tmp/agy-ultra-cross-lock-')
  const root = join(home, '.config/herdr-app/data/antigravity-profiles/ultra/home/.gemini/antigravity-cli')
  mkdirSync(root, { recursive: true })
  const modelsLog = join(home, 'models-spawns.log')
  const fakeScript = join(home, 'fake-ultra.mjs')
  writeFileSync(fakeScript, `
import { appendFileSync } from 'node:fs'
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) {
  appendFileSync(${JSON.stringify(modelsLog)}, process.pid + '\\n')
  console.log('ultra-v1\\tUltra v1')
  process.exit(0)
}
const id = '11111111-2222-3333-4444-555555555555'
const reply = (reqId, result) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: reqId, result }) + '\\n')
createInterface({ input: process.stdin }).on('line', line => {
  const req = JSON.parse(line)
  if (!req.method) return
  if (req.method === 'initialize') return reply(req.id, { protocolVersion: 1, agentCapabilities: { loadSession: true } })
  if (req.method === 'session/new' || req.method === 'session/load') {
    return reply(req.id, { sessionId: id, models: { availableModels: [{ modelId: 'ultra-v1', name: 'Ultra v1' }], currentModelId: 'ultra-v1' } })
  }
  if (req.id !== undefined) reply(req.id, {})
})
`)
  const bin = join(home, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec "${process.execPath}" "${fakeScript}" "$@"\n`, { mode: 0o700 })

  const nodeA = await startFakeNode(t, { hub: false })
  const rtA = createAgyRuntime({ home, agyBin: bin, socketPath: nodeA.path, log() {} })
  await rtA.start()
  await nodeA.ready

  const nodeB = await startFakeNode(t, { hub: false })
  const rtB = createAgyRuntime({ home, agyBin: bin, socketPath: nodeB.path, log() {} })
  await rtB.start()
  await nodeB.ready
  t.after(async () => {
    await Promise.allSettled([rtA.stop(), rtB.stop()])
    rmSync(home, { recursive: true, force: true })
  })

  // Companion A starts Ultra ACP and holds .persona-agy.lock; Companion B has no in-memory ACP handle.
  await nodeA.peer.call('session.start', { launcher: 'agy-ultra', cwd: home })
  const resWhileLocked = await nodeB.peer.call('launchers.models', { launcher: 'agy-ultra', refresh: true })
  assert.deepEqual(resWhileLocked.models, [])
  assert.equal(existsSync(modelsLog), false, 'Companion B must NOT spawn unlocked `agy models` while Companion A holds .persona-agy.lock')

  // Once Companion A releases .persona-agy.lock, Companion B may discover models normally.
  await rtA.stop()
  const resAfterRelease = await nodeB.peer.call('launchers.models', { launcher: 'agy-ultra', refresh: true })
  assert.deepEqual(resAfterRelease.models.map(m => m.id), ['ultra-v1'])
  assert.equal(existsSync(modelsLog), true)
})
