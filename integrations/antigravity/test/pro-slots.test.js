import { randomUUID } from 'node:crypto'
import assert from 'node:assert/strict'
import fs, { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createAgyRuntime } from '../lib/runtime.js'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'

async function setup(t, config = {}) {
  const home = mkdtempSync('/tmp/agy-slots-')
  const root = join(home, '.config/herdr-app/data/antigravity-profiles/pro/home/.gemini/antigravity-cli')
  mkdirSync(root, { recursive: true })
  const set = value => writeFileSync(join(root, '.persona-pro-slots.json'), JSON.stringify(value))
  set(config)
  const fake = fileURLToPath(new URL('./fake-acp-slots.mjs', import.meta.url))
  const bin = join(home, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec "${process.execPath}" "${fake}" "$@"\n`, { mode: 0o700 })
  const read = file => existsSync(join(root, file)) ? readFileSync(join(root, file), 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse) : []
  const f = { root, home, set, calls: () => read('calls'), jobs: () => read('jobs') }
  f.connect = async () => {
    const node = await startFakeNode(t, { hub: false })
    const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: node.path, log() {} })
    await runtime.start()
    await node.ready
    Object.assign(f, { node, runtime })
  }
  await f.connect()
  t.after(async () => { await f.runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  f.start = (prompt, request, launcher = 'agy') => f.node.peer.call('session.start', {
    launcher, cwd: home, prompt, session_id: request,
  }).then(r => r.session.session_id)
  f.send = (id, text, request) => f.node.peer.call('session.send', { session_id: id, text, client_msg_id: request })
  return f
}

test('two Pro tasks run in parallel on the same ACP PID through both launcher names', async t => {
  const f = await setup(t)
  const [a, b] = await Promise.all([f.start('A 1500', 'todo-a'), f.start('B 1400', 'todo-b', 'agy-pro')])
  assert.notEqual(a, b)
  await until('both jobs finish', () => f.jobs().filter(r => r.event === 'end').length === 2, 10000)
  const times = f.jobs()
  const window = Math.max(...times.map(e => e.at)) - Math.min(...times.map(e => e.at))
  const durations = ['A', 'B'].map(id => times.find(e => e.id === id && e.event === 'end').at - times.find(e => e.id === id && e.event === 'begin').at)
  t.diagnostic(`task durations ${durations} ms, common execution window ${window} ms, ACP PID ${f.calls()[0].pid}`)
  assert.ok(window <= 1.2 * Math.max(...durations))
  assert.equal(new Set(f.calls().map(c => c.pid)).size, 1)
  assert.ok(!existsSync(join(f.home, '.config/herdr-app/data/antigravity-profiles/ultra')))
  assert.equal(await f.start('A 1500', 'todo-a'), a)
  assert.equal(f.calls().filter(c => c.method === 'session/new').length, 2)
})

test('ten reservations precede native side effects and a declined request can take a freed slot once', async t => {
  const f = await setup(t)
  await Promise.all(Array.from({ length: 10 }, (_, i) => f.start('job' + i + ' 1500', 'req-' + i)))
  await assert.rejects(f.start('next 5', 'next'), { code: 'agy_profile_busy', data: { capacity: 10, occupied: 10 } })
  await assert.rejects(f.node.peer.call('launchers.check', { cwd: f.home, prompt: 'probe' }), { code: 'agy_profile_busy' })
  assert.equal(f.calls().filter(c => c.method === 'session/new').length, 10)
  f.set({ slots: 1 })
  await until('ten workers have ended', () => f.jobs().filter(j => j.event === 'end').length === 10, 12000)
  await until('a free slot', async () => {
    try { return await f.start('next 5', 'next') } catch (error) { if (error.code !== 'agy_profile_busy') throw error }
  })
  await until('retried job finishes', () => f.jobs().some(j => j.id === 'next' && j.event === 'end'))
  assert.equal(f.calls().filter(c => c.method === 'session/new').length, 11)
})

test('disconnect reloads original sessions, freezes queued input and persists uncertain commands across companion restart', async t => {
  const f = await setup(t, { slots: 2 })
  const [a, b] = await Promise.all([f.start('old-A 900', 'req-a'), f.start('old-B 900', 'req-b')])
  await until('both child jobs started', () => f.jobs().length === 2)
  const waiting = f.send(a, 'queued 5', 'req-c')
  const refused = assert.rejects(waiting, /需确认是否已执行/)
  const pid = f.calls()[0].pid
  process.kill(pid, 'SIGKILL')
  await refused
  await until('original IDs loaded automatically on replacement', () =>
    new Set(f.calls().filter(c => c.pid !== pid && c.method === 'session/load' && c.cwd === f.home).map(c => c.raw)).size === 2, 6000)
  await until('both frozen rows are visible', () => f.node.last('runtime.sessions')?.sessions
    .filter(s => [a,b].includes(s.session_id) && s.status === 'blocked' && s.turn_error === '需确认是否已执行').length === 2)
  await f.runtime.stop()
  await f.connect()
  await assert.rejects(f.send(a, 'old-A 900', 'req-a'), { code: 'agy_recovery_required' })
  const fresh = await f.start('replacement 5', 'another')
  assert.ok(![a, b].includes(fresh))
  await until('new job finishes despite both old rows', () => f.jobs().some(j => j.id === 'replacement' && j.event === 'end'))
  await until('surviving child jobs exit', () => f.jobs().filter(j => j.event === 'end').length === 3)
  assert.deepEqual(f.jobs().filter(j => j.event === 'end').map(j => j.id).sort(), ['old-A','old-B','replacement'])
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 3)
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
  await until('the new turn settles', () => db.prepare("SELECT state FROM turns WHERE request='another'").get()?.state === 'settled')
  assert.deepEqual(db.prepare("SELECT request FROM turns WHERE state='inflight' ORDER BY request").all().map(row => row.request),
    ['req-a', 'req-b'])
  db.close()
})

test('the kernel rejects a second companion on the same physical store before native initialization', async t => {
  const f = await setup(t)
  await f.start('first 10', 'first')
  await until('first job exited', () => f.jobs().some(j => j.event === 'end'))
  const otherNode = await startFakeNode(t, { hub: false })
  const other = createAgyRuntime({ home: f.home, agyBin: join(f.home, 'agy'), socketPath: otherNode.path, log() {} })
  await other.start()
  await otherNode.ready
  t.after(() => other.stop())
  await assert.rejects(otherNode.peer.call('session.start', { cwd: f.home }), /所有权|占用/)
  assert.equal(new Set(f.calls().map(c => c.pid)).size, 1)
  await f.runtime.stop()
  await otherNode.peer.call('session.start', { cwd: f.home })
  assert.equal(new Set(f.calls().map(c => c.pid)).size, 2)
})

test('model changes and prompts serialize in FIFO order within one session', async t => {
  const f = await setup(t, { slots: 1 })
  const id = await f.start('first 400', 'first')
  await until('first starts', () => f.jobs().length === 1)
  const next = f.node.peer.call('session.send', { session_id: id, text: 'second 100', client_msg_id: 'second', model: 'second-model' })
  assert.equal(f.calls().filter(c => c.method === 'session/set_model').length, 0)
  await next
  await until('successor finished', () => f.jobs().length === 4)
  assert.deepEqual(f.jobs().map(j => j.id + ':' + j.event), ['first:begin','first:end','second:begin','second:end'])
  assert.ok(f.calls().find(c => c.method === 'session/set_model').time >= f.jobs()[1].at)
})

test('a missing native session cannot prevent other interrupted sessions from loading', async t => {
  const f = await setup(t)
  const a = await f.start('a 250', 'a')
  const b = await f.start('b 250', 'b')
  await until('both jobs running', () => f.jobs().length === 2)
  writeFileSync(join(f.root, 'reject-' + a.slice(8)), '')
  process.kill(f.calls()[0].pid, 'SIGKILL')
  await until('second session reloaded', () => f.calls().some(c => c.method === 'session/load' && c.raw === b.slice(8)))
  await until('independent recovery phases', () => {
    const rows = f.node.last('runtime.sessions')?.sessions || []
    return rows.find(s => s.session_id === a)?.agy_execution?.recovery === 'reloading' &&
      rows.find(s => s.session_id === b)?.agy_execution?.recovery === 'needs_confirmation'
  })
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 2)
  await until('surviving jobs exit', () => f.jobs().length === 4)
})

test('first turn acceptance and its start receipt are atomic', async t => {
  const f = await setup(t)
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'))
  t.after(() => db.close())
  db.prepare("INSERT INTO starts(request,raw,cwd,generation) VALUES('task','original',?,'owner/1')").run(f.home)
  db.exec("INSERT INTO turns(raw,request,generation,state) VALUES('original','task','owner/2','inflight')")
  assert.equal(db.prepare("SELECT ready FROM starts WHERE request='task'").get().ready, 1)
  await assert.rejects(f.start('no replay 10', 'task'), { code: 'agy_recovery_required' })
  db.exec("UPDATE turns SET state='completed' WHERE request='task'")
  assert.match(await f.start('no replay 10', 'task'), /original$/)
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 0)
})

test('a cold companion enumerates and loads its open idle sessions without sending a prompt', async t => {
  const f = await setup(t)
  const a = await f.start('settled 10', 'one')
  const b = await f.start('', 'two')
  const closed = await f.start('', 'closed')
  const ledger = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
  t.after(() => ledger.close())
  await until('first turn settled', () => ledger.prepare("SELECT state FROM turns WHERE request='one'").get()?.state === 'settled')
  await f.node.peer.call('session.close', { session_id: closed })
  await f.runtime.stop()
  const before = f.calls().length
  await f.connect()
  const loads = () => f.calls().slice(before).filter(call => call.method === 'session/load')
  await until('both original sessions loaded without user input', () => loads().length === 2)
  assert.deepEqual(loads().map(call => 'agy-pro-' + call.raw).sort(), [a, b].sort())
  assert.ok(loads().every(call => call.cwd === f.home))
  await until('both idle UUIDs are published', () => {
    const rows = f.node.last('runtime.sessions')?.sessions || []
    return [a, b].every(id => rows.some(row => row.session_id === id && row.status === 'idle' && row.cwd === f.home))
  })
  assert.equal(f.calls().slice(before).filter(call => call.method === 'session/prompt').length, 0)
  assert.equal(f.node.last('runtime.sessions').sessions.some(row => row.session_id === closed), false)
})

test('the Pro owner samples both quota windows once per reporter round on the session ACP', async t => {
  const f = await setup(t)
  const fixture = join(f.root, 'quota-fixture.json')
  const reset = new Date(Date.now() + 7200_000).toISOString()
  const buckets = [
    { bucketId: '3p-5h', remainingFraction: 0.9, resetTime: reset },
    { bucketId: 'gemini-5h', remainingFraction: 0.41, resetTime: reset },
    { bucketId: 'gemini-weekly', remainingFraction: 0, resetTime: reset },
  ]
  const api = (status, body) => writeFileSync(fixture, JSON.stringify({ status, body }))
  api(200, { response: { groups: [{ buckets }] } })
  const request = join(f.root, '.persona-pro-quota-request.json')
  const send = (id = randomUUID()) => {
    writeFileSync(request, JSON.stringify({ id, expires_at: Date.now() + 20000 }))
    return id
  }
  const snapshot = () => {
    try { return JSON.parse(readFileSync(join(f.root, '.persona-pro-runtime.json'))) } catch { return {} }
  }
  const received = id => until('owner snapshot for the requested round', () => snapshot().quota?.round_id === id)
  const requests = () => f.calls().filter(call => call.path)
  const start = Date.now()
  const first = send()
  await received(first)
  const good = snapshot()
  assert.ok(Date.parse(good.quota.sampled_at) >= start)
  assert.deepEqual(good.quota.windows, [
    { minutes: 300, used_percent: 59, resets_at: reset }, { minutes: 10080, used_percent: 100, resets_at: reset },
  ])
  assert.deepEqual(requests().map(({ path, params }) => ({ path, params })), [{
    path: '/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary', params: { request: {}, forceRefresh: true },
  }])
  send(first)
  await f.start('quota-turn 200', 'quota-turn')
  await until('turn finishes', () => f.jobs().some(job => job.event === 'end'))
  assert.deepEqual(snapshot().quota, good.quota)
  assert.deepEqual([...new Set(f.calls().map(call => call.pid))], [good.pid])
  assert.equal(requests().length, 1)
  for (const [status, body, reason] of [
    [200, { response: { buckets: buckets.slice(1, 2) } }, 'INCOMPLETE_QUOTA'],
    [503, { message: 'private upstream diagnostic' }, 'HTTP_503'],
    [503, undefined, 'HTTP_503'],
  ]) {
    api(status, body)
    await received(send())
    const { quota } = snapshot()
    assert.equal(quota.error, reason)
    assert.ok(quota.attempted_at)
    assert.equal(quota.sampled_at, undefined)
    assert.equal(quota.windows, undefined)
    assert.doesNotMatch(JSON.stringify(quota), /private/)
  }
  assert.equal(requests().length, 4)
  await f.runtime.stop()
  await f.connect()
  await f.start('after-restart 10', 'after-restart')
  assert.equal(requests().length, 4)
  assert.ok(!existsSync(join(f.home, '.config/herdr-app/data/antigravity-profiles/ultra')))
})

test('a Pro store redirected under Ultra is refused before opening the quota ledger', async t => {
  const f = await setup(t)
  const store = join(f.home, '.config/herdr-app/data/antigravity-profiles/ultra/home/alternate-store')
  mkdirSync(store, { recursive: true })
  writeFileSync(join(store, '.persona-pro-slots.json'), '{}')
  assert.throws(() => createAgyRuntime({ home: f.home, agyDir: store, log() {} }), /distinct CLI directories/)
  assert.equal(existsSync(join(store, '.persona-pro-sessions.sqlite')), false)
})


test('EMFILE at watch construction leaves Pro sessions available and reports the sampling fault', async t => {
  const original = fs.watch
  const mocked = t.mock.method(fs, 'watch', (dir, ...args) => {
    if (String(dir).endsWith('antigravity-cli')) throw Object.assign(new Error('fixture'), { code: 'EMFILE' })
    return original(dir, ...args)
  })
  syncBuiltinESMExports()
  t.after(() => { mocked.mock.restore(); syncBuiltinESMExports() })
  const f = await setup(t)
  await f.start('healthy 10', 'first')
  writeFileSync(join(f.root, '.persona-pro-quota-request.json'), JSON.stringify({ id: randomUUID(), expires_at: Date.now() + 20000 }))
  await until('watcher failure is available to the reporter', () =>
    JSON.parse(readFileSync(join(f.root, '.persona-pro-runtime.json'))).quota?.error === 'WATCH_EMFILE')
  assert.equal(f.calls().filter(call => call.path).length, 0)
  await until('healthy session finishes', () => f.jobs().some(job => job.event === 'end'))
})

test('a credential alias fails within Pro and a replaced Pro directory never receives failure writes', async t => {
  const f = await setup(t)
  const ultra = join(f.home, '.config/herdr-app/data/antigravity-profiles/ultra/home/.gemini/antigravity-cli')
  mkdirSync(ultra, { recursive: true })
  writeFileSync(join(ultra, 'test-oauth-token'), '')
  fs.symlinkSync(join(ultra, 'test-oauth-token'), join(f.root, 'test-oauth-token'))
  const request = dir => writeFileSync(join(dir, '.persona-pro-quota-request.json'), JSON.stringify({ id: randomUUID(), expires_at: Date.now() + 20000 }))
  request(f.root)
  await until('protected failure in original Pro store', () => existsSync(join(f.root, '.persona-pro-runtime.json')))
  assert.equal(JSON.parse(readFileSync(join(f.root, '.persona-pro-runtime.json'))).quota.error, 'PROFILE_PROTECTED')
  fs.renameSync(f.root, f.root + '.original')
  fs.symlinkSync(ultra, f.root)
  request(ultra) // fixture puts a marker behind the redirect
  request(f.root + '.original') // wake the watcher bound to the original inode
  await new Promise(resolve => setTimeout(resolve, 600))
  assert.deepEqual(fs.readdirSync(ultra).sort(), ['.persona-pro-quota-request.json', 'test-oauth-token'])
  assert.equal(existsSync(join(f.root + '.original', 'calls')), false)
})

test('Pro may not enroll a descendant of the physical Ultra CLI root', async t => {
  const f = await setup(t)
  const external = join(f.home, 'external-cli')
  const alias = join(f.home, '.config/herdr-app/data/antigravity-profiles/ultra/home/.gemini')
  mkdirSync(alias, { recursive: true })
  mkdirSync(join(external, 'nested'), { recursive: true })
  fs.symlinkSync(external, join(alias, 'antigravity-cli'))
  writeFileSync(join(external, 'nested/.persona-pro-slots.json'), '{}')
  assert.throws(() => createAgyRuntime({ home: f.home, agyDir: join(external, 'nested'), log() {} }), /distinct CLI directories/)
  assert.deepEqual(fs.readdirSync(join(external, 'nested')), ['.persona-pro-slots.json'])
})
