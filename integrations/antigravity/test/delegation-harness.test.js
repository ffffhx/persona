import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import {
  clearDelegationTurnState,
  decide,
  HARNESS_PLUGIN,
  installDelegationHarness,
  loadHarnessConfig,
  registerSessionRole,
} from '../lib/delegation-harness.js'
import { createAgyRuntime } from '../lib/runtime.js'

const SCRIPT = fileURLToPath(new URL('../delegation-harness.mjs', import.meta.url))
const FAKE_ACP = fileURLToPath(new URL('./fake-acp-cancel.mjs', import.meta.url))
const MAIN_ID = '11111111-1111-4111-8111-111111111111'
const WORKER_ID = 'aaaaaaaa-1111-4111-8111-111111111111'
const BG_FEISHU_ID = '11112222-3333-4444-8555-666677778888'
const LEADER_ID = 'bbbbbbbb-2222-4222-8222-222222222222'
const SUBAGENT_ID = 'cccccccc-3333-4333-8333-333333333333'

function makeEnv(t) {
  const root = mkdtempSync(join(tmpdir(), 'agy-delegation-harness-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const home = join(root, 'home')
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const stateDir = join(agyDir, HARNESS_PLUGIN)
  const personaDir = join(home, '.persona')
  mkdirSync(stateDir, { recursive: true })
  mkdirSync(personaDir, { recursive: true })
  return { root, home, agyDir, stateDir, personaDir }
}

function writeTranscript(agyDir, convId, lines) {
  const logDir = join(agyDir, 'brain', convId, '.system_generated', 'logs')
  mkdirSync(logDir, { recursive: true })
  const file = join(logDir, 'transcript.jsonl')
  writeFileSync(file, lines.map((obj) => JSON.stringify(obj)).join('\n') + '\n')
  return file
}

test('Layer 1: main assistant is hard-blocked on local shell and file write/edit tools', (t) => {
  const { agyDir, stateDir, personaDir } = makeEnv(t)
  registerSessionRole(stateDir, MAIN_ID, 'main')
  const env = { HOME: join(agyDir, '..', '..'), PERSONA_HOME: personaDir }

  for (const [tool, args] of [
    ['run_command', { CommandLine: 'git status' }],
    ['bash', { command: 'rg foo .' }],
    ['write_file', { Path: '/tmp/a.txt', Content: 'hi' }],
    ['edit_file', { Path: '/tmp/a.txt', Target: 'a', Replacement: 'b' }],
    ['replace_file_content', { TargetFile: '/tmp/a.txt' }],
    ['multi_replace_file_content', { TargetFile: '/tmp/a.txt' }],
  ]) {
    const res = decide({ conversationId: MAIN_ID, toolCall: { name: tool, args } }, stateDir, { env })
    assert.equal(res.decision, 'deny', `main assistant must block ${tool}`)
    assert.match(res.reason, /Layer 1/)
    assert.match(res.reason, /task_plan/)
  }
})

test('Layer 1: main assistant preserves delegation, Persona MCP, KB, Feishu, and phone tools without burning read budget', (t) => {
  const { agyDir, stateDir, personaDir } = makeEnv(t)
  registerSessionRole(stateDir, MAIN_ID, 'main')
  const env = { HOME: join(agyDir, '..', '..'), PERSONA_HOME: personaDir }

  const preserved = [
    ['task_plan', { title: 'Run tests' }],
    ['task_review', { id: 'todo_1', decision: 'accepted' }],
    ['agent_send', { id: 'agy-1', text: 'check status' }],
    ['agents_list', {}],
    ['kb_search', { query: 'eval v2' }],
    ['larkx_messages', { chat: '7000000000000000001' }],
    ['inbox_draft', { chat_id: '7000000000000000001', text: 'Ack' }],
    ['ask_user', { question: 'Approve?' }],
    ['notify_user', { title: 'Done' }],
    ['phone_reminders_list', {}],
    ['mcp__persona__task_plan', { title: 'Plan' }],
    ['call_mcp_tool', { ServerName: 'persona', ToolName: 'persona_tool_call', Arguments: { name: 'task_plan' } }],
    ['call_mcp_tool', { ServerName: 'persona_a2a', ToolName: 'a2a_send', Arguments: {} }],
  ]

  for (const [tool, args] of preserved) {
    const res = decide({ conversationId: MAIN_ID, toolCall: { name: tool, args } }, stateDir, { env, now: 1_000 })
    assert.deepEqual(res, { decision: 'ask' }, `main assistant must preserve ${tool}`)
  }

  // Confirm none of the 13 preserved calls consumed the Layer 2 local read budget.
  for (let i = 1; i <= 3; i++) {
    const res = decide(
      { conversationId: MAIN_ID, lastUserInput: 'check', toolCall: { name: 'read_file', args: { Path: `/repo/file${i}.go` } } },
      stateDir,
      { env, now: 2_000 + i * 100 },
    )
    assert.deepEqual(res, { decision: 'ask' }, `local read #${i} should still succeed after preserved MCP calls`)
  }
})

test('Layer 2: per-turn step limit (>3 local reads) blocks 4th read and resets cleanly on next user turn', (t) => {
  const { agyDir, stateDir, personaDir } = makeEnv(t)
  registerSessionRole(stateDir, MAIN_ID, 'main')
  const env = { HOME: join(agyDir, '..', '..'), PERSONA_HOME: personaDir }
  const transcript = writeTranscript(agyDir, MAIN_ID, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-23T12:00:00Z' },
  ])

  for (let i = 1; i <= 3; i++) {
    const res = decide(
      {
        conversationId: MAIN_ID,
        transcriptPath: transcript,
        toolCall: { name: i === 2 ? 'grep_search' : 'read_file', args: { Path: `/repo/f${i}.go` } },
      },
      stateDir,
      { env, now: 10_000 + i * 500 },
    )
    assert.deepEqual(res, { decision: 'ask' }, `call #${i} should pass`)
  }

  // 4th local inspection call in the same turn MUST fail closed.
  const blocked = decide(
    {
      conversationId: MAIN_ID,
      transcriptPath: transcript,
      toolCall: { name: 'read_file', args: { Path: '/repo/f4.go' } },
    },
    stateDir,
    { env, now: 12_000 },
  )
  assert.equal(blocked.decision, 'deny')
  assert.match(blocked.reason, /Layer 2 circuit breaker/)
  assert.match(blocked.reason, /3\/3 calls/)
  assert.match(blocked.reason, /task_plan/)

  // New user turn in transcript resets budget cleanly.
  writeTranscript(agyDir, MAIN_ID, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-23T12:00:00Z' },
    { step_index: 5, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-23T12:01:00Z' },
  ])
  const nextTurn = decide(
    {
      conversationId: MAIN_ID,
      transcriptPath: transcript,
      toolCall: { name: 'read_file', args: { Path: '/repo/new-turn.go' } },
    },
    stateDir,
    { env, now: 70_000 },
  )
  assert.deepEqual(nextTurn, { decision: 'ask' })
})

test('Layer 2: per-turn duration circuit breaker (>25s elapsed) blocks further local reads and resets on clearDelegationTurnState', (t) => {
  const { agyDir, stateDir, personaDir } = makeEnv(t)
  registerSessionRole(stateDir, MAIN_ID, 'main')
  const env = { HOME: join(agyDir, '..', '..'), PERSONA_HOME: personaDir }
  const transcript = writeTranscript(agyDir, MAIN_ID, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-23T12:00:00Z' },
  ])

  assert.deepEqual(
    decide(
      { conversationId: MAIN_ID, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: '/repo/a.go' } } },
      stateDir,
      { env, now: 100_000 },
    ),
    { decision: 'ask' },
  )

  // At +25,001ms (>25s), even the 2nd local read is immediately blocked.
  const timedOut = decide(
    { conversationId: MAIN_ID, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: '/repo/b.go' } } },
    stateDir,
    { env, now: 125_001 },
  )
  assert.equal(timedOut.decision, 'deny')
  assert.match(timedOut.reason, /duration exceeded/)
  assert.match(timedOut.reason, /task_plan/)

  // Explicit clear (e.g. compaction/rewind) resets state cleanly.
  clearDelegationTurnState(stateDir, MAIN_ID)
  assert.deepEqual(
    decide(
      { conversationId: MAIN_ID, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: '/repo/c.go' } } },
      stateDir,
      { env, now: 126_000 },
    ),
    { decision: 'ask' },
  )
})

