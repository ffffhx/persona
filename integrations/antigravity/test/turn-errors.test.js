import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { nativeErrorStep, streamedErrorInfo } from '../lib/errors.js'
import { stepsToItems } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-pro-${RAW}`
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))
const AT = '2026-01-02T12:00:00Z'
const RESET = '2026-01-03T18:00:00Z'
const MESSAGE = 'Individual quota reached. Resets in 30h.'
const input = { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: 'Check the result.' }
const error = {
  type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', metadata: { createdAt: AT },
  errorMessage: { error: {
    userErrorMessage: MESSAGE, errorCode: 429,
    details: JSON.stringify({ error: { details: [{ reason: 'QUOTA_EXHAUSTED', metadata: { quotaResetTimeStamp: RESET } }] } }),
  } },
}

test('native errors preserve structured subscription limits and their actual timestamp', () => {
  const step = nativeErrorStep(error, 1)
  const parsed = stepsToItems([input, step])
  assert.equal(parsed.lastText, '')
  assert.deepEqual(parsed.turnError, {
    turn_error: MESSAGE, turn_error_kind: 'usage_limit', turn_error_resets_at: '2026-01-03T18:00:00.000Z',
    turn_error_code: 'rate_limited', turn_error_after_work: false,
  })
  assert.equal(parsed.items.at(-1).role, 'assistant')
  assert.equal(parsed.items.at(-1).kind, 'text')
  assert.equal(parsed.items.at(-1).text, `API Error: ${MESSAGE}`)
  const existing = stepsToItems([{ ...step, content: 'API Error: 503 unavailable' }])
  assert.equal(existing.items[0].text, 'API Error: 503 unavailable')
  const work = { step_index: 1, type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'run_command' }] }
  assert.equal(stepsToItems([input, work, { ...step, step_index: 2 }]).turnError.turn_error_after_work, true)
  assert.equal(stepsToItems([input, step, { ...input, step_index: 2 }]).turnError, undefined)
})

test('ordinary rate limits and malformed metadata keep their native error without inventing a reset', () => {
  for (const details of [undefined, 'invalid JSON', JSON.stringify({ error: { details: {} } }),
    JSON.stringify({ error: { details: [{ reason: 'QUOTA_EXHAUSTED', metadata: { quotaResetTimeStamp: 'invalid' } }] } })]) {
    const step = nativeErrorStep({ ...error, errorMessage: { error: { userErrorMessage: 'Too many requests', errorCode: 429, details } } }, 0)
    assert.deepEqual(step.turn_error, { turn_error: 'Too many requests', turn_error_code: 'rate_limited' })
  }
  assert.equal(nativeErrorStep({ type: 'CORTEX_STEP_TYPE_USER_INPUT' }, 0), null)
  assert.equal(nativeErrorStep({ type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE' }, 0), null)
  assert.equal(nativeErrorStep({ ...error, status: 'CORTEX_STEP_STATUS_CANCELLED' }, 0), null)
})

test('a bare generic 400 is a transient upstream_invalid_argument and nothing else is', () => {
  const INVALID_MEDIA_TEXT = 'INVALID_ARGUMENT (code 400): Request contains an invalid argument.'
  const TRANSIENT_401 = 'UNAUTHENTICATED (code 401): Request had invalid authentication credentials.'
  const invalidMedia = {
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE', metadata: { createdAt: AT },
    errorMessage: { error: {
      userErrorMessage: 'Agent execution terminated due to error.',
      modelErrorMessage: INVALID_MEDIA_TEXT,
      shortError: INVALID_MEDIA_TEXT,
      errorCode: 400,
      details: JSON.stringify({ error: { code: 400, message: 'Request contains an invalid argument.', details: [{ reason: 'INVALID_MEDIA' }] } }),
    } },
  }
  const bare = (err, recover) => nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE', metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: 'Agent execution terminated due to error.', modelErrorMessage: INVALID_MEDIA_TEXT,
      shortError: INVALID_MEDIA_TEXT, errorCode: 400, ...err } },
  }, 4, recover)?.turn_error
  const transient = { turn_error: INVALID_MEDIA_TEXT, turn_error_kind: 'transient', turn_error_code: 'upstream_invalid_argument' }
  const realDetails = JSON.stringify({ error: { code: 400, message: 'Request contains an invalid argument.', status: 'INVALID_ARGUMENT' } })
  assert.deepEqual(bare({ details: realDetails }), transient)
  assert.deepEqual(bare({}), transient)
  assert.deepEqual(bare({ details: JSON.stringify({ error: { code: 400, status: 'INVALID_ARGUMENT', details: [] } }) }), transient)
  assert.deepEqual(bare({ details: JSON.stringify({ error: { code: 400, details: [{ '@type': 'type.googleapis.com/google.rpc.BadRequest', fieldViolations: [] }] } }) }), transient)
  assert.deepEqual(bare({ userErrorMessage: undefined, modelErrorMessage: undefined, shortError: 'Request contains an invalid argument.' }),
    { ...transient, turn_error: 'Request contains an invalid argument.' })
  assert.deepEqual(bare({ details: realDetails }, { recover: true, tools: ['run_command', 'call_mcp_tool'] }),
    { ...transient, turn_error: `${INVALID_MEDIA_TEXT} (not run: run_command, call_mcp_tool)` })
  assert.deepEqual(bare({}, { recover: true, tools: [] }), transient)
  assert.deepEqual(bare({}, { tools: ['run_command'] }), transient)
  assert.deepEqual(streamedErrorInfo(`\n⚠ ${INVALID_MEDIA_TEXT}\n`), transient)

  const user = (text) => ({ turn_error: text, turn_error_kind: 'user' })
  for (const details of [
    [{ reason: 'INVALID_MEDIA' }],
    [{ '@type': 'type.googleapis.com/google.rpc.BadRequest', fieldViolations: [{ field: 'contents[3]', description: 'bad' }] }],
    [{ fieldViolations: {} }],
    ['not an object'],
  ]) {
    const got = bare({ details: JSON.stringify({ error: { code: 400, message: 'Request contains an invalid argument.', details } }) })
    assert.equal(got.turn_error_code, undefined, JSON.stringify(details))
    assert.equal(got.turn_error_kind, 'user', JSON.stringify(details))
  }
  assert.deepEqual(bare({ details: JSON.stringify({ error: { code: 400, message: 'The input token count exceeds the maximum.' } }) }),
    user(INVALID_MEDIA_TEXT))
  for (const text of [
    'INVALID_ARGUMENT (code 400): Request contains an invalid argument. The input token count exceeds the maximum number of tokens allowed.',
    'INVALID_ARGUMENT (code 400): Unable to process input image.',
    'INVALID_ARGUMENT (code 400): Request contains an invalid argument: context window exceeded.',
    'FAILED_PRECONDITION (code 400): Request contains an invalid argument.',
    'INVALID_ARGUMENT (code 400): API key not valid. Please pass a valid API key.',
    'INVALID_ARGUMENT (code 400): Request was cancelled by the user.',
  ]) {
    assert.deepEqual(bare({ shortError: text, modelErrorMessage: text }), user(text), text)
    assert.equal(streamedErrorInfo(`⚠ ${text}`)?.turn_error_code, undefined, text)
  }
  assert.deepEqual(bare({ errorCode: 401, shortError: TRANSIENT_401, modelErrorMessage: TRANSIENT_401 }), { turn_error: TRANSIENT_401 })
  assert.deepEqual(bare({ errorCode: 403 }), user(INVALID_MEDIA_TEXT))
  assert.deepEqual(bare({ errorCode: 429 }), { turn_error: INVALID_MEDIA_TEXT, turn_error_code: 'rate_limited' })
  assert.deepEqual(bare({ errorCode: 500 }), { turn_error: INVALID_MEDIA_TEXT })
  assert.equal(streamedErrorInfo('⚠ INVALID_ARGUMENT (code 403): Request contains an invalid argument.')?.turn_error_code, undefined)
  const quota = JSON.stringify({ error: { details: [{ reason: 'QUOTA_EXHAUSTED', metadata: { quotaResetTimeStamp: RESET } }] } })
  assert.equal(bare({ details: quota }).turn_error_kind, 'usage_limit')
  assert.equal(nativeErrorStep({ ...invalidMedia, status: 'CORTEX_STEP_STATUS_CANCELLED',
    errorMessage: { error: { shortError: INVALID_MEDIA_TEXT, errorCode: 400 } } }, 0), null)
  assert.deepEqual(nativeErrorStep(invalidMedia, 3).turn_error, { turn_error: `${INVALID_MEDIA_TEXT} (INVALID_MEDIA)`, turn_error_kind: 'user' })
})

async function fixture(t, options = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-turn-error-'))
  const sessionId = options.ultra ? `agy-ultra-${RAW}` : SESSION
  const config = options.ultra
    ? join(home, '.config/herdr-app/data/antigravity-profiles/ultra/home/.gemini/antigravity-cli')
    : join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  const transcript = join(logs, 'transcript_full.jsonl')
  const write = (steps) => writeFileSync(transcript, steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
  write([input])
  writeFileSync(join(home, 'calls.jsonl'), '')
  const nativeFile = join(home, 'trajectory.json')
  const snapshot = {
    lazyService: true,
    status: 'CASCADE_RUN_STATUS_IDLE',
    trajectory: { cascadeId: RAW, steps: [
      { type: 'CORTEX_STEP_TYPE_USER_INPUT', metadata: { source: 'CORTEX_STEP_SOURCE_USER_EXPLICIT' }, userInput: { items: [{ text: input.content }] } },
      ...Array.from({ length: options.padding || 0 }, () => ({ type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE' })),
      ...(options.rpcError ? [] : [error]),
    ] },
    promptError: options.rpcError,
  }
  writeFileSync(nativeFile, JSON.stringify(snapshot))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', snapshot.trajectory.steps.length, 'Error example', JSON.stringify([`file://${home}`]), new Date().toISOString())
  const state = (count, status = 'CASCADE_RUN_STATUS_IDLE') => db.prepare('UPDATE conversation_summaries SET status = ?, step_count = ?, last_modified_time = ? WHERE conversation_id = ?').run(status, count, new Date().toISOString(), RAW)
  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)
  const node = await startFakeNode(t)
  const runtimeOptions = { home, agyDir: options.ultra ? undefined : config, agyBin: binary, socketPath: node.path, log: () => {} }
  let runtime = createAgyRuntime(runtimeOptions)
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === sessionId)
  await until('session listed', row)
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const items = () => node.peer.call('session.items', { session_id: sessionId })
  const refresh = async () => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: sessionId, title: 'Refreshed' })
    await until('inventory refreshed', () => node.all('runtime.sessions').length > before)
  }
  const restart = async () => {
    await runtime.stop()
    const before = node.all('runtime.sessions').length
    runtime = createAgyRuntime(runtimeOptions)
    runtime.start()
    await until('restarted inventory', () => node.all('runtime.sessions').length > before)
  }
  return { node, row, calls, items, write, state, refresh, restart, transcript, nativeFile }
}

