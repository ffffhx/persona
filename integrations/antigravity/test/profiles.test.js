import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime, resolveStandardAgyDir } from '../lib/runtime.js'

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
  // override, wrong token store or inherited host HOME fails the child before it can answer.
  writeFileSync(bin, `#!/bin/sh
[ "$ANTIGRAVITY_CLI_CONFIG_DIR" = "$HOME/.gemini/antigravity-cli" ] || exit 9
[ "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1 ] || exit 10
exec "${process.execPath}" "${fake}" "$HOME" "$@"
`)
  chmodSync(bin, 0o700)
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: n.path, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    rmSync(home, { recursive: true, force: true })
  })
  const parentEnv = { ...process.env }
  await runtime.start()
  await n.ready
  const definitions = Object.fromEntries(n.hello.launchers.map((l) => [l.name, l.env.HOME]))
  assert.deepEqual(definitions, { agy: homes.pro, 'agy-pro': homes.pro, 'agy-ultra': homes.ultra })
  const start = (p) => n.peer.call('session.start', { cwd: home, ...p }).then((r) => r.session)
  for (const p of [{}, { launcher: 'agy' }, { launcher: 'agy-pro' }]) {
    assert.equal((await start(p)).launcher, 'agy-pro')
  }
  await assert.rejects(start({ resume: 'agy-11111111-2222-3333-4444-555555555555' }), /original Antigravity session ID/)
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
  // The same managed name can be assigned to either account. Health, models and start must all follow HOME.
  writeFileSync(join(homes.ultra, 'catalog.json'), JSON.stringify({ models: [{ modelId: 'ultra', name: 'ultra' }], promptError: 'Ultra unavailable' }))
  for (const [name, dir] of Object.entries(homes)) {
    const p = { launcher: 'managed-account', env: { HOME: dir } }
    assert.equal((await start(p)).launcher, 'agy-' + name)
    const models = await n.peer.call('launchers.models', { ...p, refresh: true })
    assert.deepEqual(models.models.map((m) => m.id), [name])
    const check = n.peer.call('launchers.check', { ...p, cwd: home, prompt: 'OK' })
    if (name === 'pro') assert.equal((await check).ok, true)
    else await assert.rejects(check, /Ultra unavailable/)
  }
  for (const launcher of ['agy-pro', 'agy-ultra']) {
    const check = n.peer.call('launchers.check', { launcher, cwd: home, prompt: 'OK' })
    if (launcher === 'agy-pro') assert.equal((await check).ok, true)
    else await assert.rejects(check, /Ultra unavailable/)
  }
  for (const name of ['agy', 'agy-pro']) {
    await assert.rejects(start({ launcher: name, env: { HOME: homes.ultra } }), /conflicts/)
  }
  await assert.rejects(start({ launcher: 'custom', env: { HOME: home } }), /Unknown Antigravity profile HOME/)
  assert.ok(n.hello.launchers.every((l) => l.assistant && l.agy_profile_protocol === 1))
  assert.deepEqual({ ...process.env }, parentEnv)
})