test('Layer 2: SKILL.md and MCP schema reads are exempt from the 3-read local repo budget and 25s timer', (t) => {
  const { agyDir, stateDir, personaDir } = makeEnv(t)
  registerSessionRole(stateDir, MAIN_ID, 'main')
  const env = { HOME: join(agyDir, '..', '..'), PERSONA_HOME: personaDir }
  const transcript = writeTranscript(agyDir, MAIN_ID, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-23T12:00:00Z' },
  ])

  const exemptPaths = [
    '/home/example/.gemini/antigravity-cli/mcp/persona/instructions.md',
    '/home/example/.gemini/antigravity-cli/mcp/persona/task_plan.json',
    '/home/example/.persona/assistant/.agents/skills/example-voice/SKILL.md',
    '/home/example/.gemini/antigravity-cli/builtin/skills/agy-customizations/docs/hooks.md',
  ]
  for (let i = 0; i < exemptPaths.length; i++) {
    assert.deepEqual(
      decide(
        { conversationId: MAIN_ID, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: exemptPaths[i] } } },
        stateDir,
        { env, now: 1_000 + i * 10_000 },
      ),
      { decision: 'ask' },
    )
  }

  // After 40s of exempt skill/MCP reads, the main assistant STILL gets its full 3 local reads starting now.
  for (let i = 1; i <= 3; i++) {
    assert.deepEqual(
      decide(
        { conversationId: MAIN_ID, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: `/repo/src${i}.ts` } } },
        stateDir,
        { env, now: 50_000 + i * 1_000 },
      ),
      { decision: 'ask' },
    )
  }
})