test('runtime recovers an omitted native error through a cached bounded tail without resuming the session', async (t) => {
  const { row, calls, items, refresh, restart, transcript } = await fixture(t)
  const original = readFileSync(transcript)
  const page = await items()
  assert.match(page.history, /:full:api-errors(?:$|:)/)
  assert.equal(page.to_seq, 2)
  assert.equal(page.items.at(-1).text, `API Error: ${MESSAGE}`)
  await until('quota fields published', () => row()?.turn_error_kind === 'usage_limit')
  assert.equal(row().turn_error_resets_at, '2026-01-03T18:00:00.000Z')
  await Promise.all([items(), items(), items()])
  await refresh()
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 1)
  assert.deepEqual(calls().find((call) => call.method === 'GetCascadeTrajectorySteps').params, { cascadeId: RAW, stepOffset: 1, disableRehydration: true })
  assert.equal(calls().filter((call) => call.method === 'session/list').length, 1)
  assert.equal(calls().some((call) => ['session/resume', 'session/prompt'].includes(call.method)), false)
  assert.deepEqual(readFileSync(transcript), original)
  await restart()
  assert.equal((await items()).items.at(-1).text, `API Error: ${MESSAGE}`)
  await until('quota recovered after restart', () => row()?.turn_error === MESSAGE)
})

