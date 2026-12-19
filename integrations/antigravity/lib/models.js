import { execFile, spawn } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { promisify } from 'node:util'

const run = promisify(execFile)
const SIGNED_OUT = /\b(?:sign(?:ed)?|log(?:ged)?)[ -]?in\b/i

// The CLI prints tab-separated IDs and names, with optional progress lines before the list. ACP offers the same
// catalog as modelId/name objects. Neither source requires a prompt or a billable request.
export function mapModels(entries, configured = '') {
  const seen = new Set()
  const models = entries.flatMap((entry) => {
    const id = entry?.modelId || entry?.id
    if (typeof id !== 'string' || !id || seen.has(id)) return []
    seen.add(id)
    return [{ id, name: entry.name || id }]
  })
  return models.map((model) => {
    const effort = model.id.match(/-(low|medium|high)$/)?.[1]
    const base = effort ? model.id.slice(0, -effort.length - 1) : model.id
    const efforts = ['low', 'medium', 'high'].filter((level) => seen.has(`${base}-${level}`))
    return {
      ...model,
      default: model.id === configured || model.name === configured,
      efforts,
      ...(effort ? { default_effort: effort } : {}),
    }
  })
}

export async function discoverModelsViaAcp(bin, { env = process.env, timeout = 25_000, signal, spawner = spawn } = {}) {
  const childEnv = { ...env, AGY_CLI_DISABLE_AUTO_UPDATE: env.AGY_CLI_DISABLE_AUTO_UPDATE ?? 'true' }
  const tmpDir = mkdtempSync(join(tmpdir(), 'persona-agy-models-'))
  return new Promise((resolve, reject) => {
    let settled = false
    const child = spawner(bin, ['acp', '--gemini-dir', tmpDir], {
      env: childEnv,
      stdio: ['pipe', 'pipe', 'pipe'],
      windowsHide: true,
    })
    const rl = createInterface({ input: child.stdout, crlfDelay: Infinity })
    const removeTmp = () => {
      try {
        rmSync(tmpDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 150 })
      } catch {}
    }
    const finish = (err, value) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      signal?.removeEventListener('abort', onAbort)
      rl.close()
      try { child.stdin.end() } catch {}
      if (child.exitCode === null && child.signalCode === null) {
        try { child.kill() } catch {}
      } else {
        removeTmp()
      }
      if (err) reject(err)
      else resolve(value)
    }
    const onAbort = () => finish(new Error('agy acp model discovery aborted'))
    const timer = setTimeout(() => finish(new Error('agy acp model discovery timed out')), timeout)
    timer.unref?.()
    if (signal?.aborted) {
      onAbort()
      return
    }
    signal?.addEventListener('abort', onAbort, { once: true })
    child.once('exit', () => {
      removeTmp()
      finish(new Error('agy acp exited before returning models'))
    })
    child.once('error', (err) => {
      removeTmp()
      finish(err)
    })
    rl.on('line', (line) => {
      const trimmed = line.trim()
      if (!trimmed) return
      let msg
      try { msg = JSON.parse(trimmed) } catch { return }
      if (msg.id === 1) {
        if (msg.error) return finish(new Error(msg.error.message || 'agy acp initialize failed'))
        try {
          child.stdin.write(`${JSON.stringify({
            jsonrpc: '2.0',
            id: 2,
            method: 'session/new',
            params: { cwd: tmpDir, mcpServers: [] },
          })}\n`)
        } catch (err) {
          finish(err)
        }
      } else if (msg.id === 2) {
        if (msg.error) return finish(new Error(msg.error.message || 'agy acp session/new failed'))
        const entries = msg.result?.models?.availableModels
          || msg.result?.configOptions?.find((c) => c.id === 'model' || c.category === 'model')?.options
          || []
        if (!Array.isArray(entries) || !entries.length) {
          return finish(new Error('agy acp returned no models'))
        }
        finish(null, mapModels(entries))
      }
    })
    try {
      child.stdin.write(`${JSON.stringify({
        jsonrpc: '2.0',
        id: 1,
        method: 'initialize',
        params: { protocolVersion: 1, clientCapabilities: {}, clientInfo: { name: 'persona', version: '0.1.0' } },
      })}\n`)
    } catch (err) {
      finish(err)
    }
  })
}

export async function discoverModels(bin, { env = process.env, timeout = 25_000, signal, runner = run, acpFallback = discoverModelsViaAcp } = {}) {
  const childEnv = { ...env, AGY_CLI_DISABLE_AUTO_UPDATE: env.AGY_CLI_DISABLE_AUTO_UPDATE ?? 'true' }
  try {
    const { stdout } = await runner(bin, ['models'], { env: childEnv, timeout, signal, maxBuffer: 1024 * 1024, windowsHide: true })
    const entries = stdout.split(/\r?\n/).flatMap((line) => {
      const fields = line.trim().split(/\t+/)
      return fields.length >= 2 && /^\S+$/.test(fields[0]) ? [{ id: fields[0], name: fields[1] }] : []
    })
    if (!entries.length) throw new Error('agy models returned no models')
    return mapModels(entries)
  } catch (err) {
    if (signal?.aborted || SIGNED_OUT.test(`${err?.message || ''} ${err?.stderr || ''}`)) throw err
    try {
      return await acpFallback(bin, { env: childEnv, timeout, signal })
    } catch {
      throw err
    }
  }
}
