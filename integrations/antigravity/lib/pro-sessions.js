// Local rollout state for the physical Pro CLI store. The ledger contains identifiers
// and evidence references only. Prompt text, command arguments and MCP secrets stay out.
import { existsSync, readFileSync, statSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { randomUUID } from 'node:crypto'
import { RpcError } from '../../runtime-sdk/index.js'

export const uncertain = '需确认是否已执行'
export function recoveryError() {
  return new RpcError(`Pro 连接已断，${uncertain}。请核对原作业、文件与外部回执。`, 'agy_recovery_required')
}

// Relative writes stay in the verified directory even if its pathname is replaced.
const replaceSnapshot = `
import fcntl, json, os, sys, uuid
directory = os.open(sys.argv[1], os.O_DIRECTORY | os.O_NOFOLLOW)
st = os.fstat(directory)
if (st.st_dev, st.st_ino) != (int(sys.argv[2]), int(sys.argv[3])):
    sys.exit(1)
os.fchdir(directory)
# The worker can outlive a killed JS parent and its SQLite transaction.
# Order the rename against other publications and kernel-owner transitions.
fcntl.flock(directory, fcntl.LOCK_EX)
if os.getppid() != int(sys.argv[4]): sys.exit(2)
data = json.load(sys.stdin)
try:
    with open('.persona-pro-runtime.json') as snapshot:
        previous = json.load(snapshot)
except FileNotFoundError:
    previous = {}
previous_quota = previous.get('quota') or {}
quota = data.get('quota')
if quota and previous_quota.get('round_id') == quota['round_id']:
    sys.exit(2)
result = data.get('runtime', previous.copy())
quota = quota or previous_quota
if quota:
    result['quota'] = quota
    last = quota.get('sampled_at') or previous.get('last_quota_sampled_at') or previous_quota.get('sampled_at')
    if last: result['last_quota_sampled_at'] = last
temp = '.persona-pro-runtime.' + uuid.uuid4().hex
try:
    with os.fdopen(os.open(temp, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), 'wb') as f:
        f.write(json.dumps(result).encode())
    os.replace(temp, '.persona-pro-runtime.json')
finally:
    if os.path.exists(temp): os.unlink(temp)
`

export function proSessions(dir, log, checkDirectory) {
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
  checkDirectory()
  const identity = statSync(dir, { bigint: true })
  const db = new DatabaseSync(ledger)
  db.exec('PRAGMA busy_timeout=3000')
  db.exec(`CREATE TABLE IF NOT EXISTS quota_owner (slot INTEGER PRIMARY KEY, token TEXT NOT NULL, pid INTEGER NOT NULL);
    CREATE TABLE IF NOT EXISTS quota_round (slot INTEGER PRIMARY KEY, id TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS sessions (
    raw TEXT PRIMARY KEY, address TEXT NOT NULL, cwd TEXT NOT NULL, assistant INTEGER NOT NULL, mcp TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS starts (
    request TEXT PRIMARY KEY, raw TEXT, cwd TEXT NOT NULL, generation TEXT NOT NULL, ready INTEGER NOT NULL DEFAULT 0, created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
    CREATE TABLE IF NOT EXISTS start_reviews(request TEXT, generation TEXT, evidence TEXT);
    CREATE TABLE IF NOT EXISTS turns (
    raw TEXT NOT NULL, request TEXT NOT NULL, generation TEXT NOT NULL,
    state TEXT NOT NULL, created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, evidence TEXT,
    PRIMARY KEY(raw,request));
    CREATE INDEX IF NOT EXISTS outstanding ON turns(state);
    CREATE TRIGGER IF NOT EXISTS accept_first_turn AFTER INSERT ON turns BEGIN
      UPDATE starts SET ready=1 WHERE raw=NEW.raw AND request=NEW.request AND ready=0;
    END;
    CREATE TABLE IF NOT EXISTS operations (
    raw TEXT, request TEXT, operation TEXT, kind TEXT, status TEXT,
    PRIMARY KEY(raw,request,operation));`)
  const epoch = randomUUID()
  const active = new Map()
  const tails = new Map()
  const rows = () => db.prepare(`SELECT sessions.*, unixepoch(coalesce(
    (SELECT max(created) FROM turns WHERE raw=sessions.raw),
    (SELECT min(created) FROM starts WHERE raw=sessions.raw))) * 1000 AS lastActivity FROM sessions`).all()
  const open = () => db.prepare("SELECT * FROM turns WHERE state='inflight'").all()
  const unresolved = () => open().filter(row => active.get(row.raw) !== row.request)
  function admit(raw) {
    if (typeof raw === 'string' && db.prepare("SELECT request FROM turns WHERE raw=? AND state='inflight'")
      .all(raw).some(row => active.get(raw) !== row.request)) throw recoveryError()
  }
  function reserve(key) {
    admit(key)
    const prior = tails.get(key)
    const cap = capacity()
    if ((!prior && tails.size >= cap) || cap === 0) {
      throw new RpcError(`Pro 执行槽已满（${tails.size}/${cap}），任务可排队等待。`, 'agy_profile_busy', { capacity: cap, occupied: tails.size })
    }
    let finish
    const done = new Promise(resolve => { finish = resolve })
    const token = {
      prior,
      bind(raw) {
        if (key === raw) return
        if (tails.has(raw)) throw recoveryError()
        tails.delete(key)
        key = raw
        tails.set(key, done)
      },
      release() { if (tails.get(key) === done) tails.delete(key); finish() },
    }
    tails.set(key, done)
    return token
  }
  return {
    epoch, reportedCapacity: () => lastCapacity, reserve, admit, rows, unresolved, active, tails, db,
    publish(owner, pid, models, sampledAt, quota) {
      checkDirectory()
      const own = owner && db.prepare('SELECT token FROM quota_owner WHERE slot=1').get()?.token === owner
      if (!own && (owner || !quota?.error)) return false
      const runtime = own && pid ? { pid, models, sampled_at: sampledAt, active_sessions: active.size } : undefined
      const result = spawnSync('python3', ['-c', replaceSnapshot, dir, String(identity.dev), String(identity.ino), String(process.pid)],
        { input: JSON.stringify({ runtime, quota }), timeout: 3000 })
      if (result.status === 2) return false
      if (result.status !== 0) throw new Error('Pro runtime snapshot write failed')
      return true
    },
    transaction(fn) {
      checkDirectory()
      db.exec('BEGIN IMMEDIATE')
      try { const result = fn(); db.exec('COMMIT'); return result }
      catch (err) { db.exec('ROLLBACK'); throw err }
    },
    remember(raw, address, cwd, assistant, mcp) {
      db.prepare('INSERT OR REPLACE INTO sessions VALUES(?,?,?,?,?)').run(raw, address, cwd, Number(assistant), JSON.stringify(mcp))
    },
    begin(raw, request, generation) {
      admit(raw)
      db.prepare("INSERT INTO turns(raw, request, generation, state) VALUES(?,?,?,'inflight')").run(raw, request, epoch + '/' + generation)
      active.set(raw, request)
    },
    complete(raw, request) {
      db.prepare("UPDATE turns SET state='settled' WHERE raw=? AND request=? AND state='inflight'").run(raw, request)
      active.delete(raw)
    },
    operation(raw, update) {
      const request = active.get(raw)
      if (!request || !update.toolCallId) return
      db.prepare('INSERT OR REPLACE INTO operations VALUES(?,?,?,?,?)').run(raw, request, String(update.toolCallId), update.kind || 'tool', update.status || 'pending')
    },
  }
}
