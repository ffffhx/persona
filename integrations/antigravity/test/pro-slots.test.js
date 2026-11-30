import { nativeTerminal } from './native-summary-fixture.mjs'
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { proSessions } from '../lib/pro-sessions.js'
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
  f.connect = async (options = {}) => {
    const node = await startFakeNode(t, { hub: false, strict: true, ...options })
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
  assert.equal(db.prepare("SELECT COUNT(*) AS count FROM turns WHERE state='inflight'").get().count, 2)
  db.close()
})

test('the kernel rejects a second companion on the same physical store before native initialization', async t => {
  const f = await setup(t)
  await f.start('first 10', 'first')
  await until('first job exited', () => f.jobs().some(j => j.event === 'end'))
  const otherNode = await startFakeNode(t, { hub: false, strict: true })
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

for (const [label, outcome] of [['已核对，未执行', 'not_executed'], ['已执行', 'executed']]) {
  test(`cold recovery card settles only its turn as ${outcome}, with zero prompt replays`, async t => {
    const f = await setup(t)
    const executed = outcome === 'executed'
    const original = executed ? 'original 500' : 'crash-before-tool'
    const old = await f.start(original, 'initial-key')
    if (executed) {
      await until('old child started', () => f.jobs().length === 1)
      process.kill(f.calls()[0].pid, 'SIGKILL')
      await until('detached job ended', () => f.jobs().length === 2)
      nativeTerminal(f.root, old.slice(8), original)
    } else {
      await until('old ACP disconnected before tool dispatch', () => f.calls().some(c => c.method === 'session/load'))
    }
    await f.runtime.stop()
    await f.connect({ hub: true })
    const ledger = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
    t.after(() => ledger.close())
    const turn = () => ledger.prepare("SELECT * FROM turns WHERE request='initial-key'").get()
    let answer
    f.node.resolve = () => new Promise(resolve => { answer = resolve })
    const card = await until('real question interaction', () => f.node.asked.find(ix => ix.session_id === old))
    assert.deepEqual(f.node.refused, [])
    assert.equal(card.kind, 'question')
    const [question] = card.questions
    assert.deepEqual(question.options.map(o => o.label), ['已核对，未执行', '已执行'])
    assert.equal(turn().state, 'inflight')
    assert.equal(ledger.prepare("SELECT status FROM operations WHERE request='initial-key'").get()?.status, executed ? 'in_progress' : undefined)
    answer({ answers: { [question.question]: label } })
    await until('settlement persisted', () => turn().state === 'settled')
    assert.equal(JSON.parse(turn().evidence).outcome, outcome)
    assert.equal(await f.start(original, 'initial-key'), old)
    await f.send(old, original, 'initial-key')
    assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 1)
    await f.start('new 10', 'fresh-key')
    await f.send(old, 'followup 10', 'followup-key')
    await until('fresh requests complete', () => f.jobs().filter(j => j.event === 'end').length === (executed ? 3 : 2))
    assert.equal(f.jobs().filter(j => j.id === 'original' && j.event === 'begin').length, executed ? 1 : 0)
  })
}

for (const method of ['session.interrupt', 'session.close']) {
  test(`${method} settles only its own confirmed cancellation and drops its queued send`, async t => {
    const f = await setup(t)
    const a = await f.start(method === 'session.close' ? 'cancel-rpc 6000' : 'cancel-me 6000', 'a')
    await f.start('other 2500', 'b')
    await until('both jobs started', () => f.jobs().length === 2)
    const queued = assert.rejects(f.send(a, 'queued 10', 'queued-key'), { code: 'cancelled' })
    await f.node.peer.call(method, { session_id: a })
    const ledger = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
    t.after(() => ledger.close())
    const turns = ledger.prepare('SELECT request,state,evidence FROM turns ORDER BY request').all()
    assert.deepEqual(turns.map(r => [r.request, r.state]), [['a','settled'], ['b','inflight']])
    assert.equal(JSON.parse(turns[0].evidence).outcome, 'cancelled')
    await queued
    await f.start('fresh 10', 'new-key')
    await until('unrelated and new jobs complete', () => f.jobs().filter(j => j.event === 'end').length === 2)
    assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 3)
  })
}