test('Fix A Protect B: worker Agents, direction leaders, background Feishu listener, and subagents remain 100% unrestricted', (t) => {
  const { agyDir, stateDir, personaDir } = makeEnv(t)
  registerSessionRole(stateDir, MAIN_ID, 'main')
  registerSessionRole(stateDir, BG_FEISHU_ID, 'side')
  registerSessionRole(stateDir, WORKER_ID, 'worker')

  // Write supervision meta for a direction leader (non-main) and verify it is NOT restricted.
  const leaderMetaDir = join(agyDir, 'persona-supervision', LEADER_ID)
  mkdirSync(leaderMetaDir, { recursive: true })
  writeFileSync(join(leaderMetaDir, '.policy-meta.json'), JSON.stringify({ version: 'v2', key: 'guided:leader', role: 'leader' }))

  const baseEnv = { HOME: join(agyDir, '..', '..'), PERSONA_HOME: personaDir }
  const unrestrictedSessions = [
    { label: 'worker registered', id: WORKER_ID, env: baseEnv },
    { label: 'worker env flag', id: 'dddddddd-4444-4444-8444-444444444444', env: { ...baseEnv, PERSONA_AGENT: '1', PERSONA_MAIN_ASSISTANT: '1' } },
    { label: 'background Feishu listener', id: BG_FEISHU_ID, env: baseEnv },
    { label: 'direction leader', id: LEADER_ID, env: baseEnv },
    { label: 'subagent with different conversationId', id: SUBAGENT_ID, env: { ...baseEnv, PERSONA_MAIN_ASSISTANT: '1', PERSONA_MAIN_ASSISTANT_CONVERSATION_ID: MAIN_ID } },
  ]

  for (const s of unrestrictedSessions) {
    for (const tool of ['run_command', 'write_file', 'edit_file']) {
      assert.deepEqual(
        decide({ conversationId: s.id, toolCall: { name: tool, args: { CommandLine: 'npm test', Path: '/repo/a.ts' } } }, stateDir, { env: s.env }),
        { decision: 'ask' },
        `${s.label} must remain unrestricted on ${tool}`,
      )
    }
    for (let i = 1; i <= 10; i++) {
      assert.deepEqual(
        decide({ conversationId: s.id, toolCall: { name: 'read_file', args: { Path: `/repo/f${i}.ts` } } }, stateDir, { env: s.env, now: i * 10_000 }),
        { decision: 'ask' },
        `${s.label} must remain unrestricted on read #${i} even past 25s`,
      )
    }
  }
})

