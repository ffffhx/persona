import assert from 'node:assert/strict'
import test from 'node:test'
import { windowsCLI } from '../agy-quota-reporter.mjs'

test('Windows CLI discovery preserves drive letters, spaces and quoted PATH entries', () => {
  const env = { Path: 'relative;"D:\\Tools 中文";C:\\Other', APPDATA: 'C:\\Roaming' }
  const home = 'C:\\Users\\example'
  assert.equal(windowsCLI('agy', home, env, () => true), 'D:\\Tools 中文\\agy.exe')
  assert.equal(windowsCLI('codex', home, env, p => p.includes('npm')), 'C:\\Roaming\\npm\\codex.exe')
  assert.equal(windowsCLI('agy', home, { AGY_BIN: 'D:\\agy.cmd' }, p => p.endsWith('.cmd')), undefined)
})