test('a second companion cannot confirm or cancel the first owner’s live turn even with an old timestamp', async t => {
  const f = await setup(t)
  const id = await f.start('still-running 60000', 'live')
  await until('owner started job', () => f.jobs().length === 1)
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'))
  t.after(() => db.close())
  db.exec("UPDATE turns SET created='2000-01-01' WHERE request='live'")
  const peer = await startFakeNode(t, { strict: true })
  const other = createAgyRuntime({ home: f.home, agyBin: join(f.home, 'agy'), socketPath: peer.path, log() {} })
  t.after(() => other.stop())
  await other.start()
  await peer.ready
  await until('second companion listed old row', () => peer.last('runtime.sessions')?.sessions.some(s => s.session_id === id))
  await assert.rejects(peer.peer.call('session.interrupt', { session_id: id }), { code: 'agy_recovery_required' })
  assert.deepEqual(peer.asked, [])
  assert.equal(db.prepare("SELECT state FROM turns WHERE request='live'").get().state, 'inflight')
  await f.node.peer.call('session.interrupt', { session_id: id })
})

test('ledger admission is per session and a stale decision cannot rewrite a live or settled receipt', t => {
  const root = mkdtempSync('/tmp/agy-ledger-')
  writeFileSync(join(root, '.persona-pro-slots.json'), '{}')
  const ledger = proSessions(root, () => {})
  t.after(() => { ledger.db.close(); rmSync(root, { recursive: true, force: true }) })
  const interrupted = { raw: 'old', request: 'same-key', generation: 'old-owner/1' }
  ledger.db.prepare("INSERT INTO turns(raw,request,generation,state) VALUES(?,?,?,'inflight')")
    .run(interrupted.raw, interrupted.request, interrupted.generation)
  const next = ledger.reserve('fresh')
  ledger.begin('fresh', 'same-key', 1)
  assert.equal(ledger.confirm({ raw: 'fresh', request: 'same-key', generation: ledger.epoch + '/1' }, 'executed'), false)
  assert.throws(() => ledger.reserve('old'), { code: 'agy_recovery_required' })
  assert.equal(ledger.confirm({ ...interrupted, generation: 'another-owner/1' }, 'executed'), false)
  assert.equal(ledger.confirm(interrupted, 'not_executed'), true)
  assert.equal(ledger.confirm(interrupted, 'executed'), false)
  assert.deepEqual(ledger.db.prepare('SELECT raw,state FROM turns ORDER BY raw').all().map(r => [r.raw, r.state]),
    [['fresh', 'inflight'], ['old', 'settled']])
  ledger.reserve('old').release()
  ledger.complete('fresh', 'same-key')
  next.release()
})

test('lost terminal receipt after cancel preserves the turn and permits another session', async t => {
  const f = await setup(t)
  const id = await f.start('lose-cancel 800', 'interrupted-cancel')
  await until('job running', () => f.jobs().length === 1)
  await assert.rejects(f.node.peer.call('session.interrupt', { session_id: id }), { code: 'agy_recovery_required' })
  await f.start('independent 10', 'independent')
  await until('both bounded jobs ended', () => f.jobs().filter(j => j.event === 'end').length === 2)
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
  t.after(() => db.close())
  assert.equal(db.prepare("SELECT state FROM turns WHERE request='interrupted-cancel'").get().state, 'inflight')
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 2)
})

