// Test child. Each prompt starts a separate real, bounded subprocess in the fixture directory.
import { createServer } from 'node:http'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { appendFileSync, existsSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const root = process.env.ANTIGRAVITY_CLI_CONFIG_DIR
const audit = fields => appendFileSync(join(root, 'calls'), JSON.stringify({ time: Date.now(), pid: process.pid, ...fields }) + '\n')
const reply = (id, result) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result }) + '\n')
const quotaFixture = join(root, 'quota-fixture.json')
if (existsSync(quotaFixture)) {
  const native = createServer(async (req, res) => {
    if (req.method !== 'POST' || req.url !== '/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary') return res.writeHead(404).end()
    const chunks = []
    for await (const chunk of req) chunks.push(chunk)
    audit({ path: req.url, params: JSON.parse(Buffer.concat(chunks)) })
    const { status, body, delayMs } = JSON.parse(readFileSync(quotaFixture))
    if (delayMs) await new Promise(resolve => setTimeout(resolve, delayMs))
    res.writeHead(status).end(JSON.stringify(body))
  })
  await new Promise(resolve => native.listen(0, '127.0.0.1', resolve))
  writeFileSync(process.argv[process.argv.indexOf('--log-file') + 1],
    `Language server listening on random port at ${native.address().port} for HTTP\n`)
}
const childProgram = `
const fs = require('node:fs')
const [path, id, delay] = process.argv.slice(1)
const record = event => fs.appendFileSync(path, JSON.stringify({ event, id, at: Date.now() }) + '\\n')
record('begin')
setTimeout(() => record('end'), Number(delay))
`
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
    const child = spawn(process.execPath, ['-e', childProgram, join(root, 'jobs'), name, delay], { stdio: 'ignore' })
    child.on('exit', () => reply(id, { stopReason: 'end_turn' }))
    return
  }
  if (id !== undefined) reply(id, {})
})
