import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import { createAgyRuntime } from '../lib/runtime.js'

const TIMEOUT = { timeout: 15_000 }

function makeFakeSlowLoadAgy(dir) {
  const script = join(dir, 'fake-slow-load.mjs')
  writeFileSync(script, `
import { createInterface } from 'node:readline'
const rl = createInterface({ input: process.stdin, crlfDelay: Infinity })
const reply = (id, result) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result }) + '\\n')
const notify = (method, params) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', method, params }) + '\\n')
let loadCalls = 0
rl.on('line', (line) => {
  const msg = JSON.parse(line)
  if (msg.method === 'initialize') {
    return reply(msg.id, { protocolVersion: 1, agentCapabilities: { loadSession: true } })
  }
  if (msg.method === 'session/list') {
    return reply(msg.id, { sessions: [] })
  }
  if (msg.method === 'session/load' || msg.method === 'session/resume') {
    loadCalls += 1
    const count = loadCalls
    const sid = msg.params.sessionId
    const delay = sid === 'timeout-sid' ? 500 : 120
    // Replay historical tool calls and chunks while load is in flight, plus a session_info_update.
    for (let i = 0; i < 5; i++) {
      notify('session/update', { sessionId: sid, update: { sessionUpdate: 'tool_call', toolCallId: 'hist-' + i, title: 'Read' } })
      notify('session/update', { sessionId: sid, update: { sessionUpdate: 'tool_call_update', toolCallId: 'hist-' + i, status: 'completed', rawOutput: 'ok' } })
      notify('session/update', { sessionId: sid, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'old' } } })
    }
    notify('session/update', { sessionId: sid, update: { sessionUpdate: 'session_info_update', title: 'Loaded Title' } })
    setTimeout(() => {
      reply(msg.id, { models: { availableModels: [] }, loadCount: count, mcpCount: (msg.params.mcpServers || []).length })
    }, delay)
    return
  }
  if (msg.method === 'session/set_model' || msg.method === 'session/set_mode' || msg.method === 'session/set_config_option') {
    return reply(msg.id, {})
  }
  if (msg.method === 'session/prompt') {
    return reply(msg.id, { stopReason: 'end_turn' })
  }
  reply(msg.id, {})
})
`)
  return script
}

describe('agy session/load deduplication, timeout, and replay suppression', () => {
  it('defaults loadTimeoutMs to 120s, deduplicates concurrent loads, and sequences MCP upgrades', TIMEOUT, async (t) => {
    const dir = mkdtempSync(join(tmpdir(), 'agy-load-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    const script = makeFakeSlowLoadAgy(dir)

    const client = new AgyAcpClient({ bin: process.execPath, args: [script], log: () => {} })
    t.after(() => client.stop())
    assert.equal(client.loadTimeoutMs, 120_000)

    await client.ensureStarted()

    // Two concurrent non-MCP loads share a single in-flight RPC.
    const p1 = client.ensureSessionLoaded('s-dedup', dir, [])
    const p2 = client.ensureSessionLoaded('s-dedup', dir, [])
    await new Promise((r) => setImmediate(r))
    assert.equal(client.isLoadingSession('s-dedup'), true)
    const [r1, r2] = await Promise.all([p1, p2])
    assert.equal(client.isLoadingSession('s-dedup'), false)
    assert.equal(r1.loadCount, 1)
    assert.equal(r2.loadCount, 1)

    // A concurrent MCP load waits for an in-flight non-MCP load instead of overlapping it.
    const pNoMcp = client.ensureSessionLoaded('s-upgrade', dir, [])
    const pWithMcp = client.ensureSessionLoaded('s-upgrade', dir, [{ name: 'persona', command: 'echo' }])
    const [rNoMcp, rWithMcp] = await Promise.all([pNoMcp, pWithMcp])
    assert.equal(rNoMcp.loadCount, 2)
    assert.equal(rNoMcp.mcpCount, 0)
    assert.equal(rWithMcp.loadCount, 3)
    assert.equal(rWithMcp.mcpCount, 1)
    assert.equal(client.loadedSessions.get('s-upgrade'), true)

    // A non-MCP caller shares an in-flight MCP load directly.
    const pMcpFirst = client.ensureSessionLoaded('s-mcp-first', dir, [{ name: 'persona', command: 'echo' }])
    const pPlainSecond = client.ensureSessionLoaded('s-mcp-first', dir, [])
    const [rMcpFirst, rPlainSecond] = await Promise.all([pMcpFirst, pPlainSecond])
    assert.equal(rMcpFirst.loadCount, 4)
    assert.equal(rPlainSecond.loadCount, 4)

    // Custom loadTimeoutMs rejects cleanly and clears loadingSessions.
    const fastTimeoutClient = new AgyAcpClient({ bin: process.execPath, args: [script], loadTimeoutMs: 50, log: () => {} })
    t.after(() => fastTimeoutClient.stop())
    await fastTimeoutClient.ensureStarted()
    await assert.rejects(fastTimeoutClient.ensureSessionLoaded('timeout-sid', dir, []), /timed out after 50ms/)
    assert.equal(fastTimeoutClient.isLoadingSession('timeout-sid'), false)
  })

  it('suppresses historical tool_call replay syncTranscriptAppend during session/load while keeping session_info_update', TIMEOUT, async (t) => {
    const dir = mkdtempSync(join(tmpdir(), 'agy-load-rt-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    const script = makeFakeSlowLoadAgy(dir)

    const agyDir = join(dir, 'config')
    const rawId = '11111111-2222-4333-8444-555555555555'
    const sessionId = `agy-pro-${rawId}`
    const logDir = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
    mkdirSync(logDir, { recursive: true })
    writeFileSync(join(logDir, 'transcript_full.jsonl'), [
      JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-18T00:00:00Z', content: 'hi' }),
      JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-18T00:00:01Z', content: 'hello' }),
    ].join('\n') + '\n')

    const binary = join(dir, 'agy')
    writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${script}' "$@"\n`)
    chmodSync(binary, 0o700)

    const node = await startFakeNode(t)
    const runtime = createAgyRuntime({ home: dir, agyDir, agyBin: binary, socketPath: node.path, log: () => {} })
    t.after(async () => { await runtime.stop() })
    runtime.start()
    await node.ready
    await until('session listed', () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === sessionId))

    // Append a new step on disk that hasn't been pushed yet, then trigger session/load via session.mode.
    // Historical tool_call / tool_call_update replays during session/load must NOT call syncTranscriptAppend.
    writeFileSync(join(logDir, 'transcript_full.jsonl'), [
      JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-18T00:00:00Z', content: 'hi' }),
      JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-18T00:00:01Z', content: 'hello' }),
      JSON.stringify({ step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-18T00:00:02Z', content: 'later' }),
    ].join('\n') + '\n')

    const appendsBefore = node.all('session.append').length
    await node.peer.call('session.modes', { session_id: sessionId, permission_mode: 'acceptEdits' })
    assert.equal(node.all('session.append').length, appendsBefore)

    await until('loaded title published', () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === sessionId)?.title === 'Loaded Title')
  })
})