test('Supervision meta fallback (:main) and kill-switch rollback work cleanly', (t) => {
  const { agyDir, stateDir, personaDir } = makeEnv(t)
  const mainMetaDir = join(agyDir, 'persona-supervision', MAIN_ID)
  mkdirSync(mainMetaDir, { recursive: true })
  writeFileSync(join(mainMetaDir, '.policy-meta.json'), JSON.stringify({ version: 'v2', key: 'guided:main', role: '' }))

  const env = { HOME: join(agyDir, '..', '..'), PERSONA_HOME: personaDir }
  // Without any entry in main-sessions.json, supervision_meta identifies Main and enforces Layer 1.
  const denied = decide({ conversationId: MAIN_ID, toolCall: { name: 'run_command', args: { CommandLine: 'ls' } } }, stateDir, { env })
  assert.equal(denied.decision, 'deny')

  // Config file kill-switch disables enforcement cleanly.
  const cfgPath = join(personaDir, 'main-assistant-harness.json')
  writeFileSync(cfgPath, JSON.stringify({ enabled: false }))
  assert.equal(loadHarnessConfig({ env }).enabled, false)
  assert.deepEqual(
    decide({ conversationId: MAIN_ID, toolCall: { name: 'run_command', args: { CommandLine: 'ls' } } }, stateDir, { env }),
    { decision: 'ask' },
  )

  // Env override re-enables and overrides limits.
  const overrideEnv = { ...env, PERSONA_MAIN_ASSISTANT_HARNESS: '1', PERSONA_MAIN_ASSISTANT_MAX_LOCAL_READS: '2' }
  assert.equal(loadHarnessConfig({ env: overrideEnv }).maxLocalReads, 2)
  assert.equal(
    decide({ conversationId: MAIN_ID, toolCall: { name: 'run_command', args: { CommandLine: 'ls' } } }, stateDir, { env: overrideEnv }).decision,
    'deny',
  )
})

test('End-to-end plugin install (primary + agy@ultra profile) executes hooks.json command cleanly', (t) => {
  const { root, agyDir, stateDir, personaDir } = makeEnv(t)
  const profileAgyDir = join(root, 'ultra-profile', 'home', '.gemini', 'antigravity-cli')
  mkdirSync(profileAgyDir, { recursive: true })

  const primaryPlugin = installDelegationHarness({ agyDir, stateDir, script: SCRIPT })
  const profilePlugin = installDelegationHarness({ agyDir: profileAgyDir, stateDir, script: SCRIPT })
  assert.ok(primaryPlugin && existsSync(join(primaryPlugin, 'hooks.json')))
  assert.ok(profilePlugin && existsSync(join(profilePlugin, 'hooks.json')))

  registerSessionRole(stateDir, MAIN_ID, 'main')
  const hooks = JSON.parse(readFileSync(join(profilePlugin, 'hooks.json'), 'utf8'))
  const cmd = hooks[HARNESS_PLUGIN].PreToolUse[0].hooks[0].command
  const runHook = (payload) => JSON.parse(
    execFileSync('/bin/sh', ['-c', cmd], {
      input: JSON.stringify(payload),
      env: { ...process.env, PERSONA_HOME: personaDir, PERSONA_AGENT: '', PERSONA_MAIN_ASSISTANT_HARNESS: '' },
      encoding: 'utf8',
    }),
  )

  // Main assistant running under agy@ultra profile sees shared stateDir and is blocked on run_command.
  const mainBlocked = runHook({ conversationId: MAIN_ID, toolCall: { name: 'run_command', args: { CommandLine: 'pwd' } } })
  assert.equal(mainBlocked.decision, 'deny')
  assert.match(mainBlocked.reason, /Layer 1/)

  // Worker Agent running under the EXACT same agy@ultra profile passes through unrestricted.
  const workerAllowed = runHook({ conversationId: WORKER_ID, toolCall: { name: 'run_command', args: { CommandLine: 'pwd' } } })
  assert.deepEqual(workerAllowed, { decision: 'ask' })
})

