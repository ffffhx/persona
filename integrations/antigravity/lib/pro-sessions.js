// Local rollout state for the physical Pro CLI store. The ledger contains identifiers
// and evidence references only. Prompt text, command arguments and MCP secrets stay out.
import { existsSync, readFileSync, writeFileSync, renameSync } from 'node:fs'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { randomUUID } from 'node:crypto'
import { RpcError } from '../../runtime-sdk/index.js'

export const uncertain = '需确认是否已执行'
export function recoveryError() {
  return new RpcError(`Pro 连接已断，${uncertain}。请核对原作业、文件与外部回执。`, 'agy_recovery_required')
}

export function proSessions(dir, log) {
  const config = join(dir, '.persona-pro-slots.json')
  const ledger = join(dir, '.persona-pro-sessions.sqlite')
  if (!existsSync(config) && !existsSync(ledger)) return
  // Removing the rollout marker after use leaves the ledger and its safety gate in force.
  let lastCapacity
  const capacity = () => {
    let configText
    try { configText = readFileSync(config, 'utf8') } catch (error) {
      if (error.code === 'ENOENT') { lastCapacity = 1; return lastCapacity }
      throw error
    }
    const settings = JSON.parse(configText)
    if (!settings || Array.isArray(settings) || typeof settings !== 'object') throw new Error('Invalid Pro slot configuration')
    const n = settings.slots === undefined ? 10 : settings.slots
    if (!Number.isInteger(n) || n < 0 || n > 10) throw new Error('Pro slots must be an integer from 0 to 10')
    lastCapacity = n
    return n
  }
  // A malformed opt-in drains this profile while the companion keeps serving its other profiles.
  try { capacity() } catch (error) { lastCapacity = 0; log(`Pro slot configuration: ${error.message}`) }
  const db = new DatabaseSync(ledger)
  db.exec(`CREATE TABLE IF NOT EXISTS sessions (
    raw TEXT PRIMARY KEY, address TEXT NOT NULL, cwd TEXT NOT NULL, assistant INTEGER NOT NULL, mcp TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS pro_archives (raw TEXT PRIMARY KEY);
    CREATE TABLE IF NOT EXISTS starts (
    request TEXT PRIMARY KEY, raw TEXT, cwd TEXT NOT NULL, generation TEXT NOT NULL, ready INTEGER NOT NULL DEFAULT 0, created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
    CREATE TABLE IF NOT EXISTS start_reviews(request TEXT, generation TEXT, evidence TEXT);
    CREATE TABLE IF NOT EXISTS turns (
    raw TEXT NOT NULL, request TEXT NOT NULL, generation TEXT NOT NULL,
    state TEXT NOT NULL, created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, evidence TEXT,
    PRIMARY KEY(raw,request));
    CREATE TABLE IF NOT EXISTS turn_inputs (
      raw TEXT, request TEXT, generation TEXT, next_step INTEGER, started INTEGER, input_hash TEXT,
      PRIMARY KEY(raw,request,generation));
    CREATE INDEX IF NOT EXISTS outstanding ON turns(state);
    CREATE TRIGGER IF NOT EXISTS accept_first_turn AFTER INSERT ON turns BEGIN
      UPDATE starts SET ready=1 WHERE raw=NEW.raw AND request=NEW.request AND ready=0;
    END;
    CREATE TRIGGER IF NOT EXISTS settle_first_turn AFTER UPDATE OF state ON turns
    WHEN OLD.state='inflight' AND NEW.state='settled' BEGIN
      UPDATE starts SET ready=1 WHERE raw=NEW.raw AND request=NEW.request AND ready=0;
    END;
    CREATE TABLE IF NOT EXISTS turn_review_cards (
      raw TEXT, request TEXT, generation TEXT, attempt INTEGER NOT NULL, PRIMARY KEY(raw,request,generation));
    CREATE TABLE IF NOT EXISTS operations (
    raw TEXT, request TEXT, operation TEXT, kind TEXT, status TEXT,
    PRIMARY KEY(raw,request,operation));`)
  const epoch = randomUUID()
  const active = new Map()
  const tails = new Map()
  const reservations = new Set()
  const rows = () => db.prepare(`SELECT sessions.*, unixepoch(coalesce(
    (SELECT max(created) FROM turns WHERE raw=sessions.raw),
    (SELECT min(created) FROM starts WHERE raw=sessions.raw))) * 1000 AS lastActivity FROM sessions`).all()
  const open = () => db.prepare(`SELECT turns.*, next_step, started, input_hash, coalesce(attempt,0) AS attempt FROM turns
    LEFT JOIN turn_inputs USING(raw,request,generation)
    LEFT JOIN turn_review_cards USING(raw,request,generation) WHERE state='inflight'`).all()
  const unresolved = () => open().filter(row => active.get(row.raw) !== row.request)
  function admit(raw) {
    if (typeof raw === 'string' && db.prepare("SELECT request FROM turns WHERE raw=? AND state='inflight'")
      .all(raw).some(row => active.get(raw) !== row.request)) throw recoveryError()
  }
  function checkWritable(raw) {
    if (typeof raw === 'string' && db.prepare('SELECT 1 FROM pro_archives WHERE raw=?').get(raw)) {
      throw new RpcError('Restore the archived Pro session before sending another input', 'session_archived')
    }
  }
  function reserve(key) {
    checkWritable(key)
    admit(key)
    const prior = tails.get(key)
    const cap = capacity()
    if ((!prior && tails.size >= cap) || cap === 0) {
      throw new RpcError(`Pro 执行槽已满（${tails.size}/${cap}），任务可排队等待。`, 'agy_profile_busy', { capacity: cap, occupied: tails.size })
    }
    let finish
    const done = new Promise(resolve => { finish = resolve })
    const token = {
      prior, key, cancelled: false, dispatchedRequest: undefined,
      bind(raw) {
        if (key === raw) return
        if (tails.has(raw)) throw recoveryError()
        tails.delete(key)
        key = raw
        token.key = raw
        tails.set(key, done)
      },
      release() {
        reservations.delete(token)
        if (tails.get(key) === done) tails.delete(key)
        finish()
      },
    }
    tails.set(key, done)
    reservations.add(token)
    return token
  }
  return {
    epoch, reportedCapacity: () => lastCapacity, reserve, admit, rows, unresolved, active, tails, db,
    cancelQueued(raw) {
      const captured = [...reservations].filter(token => token.key === raw)
      if (!captured.length) return
      for (const token of captured) token.cancelled = true
      return { done: tails.get(raw), dispatched: captured.map(token => token.dispatchedRequest).filter(Boolean) }
    },
    publish(pid, models, sampledAt) {
      if (!pid) return
      const file = join(dir, '.persona-pro-runtime.json')
      const temp = file + '.' + epoch
      try {
        writeFileSync(temp, JSON.stringify({ pid, active_sessions: active.size, models, sampled_at: sampledAt }), { mode: 0o600 })
        renameSync(temp, file)
      } catch (error) { log(`Pro runtime snapshot: ${error.message}`) }
    },
    remember(raw, address, cwd, assistant, mcp) {
      db.prepare('INSERT OR REPLACE INTO sessions VALUES(?,?,?,?,?)').run(raw, address, cwd, Number(assistant), JSON.stringify(mcp))
    },
    begin(raw, request, generation, anchor) {
      checkWritable(raw)
      admit(raw)
      const owner = epoch + '/' + generation
      db.exec('BEGIN IMMEDIATE')
      try {
        db.prepare("INSERT INTO turns(raw,request,generation,state) VALUES(?,?,?,'inflight')").run(raw, request, owner)
        if (anchor?.inputHash) db.prepare("INSERT INTO turn_inputs VALUES(?,?,?,?,?,?)")
          .run(raw, request, owner, anchor.next, anchor.started, anchor.inputHash)
        db.exec('COMMIT')
      } catch (error) {
        db.exec('ROLLBACK')
        throw error
      }
      active.set(raw, request)
    },
    renewCard({ raw, request, generation, attempt }) {
      // The Hub caches the outcome (including dismissal) of each interaction ID.
      return db.prepare(`INSERT INTO turn_review_cards(raw,request,generation,attempt)
        SELECT raw,request,generation,? FROM turns WHERE raw=? AND request=? AND generation=? AND state='inflight'
        ON CONFLICT(raw,request,generation) DO UPDATE SET attempt=excluded.attempt
        WHERE turn_review_cards.attempt=excluded.attempt-1`).run(attempt + 1, raw, request, generation).changes === 1
    },
    confirm({ raw, request, generation, attempt = 0 }, outcome) {
      if (active.has(raw)) return false
      const evidence = JSON.stringify({ source: 'agent_card', outcome })
      return db.prepare(`UPDATE turns SET state='settled', evidence=? WHERE raw=? AND request=? AND generation=? AND state='inflight'
        AND coalesce((SELECT attempt FROM turn_review_cards c WHERE c.raw=turns.raw
          AND c.request=turns.request AND c.generation=turns.generation),0)=?`)
        .run(evidence, raw, request, generation, attempt).changes === 1
    },
    complete(raw, request, stopReason) {
      db.prepare("UPDATE turns SET state='settled', evidence=? WHERE raw=? AND request=? AND state='inflight'")
        .run(stopReason === 'cancelled' ? JSON.stringify({ source: 'acp', outcome: 'cancelled' }) : null, raw, request)
      active.delete(raw)
    },
    operation(raw, update) {
      const request = active.get(raw)
      if (!request || !update.toolCallId) return
      db.prepare('INSERT OR REPLACE INTO operations VALUES(?,?,?,?,?)').run(raw, request, String(update.toolCallId), update.kind || 'tool', update.status || 'pending')
    },
  }
}