test('new and existing tasks check the resolved profile before using ACP and reread the protection deadline', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-protection-'))
  const file = join(home, '.persona', 'agy-profile-protection.json')
  mkdirSync(join(home, '.persona'))
  const saved = process.env.AGY_PROFILE_PROTECTION_FILE
  delete process.env.AGY_PROFILE_PROTECTION_FILE
  t.after(() => {
    if (saved === undefined) delete process.env.AGY_PROFILE_PROTECTION_FILE
    else process.env.AGY_PROFILE_PROTECTION_FILE = saved
  })

  const bin = join(home, 'fake-agy')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\necho "$@" >> "$HOME/launched"\nexec "${process.execPath}" "${fake}" "$HOME" "$@"\n`, { mode: 0o700 })
  const node = await startFakeNode(t, { hub: false })
  const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: node.path, log: () => {} })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await runtime.start()
  await node.ready
  const homes = Object.fromEntries(node.hello.launchers.map((l) => [l.name, l.env.HOME]))
  for (const dir of new Set(Object.values(homes))) {
    mkdirSync(dir, { recursive: true })
    writeFileSync(join(dir, 'catalog.json'), '{"models":[]}')
  }
  const start = (params) => node.peer.call('session.start', { cwd: home, ...params }).then((r) => r.session.launcher)
  const deadline = '2026-11-30T01:00:00+08:00'
  let now = Date.parse('2026-11-29T16:59:59.999Z')
  const clock = t.mock.method(Date, 'now', () => now)
  writeFileSync(file, JSON.stringify({ protected_until: { ultra: deadline } }))
  const protectedUltra = {
    code: 'agy_profile_protected', message: 'Ultra 正在保护期，暂时不接任务',
    data: { agy_profile: 'ultra', protected_until: new Date(deadline).toISOString() },
  }
  await assert.rejects(start({ launcher: 'agy-ultra', prompt: 'new task' }), protectedUltra)
  await assert.rejects(start({ launcher: 'managed', env: { HOME: homes['agy-ultra'] }, prompt: 'task' }), protectedUltra)
  await assert.rejects(start({ launcher: 'agy-ultra', assistant: true }), protectedUltra)
  const ultra = { launcher: 'agy-ultra', cwd: home }
  await assert.rejects(node.peer.call('launchers.check', { ...ultra, prompt: 'fixture' }), protectedUltra)
  await assert.rejects(node.peer.call('launchers.models', { ...ultra, refresh: true }), protectedUltra)
  assert.equal(existsSync(join(homes['agy-ultra'], 'launched')), false)
  for (const params of [{}, { launcher: 'agy' }, { launcher: 'agy-pro' }]) {
    assert.equal(await start(params), 'agy-pro')
  }

  now++ // exactly 01:00 in the configured offset
  const { session } = await node.peer.call('session.start', { cwd: home, launcher: 'managed', env: { HOME: homes['agy-ultra'] } })
  assert.equal(session.launcher, 'agy-ultra')
  const send = () => node.peer.call('session.send', { session_id: session.session_id, text: 'continue' })
  const calls = () => ['launched', 'calls.jsonl'].map((name) => readFileSync(join(homes['agy-ultra'], name), 'utf8'))
  const before = calls()
  now--
  await assert.rejects(send(), protectedUltra)
  assert.deepEqual(calls(), before)
  now += 2
  assert.equal(await start({ launcher: 'agy-ultra' }), 'agy-ultra')
  now -= 2
  const override = join(home, 'override.json')
  process.env.AGY_PROFILE_PROTECTION_FILE = override
  assert.equal(await start({ launcher: 'agy-ultra' }), 'agy-ultra') // missing override
  for (const config of [{}, { protected_until: {} }]) {
    writeFileSync(override, JSON.stringify(config))
    assert.equal(await start({ launcher: 'agy-ultra' }), 'agy-ultra')
  }
  writeFileSync(override, JSON.stringify({ protected_until: { pro: deadline } }))
  await assert.rejects(start({ launcher: 'agy' }), { code: 'agy_profile_protected', message: 'Pro 正在保护期，暂时不接任务' })
  assert.equal(await start({ launcher: 'agy-ultra' }), 'agy-ultra')
  writeFileSync(override, JSON.stringify({ protected_until: { ultra: 'invalid' } }))
  await assert.rejects(start({ launcher: 'agy-ultra' }), { code: 'agy_protection_config_invalid' })
  assert.equal(await start({ launcher: 'agy-pro' }), 'agy-pro')

  writeFileSync(override, JSON.stringify({ protected_until: { ultra: deadline } }))
  now = Date.parse(deadline)
  await send()
  clock.mock.restore()
  await until('follow-up reaches Ultra at expiry', () => calls()[1].includes('session/prompt'))
})

test('an empty launcher rejects the host .gemini tree, sibling accounts and symlinks passed to --agy-dir', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-config-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const old = join(home, '.gemini', 'antigravity-cli')
  mkdirSync(old, { recursive: true })
  symlinkSync(join(home, '.gemini'), join(home, 'alias'), 'dir')
  const companion = fileURLToPath(new URL('../companion.mjs', import.meta.url))
  for (const agyDir of [old, join(home, '.gemini'), join(home, '.gemini/other-account'), join(home, 'alias/other-account'), join(home, 'alias/antigravity-cli')]) {
    const cli = spawnSync(process.execPath, [companion, '--agy-dir', agyDir, '--no-update'], {
      env: { ...process.env, HOME: home }, encoding: 'utf8', timeout: 3000,
    })
    assert.equal(cli.status, 1)
    assert.match(cli.stderr, /legacy host CLI directory/)
    const n = await startFakeNode(t)
    await assert.rejects(async () => {
      const runtime = createAgyRuntime({ home, agyDir, agyBin: process.execPath, socketPath: n.path })
      t.after(() => runtime.stop())
      await runtime.start()
      await n.ready
      await n.peer.call('session.start', {})
    }, /legacy host CLI directory/)
    assert.equal(n.hellos, 0)
  }
})

test('old nodes cannot dispatch an AGY session before or after hello', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-handshake-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const n = await startFakeNode(t, { features: [] })
  let release
  n.holdHello = new Promise((resolve) => { release = resolve })
  const bin = join(home, 'fake-agy')
  writeFileSync(bin, '#!/bin/sh\nexit 1\n', { mode: 0o700 })
  const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: n.path, log: () => {} })
  t.after(() => runtime.stop())
  await runtime.start()
  await until('pending hello', () => n.hellos === 1)
  const [peer] = n.peers
  const rejected = assert.rejects(peer.call('session.start', {}), /closed|required features|connection/i)
  release()
  await rejected
  await peer.done
  await assert.rejects(peer.call('session.start', {}), /closed/)
})

test('bare IDs resume host-only or previous Pro-only history and disappear from inventory on a UUID collision', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-old-session-'))
  const proHome = join(home, '.config/herdr-app/data/antigravity-profiles/pro/home')
  const raw = '11111111-2222-3333-4444-555555555555'
  function transcript(dir, text) {
    const logs = join(dir, '.gemini/antigravity-cli/brain', raw, '.system_generated/logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: text, status: 'DONE' }) + '\n')
  }
  const bin = join(home, 'fake-agy')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\nexec "${process.execPath}" "${fake}" "$HOME" "$@"\n`, { mode: 0o700 })
  mkdirSync(proHome, { recursive: true })
  for (const dir of [home, proHome]) writeFileSync(join(dir, 'catalog.json'), JSON.stringify({ models: [{ modelId: 'm', name: 'm' }] }))
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: n.path, log: () => {} })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await runtime.start()
  await n.ready
  const oldId = 'agy-' + raw
  const send = () => n.peer.call('session.send', { session_id: oldId, text: 'continue' })
  const history = (id) => n.peer.call('session.items', { session_id: id })
  await assert.rejects(send(), /unique original/)
  // 561adef5 wrote this Pro history under a bare Persona ID. There is no host copy.
  transcript(proHome, 'first profile release')
  assert.equal((await history(oldId)).items[0].text, 'first profile release')
  await send()
  await until('previous Pro ID receives prompt on Pro', () => readFileSync(join(proHome, 'calls.jsonl'), 'utf8').includes('session/prompt'))
  await until('previous Pro ID listed', () => n.last('runtime.sessions')?.sessions.some((s) => s.session_id === oldId))
  rmSync(join(proHome, '.gemini'), { recursive: true })
  transcript(home, 'original conversation')
  assert.equal((await history(oldId)).items[0].text, 'original conversation')
  await send()
  await until('only original ACP received prompt', () => readFileSync(join(home, 'calls.jsonl'), 'utf8').includes('session/prompt'))
  const { session } = await n.peer.call('session.start', { launcher: 'agy-pro', cwd: home })
  assert.equal(session.session_id, 'agy-pro-' + raw)
  transcript(proHome, 'separate Pro conversation')
  const before = readFileSync(join(proHome, 'calls.jsonl'), 'utf8')
  await assert.rejects(send(), /unique original/)
  await assert.rejects(history(oldId), /unique original/)
  await until('ambiguous ID removed from inventory', () => {
    const rows = n.last('runtime.sessions')?.sessions || []
    return rows.some((s) => s.session_id === session.session_id) && !rows.some((s) => s.session_id === oldId)
  })
  assert.equal((await history(session.session_id)).items[0].text, 'separate Pro conversation')
  assert.equal(readFileSync(join(proHome, 'calls.jsonl'), 'utf8'), before)
  // After restart a newly issued scoped ID still cannot be mistaken for one from 561adef5.
  await runtime.stop()
  rmSync(join(home, '.gemini'), { recursive: true })
  const next = await startFakeNode(t)
  const restarted = createAgyRuntime({ home, agyBin: bin, socketPath: next.path, log: () => {} })
  t.after(() => restarted.stop())
  await restarted.start()
  await next.ready
  await assert.rejects(next.peer.call('session.send', { session_id: oldId, text: 'continue' }), /unique original/)
  assert.equal((await next.peer.call('session.items', { session_id: session.session_id })).items[0].text, 'separate Pro conversation')
})