test('Runtime integration: createAgyRuntime registers main assistant sessions while leaving worker and background sessions unrestricted', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'agy-delegation-harness-rt-'))
  const home = join(root, 'home')
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const stateDir = join(agyDir, HARNESS_PLUGIN)
  const personaDir = join(home, '.persona')
  const assistantDir = join(personaDir, 'assistant')
  const work = join(root, 'work')
  mkdirSync(stateDir, { recursive: true })
  mkdirSync(assistantDir, { recursive: true })
  mkdirSync(work, { recursive: true })
  const record = join(root, 'record.jsonl')
  writeFileSync(record, '')
  const fakeBin = join(root, 'fake-agy')
  writeFileSync(fakeBin, `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(FAKE_ACP)} "$@"\n`)
  chmodSync(fakeBin, 0o755)
  t.after(() => {
    if (existsSync(record)) {
      for (const line of readFileSync(record, 'utf8').split('\n').filter(Boolean)) {
        try {
          const msg = JSON.parse(line)
          if (msg.started) process.kill(msg.started, 'SIGKILL')
        } catch {}
      }
    }
    rmSync(root, { recursive: true, force: true })
  })

  const n = await startFakeNode(t, { features: ['prefer_running', 'input', 'assistant_command_gate'] })
  const rt = createAgyRuntime({
    socketPath: n.path,
    home,
    agyDir,
    agyBin: fakeBin,
    agyArgs: ['--record', record],
    env: { HOME: home, FAKE_ACP_RECORD: record, PERSONA_AGY_SHARED_MAX: '4' },
    retryMs: 20,
    idleCheckMs: 20,
    catalogEveryMs: 0,
    usageWindowsEveryMs: 0,
    listDays: 3650,
  })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('runtime hello completed', () => n.hellos > 0, 15_000)

  // 1. Start Main Assistant session via runtime RPC (is_main: true).
  const mainStarted = await n.peer.call('session.start', {
    cwd: assistantDir,
    assistant: true,
    is_main: true,
    delegation_harness: { enabled: true, max_local_reads: 2, max_turn_duration_ms: 25_000 },
  })
  const mainRawId = mainStarted.session.session_id.replace(/^agy-/, '')
  const hookEnv = { HOME: home, PERSONA_HOME: personaDir }
  const mainDenied = decide({ conversationId: mainRawId, toolCall: { name: 'run_command', args: { CommandLine: 'ls' } } }, stateDir, { env: hookEnv })
  assert.equal(mainDenied.decision, 'deny')
  assert.match(mainDenied.reason, /Layer 1/)
  // Per-session max_local_reads=2 override propagated from session.start:
  assert.deepEqual(decide({ conversationId: mainRawId, lastUserInput: 't1', toolCall: { name: 'read_file', args: { Path: '/repo/1.go' } } }, stateDir, { env: hookEnv, now: 1000 }), { decision: 'ask' })
  assert.deepEqual(decide({ conversationId: mainRawId, lastUserInput: 't1', toolCall: { name: 'read_file', args: { Path: '/repo/2.go' } } }, stateDir, { env: hookEnv, now: 2000 }), { decision: 'ask' })
  assert.equal(decide({ conversationId: mainRawId, lastUserInput: 't1', toolCall: { name: 'read_file', args: { Path: '/repo/3.go' } } }, stateDir, { env: hookEnv, now: 3000 }).decision, 'deny')

  // 2. Start Background Assistant session (is_main: false, e.g. Feishu listener) -> unrestricted!
  const bgStarted = await n.peer.call('session.start', {
    cwd: assistantDir,
    assistant: true,
    is_main: false,
  })
  const bgRawId = bgStarted.session.session_id.replace(/^agy-/, '')
  assert.deepEqual(
    decide({ conversationId: bgRawId, toolCall: { name: 'run_command', args: { CommandLine: 'ls' } } }, stateDir, { env: hookEnv }),
    { decision: 'ask' },
  )

  // 3. Start Worker Agent session (assistant: false) -> 100% unrestricted!
  const workerStarted = await n.peer.call('session.start', {
    cwd: work,
    assistant: false,
  })
  const workerRawId = workerStarted.session.session_id.replace(/^agy-/, '')
  assert.deepEqual(
    decide({ conversationId: workerRawId, toolCall: { name: 'run_command', args: { CommandLine: 'go test ./...' } } }, stateDir, { env: hookEnv }),
    { decision: 'ask' },
  )
})
