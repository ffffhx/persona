import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'

// Native export and SQLite snapshot written after the fixture has observed a terminal result.
export function nativeTerminal(root, raw, text, failed = false) {
  const dir = join(root, 'brain', raw, '.system_generated', 'logs')
  mkdirSync(dir, { recursive: true })
  const created_at = new Date().toISOString()
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: text, created_at },
    { step_index: 1, type: failed ? 'ERROR_MESSAGE' : 'PLANNER_RESPONSE', source: 'MODEL',
      status: failed ? 'ERROR' : 'DONE', content: failed ? 'prompt rejected before execution' : 'job finished', created_at },
  ]
  writeFileSync(join(dir, 'transcript_full.jsonl'), steps.map(s => JSON.stringify(s)).join('\n'))
  const db = new DatabaseSync(join(root, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries(conversation_id PRIMARY KEY,status,not_fully_idle,killed,step_count,title,workspace_uris,last_modified_time)')
    db.prepare("INSERT OR REPLACE INTO conversation_summaries VALUES(?,'CASCADE_RUN_STATUS_IDLE',0,0,2,'','[]',?)").run(raw, created_at)
  } finally { db.close() }
}
