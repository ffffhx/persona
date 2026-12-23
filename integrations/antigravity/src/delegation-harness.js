import { createHash, randomBytes } from 'node:crypto'
import {
  appendFileSync,
  closeSync,
  existsSync,
  fstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import { dirname, join } from 'node:path'
import {
  classifyTool,
  HARNESS_DEFAULTS,
  HARNESS_PLUGIN,
  identifySession,
  loadHarnessConfig,
  normalizeId,
  PASS,
  readJsonSafe,
  REGISTRY_FILE,
} from './delegation-harness-policy.js'
import { stableNodePath } from './media-guard.js'

export { classifyTool, HARNESS_DEFAULTS, HARNESS_PLUGIN, identifySession, loadHarnessConfig, PASS }

const MAX_TRANSCRIPT_SCAN_BYTES = 2 << 20
const TRANSCRIPT_CHUNK_BYTES = 64 << 10
const MAX_EPOCH_LINE_BYTES = 256 << 10
const LOCK_STALE_MS = 5_000
const LOCK_WAIT_MS = 150
const SLEEP_BUF = new Int32Array(new SharedArrayBuffer(4))
const EVENTS_FILE = 'events.jsonl'
const MAX_REGISTRY_SESSIONS = 128

function atomicWrite(filePath, data) {
  mkdirSync(dirname(filePath), { recursive: true, mode: 0o700 })
  const tmp = `${filePath}.${process.pid}.${randomBytes(4).toString('hex')}.tmp`
  try {
    writeFileSync(tmp, data, { mode: 0o600 })
    renameSync(tmp, filePath)
  } finally {
    rmSync(tmp, { force: true })
  }
}

function withFileLock(targetFile, fn) {
  mkdirSync(dirname(targetFile), { recursive: true, mode: 0o700 })
  const lockPath = `${targetFile}.lock`
  const deadline = Date.now() + LOCK_WAIT_MS
  for (;;) {
    try {
      closeSync(openSync(lockPath, 'wx', 0o600))
      break
    } catch (err) {
      if (err?.code !== 'EEXIST' || Date.now() >= deadline) throw err
      const lock = statSync(lockPath, { throwIfNoEntry: false })
      if (!lock) continue
      if (Date.now() - lock.mtimeMs > LOCK_STALE_MS) {
        rmSync(lockPath, { force: true })
        continue
      }
      Atomics.wait(SLEEP_BUF, 0, 0, 5)
    }
  }
  try {
    return fn(targetFile)
  } finally {
    rmSync(lockPath, { force: true })
  }
}

export function registerSessionRole(stateDir, conversationId, role, harnessConfig = undefined, now = Date.now()) {
  const id = normalizeId(conversationId)
  if (!stateDir || !id) return false
  const cleanRole = typeof role === 'string' && role.trim() ? role.trim().toLowerCase() : 'side'
  const regPath = join(stateDir, REGISTRY_FILE)
  try {
    return withFileLock(regPath, (file) => {
      const cur = readJsonSafe(file)
      const sessions = cur?.sessions && typeof cur.sessions === 'object' ? { ...cur.sessions } : {}
      const prev = sessions[id]
      if (cleanRole !== 'main' && !prev) return false
      const next = {
        role: cleanRole,
        updated_at: now,
        ...(cleanRole === 'main' && harnessConfig && typeof harnessConfig === 'object' ? { harness: harnessConfig } : {}),
      }
      if (prev && prev.role === next.role && JSON.stringify(prev.harness || null) === JSON.stringify(next.harness || null)) {
        return false
      }
      sessions[id] = next
      const keys = Object.keys(sessions)
      if (keys.length > MAX_REGISTRY_SESSIONS) {
        keys
          .sort((a, b) => (sessions[a]?.updated_at || 0) - (sessions[b]?.updated_at || 0))
          .slice(0, keys.length - MAX_REGISTRY_SESSIONS)
          .forEach((k) => delete sessions[k])
      }
      atomicWrite(file, `${JSON.stringify({ version: 1, sessions }, null, 2)}\n`)
      return true
    })
  } catch {
    return false
  }
}

function readRange(fd, buf, off, end, pos = 0) {
  while (off < end) {
    const n = readSync(fd, buf, off, end - off, pos + off)
    if (n <= 0) break
    off += n
  }
  return off
}

function stepEpoch(line, lineOff) {
  if (!line || (!line.includes('USER_INPUT') && !line.includes('CHECKPOINT') && !line.includes('SYSTEM_MESSAGE'))) return null
  let step
  try {
    step = JSON.parse(line)
  } catch {
    return null
  }
  if (!step || typeof step !== 'object') return null
  const type = typeof step.type === 'string' ? step.type.trim() : ''
  const isCompact = type === 'CHECKPOINT' || type === 'CORTEX_STEP_TYPE_CHECKPOINT'
  const src = typeof step.source === 'string' ? step.source.trim() : ''
  const isUser = (type === 'USER_INPUT' || type === 'CORTEX_STEP_TYPE_USER_INPUT') &&
    (!src || src === 'USER_EXPLICIT' || src === 'CORTEX_STEP_SOURCE_USER_EXPLICIT')
  const isSystem = (type === 'SYSTEM_MESSAGE' || type === 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE') &&
    (!src || src === 'SYSTEM' || src === 'CORTEX_STEP_SOURCE_SYSTEM')
  if (!isCompact && !isUser && !isSystem) return null
  const posKey = Number.isInteger(step.step_index) && step.step_index >= 0 ? step.step_index : `o${lineOff}`
  const at = typeof step.created_at === 'string' ? step.created_at.trim() : ''
  const prefix = isCompact ? 'c' : isSystem ? 's' : 'u'
  return `${prefix}${posKey}${at ? `:${createHash('sha256').update(at).digest('hex').slice(0, 8)}` : ''}`
}

export function readTurnEpoch(transcriptPath) {
  if (!transcriptPath) return null
  let fd
  try {
    fd = openSync(transcriptPath, 'r')
    const st = fstatSync(fd)
    if (!st.isFile() || !st.size) return null
    const minPos = Math.max(0, st.size - MAX_TRANSCRIPT_SCAN_BYTES)
    let end = st.size
    let carry = Buffer.alloc(0)
    let skipLong = false
    while (end > minPos) {
      const start = Math.max(minPos, end - TRANSCRIPT_CHUNK_BYTES)
      const len = end - start
      const chunk = Buffer.allocUnsafe(len)
      if (readRange(fd, chunk, 0, len, start) < len) return null
      let lineEnd = len
      for (;;) {
        const nl = chunk.lastIndexOf(10, lineEnd - 1)
        if (nl < 0) {
          if (skipLong) break
          const slice = chunk.subarray(0, lineEnd)
          const piece = carry.length ? Buffer.concat([slice, carry]) : slice
          if (piece.length > MAX_EPOCH_LINE_BYTES) {
            carry = Buffer.alloc(0)
            skipLong = true
          } else if (start === 0) {
            const ep = stepEpoch(piece.toString('utf8').trim(), 0)
            if (ep) return ep
          } else {
            carry = piece
          }
          break
        }
        const lineStart = nl + 1
        if (!skipLong && (lineEnd > lineStart || carry.length)) {
          const slice = chunk.subarray(lineStart, lineEnd)
          const rawLine = carry.length ? Buffer.concat([slice, carry]) : slice
          if (rawLine.length <= MAX_EPOCH_LINE_BYTES) {
            const ep = stepEpoch(rawLine.toString('utf8').trim(), start + lineStart)
            if (ep) return ep
          }
        }
        carry = Buffer.alloc(0)
        skipLong = false
        lineEnd = nl
        if (lineEnd === 0) break
      }
      end = start
    }
    return null
  } catch {
    return null
  } finally {
    if (fd !== undefined) closeSync(fd)
  }
}

function resolveTurnEpoch(payload, stateDir, conversationId) {
  const explicit = payload?.transcriptPath || payload?.transcript_path
  const transcriptPath = typeof explicit === 'string' && explicit
    ? explicit
    : stateDir && conversationId && dirname(stateDir) !== stateDir
      ? join(dirname(stateDir), 'brain', conversationId, '.system_generated', 'logs', 'transcript.jsonl')
      : ''
  const fromTranscript = readTurnEpoch(transcriptPath)
  if (fromTranscript) return fromTranscript
  const lastInput = typeof payload?.lastUserInput === 'string' ? payload.lastUserInput.trim() : ''
  return lastInput ? `i:${createHash('sha256').update(lastInput).digest('hex').slice(0, 12)}` : 'default'
}

function recordAuditEvent(stateDir, event) {
  if (!stateDir) return
  try {
    mkdirSync(stateDir, { recursive: true, mode: 0o700 })
    appendFileSync(join(stateDir, EVENTS_FILE), `${JSON.stringify(event)}\n`, { mode: 0o600 })
  } catch {}
}

export function clearDelegationTurnState(stateDir, conversationId) {
  const id = normalizeId(conversationId)
  if (!stateDir || !id) return
  try {
    withFileLock(join(stateDir, `${id}.turn.json`), (file) => rmSync(file, { force: true }))
  } catch {}
}

function checkTurnBudget(stateDir, conversationId, epoch, classification, config, now) {
  if (!stateDir || !conversationId) {
    return {
      decision: 'deny',
      reason: 'Main Assistant Delegation Harness (Layer 2): missing turn state path; dispatch via `task_plan` instead of local inspection.',
    }
  }
  const turnFile = join(stateDir, `${conversationId}.turn.json`)
  try {
    return withFileLock(turnFile, (file) => {
      const stored = readJsonSafe(file)
      let count = Number.isInteger(stored?.count) && stored.count >= 0 ? stored.count : 0
      let exemptCount = Number.isInteger(stored?.exemptCount) && stored.exemptCount >= 0 ? stored.exemptCount : 0
      let startedAt = Number.isFinite(stored?.startedAt) && stored.startedAt > 0 ? stored.startedAt : 0
      if (epoch !== (typeof stored?.epoch === 'string' ? stored.epoch : '')) {
        count = 0
        exemptCount = 0
        startedAt = 0
      }
      if (classification.kind === 'exempt_read') {
        if (exemptCount >= config.maxExemptReads) {
          const reason = `Main Assistant Delegation Harness (Layer 2 circuit breaker): skill/MCP schema read limit reached (${exemptCount}/${config.maxExemptReads} in this turn). Dispatch a worker Agent via \`task_plan\` instead.`
          recordAuditEvent(stateDir, { at: now, conversationId, layer: 'layer2_exempt_limit', tool: classification.tool, exemptCount, decision: 'deny' })
          return { decision: 'deny', reason }
        }
        atomicWrite(file, `${JSON.stringify({ epoch, count, exemptCount: exemptCount + 1, startedAt })}\n`)
        return PASS
      }
      if (count >= config.maxLocalReads) {
        const elapsedMs = startedAt > 0 ? Math.max(0, now - startedAt) : 0
        const reason = `Main Assistant Delegation Harness (Layer 2 circuit breaker): per-turn local inspection limit exceeded (${count}/${config.maxLocalReads} calls in this turn; blocked \`${classification.tool}\`). Stop investigating locally and immediately dispatch a worker Agent via \`task_plan\`.`
        recordAuditEvent(stateDir, { at: now, conversationId, layer: 'layer2_step_limit', tool: classification.tool, count, elapsedMs, decision: 'deny' })
        return { decision: 'deny', reason }
      }
      if (startedAt > 0 && now - startedAt > config.maxTurnDurationMs) {
        const elapsedMs = now - startedAt
        const reason = `Main Assistant Delegation Harness (Layer 2 circuit breaker): per-turn local inspection duration exceeded (${(elapsedMs / 1000).toFixed(1)}s > ${(config.maxTurnDurationMs / 1000).toFixed(0)}s limit; blocked \`${classification.tool}\`). Stop investigating locally and immediately dispatch a worker Agent via \`task_plan\`.`
        recordAuditEvent(stateDir, { at: now, conversationId, layer: 'layer2_duration_limit', tool: classification.tool, count, elapsedMs, decision: 'deny' })
        return { decision: 'deny', reason }
      }
      atomicWrite(file, `${JSON.stringify({ epoch, count: count + 1, exemptCount, startedAt: startedAt > 0 ? startedAt : now })}\n`)
      return PASS
    })
  } catch {
    return {
      decision: 'deny',
      reason: 'Main Assistant Delegation Harness (Layer 2): turn budget state unavailable; dispatch a worker Agent via `task_plan` instead.',
    }
  }
}

export function decide(payload, stateDir, opts = {}) {
  try {
    if (!payload || typeof payload !== 'object') return PASS
    const identity = identifySession(payload, stateDir, opts)
    if (!identity.isMain) return PASS
    const config = loadHarnessConfig({ ...opts, sessionConfig: opts.sessionConfig ?? identity.sessionConfig })
    if (!config.enabled) return PASS

    const toolCall = payload.toolCall || payload.tool_call || {}
    const toolName = toolCall.name || payload.toolName || payload.tool_name || ''
    const toolArgs = toolCall.args || toolCall.input || payload.toolInput || {}
    const classification = classifyTool(toolName, toolArgs, config)
    const now = typeof opts.now === 'number' && Number.isFinite(opts.now) ? opts.now : Date.now()
    if (classification.kind === 'allow_delegation' || classification.kind === 'passthrough') return PASS
    if (classification.kind === 'block_layer1') {
      const reason = `Main Assistant Delegation Harness (Layer 1): \`${classification.tool}\` is hard-blocked in the main assistant session to prevent local execution or file edits. Dispatch a worker Agent via \`task_plan\` immediately (worker Agents are 100% unrestricted).`
      recordAuditEvent(stateDir, { at: now, conversationId: identity.conversationId, layer: 'layer1_tool_block', tool: classification.tool, decision: 'deny' })
      return { decision: 'deny', reason }
    }
    return checkTurnBudget(stateDir, identity.conversationId, resolveTurnEpoch(payload, stateDir, identity.conversationId), classification, config, now)
  } catch {
    return PASS
  }
}

export function installDelegationHarness({
  agyDir,
  stateDir = agyDir ? join(agyDir, HARNESS_PLUGIN) : '',
  script,
  node = process.execPath,
  platform = process.platform,
  log = () => {},
}) {
  try {
    node = stableNodePath(node)
    const pluginDir = join(dirname(agyDir), 'config', 'plugins', HARNESS_PLUGIN)
    const installedScript = join(pluginDir, 'delegation-harness.mjs')
    const installedLib = join(pluginDir, 'lib', 'delegation-harness.js')
    const shQuote = (s) => `'${String(s).replace(/'/g, "'\\''")}'`
    const winQuote = (s) => `"${s}"`
    const shCmd = `if [ -r ${shQuote(installedScript)} ] && [ -r ${shQuote(installedLib)} ] && [ -x ${shQuote(node)} ]; then exec ${shQuote(node)} ${shQuote(installedScript)} --state ${shQuote(stateDir)}; else cat >/dev/null 2>&1; printf '%s\\n' '{"decision":"ask"}'; fi`
    const winFallback = 'echo {"decision":"ask"}'
    const hookSpec = {
      PreToolUse: [
        {
          matcher: '*',
          hooks: [
            {
              type: 'command',
              command: platform === 'win32'
                ? `if exist ${winQuote(node)} (if exist ${winQuote(installedScript)} (if exist ${winQuote(installedLib)} (${winQuote(node)} ${winQuote(installedScript)} --state ${winQuote(stateDir)}) else (${winFallback})) else (${winFallback})) else (${winFallback})`
                : `/bin/sh -c ${shQuote(shCmd)}`,
              timeout: 10,
            },
          ],
        },
      ],
    }

    mkdirSync(join(pluginDir, 'lib'), { recursive: true, mode: 0o700 })
    const srcDir = dirname(script)
    for (const [src, dst] of [
      [script, installedScript],
      [join(srcDir, 'lib', 'delegation-harness.js'), installedLib],
      [join(srcDir, 'lib', 'delegation-harness-policy.js'), join(pluginDir, 'lib', 'delegation-harness-policy.js')],
      [join(srcDir, 'lib', 'media-guard.js'), join(pluginDir, 'lib', 'media-guard.js')],
    ]) {
      const buf = readFileSync(src)
      if (!existsSync(dst) || !readFileSync(dst).equals(buf)) atomicWrite(dst, buf)
    }
    for (const [fileName, obj] of [
      ['package.json', { type: 'module' }],
      ['plugin.json', { name: HARNESS_PLUGIN }],
      ['hooks.json', { [HARNESS_PLUGIN]: hookSpec }],
    ]) {
      const dst = join(pluginDir, fileName)
      const content = `${JSON.stringify(obj, null, 2)}\n`
      if (!existsSync(dst) || readFileSync(dst, 'utf8') !== content) atomicWrite(dst, content)
    }
    return pluginDir
  } catch (err) {
    log(`delegation harness: ${err.message}`)
    return ''
  }
}
