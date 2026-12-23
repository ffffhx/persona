#!/usr/bin/env node
import { readFileSync } from 'node:fs'
import { parseArgs } from 'node:util'
import { decide } from './lib/delegation-harness.js'

const { values } = parseArgs({
  options: { state: { type: 'string' }, config: { type: 'string' } },
  strict: false,
})
let payload
try {
  payload = JSON.parse(readFileSync(0, 'utf8'))
} catch {}
process.stdout.write(JSON.stringify(decide(payload, values.state, { configPath: values.config })) + '\n')
