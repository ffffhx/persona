import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AGY_TPS_MIN_GEN_MS, AGY_TPS_THINKING_MIN_GEN_MS, computeAgyStepTps, createAgyRuntime } from '../lib/runtime.js'

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-pro-${RAW}`

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

async function fixture(t) {
  const directory = mkdtempSync(join(tmpdir(), 'agy-ttft-'))
  writeFileSync(join(directory, 'updates.jsonl'), '')
  writeFileSync(join(directory, 'calls.jsonl'), '')
  const binary = join(directory, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${directory}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(directory, 'config/brain', RAW), { recursive: true })
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ agyBin: binary, agyDir: join(directory, 'config'), home: directory, socketPath: node.path, log: () => {} })
  t.after(async () => { await runtime.stop(); rmSync(directory, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory })
  await node.peer.call('session.watch', { session_id: SESSION })
  const calls = () => readFileSync(join(directory, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const update = (...values) => {
    appendFileSync(join(directory, 'updates.jsonl'), values.map((value) => JSON.stringify(value)).join('\n') + '\n')
  }
  const promptCount = (count) => until(`${count} prompts started`, () => calls().filter((r) => r.method === 'session/prompt').length === count, 15_000)
  const ttfts = () => node.all('runtime.ttft')
  const writeTranscript = (steps) => {
    const logDir = join(directory, 'config/brain', RAW, '.system_generated/logs')
    mkdirSync(logDir, { recursive: true })
    writeFileSync(join(logDir, 'transcript.jsonl'), steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  }
  const finishTurn = async () => {
    const before = node.all('session.delta').length
    update({ end: true })
    await until('turn ended', () => node.all('session.delta').length > before && node.last('session.delta')?.text === '', 15_000)
  }
  return { node, update, promptCount, ttfts, writeTranscript, finishTurn }
}

test('step=1 records exactly one TTFT for first agent_thought_chunk, agent_message_chunk, or tool_call', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, finishTurn } = await fixture(t)

  // Turn 1: first output is agent_thought_chunk, followed by another thought and message chunks.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Thought first.' })
  await promptCount(1)
  await sleep(30)
  update(
    { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Thinking...' } },
    { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: ' still thinking.' } },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Final answer.' } },
  )
  await until('turn 1 delta', () => node.last('session.delta')?.text === 'Final answer.', 15_000)
  await finishTurn()

  assert.equal(ttfts().length, 1)
  assert.equal(ttfts()[0].agent, 'agy')
  assert.equal(ttfts()[0].precision, 'stream_ttft')
  assert.equal(ttfts()[0].sample_key, `agy:${RAW}:1:1`)
  assert.ok(ttfts()[0].ttft_ms >= 20, `expected ttft_ms >= 20, got ${ttfts()[0].ttft_ms}`)

  // Turn 2: first output is agent_message_chunk (no thought).
  await node.peer.call('session.send', { session_id: SESSION, text: 'Message first.' })
  await promptCount(2)
  await sleep(30)
  update(
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Direct ' } },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'reply.' } },
  )
  await until('turn 2 delta', () => node.last('session.delta')?.text === 'Direct reply.', 15_000)
  await finishTurn()

  assert.equal(ttfts().length, 2)
  assert.equal(ttfts()[1].sample_key, `agy:${RAW}:2:1`)

  // Turn 3: first output is tool_call (no thought or message before it).
  await node.peer.call('session.send', { session_id: SESSION, text: 'Tool first.' })
  await promptCount(3)
  await sleep(30)
  update(
    { sessionUpdate: 'tool_call', toolCallId: 't-first-1', title: 'Read' },
    { sessionUpdate: 'tool_call', toolCallId: 't-first-2', title: 'Read' },
  )
  await until('turn 3 step=1 TTFT recorded', () => ttfts().length === 3, 15_000)
  await finishTurn()

  assert.equal(ttfts().length, 3)
  assert.equal(ttfts()[2].sample_key, `agy:${RAW}:3:1`)
})

test('serially streamed parallel tool batch never emits false TTFT samples and records true step=2 TTFT', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, finishTurn } = await fixture(t)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Run three parallel tools.' })
  await promptCount(1)
  await sleep(25)

  // Step 1 thought records step=1 TTFT.
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Planning 3 reads.' } })
  await until('step=1 TTFT recorded', () => ttfts().length === 1, 15_000)

  // agy acp streams a single PLANNER_RESPONSE's parallel tools serially:
  // tool_call #1 -> completed -> ~5ms -> tool_call #2 -> completed -> ~5ms -> tool_call #3 -> completed.
  update(
    { sessionUpdate: 'tool_call', toolCallId: 'batch-1', title: 'Read A' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'batch-1', status: 'completed', rawOutput: 'a' },
  )
  await sleep(5)
  update(
    { sessionUpdate: 'tool_call', toolCallId: 'batch-2', title: 'Read B' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'batch-2', status: 'completed', rawOutput: 'b' },
  )
  await sleep(5)
  update(
    { sessionUpdate: 'tool_call', toolCallId: 'batch-3', title: 'Read C' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'batch-3', status: 'completed', rawOutput: 'c' },
  )

  // Wait longer than the fake ACP poll interval to prove no false TTFT was emitted during the batch.
  await sleep(120)
  assert.equal(ttfts().length, 1, `expected no false TTFTs during serial tool batch, got ${JSON.stringify(ttfts())}`)

  // Next real LLM response starts after all tools finished.
  update(
    { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Synthesizing results.' } },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'All three read.' } },
  )
  await until('step=2 TTFT and delta recorded', () => ttfts().length === 2 && node.last('session.delta')?.text === 'All three read.', 15_000)
  await finishTurn()

  assert.equal(ttfts().length, 2)
  assert.equal(ttfts()[0].sample_key, `agy:${RAW}:1:1`)
  assert.equal(ttfts()[1].sample_key, `agy:${RAW}:1:2`)
  assert.ok(ttfts()[1].ttft_ms >= 90, `expected step=2 ttft_ms >= 90ms (measured after batch-3), got ${ttfts()[1].ttft_ms}`)
})

test('serial parallel tool batch starting directly with tool_call in step=1 never emits false samples', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, finishTurn } = await fixture(t)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Direct parallel tools.' })
  await promptCount(1)
  await sleep(25)

  update(
    { sessionUpdate: 'tool_call', toolCallId: 'direct-1', title: 'Read 1' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'direct-1', status: 'completed' },
  )
  await until('step=1 TTFT from first tool_call', () => ttfts().length === 1, 15_000)

  await sleep(5)
  update(
    { sessionUpdate: 'tool_call', toolCallId: 'direct-2', title: 'Read 2' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'direct-2', status: 'completed' },
  )
  await sleep(100)
  assert.equal(ttfts().length, 1)

  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Done.' } })
  await until('step=2 TTFT recorded', () => ttfts().length === 2 && node.last('session.delta')?.text === 'Done.', 15_000)
  await finishTurn()

  assert.equal(ttfts().length, 2)
  assert.equal(ttfts()[0].sample_key, `agy:${RAW}:1:1`)
  assert.equal(ttfts()[1].sample_key, `agy:${RAW}:1:2`)
  assert.ok(ttfts()[1].ttft_ms >= 70, `expected step=2 ttft_ms >= 70ms, got ${ttfts()[1].ttft_ms}`)
})

test('non-terminal and duplicate terminal tool_call_update do not re-arm TTFT or inflate ttftStep', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, finishTurn } = await fixture(t)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Check duplicate updates.' })
  await promptCount(1)
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Starting tool.' } })
  await until('step=1 TTFT recorded', () => ttfts().length === 1, 15_000)

  update(
    { sessionUpdate: 'tool_call', toolCallId: 'dup-1', title: 'Run' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'dup-1', status: 'in_progress' },
  )
  await sleep(40)
  // First terminal update arms step=2 timer.
  const firstDoneAt = Date.now()
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'dup-1', status: 'completed', rawOutput: 'ok' })
  await sleep(100)
  // Duplicate terminal update must NOT overwrite ttftPendingSince or increment ttftStep.
  const dupAt = Date.now()
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'dup-1', status: 'completed', rawOutput: 'ok' })
  await sleep(30)

  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Part 1 ' } })
  await until('step=2 TTFT recorded', () => ttfts().length === 2, 15_000)
  const step2 = ttfts()[1]
  assert.equal(step2.sample_key, `agy:${RAW}:1:2`)
  // Must include the wait before the duplicate update, not just the 30ms after it.
  assert.ok(step2.ttft_ms >= (dupAt - firstDoneAt) - 20, `duplicate update reset ttftPendingSince: got ${step2.ttft_ms}ms`)

  // A late duplicate terminal update AFTER step=2 was recorded must NOT re-arm TTFT for the next chunk.
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'dup-1', status: 'completed', rawOutput: 'ok' })
  await sleep(30)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Part 2.' } })
  await until('part 2 streamed', () => node.last('session.delta')?.text === 'Part 1 Part 2.', 15_000)
  await sleep(40)
  await finishTurn()

  assert.equal(ttfts().length, 2, `late duplicate tool_call_update re-armed TTFT: ${JSON.stringify(ttfts())}`)
})

test('concurrent tools arm TTFT only after the last in-flight tool finishes and multi-round turns record each real step', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, finishTurn } = await fixture(t)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Multi-round concurrent tools.' })
  await promptCount(1)
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Round 1 thinking.' } })
  await until('round 1 TTFT', () => ttfts().length === 1, 15_000)

  // Both tools are in flight simultaneously; #2 finishes before #1.
  const firstCompletedAt = Date.now()
  update(
    { sessionUpdate: 'tool_call', toolCallId: 'conc-1', title: 'Slow tool' },
    { sessionUpdate: 'tool_call', toolCallId: 'conc-2', title: 'Fast tool' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'conc-2', status: 'completed' },
  )
  await sleep(180)
  // #1 finishes now; step=2 timer must start HERE, not 180ms earlier when #2 finished.
  const allDoneAt = Date.now()
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'conc-1', status: 'completed' })
  await sleep(40)
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Round 2 thinking.' } })
  await until('round 2 TTFT', () => ttfts().length === 2, 15_000)
  const round2ElapsedUpper = Date.now() - allDoneAt + 30
  const sinceFirstCompleted = Date.now() - firstCompletedAt
  assert.equal(ttfts()[1].sample_key, `agy:${RAW}:1:2`)
  assert.ok(
    ttfts()[1].ttft_ms <= round2ElapsedUpper && ttfts()[1].ttft_ms < sinceFirstCompleted - 100,
    `expected round 2 TTFT measured from last tool completion (<= ${round2ElapsedUpper}ms, < ${sinceFirstCompleted - 100}ms), got ${ttfts()[1].ttft_ms}ms`,
  )

  // Round 2 executes a tool that fails, followed by Round 3 final answer.
  update(
    { sessionUpdate: 'tool_call', toolCallId: 'round2-1', title: 'Check' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'round2-1', status: 'failed', rawOutput: 'boom' },
  )
  await sleep(50)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Recovered.' } })
  await until('round 3 TTFT and delta', () => ttfts().length === 3 && node.last('session.delta')?.text === 'Recovered.', 15_000)
  await finishTurn()

  assert.equal(ttfts().length, 3)
  assert.deepEqual(
    ttfts().map((s) => s.sample_key),
    [`agy:${RAW}:1:1`, `agy:${RAW}:1:2`, `agy:${RAW}:1:3`],
  )
  assert.ok(ttfts()[2].ttft_ms >= 35, `expected round 3 TTFT >= 35ms, got ${ttfts()[2].ttft_ms}`)
})

test('streaming turn enriches TTFT sample with real TPS from transcript output_tokens and excludes TTFT wait', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, writeTranscript, finishTurn } = await fixture(t)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Explain TPS.' })
  await promptCount(1)
  await sleep(120) // TTFT wait (must be excluded from gen_duration_ms)

  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Reasoning...' } })
  await until('initial TTFT', () => ttfts().length === 1, 15_000)
  await sleep(1600) // streaming output generation time (>= 1500ms and >= 2 * ttft_ms)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Answer.' } })
  await until('final delta', () => node.last('session.delta')?.text === 'Answer.', 15_000)

  // Write native transcript with real output_tokens before turn completes.
  writeTranscript([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Explain TPS.' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 240, content: 'Answer.' },
  ])
  await finishTurn()

  await until('TPS enrichment emitted', () => ttfts().some((s) => s.tps > 0), 15_000)
  const enriched = ttfts().find((s) => s.tps > 0)
  assert.equal(enriched.sample_key, `agy:${RAW}:1:1`)
  assert.equal(enriched.output_tokens, 240)
  assert.equal(enriched.model, 'gemini-4-neon-high')
  assert.ok(enriched.gen_duration_ms >= AGY_TPS_MIN_GEN_MS && enriched.gen_duration_ms < 4000, `unexpected gen_duration_ms=${enriched.gen_duration_ms}`)
  const expectedTps = Math.round((240 / (enriched.gen_duration_ms / 1000)) * 100) / 100
  assert.equal(enriched.tps, expectedTps)
})

test('multi-tool parallel batch freezes step 1 output end before tool execution and enriches both steps cleanly', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, writeTranscript, finishTurn } = await fixture(t)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Parallel tools + answer.' })
  await promptCount(1)
  await sleep(30)

  // Step 1 streams thought for ~1600ms, then dispatches a serial parallel tool batch whose tools take ~500ms total.
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Planning...' } })
  await until('step 1 TTFT', () => ttfts().length === 1, 15_000)
  await sleep(1600)
  update({ sessionUpdate: 'tool_call', toolCallId: 'p1', title: 'Read 1' })
  await sleep(250) // tool 1 execution (MUST be excluded from step 1 gen_duration_ms)
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'p1', status: 'completed', rawOutput: 'a' })
  update({ sessionUpdate: 'tool_call', toolCallId: 'p2', title: 'Read 2' })
  await sleep(250) // tool 2 execution (MUST be excluded from step 1 gen_duration_ms)
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'p2', status: 'completed', rawOutput: 'b' })

  // Step 2 streams final answer over ~1600ms.
  await sleep(40)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Part 1 ' } })
  await until('step 2 TTFT', () => ttfts().length === 2, 15_000)
  await sleep(1600)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Part 2.' } })
  await until('step 2 delta', () => node.last('session.delta')?.text === 'Part 1 Part 2.', 15_000)

  writeTranscript([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Parallel tools + answer.' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 220, thinking: 'Planning...' },
    { step_index: 2, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), content: 'a' },
    { step_index: 3, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), content: 'b' },
    { step_index: 4, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 260, content: 'Part 1 Part 2.' },
  ])
  await finishTurn()

  await until('both TPS enrichments emitted', () => ttfts().filter((s) => s.tps > 0).length === 2, 15_000)
  const tpsList = ttfts().filter((s) => s.tps > 0)
  assert.equal(tpsList[0].sample_key, `agy:${RAW}:1:1`)
  assert.equal(tpsList[0].output_tokens, 220)
  // Step 1 must exclude the ~500ms of tool execution time.
  assert.ok(tpsList[0].gen_duration_ms >= AGY_TPS_MIN_GEN_MS && tpsList[0].gen_duration_ms < 2050, `step 1 gen_duration_ms leaked tool time: ${tpsList[0].gen_duration_ms}`)
  assert.equal(tpsList[1].sample_key, `agy:${RAW}:1:2`)
  assert.equal(tpsList[1].output_tokens, 260)
  assert.ok(tpsList[1].gen_duration_ms >= AGY_TPS_MIN_GEN_MS, `step 2 gen_duration_ms=${tpsList[1].gen_duration_ms}`)
})

test('TPS is skipped on long hidden-thinking + short visible burst, short thought tail, missing output_tokens, and misaligned steps', { timeout: 20_000 }, async (t) => {
  const { node, update, promptCount, ttfts, writeTranscript, finishTurn } = await fixture(t)

  // Turn 1: long silent thinking (TTFT ~450ms) + short visible burst (~280ms, no thought chunk) -> TTFT recorded, NO TPS.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Silent think then short burst.' })
  await promptCount(1)
  await sleep(450)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Short ' } })
  await until('turn 1 TTFT', () => ttfts().length === 1, 15_000)
  await sleep(280)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'answer.' } })
  await until('turn 1 delta', () => node.last('session.delta')?.text === 'Short answer.', 15_000)
  writeTranscript([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Silent think then short burst.' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 213, content: 'Short answer.' },
  ])
  await finishTurn()
  assert.equal(ttfts().length, 1)
  assert.equal(ttfts().filter((s) => s.tps > 0).length, 0)

  // Turn 2: thought chunk + short burst (~280ms, below both 1500ms and 6000ms) -> TTFT recorded, NO TPS.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Short thought tail.' })
  await promptCount(2)
  await sleep(300)
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Thinking...' } })
  await until('turn 2 TTFT', () => ttfts().length === 2, 15_000)
  await sleep(280)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Done.' } })
  await until('turn 2 delta', () => node.last('session.delta')?.text === 'Done.', 15_000)
  writeTranscript([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Silent think then short burst.' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 213, content: 'Short answer.' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Short thought tail.' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 240, thinking: 'Thinking...', content: 'Done.' },
  ])
  await finishTurn()
  assert.equal(ttfts().length, 2)
  assert.equal(ttfts().filter((s) => s.tps > 0).length, 0)

  // Turn 3: long stream (>= 1600ms), but missing output_tokens in transcript -> NO TPS.
  await node.peer.call('session.send', { session_id: SESSION, text: 'No usage.' })
  await promptCount(3)
  await sleep(25)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Hello ' } })
  await sleep(1600)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'there' } })
  await until('turn 3 delta', () => node.last('session.delta')?.text === 'Hello there', 15_000)
  writeTranscript([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Silent think then short burst.' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 213, content: 'Short answer.' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Short thought tail.' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', output_tokens: 240, thinking: 'Thinking...', content: 'Done.' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'No usage.' },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), model: 'gemini-4-neon-high', content: 'Hello there' },
  ])
  await finishTurn()
  assert.equal(ttfts().filter((s) => s.tps > 0).length, 0)
})

test('computeAgyStepTps aligns hidden-thinking numerator/denominator across burst, steady-state, and non-thinking cases', () => {
  const step = (ttftMs, genMs, hasThought) => ({
    ttftMs,
    firstOutputAt: 1_000_000,
    lastOutputAt: 1_000_000 + genMs,
    hasThought,
  })

  // 1. Long hidden thinking + short visible burst (no agent_thought_chunk): MUST be rejected.
  assert.equal(computeAgyStepTps(step(20_179, 237, false), { output_tokens: 213 }), null)
  assert.equal(computeAgyStepTps(step(10_514, 249, false), { output_tokens: 118 }), null)
  assert.equal(computeAgyStepTps(step(14_062, 756, false), { output_tokens: 322 }), null)
  assert.equal(computeAgyStepTps(step(7_092, 2_570, false), { output_tokens: 506 }), null)
  // Even a 7s visible tail after 20s silent thinking (no thought chunk) is rejected because gen < 2 * ttft.
  assert.equal(computeAgyStepTps(step(20_000, 7_000, false), { output_tokens: 1_400 }), null)

  // 2. Thought chunk present, but post-first-chunk window is too short (< 6000ms) or dwarfed by TTFT.
  assert.equal(computeAgyStepTps(step(10_883, 519, true), { output_tokens: 240 }), null)
  assert.equal(computeAgyStepTps(step(6_890, 1_696, true), { output_tokens: 533 }), null)
  assert.equal(computeAgyStepTps(step(6_385, 5_228, true), { output_tokens: 1_211 }), null)
  assert.equal(computeAgyStepTps(step(20_000, 6_500, true), { output_tokens: 1_200 }), null) // 2 * gen < ttft

  // 3. Aligned long streaming with thinking chunks (text and tool-call-sealed steps): accepted accurately.
  assert.deepEqual(
    computeAgyStepTps(step(12_416, 6_290, true), { output_tokens: 978 }),
    { outputTokens: 978, genMs: 6_290, tps: 155.48 },
  )
  assert.deepEqual(
    computeAgyStepTps(step(13_646, 13_246, true), { output_tokens: 1_771 }),
    { outputTokens: 1_771, genMs: 13_246, tps: 133.7 },
  )
  assert.deepEqual(
    computeAgyStepTps(step(7_020, 32_520, true), { output_tokens: 6_050 }),
    { outputTokens: 6_050, genMs: 32_520, tps: 186.04 },
  )
  // Exact threshold boundary for aligned thinking stream: gen == 6000ms and 2 * gen == ttft.
  assert.deepEqual(
    computeAgyStepTps(step(12_000, AGY_TPS_THINKING_MIN_GEN_MS, true), { output_tokens: 840 }),
    { outputTokens: 840, genMs: 6_000, tps: 140 },
  )

  // 4. Fast non-thinking streaming (gen >= 1500ms && gen >= 2 * ttft): preserved cleanly.
  assert.deepEqual(
    computeAgyStepTps(step(500, 2_000, false), { output_tokens: 280 }),
    { outputTokens: 280, genMs: 2_000, tps: 140 },
  )
  assert.deepEqual(
    computeAgyStepTps(step(750, AGY_TPS_MIN_GEN_MS, false), { output_tokens: 210 }),
    { outputTokens: 210, genMs: 1_500, tps: 140 },
  )
  assert.equal(computeAgyStepTps(step(751, AGY_TPS_MIN_GEN_MS, false), { output_tokens: 210 }), null)
  assert.equal(computeAgyStepTps(step(200, AGY_TPS_MIN_GEN_MS - 1, false), { output_tokens: 210 }), null)

  // 5. Invalid / out-of-bounds inputs.
  assert.equal(computeAgyStepTps(step(500, 2_000, false), { output_tokens: 0 }), null)
  assert.equal(computeAgyStepTps(step(0, 2_000, false), { output_tokens: 200 }), null)
  assert.equal(computeAgyStepTps(step(500, 3_600_001, false), { output_tokens: 500_000 }), null)
  assert.equal(computeAgyStepTps(step(500, 2_000, false), { output_tokens: 25_000 }), null) // > 10,000 tok/s
})

test('computeAgyStepTps backtest on historical thinking samples brings P50 from 196.9 into steady-state 130-150 tok/s', () => {
  // Empirical anonymized [ttftMs, genMs, outputTokens, hasThought] samples observed before the fix.
  const samples = [
    [12416, 6290, 978, true], [9659, 1280, 359, false], [13646, 13246, 1771, true], [13958, 1323, 266, false],
    [12258, 11297, 1248, true], [16064, 2614, 490, true], [10901, 13513, 1612, true], [20179, 237, 213, false],
    [7092, 2570, 506, false], [7020, 32520, 6050, true], [6890, 1696, 533, true], [10514, 249, 118, false],
    [6490, 19889, 2623, true], [7592, 12593, 2278, true], [6385, 5228, 1211, true], [7021, 7611, 1386, true],
    [13322, 1808, 385, false], [12731, 3525, 710, true], [12183, 1267, 327, false], [18632, 11411, 1414, true],
    [14062, 756, 322, false], [6495, 3269, 647, false], [25307, 2001, 481, true], [6970, 16459, 2789, true],
    [10878, 3769, 738, true], [10883, 519, 240, true], [6877, 3022, 707, true], [8049, 3951, 277, true],
    [7361, 18019, 3167, true], [5930, 7378, 1285, true], [6970, 1106, 429, true], [6498, 13379, 1567, true],
    [6478, 3456, 475, true], [8269, 3625, 587, true], [10938, 689, 337, true], [17499, 10981, 1359, true],
    [12543, 1742, 449, true], [12304, 452, 89, false], [11966, 327, 76, false],
  ]
  const median = (arr) => {
    const s = [...arr].sort((a, b) => a - b)
    const m = Math.floor(s.length / 2)
    return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2
  }
  const rawTps = samples.map(([, gen, out]) => Math.round((out / (gen / 1000)) * 100) / 100)
  const alignedTps = samples
    .map(([ttft, gen, out, hasThought]) => computeAgyStepTps({ ttftMs: ttft, firstOutputAt: 0, lastOutputAt: gen, hasThought }, { output_tokens: out }))
    .filter(Boolean)
    .map((r) => r.tps)

  assert.equal(median(rawTps), 196.89)
  assert.equal(alignedTps.length, 14)
  const alignedP50 = Math.round(median(alignedTps) * 100) / 100
  assert.equal(alignedP50, 144.59)
  assert.ok(alignedP50 >= 130 && alignedP50 <= 150, `expected aligned P50 in [130, 150], got ${alignedP50}`)
  assert.ok(Math.max(...alignedTps) < 200, `expected no burst spikes >= 200 tok/s, got max=${Math.max(...alignedTps)}`)
})