test('host config identity survives case variants and directory links', async (t) => {
  const base = mkdtempSync(join(tmpdir(), 'agy-inode-'))
  t.after(() => rmSync(base, { recursive: true, force: true }))
  const home = join(base, 'server')
  const config = join(home, '.gemini')
  mkdirSync(config, { recursive: true })
  const variant = join(base, 'SERVER')
  if (!existsSync(variant)) symlinkSync(home, variant, 'dir')
  assert.equal(statSync(variant).ino, statSync(home).ino)
  const alias = join(base, 'linked-config')
  symlinkSync(join(variant, '.gemini'), alias, 'dir')
  for (const [name, parent] of [['case variant', join(variant, '.gemini')], ['symlink', alias]]) {
    await t.test(name, () => {
      assert.throws(() => createAgyRuntime({ home, agyDir: join(parent, 'missing', 'cli') }),
        /legacy host CLI directory/, parent)
    })
  }
})

test('standard Antigravity CLI fallback works without herdr-app profiles directory', async (t) => {
  const savedForce = process.env.AGY_CLI_FORCE_FILE_TOKEN_STORAGE
  delete process.env.AGY_CLI_FORCE_FILE_TOKEN_STORAGE
  t.after(() => {
    if (savedForce === undefined) delete process.env.AGY_CLI_FORCE_FILE_TOKEN_STORAGE
    else process.env.AGY_CLI_FORCE_FILE_TOKEN_STORAGE = savedForce
  })
  const home = mkdtempSync(join(tmpdir(), 'agy-standard-'))
  const stdDir = join(home, '.gemini', 'antigravity-cli')
  const raw = '11111111-2222-3333-4444-555555555555'
  const logs = join(stdDir, 'brain', raw, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript.jsonl'), JSON.stringify({
    step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'hello standard agy', status: 'DONE',
  }) + '\n')
  writeFileSync(join(home, 'catalog.json'), JSON.stringify({ models: [{ modelId: 'standard-model', name: 'Standard Model' }] }))
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  const bin = join(home, 'agy')
  writeFileSync(bin, `#!/bin/sh
[ "$HOME" = "${home}" ] || exit 11
[ -z "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" ] || exit 12
exec "${process.execPath}" "${fake}" "$HOME" "$@"
`)
  chmodSync(bin, 0o700)
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyBin: bin, socketPath: n.path, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    rmSync(home, { recursive: true, force: true })
  })
  await runtime.start()
  await n.ready

  assert.deepEqual(n.hello.launchers.map((l) => l.name), ['agy'])
  assert.equal(n.hello.launchers[0].agy_profile_protocol, 1)
  assert.equal(n.hello.launchers[0].env.HOME, home)

  const catalog = await n.peer.call('launchers.models', { launcher: 'agy', refresh: true })
  assert.deepEqual(catalog.models.map((m) => m.id), ['standard-model'])

  const { session } = await n.peer.call('session.start', { cwd: home, launcher: 'agy' })
  assert.equal(session.session_id, 'agy-' + raw)
  assert.equal(session.launcher, 'agy')

  const history = await n.peer.call('session.items', { session_id: session.session_id })
  assert.equal(history.items[0].text, 'hello standard agy')
  assert.equal(existsSync(join(home, '.config', 'herdr-app')), false)
})

