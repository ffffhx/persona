// Test child. Each prompt starts a separate real, bounded subprocess in the fixture directory.
import { nativeTerminal } from './native-summary-fixture.mjs'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { appendFileSync, existsSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const root = process.env.ANTIGRAVITY_CLI_CONFIG_DIR
const audit = fields => appendFileSync(join(root, 'calls'), JSON.stringify({ time: Date.now(), pid: process.pid, ...fields }) + '\n')
const reply = (id, result) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result }) + '\n')
const childProgram = `
const fs = require('node:fs')
const [path, id, delay] = process.argv.slice(1)
const record = event => fs.appendFileSync(path, JSON.stringify({ event, id, at: Date.now() }) + '\\n')
record('begin')
setTimeout(() => record('end'), Number(delay))
`
const running = new Map()
createInterface({ input: process.stdin }).on('line', line => {
  const { id, method, params } = JSON.parse(line)
  if (!method) return
  audit({ method, raw: params.sessionId, cwd: params.cwd })
  if (method === 'initialize') return reply(id, { agentCapabilities: { loadSession: true } })
  if (method === 'session/new') return reply(id, { sessionId: randomUUID() })
  if (method === 'session/load' && existsSync(join(root, 'reject-' + params.sessionId))) {
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, error: { code: -32000, message: 'Missing session' } }) + '\n')
    return
  }
  if (method === 'session/prompt') {
    const [name, delay] = params.prompt[0].text.split(' ')
    if (name === 'crash-before-tool') {
      nativeTerminal(root, params.sessionId, params.prompt[0].text, true)
      process.exit(42) // terminal export, no ACP reply
    }
    const child = spawn(process.execPath, ['-e', childProgram, join(root, 'jobs'), name, delay], { stdio: 'ignore' })
    running.set(params.sessionId, { child, name })
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', method: 'session/update', params: {
      sessionId: params.sessionId, update: { sessionUpdate: 'tool_call', toolCallId: name, kind: 'execute', status: 'in_progress' },
    } }) + '\n')
    child.on('exit', (_, signal) => {
      running.delete(params.sessionId)
      if (signal && name === 'cancel-no-receipt') {
        reply(id, { ok: true })
      } else if (signal && name === 'cancel-rpc') {
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, error: { code: -32800, message: 'Request cancelled' } }) + '\n')
      } else {
        reply(id, { stopReason: signal ? 'cancelled' : 'end_turn' })
      }
    })
    return
  }
  if (method === 'session/cancel') {
    const job = running.get(params.sessionId)
    if (job?.name === 'lose-cancel') process.exit(43)
    job?.child.kill()
    return
  }
  if (id !== undefined) reply(id, {})
})