test('an expired recovery question gets a new ID across cold start and still requires a choice', async t => {
  const f = await setup(t)
  const id = await f.start('crash-before-tool', 'lost')
  await until('recovery loaded', () => f.calls().some(c => c.method === 'session/load'))
  await f.runtime.stop()
  await f.connect({ hub: true })
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
  t.after(() => db.close())
  const expired = await until('dismissal recorded', () =>
    db.prepare("SELECT attempt FROM turn_review_cards WHERE request='lost'").get()?.attempt && f.node.asked[0])
  assert.equal(db.prepare("SELECT state FROM turns WHERE request='lost'").get().state, 'inflight')
  await f.runtime.stop()
  await f.connect({ hub: true })
  f.node.resolve = ix => ({ answers: { [ix.questions[0].question]: '已核对，未执行' } })
  await until('new card accepted', () => db.prepare("SELECT state FROM turns WHERE request='lost'").get().state === 'settled')
  assert.equal(f.node.asked[0].session_id, id)
  assert.notEqual(f.node.asked[0].id, expired.id)
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 1)
})

test('a card answer rechecks native activity before settling the selected turn', async t => {
  const f = await setup(t)
  const id = await f.start('crash-before-tool', 'stale-card')
  await until('replacement owns the profile', () => f.calls().some(c => c.method === 'session/load'))
  let answer
  f.node.resolve = () => new Promise(resolve => { answer = resolve })
  f.node.setHub(true)
  const card = await until('card issued', () => f.node.asked.find(ix => ix.session_id === id))
  const native = new DatabaseSync(join(f.root, 'conversation_summaries.db'))
  t.after(() => native.close())
  native.prepare("INSERT OR REPLACE INTO conversation_summaries VALUES(?,'CASCADE_RUN_STATUS_RUNNING',1,0,1,'','[]','')").run(id.slice(8))
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
  t.after(() => db.close())
  answer({ answers: { [card.questions[0].question]: '已执行' } })
  await until('old answer discarded', () => db.prepare("SELECT attempt FROM turn_review_cards WHERE request='stale-card'").get()?.attempt)
  assert.equal(db.prepare("SELECT state FROM turns WHERE request='stale-card'").get().state, 'inflight')
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 1)
})

test('dead ACP with a surviving child and missing summary keeps the turn even after human confirmation', async t => {
  const f = await setup(t)
  const id = await f.start('detached 5000', 'detached')
  await until('real child started', () => f.jobs().length === 1)
  process.kill(f.calls()[0].pid, 'SIGKILL')
  f.node.resolve = ix => ({ answers: { [ix.questions[0].question]: '已执行' } })
  f.node.setHub(true)
  await until('rejected click yields a new card', () => f.node.asked.filter(ix => ix.session_id === id).length >= 2)
  assert.equal(f.jobs().length, 1)
  assert.equal(existsSync(join(f.root, 'conversation_summaries.db')), false)
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
  try { assert.equal(db.prepare("SELECT state FROM turns WHERE request='detached'").get().state, 'inflight') } finally { db.close() }
  await f.start('independent 10', 'fresh')
  await until('both bounded children end', () => f.jobs().filter(j => j.event === 'end').length === 2, 10000)
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 2)
})

for (const failure of ['assistant', 'locked', 'different input']) {
  test(`recovery rejects ${failure} and requires a fresh user click after repair`, async t => {
    const f = await setup(t)
    const id = await f.start('crash-before-tool', 'lost')
    const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
    t.after(() => db.close())
    const status = () => db.prepare("SELECT state FROM turns WHERE request='lost'").get().state
    const offers = []
    f.node.resolve = ix => new Promise(resolve => offers.push({ id: ix.id, answer: fields =>
      resolve({ answers: { [ix.questions[0].question]: '已执行' }, ...fields }) }))
    f.node.setHub(true)
    await until('first offer', () => offers.length)
    assert.equal(f.node.asked[0].tool_name, 'agy_turn_review')
    const summary = new DatabaseSync(join(f.root, 'conversation_summaries.db'))
    t.after(() => summary.close())
    if (failure === 'locked') summary.exec('BEGIN EXCLUSIVE')
    if (failure === 'different input') nativeTerminal(f.root, id.slice(8), 'previous request')
    offers[0].answer(failure === 'assistant' ? { answered_by: 'assistant' } : {})
    await until('fresh card after rejected answer', () => offers.length === 2)
    if (failure === 'locked') summary.exec('ROLLBACK')
    if (failure === 'different input') nativeTerminal(f.root, id.slice(8), 'crash-before-tool', true)
    assert.notEqual(offers[1].id, offers[0].id)
    assert.equal(status(), 'inflight')
    offers[1].answer({})
    await until('fresh human answer settles turn', () => status() === 'settled')
    assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 1)
  })
}