test('resolveStandardAgyDir and ANTIGRAVITY_HOME activate standard mode without herdr-app', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-env-home-'))
  const customRoot = join(home, 'my-antigravity')
  const customCli = join(customRoot, 'antigravity-cli')
  mkdirSync(customCli, { recursive: true })
  t.after(() => rmSync(home, { recursive: true, force: true }))

  assert.equal(resolveStandardAgyDir(home, { ANTIGRAVITY_HOME: customRoot }), customCli)
  assert.equal(resolveStandardAgyDir(home, { ANTIGRAVITY_CLI_CONFIG_DIR: '/tmp/direct-agy' }), '/tmp/direct-agy')
  assert.equal(resolveStandardAgyDir(home, {}), join(home, '.gemini', 'antigravity-cli'))

  writeFileSync(join(home, 'catalog.json'), JSON.stringify({ models: [{ modelId: 'env-model', name: 'Env Model' }] }))
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  const bin = join(home, 'agy')
  writeFileSync(bin, `#!/bin/sh
exec "${process.execPath}" "${fake}" "$HOME" "$@"
`)
  chmodSync(bin, 0o700)
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home,
    env: { ANTIGRAVITY_HOME: customRoot },
    agyBin: bin,
    socketPath: n.path,
    log: () => {},
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await n.ready
  assert.deepEqual(n.hello.launchers.map((l) => l.name), ['agy'])
  const models = await n.peer.call('launchers.models', { launcher: 'agy', refresh: true })
  assert.deepEqual(models.models.map((m) => m.id), ['env-model'])
})
