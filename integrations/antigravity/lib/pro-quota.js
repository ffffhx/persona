// The reporter owns the sampling schedule. An enrolled Pro owner consumes its round
// request and queries the language server belonging to its already fenced ACP client.
import { readFileSync, watch } from 'node:fs'
import { join } from 'node:path'

function quotaWindows({ response } = {}, at) {
  const windows = new Map()
  // New responses put buckets in groups. Older servers also expose a flat list.
  const grouped = response?.groups?.flatMap(group => group.buckets || []) || []
  for (const bucket of grouped.length ? grouped : response?.buckets || []) {
    const id = bucket?.bucketId ?? bucket?.bucket_id
    if (typeof id !== 'string' || !/^gemini-/i.test(id) || bucket.disabled) continue
    const minutes = /-(5h|300m)$/i.test(id) ? 300 : /-(weekly|7d|168h|10080m)$/i.test(id) ? 10080 : 0
    if (!minutes) continue
    const fraction = bucket.remainingFraction ?? bucket.remaining_fraction
    const reset = Date.parse(bucket.resetTime ?? bucket.reset_time)
    if (!Number.isFinite(fraction) || fraction < 0 || fraction > 1 || !(reset > at) || windows.has(minutes)) {
      throw new Error('INVALID_QUOTA')
    }
    windows.set(minutes, { minutes, used_percent: Math.round((1 - fraction) * 1000) / 10, resets_at: new Date(reset).toISOString() })
  }
  if (windows.size !== 2) throw new Error('INCOMPLETE_QUOTA')
  return [windows.get(300), windows.get(10080)]
}

function errorCode(error, fallback = 'QUOTA_RPC_FAILED') {
  if (Number.isInteger(error?.status) && error.status >= 400 && error.status <= 599) return 'HTTP_' + error.status
  if (['INVALID_QUOTA', 'INCOMPLETE_QUOTA'].includes(error?.message)) return error.message
  if (['agy_profile_protected', 'agy_protection_config_invalid'].includes(error?.code)) return 'PROFILE_PROTECTED'
  if (['EACCES', 'ENOENT'].includes(error?.code)) return 'ACP_START_FAILED'
  if (/timed out/i.test(error?.message)) return 'TIMEOUT'
  return fallback
}

export function watchQuotaRequests(dir, pro, { checkDirectory, currentToken, prepare, fetchQuota, publish, log, watchDir = watch }) {
  const filename = '.persona-pro-quota-request.json'
  const read = name => {
    checkDirectory()
    try { return JSON.parse(readFileSync(join(dir, name), 'utf8')) } catch (err) {
      if (err.code === 'ENOENT' || err instanceof SyntaxError) return null
      throw err
    }
  }
  const lastClaim = pro.db.prepare('SELECT id FROM quota_round WHERE slot=1')
  const claim = pro.db.prepare('INSERT OR REPLACE INTO quota_round (slot,id) VALUES (1,?)')
  const owner = pro.db.prepare('SELECT token,pid FROM quota_owner WHERE slot=1')
  const active = new Set()
  let stopped = false
  let settled
  let observed
  let watcherError
  function pending(req, timeout = false) {
    const current = read(filename)
    return !stopped && current?.id === req.id && (!current.status || (timeout && current.status === 'timeout')) && read('.persona-pro-runtime.json')?.quota?.round_id !== req.id
  }
  function finish(req, token, result) {
    return pro.transaction(() => {
      if (!pending(req, result.error === 'TIMEOUT') || (token && owner.get()?.token !== token)) return
      if (!token && Date.now() < req.expires_at) {
        if (lastClaim.get()?.id === req.id) return
        const recorded = owner.get()
        if (recorded && recorded.token !== currentToken()) {
          try { process.kill(recorded.pid, 0); return } catch (err) { if (err.code !== 'ESRCH') return }
        }
      }
      if (Date.now() >= req.expires_at) result = { error: 'TIMEOUT' }
      if (result.error) result.attempted_at = new Date().toISOString()
      if (publish(token, { round_id: req.id, ...result })) settled = req.id
    })
  }
  async function consume() {
    const req = read(filename)
    if (!req || !/^[0-9a-f-]{36}$/.test(req.id) || !Number.isFinite(req.expires_at) || settled === req.id) return
    observed = req.id
    if (!pending(req, req.status === 'timeout')) { settled = req.id; return }
    if (req.status === 'timeout') return finish(req, null, { error: 'TIMEOUT' })
    if (Date.now() >= req.expires_at) return finish(req, null, { error: 'TIMEOUT' })
    if (active.has(req.id)) return
    active.add(req.id)
    let token
    try {
      token = await prepare()
      if (stopped) return
      const action = pro.transaction(() => {
        if (!pending(req) || owner.get()?.token !== token) return
        if (lastClaim.get()?.id === req.id) return 'RESULT_UNKNOWN'
        if (Date.now() >= req.expires_at) return 'TIMEOUT'
        if (watcherError) return watcherError
        claim.run(req.id)
        return 'fetch'
      })
      if (!action) return
      if (action !== 'fetch') return finish(req, token, { error: action })
      const guard = () => {
        if (!pending(req) || owner.get()?.token !== token || Date.now() >= req.expires_at) throw new Error('request timed out')
      }
      guard()
      const result = await fetchQuota(guard)
      const at = Date.now()
      if (!stopped) finish(req, token, { sampled_at: new Date(at).toISOString(), windows: quotaWindows(result, at) })
    } catch (err) {
      if (!stopped && err.code !== 'AGY_OWNER_UNCONFIRMED') {
        finish(req, token, { error: errorCode(err, token ? 'QUOTA_RPC_FAILED' : 'ACP_START_FAILED') })
      }
    } finally { active.delete(req.id) }
  }
  const observe = () => { void consume().catch(() => log('Pro quota request could not be processed')) }
  let watcher
  const unavailable = err => {
    watcherError = 'WATCH_' + (['EMFILE', 'ENFILE', 'EACCES', 'ENOSPC'].includes(err?.code) ? err.code : 'UNAVAILABLE')
    log('Pro quota request watcher unavailable: ' + watcherError)
    observe()
  }
  try {
    watcher = watchDir(dir, { persistent: false }, (_event, changed) => {
      if (!changed || changed === filename) observe()
    })
    watcher.on('error', unavailable)
  } catch (err) { unavailable(err) }
  // A kernel lock may become available without a filesystem event. Also settle a
  // deadline while ACP initialization or an upstream operation is still in flight.
  const timer = setInterval(() => { if (watcherError || observed !== settled) observe() }, 500)
  timer.unref()
  observe()
  return () => { stopped = true; clearInterval(timer); watcher?.close() }
}