test('interrupting native RUNNING without a local reservation never claims settlement', async t => {
  const f = await setup(t)
  const id = await f.start('', 'open')
  nativeTerminal(f.root, id.slice(8), 'external')
  const db = new DatabaseSync(join(f.root, 'conversation_summaries.db'))
  db.exec("UPDATE conversation_summaries SET status='CASCADE_RUN_STATUS_RUNNING',not_fully_idle=1")
  db.close()
  assert.deepEqual(await f.node.peer.call('session.interrupt', { session_id: id }), { ok: true })
})

test('a cold owner publishes the historical bare Pro card only on the unique physical address', async t => {
  const f = await setup(t)
  const raw = '12345678-1234-1234-1234-123456789abc'
  const bare = 'agy-' + raw
  const logs = join(f.root, 'brain', raw, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), '')
  await f.send(bare, 'crash-before-tool', 'historical')
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), { readOnly: true })
  t.after(() => db.close())
  await until('old owner recorded bare address', () => db.prepare('SELECT address FROM sessions WHERE raw=?').get(raw)?.address === bare && existsSync(join(f.root, 'conversation_summaries.db')))
  await f.runtime.stop()
  await f.connect({ hub: true })
  let resolve
  f.node.resolve = () => new Promise(r => { resolve = r })
  const card = await until('original agent receives card', () => f.node.asked.find(ix => ix.session_id === bare))
  assert.equal(f.node.last('runtime.sessions').sessions.filter(row => row.session_id.endsWith(raw)).length, 1)
  const collision = join(f.home, '.gemini', 'antigravity-cli', 'brain', raw, '.system_generated', 'logs')
  mkdirSync(collision, { recursive: true })
  writeFileSync(join(collision, 'transcript.jsonl'), '')
  resolve({ answers: { [card.questions[0].question]: '已执行' } })
  await until('ambiguous address removed from inventory', () => !f.node.last('runtime.sessions').sessions.some(row => row.session_id === bare))
  assert.equal(db.prepare("SELECT state FROM turns WHERE request='historical'").get().state, 'inflight')
})

test('archive receipt fences new sends across a cold restart until the owner processes restore', async t => {
  const f = await setup(t)
  const id = await f.start('archive 10000', 'initial')
  const control = flags => f.node.peer.call('session.interrupt', {session_id: id, ...flags})
  assert.deepEqual(await control({archive:true}), {ok:true, archive_ready:true, settled:true})
  await assert.rejects(f.send(id, 'raced 10', 'raced'), {code:'session_archived'})
  await f.runtime.stop()
  await f.connect()
  await assert.rejects(f.send(id, 'raced 10', 'raced'), {code:'session_archived'})
  assert.deepEqual(await control({archive:true}), {ok:true, archive_ready:true})
  assert.deepEqual(await control({restore_archive:true}), {ok:true, archive_ready:true})
  await f.send(id, 'restored 10', 'raced')
  await until('restored send completed', () => f.jobs().some(j => j.id === 'restored' && j.event === 'end'))
  assert.equal(f.calls().filter(c => c.method === 'session/prompt').length, 2)
})

test('ordinary prompt ok after cancel retains the exact request without terminal evidence', async t => {
  const f = await setup(t)
  const id = await f.start('cancel-no-receipt 6000', 'unconfirmed')
  await until('job started', () => f.jobs().length === 1)
  await assert.rejects(f.node.peer.call('session.interrupt', {session_id: id}), {code:'agy_recovery_required'})
  const db = new DatabaseSync(join(f.root, '.persona-pro-sessions.sqlite'), {readOnly:true})
  try { assert.equal(db.prepare("SELECT state FROM turns WHERE request='unconfirmed'").get().state, 'inflight') } finally { db.close() }
})
