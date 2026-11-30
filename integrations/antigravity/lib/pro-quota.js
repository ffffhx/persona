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

export function watchQuotaRequests(dir, db, prepare, fetchQuota, publish, log) {
  const filename = '.persona-pro-quota-request.json'
  const file = join(dir, filename)
  // Keep just the last claim, including across owner crashes. A dying owner must
  // never cause a replacement to replay an upstream call in the same round.
  db.exec('CREATE TABLE IF NOT EXISTS quota_round (slot INTEGER PRIMARY KEY, id TEXT NOT NULL)')
  const claim = db.prepare('INSERT INTO quota_round VALUES (1,?) ON CONFLICT(slot) DO UPDATE SET id=excluded.id WHERE id<>excluded.id')
  const lastClaim = db.prepare('SELECT id FROM quota_round WHERE slot = 1')
  const current = () => {
    try { return JSON.parse(readFileSync(file, 'utf8')) } catch { return null }
  }
  let stopped = false
  let seen
  async function consume() {
    const req = current()
    if (!req || !/^[0-9a-f-]{36}$/.test(req.id) || req.id === seen || !(req.expires_at > Date.now())) return
    seen = req.id
    if (lastClaim.get()?.id === req.id) return
    let failure
    try { await prepare() } catch (err) {
      // Only an initialized owner can win the claim. A second companion may be
      // listening while its ACP is refused the store's existing kernel lock.
      if (err.code === 'AGY_OWNER_UNCONFIRMED') return
      failure = errorCode(err, 'ACP_START_FAILED')
    }
    if (stopped || current()?.id !== req.id || Date.now() >= req.expires_at || !claim.run(req.id).changes) return
    let quota
    try {
      if (!failure) {
        const result = await fetchQuota()
        const at = Date.now()
        quota = { sampled_at: new Date(at).toISOString(), windows: quotaWindows(result, at) }
      }
    } catch (err) { failure = errorCode(err) }
    if (!stopped && current()?.id === req.id) {
      publish({ round_id: req.id, ...(quota || { error: failure, attempted_at: new Date().toISOString() }) })
    }
  }
  const observe = () => { void consume().catch(() => log('Pro quota request could not be processed')) }
  const watcher = watch(dir, { persistent: false }, (_event, changed) => {
    if (!changed || changed === filename) observe()
  })
  watcher.on('error', () => log('Pro quota request watcher unavailable'))
  observe()
  return () => { stopped = true; watcher.close() }
}