test('new user input and successful response clear the old native failure', async (t) => {
  const { row, items, write, state, refresh } = await fixture(t)
  await items()
  await until('initial error', () => row()?.turn_error === MESSAGE)
  write([input, { ...input, step_index: 2, created_at: '2026-01-02T12:01:00Z', content: 'Continue.' },
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-01-02T12:01:01Z', content: 'Finished.' }])
  state(4)
  await refresh()
  assert.equal(row().turn_error, undefined)
  assert.equal(row().last_text, 'Finished.')
  assert.equal((await items()).items.some((item) => item.kind === 'notice'), false)
})

test('native recovery reads only the final eight steps of a large export gap', async (t) => {
  const { calls, items } = await fixture(t, { padding: 20 })
  const page = await items()
  assert.equal(page.to_seq, 22)
  assert.equal(page.items.at(-1).text, `API Error: ${MESSAGE}`)
  assert.equal(calls().find((call) => call.method === 'GetCascadeTrajectorySteps').params.stepOffset, 14)
})

test('rewinding a failed turn removes its recovered error', async (t) => {
  const { node, row, items } = await fixture(t)
  await items()
  await until('initial error', () => row()?.turn_error === MESSAGE)
  await node.peer.call('session.rewind', { session_id: SESSION, prompt: input.content, occurrence: 1, prompts_after: 0, restore: 'conversation' })
  assert.deepEqual((await items()).items, [])
  await until('rewound inventory', () => row()?.turn_error === undefined)
})

test('a rejected ACP prompt publishes its failure through the normal session row', async (t) => {
  const { node, row, write, state, refresh } = await fixture(t, { rpcError: 'Upstream connection closed' })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.' })
  await until('RPC failure published', () => row()?.turn_error === 'Upstream connection closed')
  assert.notEqual(row().status, 'working')
  write([input, { ...input, step_index: 1, created_at: '2026-01-02T12:01:00Z', content: 'Another request.' }])
  state(2)
  await refresh()
  assert.equal(row().turn_error, undefined)
})

for (const ultra of [false, true]) test(`agy-${ultra ? 'ultra' : 'pro'} live retries stay out of the transcript until terminal failure`, async (t) => {
  const sessionId = ultra ? `agy-ultra-${RAW}` : SESSION
  const { node, row, items, write, state, refresh } = await fixture(t, { ultra, rpcError: 'unused' })
  const a1 = { step_index: 1, source: 'SYSTEM', type: 'ERROR_MESSAGE', status: 'DONE', created_at: '2026-01-02T12:00:05Z', error: 'API error (attempt 1): request failed: write: broken pipe' }
  const a2 = { step_index: 2, source: 'SYSTEM', type: 'ERROR_MESSAGE', status: 'DONE', created_at: '2026-01-02T12:00:10Z', error: 'API error (attempt 2): request failed: write: broken pipe' }
  const ok = { step_index: 3, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-01-02T12:00:15Z', content: 'Recovered cleanly.' }

  await node.peer.call('session.watch', { session_id: sessionId, watching: true })
  const pushesBefore = node.all('session.items').length

  // Turn is running and hits two transient retries: no error items are pushed and to_seq does not advance.
  state(3, 'CASCADE_RUN_STATUS_RUNNING')
  write([input, a1, a2])
  await refresh()
  assert.equal(row().status, 'working')
  assert.equal(row().turn_error, undefined)
  const during = await items()
  assert.equal(during.to_seq, 1)
  assert.deepEqual(during.items.map((it) => it.text), [input.content])
  assert.equal(node.all('session.items').length, pushesBefore)

  await until('live retry', () => node.all('session.live').at(-1)?.live?.retry_attempt === 2)
  const retry = node.all('session.live').at(-1)
  assert.equal(retry.session_id, sessionId)
  assert.equal(retry.live.retry_error, 'network')
  assert.equal(retry.live.retry_max, undefined)
  assert.ok(!JSON.stringify(retry).includes('broken pipe'))

  // Recovery appends only the planner response with no history rewrite.
  write([input, a1, a2, ok])
  state(4, 'CASCADE_RUN_STATUS_IDLE')
  await until('recovered reply pushed', () => node.all('session.items').length > pushesBefore)
  assert.equal(node.all('session.live').at(-1).live, null)
  const recPush = node.all('session.items').at(-1)
  assert.equal(recPush.from_seq, 1)
  assert.equal(recPush.to_seq, 4)
  assert.deepEqual(recPush.items.map((it) => it.text), ['Recovered cleanly.'])

  // Next turn fails terminally after two retries: stays silent while running, then emits only attempt 2 once idle.
  const u2 = { step_index: 4, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: '2026-01-02T12:01:00Z', content: 'Second turn.' }
  const b1 = { step_index: 5, source: 'SYSTEM', type: 'ERROR_MESSAGE', status: 'DONE', created_at: '2026-01-02T12:01:05Z', error: 'API error (attempt 1): request failed: EOF' }
  const b2 = { step_index: 6, source: 'SYSTEM', type: 'ERROR_MESSAGE', status: 'DONE', created_at: '2026-01-02T12:01:10Z', error: 'API error (attempt 2): request failed: EOF' }
  state(7, 'CASCADE_RUN_STATUS_RUNNING')
  write([input, a1, a2, ok, u2, b1, b2])
  await until('second user input pushed', () => node.all('session.items').at(-1)?.to_seq === 5)
  assert.deepEqual(node.all('session.items').at(-1).items.map((it) => it.text), ['Second turn.'])

  const pushesBeforeIdle = node.all('session.items').length
  state(7, 'CASCADE_RUN_STATUS_IDLE')
  await until('terminal failure pushed once idle', () => node.all('session.items').length > pushesBeforeIdle)
  assert.equal(node.all('session.live').at(-1).live, null)
  const failPush = node.all('session.items').at(-1)
  assert.equal(failPush.from_seq, 5)
  assert.equal(failPush.to_seq, 7)
  assert.deepEqual(failPush.items.map((it) => it.text), [`API Error: ${b2.error}`])
  await until('row turn_error reflects final attempt', () => row()?.turn_error === b2.error)
})

for (const ultra of [false, true]) test(`agy-${ultra ? 'ultra' : 'pro'} bounds reset pushes without cutting stored history`, async (t) => {
  const session_id = ultra ? `agy-ultra-${RAW}` : SESSION
  const { node, write, state } = await fixture(t, { ultra, rpcError: 'unused' })
  const steps = Array.from({ length: 601 }, (_, step_index) => ({ ...input, step_index, content: `Prompt ${step_index}` }))
  state(601)
  write(steps)
  await node.peer.call('session.watch', { session_id, watching: true })
  // The native summary temporarily clips the export, changing its history tag.
  state(600)
  await until('cut tail pushed', () => node.last('session.items')?.to_seq === 600)
  const reset = node.last('session.items')
  assert.equal(reset.from_seq, 0)
  assert.match(reset.history, /:cut:600$/)
  assert.deepEqual(reset.items.map(i => i.seq), [599, 600])
  const earlier = await node.peer.call('session.items', { session_id, before_seq: 599, turns: 2 })
  assert.equal(earlier.has_more, true)
  assert.deepEqual(earlier.items.map(i => i.seq), [597, 598])
  state(601)
  await until('restored tail pushed', () => node.last('session.items')?.to_seq === 601)
  assert.deepEqual(node.last('session.items').items.map(i => i.seq), [600, 601])
})
