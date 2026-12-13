import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { defaultAgyDir, findAgyBin, findCodexBin, profileProtection } from '../agy-quota-reporter.mjs'

test('defaultAgyDir discovers standard Antigravity CLI directories from env or home', () => {
  const home = mkdtempSync(join(tmpdir(), 'agy-reporter-dir-'))
  try {
    assert.equal(defaultAgyDir(home, {}), join(home, '.gemini', 'antigravity-cli'))
    assert.equal(
      defaultAgyDir(home, { ANTIGRAVITY_CLI_CONFIG_DIR: '/custom/cfg' }),
      '/custom/cfg',
    )
    assert.equal(
      defaultAgyDir(home, { ANTIGRAVITY_CLI_HOME: '/custom/cli-home' }),
      '/custom/cli-home',
    )

    const agyHome = join(home, 'custom-agy')
    mkdirSync(agyHome, { recursive: true })
    assert.equal(defaultAgyDir(home, { ANTIGRAVITY_HOME: agyHome }), agyHome)

    const nested = join(agyHome, 'antigravity-cli')
    mkdirSync(nested, { recursive: true })
    assert.equal(defaultAgyDir(home, { ANTIGRAVITY_HOME: agyHome }), nested)
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
})

test('profileProtection has no hardcoded operator deadline when protection file is absent', () => {
  const home = mkdtempSync(join(tmpdir(), 'agy-reporter-prot-'))
  try {
    const missing = join(home, 'missing-protection.json')
    assert.equal(profileProtection('ultra', Date.parse('2026-01-01T00:00:00Z'), missing), undefined)
    assert.equal(profileProtection('default', Date.parse('2026-01-01T00:00:00Z'), missing), undefined)

    const policyFile = join(home, 'protection.json')
    writeFileSync(policyFile, JSON.stringify({ protected_until: { ultra: '2026-12-31T00:00:00Z' } }))
    const active = profileProtection('ultra', Date.parse('2026-12-01T00:00:00Z'), policyFile)
    assert.equal(active?.reason, 'agy_profile_protected')
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
})

test('findCodexBin and findAgyBin discover dynamic nvm versions without hardcoded version numbers', () => {
  const home = mkdtempSync(join(tmpdir(), 'agy-reporter-bins-'))
  try {
    const v20 = join(home, '.nvm', 'versions', 'node', 'v20.11.0', 'bin')
    const v24 = join(home, '.nvm', 'versions', 'node', 'v24.2.0', 'bin')
    mkdirSync(v20, { recursive: true })
    mkdirSync(v24, { recursive: true })
    writeFileSync(join(v20, 'codex'), '#!/bin/sh\n')
    writeFileSync(join(v24, 'codex'), '#!/bin/sh\n')
    writeFileSync(join(v24, 'agy'), '#!/bin/sh\n')

    assert.equal(findCodexBin(home, { PATH: '' }), join(v24, 'codex'))
    assert.equal(findAgyBin(home, { PATH: '' }), join(v24, 'agy'))
    assert.equal(findCodexBin(home, { PATH: '', CODEX_BIN: join(v20, 'codex') }), join(v20, 'codex'))
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
})
