import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

test('overlapping starts, follow-up calls and model discovery use the selected profile', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-profiles-'))
  const root = join(home, '.config/herdr-app/data/antigravity-profiles')
  const homes = Object.fromEntries(['pro', 'ultra'].map((name) => [name, join(root, name, 'home')]))
  for (const [name, dir] of Object.entries(homes)) {
    mkdirSync(dir, { recursive: true })
    writeFileSync(join(dir, 'catalog.json'), JSON.stringify({ models: [{ modelId: name, name }] }))
  }
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  const bin = join(home, 'agy')
  // Use the actual child environment to locate the fake account. A leaked config-dir
  // override or inherited host HOME fails the child before it can answer.
  writeFileSync(bin, `#!/bin/sh
[ "$ANTIGRAVITY_CLI_CONFIG_DIR" = "$HOME/.gemini/antigravity-cli" ] || exit 9
exec "${process.execPath}" "${fake}" "$HOME" "$@"
`)
  chmodSync(bin, 0o700)
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: n.path, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    rmSync(home, { recursive: true, force: true })
  })
  const parentHome = process.env.HOME
  await runtime.start()
  await n.ready
  const definitions = Object.fromEntries(n.hello.launchers.map((l) => [l.name, l.env.HOME]))
  assert.deepEqual(definitions, { agy: homes.pro, 'agy-pro': homes.pro, 'agy-ultra': homes.ultra })
  const start = (p) => n.peer.call('session.start', { cwd: home, ...p }).then((r) => r.session)
  for (const p of [{}, { launcher: 'agy' }, { launcher: 'agy-pro' }]) {
    assert.equal((await start(p)).launcher, 'agy-pro')
  }
  assert.equal(existsSync(join(homes.ultra, 'calls.jsonl')), false)
  const [pro, ultra] = await Promise.all([
    start({ launcher: 'agy-pro' }),
    start({ launcher: 'managed-account', env: { HOME: homes.ultra } }),
  ])
  // Both fake accounts deliberately return the same native UUID.
  assert.notEqual(pro.session_id, ultra.session_id)
  assert.equal(ultra.launcher, 'agy-ultra')
  assert.equal((await start({ launcher: 'agy-ultra' })).session_id, ultra.session_id)
  await Promise.all([[pro, 'pro'], [ultra, 'ultra']].map(async ([s, name]) => {
    const catalog = await n.peer.call('launchers.models', { launcher: s.launcher, refresh: true })
    assert.deepEqual(catalog.models.map((m) => m.id), [name])
    await n.peer.call('session.modes', { session_id: s.session_id, model: name })
    const calls = readFileSync(join(homes[name], 'calls.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
    assert.deepEqual(calls.filter((c) => c.method === 'session/set_model').map((c) => c.params.modelId), [name])
  }))
  await assert.rejects(start({ env: { HOME: home } }), /Unknown Antigravity profile HOME/)
  assert.equal(process.env.HOME, parentHome)
})
