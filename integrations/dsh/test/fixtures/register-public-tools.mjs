// Run by the Go reconnect test against its node's isolated runtime socket.
import { createDshRuntime } from '../../lib/dsh.js'
import { until } from '../../../runtime-sdk/testing/fake-node.js'

const registered = new Set()
const runtime = createDshRuntime({
  on() {},
  controller: { list: async () => ({ items: [] }) },
  registerTool(tool) {
    registered.add(tool.name)
    return () => registered.delete(tool.name)
  },
}, { socketPath: process.argv[2] })

runtime.start()
try {
  await until('DSH registered the public contacts tool', () => registered.has('mcp__persona__phone_contacts'))
} finally {
  runtime.stop()
}
