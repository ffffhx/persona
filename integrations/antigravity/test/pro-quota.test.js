import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { proSessions } from '../lib/pro-sessions.js'
import { watchQuotaRequests } from '../lib/pro-quota.js'

function setup(t) {
  const dir = mkdtempSync(join(tmpdir(), 'pro-quota-'))
  const file = name => join(dir, '.persona-pro-' + name)
  writeFileSync(file('slots.json'), '{}')
  const store = proSessions(dir, () => {}, () => {})
  const snapshot = () => JSON.parse(readFileSync(file('runtime.json')))
  const id = randomUUID()
  const start = Date.now()
  const setOwner = token => store.db.prepare('INSERT OR REPLACE INTO quota_owner VALUES (1,?,?)').run(token, process.pid)
  setOwner('first')
  writeFileSync(file('quota-request.json'), JSON.stringify({ id, expires_at: start + 20000 }))
  t.after(() => { store.db.close(); rmSync(dir, { recursive: true, force: true }) })
  const calls = []
  const response = { response: { buckets: ['gemini-5h', 'gemini-weekly'].map(bucketId =>
    ({ bucketId, remainingFraction: 0.5, resetTime: new Date(start + 86400000).toISOString() })) } }
  const listen = (token, options) => {
    let published
    const done = new Promise(resolve => { published = resolve })
    const stop = watchQuotaRequests(dir, store, {
      checkDirectory() {}, currentToken: () => token, prepare: async () => token,
      fetchQuota() { calls.push(token); return response },
      publish(owner, result) { const wrote = store.publish(owner, process.pid, [], 0, result); published(); return wrote },
      log() {}, ...options,
    })
    t.after(stop)
    return { stop, done }
  }
  return { store, snapshot, id, start, setOwner, listen, calls, response }
}

test('a successor settles an abandoned claim without replay and rejects a stale writer', async t => {
  const f = setup(t)
  let entered, release
  const started = new Promise(resolve => { entered = resolve })
  const delayed = new Promise(resolve => { release = resolve })
  const first = f.listen('first', { async fetchQuota() { f.calls.push('first'); entered(); await delayed; return f.response } })
  await started
  first.stop()
  f.setOwner('second')
  await f.listen('second').done
  assert.equal(f.snapshot().quota.error, 'RESULT_UNKNOWN')
  release()
  assert.deepEqual(f.calls, ['first'])
  assert.equal(f.store.transaction(() => f.store.publish('first', undefined, [], 0)), false)
  const committed = f.snapshot().quota
  f.store.transaction(() => f.store.publish('second', process.pid, [], 1))
  assert.deepEqual(f.snapshot().quota, committed)
})

for (const [stage, offset, expected] of [['prepare', 20000, 'TIMEOUT'], ['rpc', 20000, 'TIMEOUT'], ['rpc', 20001, 'TIMEOUT'], ['rpc', 19999, undefined]]) {
  test(stage + ' finishes at +' + offset + ' ms', async t => {
    const f = setup(t)
    let time = f.start
    t.mock.method(Date, 'now', () => time)
    await f.listen('first', {
      async prepare() { if (stage === 'prepare') time += offset; return 'first' },
      async fetchQuota() { f.calls.push('rpc'); time += offset; return f.response },
    }).done
    assert.equal(f.calls.length, stage === 'rpc' ? 1 : 0)
    assert.equal(f.snapshot().quota.error, expected)
    assert.equal(Boolean(f.snapshot().quota.windows), !expected)
  })
}

test('a competing companion with EMFILE cannot settle a healthy owner request', async t => {
  const f = setup(t)
  const unavailable = () => { throw Object.assign(new Error(), { code: 'EMFILE' }) }
  f.listen('loser', { watchDir: unavailable, async prepare() { throw Object.assign(new Error(), { code: 'AGY_OWNER_UNCONFIRMED' }) } })
  await f.listen('first').done
  assert.equal(f.snapshot().quota.windows.length, 2)
  assert.deepEqual(f.calls, ['first'])
})
