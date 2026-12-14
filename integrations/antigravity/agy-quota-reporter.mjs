#!/usr/bin/env node
// Mac daemon & one-shot reporter for Persona "agy-quota" extension.
// Reads Herdr's Antigravity statusLine usage snapshots (~/.config/herdr-app/data/antigravity-usage),
// Antigravity profile definitions, local `agy models` catalog, and `agy` runtime health,
// then posts normalized snapshots to Persona Hub's /api/v1/extensions/agy-quota/report endpoint.

import { execFile, spawn, spawnSync } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import { closeSync, constants, existsSync, fstatSync, openSync, mkdirSync, mkdtempSync, lstatSync, statSync, readdirSync, realpathSync, readFileSync, renameSync, rmSync, watch, writeFileSync } from 'node:fs'
import https from 'node:https'
import http from 'node:http'
import { homedir, hostname, tmpdir } from 'node:os'
import { join, win32 } from 'node:path'
import { createInterface } from 'node:readline'
import { pathToFileURL } from 'node:url'
import { setTimeout as delay } from 'node:timers/promises'
import { promisify } from 'node:util'

const execFileAsync = promisify(execFile)

const HOME = homedir()
const PERSONA_DIR = process.env.PERSONA_HOME || join(HOME, '.persona')
const CONFIG_PATH = process.env.AGY_QUOTA_REPORTER_CONFIG || join(PERSONA_DIR, 'agy-quota-reporter.json')
const HERDR_HOME = process.env.HERDR_APP_HOME || join(process.env.XDG_CONFIG_HOME || (process.platform === 'win32' && process.env.APPDATA) || join(HOME, '.config'), 'herdr-app')
const USAGE_DIR = join(HERDR_HOME, 'data', 'antigravity-usage')
const PROFILES_FILE = join(HERDR_HOME, 'data', 'antigravity-profiles', 'profiles.json')
const AGY_PROBED_PATH = join(PERSONA_DIR, 'usage', 'agy-probed.json')
const AGY_HOLDS_PATH = join(PERSONA_DIR, 'agy-quota-profile-holds.json')
const PROTECTION_PATH = process.env.AGY_PROFILE_PROTECTION_FILE || join(PERSONA_DIR, 'agy-profile-protection.json')
const DEEPSEEK_CACHE_PATH = join(PERSONA_DIR, 'usage', 'deepseek.json')
const CLAUDE_SETTINGS = join(HOME, '.claude', 'settings.json')
const PYTHON_BIN = existsSync('/usr/bin/python3') ? '/usr/bin/python3' : 'python3'

function nvmBinCandidates(name, home = HOME) {
  const versionsDir = join(home, '.nvm', 'versions', 'node')
  if (!existsSync(versionsDir)) return []
  try {
    return readdirSync(versionsDir)
      .sort((a, b) => b.localeCompare(a, undefined, { numeric: true }))
      .map((ver) => join(versionsDir, ver, 'bin', name))
  } catch {
    return []
  }
}

export function defaultAgyDir(home = HOME, env = process.env) {
  const direct = (env.ANTIGRAVITY_CLI_CONFIG_DIR || env.ANTIGRAVITY_CLI_HOME || '').trim()
  if (direct) return direct
  const agyHome = (env.ANTIGRAVITY_HOME || '').trim()
  if (agyHome) {
    const nested = join(agyHome, 'antigravity-cli')
    if (existsSync(nested)) return nested
    const geminiNested = join(agyHome, '.gemini', 'antigravity-cli')
    if (existsSync(geminiNested)) return geminiNested
    return agyHome
  }
  return join(home, '.gemini', 'antigravity-cli')
}

// Native executables only. A batch shim cannot be passed to spawn without a shell.
export function windowsCLI(name, home, env, exists = existsSync) {
  const explicit = env[name.toUpperCase() + '_BIN']?.trim()
  const dirs = [
    ...(env.PATH || env.Path || '').split(';').map(d => d.trim().replace(/^"(.*)"$/, '$1')),
    win32.join(home, '.local', 'bin'),
    env.APPDATA && win32.join(env.APPDATA, 'npm'),
    env.LOCALAPPDATA && win32.join(env.LOCALAPPDATA, 'Volta', 'bin'),
  ].filter(d => d && win32.isAbsolute(d))
  return [explicit, ...dirs.map(d => win32.join(d, name + '.exe'))]
    .find(p => p && win32.isAbsolute(p) && /\.exe$/i.test(p) && exists(p))
}

export function findAgyBin(home = HOME, env = process.env) {
  if (process.platform === 'win32') return windowsCLI('agy', home, env) || 'agy.exe'
  const explicit = (env.AGY_BIN || '').trim()
  const candidates = [
    ...(explicit ? [explicit] : []),
    ...(env.PATH || '').split(':').filter(Boolean).map((d) => join(d, 'agy')),
    join(home, '.local', 'bin', 'agy'),
    join(home, '.volta', 'bin', 'agy'),
    ...nvmBinCandidates('agy', home),
    '/opt/homebrew/bin/agy',
    '/usr/local/bin/agy',
  ]
  return candidates.find((p) => existsSync(p)) || 'agy'
}

const AGY_SETTINGS = join(defaultAgyDir(), 'settings.json')
const AGY_BIN = findAgyBin()

let cachedModels = []
let cachedModelsAt = null
let cachedModelsErr = ''
const CODEX_CACHE_PATH = join(PERSONA_DIR, 'usage', 'codex-probed.json')
const MODELS_CACHE_PATH = join(PERSONA_DIR, 'usage', 'agy-models-probe.json')
let lastPayloadHash = ''
let inFlight = false

function readJSON(path) {
  try {
    return JSON.parse(readFileSync(path, 'utf8').replace(/^\uFEFF/, ''))
  } catch {
    return null
  }
}

function effectiveProfile(id) {
  return id === 'default' ? process.env.HERDR_ANTIGRAVITY_PROFILE || id : id
}

// Operator policy is independent of probe history. Never cache it as a credential failure.
export function profileProtection(id, now = Date.now(), protectionPath = PROTECTION_PATH) {
  const profile = effectiveProfile(id)
  // A bad file pauses AGY only. An invalid deadline affects only its own profile.
  const invalid = { reason: 'agy_protection_config_invalid' }
  let policy
  try {
    policy = JSON.parse(readFileSync(protectionPath, 'utf8'))
  } catch (err) {
    return err.code === 'ENOENT' ? undefined : invalid
  }
  const isObject = value => value !== null && typeof value === 'object' && !Array.isArray(value)
  if (!isObject(policy) || (policy.protected_until !== undefined && !isObject(policy.protected_until))) return invalid
  const entries = policy.protected_until || {}
  if (!Object.hasOwn(entries, profile)) return undefined
  const until = entries[profile]
  const match = typeof until === 'string' && /^(\d{4}-\d\d-\d\d)T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(until)
  if (!match) return invalid
  const day = Date.parse(match[1])
  const deadline = Date.parse(until)
  if (!Number.isFinite(day) || new Date(day).toISOString().slice(0, 10) !== match[1] || !Number.isFinite(deadline)) return invalid
  const normalized = new Date(deadline).toISOString()
  if (normalized.length !== 24) return invalid // RFC3339 requires a four-digit year.
  return { reason: now < deadline ? 'agy_profile_protected' : 'agy_profile_awaiting_confirmation', protected_until: normalized }
}

function protectionStamp(until) {
  const parts = new Intl.DateTimeFormat('en', { timeZone: 'Asia/Shanghai', month: '2-digit',
    day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).formatToParts(Date.parse(until))
  const { month, day, hour, minute } = Object.fromEntries(parts.map(p => [p.type, p.value]))
  return `${month}-${day} ${hour}:${minute}`
}

function windowLabel(minutes) {
  if (!Number.isFinite(minutes) || minutes <= 0) return '窗口'
  if (minutes % 1440 === 0) return `${minutes / 1440}d`
  if (minutes % 60 === 0) return `${minutes / 60}h`
  return `${minutes}m`
}

function inferFamily(id, name) {
  const low = `${id} ${name}`.toLowerCase()
  if (low.includes('neon')) return 'Gemini 4 Neon'
  if (low.includes('carbon')) return 'Gemini 4 Carbon'
  if (low.includes('argon')) return 'Gemini 4 Argon'
  if (low.includes('hydrogen')) return 'Gemini 4 Hydrogen'
  if (low.includes('orchestrator')) return 'Orchestrator'
  if (low.includes('flash')) return 'Gemini Flash'
  if (low.includes('claude')) return 'Claude (3P)'
  if (low.includes('gpt')) return 'GPT (3P)'
  return '其他模型'
}

function inferEffort(id) {
  const m = String(id).toLowerCase().match(/-(xhigh|high|medium|low|max)$/)
  return m ? m[1] : ''
}

function parseValidWindows(rawWindows, nowMs = Date.now()) {
  return (Array.isArray(rawWindows) ? rawWindows : [])
    .filter((w) => Number.isFinite(w?.minutes) && w.minutes > 0 && Number.isFinite(w?.remaining))
    .map((w) => {
      const remaining = Math.max(0, Math.min(100, Number(w.remaining)))
      const resetsAtMs = Number.isFinite(w.resetsAt) && w.resetsAt > 0 ? Number(w.resetsAt) : 0
      if (resetsAtMs > 0 && resetsAtMs <= nowMs) return null
      return {
        label: windowLabel(Number(w.minutes)),
        sampled_at: w.sampled_at,
        minutes: Number(w.minutes),
        remaining: Math.round(remaining * 10) / 10,
        used: Math.round((100 - remaining) * 10) / 10,
        resetsAtMs,
        resets_at: resetsAtMs > 0 ? new Date(resetsAtMs).toISOString() : undefined,
      }
    })
    .filter(Boolean)
    .sort((a, b) => a.minutes - b.minutes)
}

function applyRecordToEntry(entry, rec, validWindows, updatedMs, file, nowMs, preserveName = false) {
  if (!rec?.probed && nowMs - updatedMs <= 60 * 60 * 1000) {
    entry.activeTerminals += 1
  }
  if (!validWindows.length) return
  const pool = rec.pool === '3p' ? '3p' : 'gemini'
  if (entry.pool !== pool && entry.updatedAtMs > updatedMs) return
  const byMin = new Map((entry.pool === pool ? entry.windows : []).map(w => [w.minutes, w]))
  for (const window of validWindows) {
    const previous = byMin.get(window.minutes)
    const sampledAt = window.sampled_at || new Date(updatedMs).toISOString()
    if (!previous || Date.parse(sampledAt) >= Date.parse(previous.sampled_at)) {
      byMin.set(window.minutes, { ...window, sampled_at: sampledAt })
    }
  }
  entry.windows = Array.from(byMin.values()).sort((a, b) => a.minutes - b.minutes)
  if (updatedMs >= entry.updatedAtMs) {
    if (!preserveName && rec.profileName) entry.name = String(rec.profileName)
    entry.pool = rec.pool === '3p' ? '3p' : 'gemini'
    entry.updatedAtMs = updatedMs
    entry.source = file.split('-')[0] || ''
    entry.status = nowMs - updatedMs > 60 * 60 * 1000 ? 'stale' : 'ok'
  }
}

function findMatchingNamedProfile(validWindows, namedFingerprints) {
  // Prefer matching longer windows (e.g. 7d / 10080m) first as the strongest account fingerprint.
  const sorted = [...validWindows].sort((a, b) => b.minutes - a.minutes)
  for (const w of sorted) {
    if (!w.resetsAtMs) continue
    for (const [profileId, fpList] of namedFingerprints.entries()) {
      for (const fp of fpList) {
        if (fp.minutes === w.minutes && Math.abs(fp.resetsAtMs - w.resetsAtMs) <= 60_000) {
          return profileId
        }
      }
    }
  }
  return null
}

function readAgyStore() {
  const store = readJSON(AGY_PROBED_PATH) || { version: 1, profiles: {} }
  store.profiles ||= {}
  // The holds file owns the manual flag. Removing a hold leaves its timed cooldown intact.
  for (const entry of Object.values(store.profiles)) {
    if (entry?.retry?.manualHold) delete entry.retry.manualHold
    if (entry?.retry && !entry.retry.after && ['invalid_grant', 'rejected'].includes(entry.probe?.reason)) {
      entry.retry.after = Date.parse(entry.probe.failed_at || entry.probe.at) + 86400_000
    }
  }
  if (existsSync(AGY_HOLDS_PATH)) {
    // A malformed operator hold must never silently enable a profile.
    const holds = JSON.parse(readFileSync(AGY_HOLDS_PATH, 'utf8'))
    if (!Array.isArray(holds)) throw new Error('Invalid AGY profile holds')
    for (const hold of holds) {
      if (!hold.id || !hold.reason || !Number.isFinite(Date.parse(hold.at)) ||
          !Number.isFinite(Date.parse(hold.after))) throw new Error('Invalid AGY profile hold')
      store.profiles[hold.id] = {
        ...store.profiles[hold.id],
        waiting: undefined,
        probe: { at: hold.at, reason: hold.reason, refresh_seconds: DEFAULT_AGY_REFRESH_SECONDS },
        retry: { after: Date.parse(hold.after), manualHold: true },
      }
    }
  }
  return store
}

export function collectAccounts(nowMs = Date.now()) {
  const profileNames = new Map()
  const profFile = readJSON(PROFILES_FILE)
  if (Array.isArray(profFile?.profiles)) {
    for (const p of profFile.profiles) {
      if (p?.id) profileNames.set(String(p.id), String(p.name || p.id))
    }
  }
  const hasConfiguredProfiles = profileNames.size > 0
  if (!hasConfiguredProfiles) {
    profileNames.set('default', '默认账号')
  }

  if (!profileNames.has('pro') && companionStore('pro')) profileNames.set('pro', 'Pro')

  const byProfile = new Map()
  const ensureProfile = (id, name) => {
    if (!byProfile.has(id)) {
      byProfile.set(id, {
        id,
        name: name || (id === 'default' ? '默认账号' : id),
        pool: 'gemini',
        status: 'waiting',
        windows: [],
        updatedAtMs: 0,
        activeTerminals: 0,
        records: [],
        source: '',
      })
    }
    return byProfile.get(id)
  }
  for (const [id, name] of profileNames.entries()) {
    ensureProfile(id, name)
  }

  const namedRecords = []
  const unprofiledRecords = []

  if (existsSync(USAGE_DIR)) {
    for (const file of readdirSync(USAGE_DIR)) {
      if (!file.endsWith('.json')) continue
      const rec = readJSON(join(USAGE_DIR, file))
      if (!rec || rec.provider !== 'antigravity') continue
      const updatedMs = Number(rec.updatedAt || 0)
      if (!Number.isFinite(updatedMs) || updatedMs <= 0) continue

      const validWindows = parseValidWindows(rec.windows, nowMs)
      const rawProfile = typeof rec.profile === 'string' ? rec.profile.trim() : ''
      if (rawProfile && rawProfile !== 'default') {
        namedRecords.push({ file, rec, updatedMs, validWindows, profileId: rawProfile })
      } else {
        unprofiledRecords.push({ file, rec, updatedMs, validWindows })
      }
    }
  }

  const probedStore = readAgyStore()
  if (probedStore && typeof probedStore.profiles === 'object' && probedStore.profiles) {
    for (const [profId, rec] of Object.entries(probedStore.profiles)) {
      if (!rec || rec.provider !== 'antigravity') continue
      const updatedMs = Number(rec.updatedAt || 0)
      if (!Number.isFinite(updatedMs) || updatedMs <= 0) continue
      const validWindows = parseValidWindows(rec.windows, nowMs)
      if (profId && profId !== 'default') {
        namedRecords.push({ file: rec.source === 'ultra_rpc' ? 'ultra_rpc-statusline' : 'probe-statusline', rec: { ...rec, probed: true }, updatedMs, validWindows, profileId: profId })
      } else {
        unprofiledRecords.push({ file: rec.source === 'ultra_rpc' ? 'ultra_rpc-statusline' : 'probe-statusline', rec: { ...rec, probed: true }, updatedMs, validWindows })
      }
    }
  }

  // Pass 1: apply all explicitly named profile records and collect their window reset fingerprints.
  const namedFingerprints = new Map()
  for (const item of namedRecords) {
    const name = String(item.rec.profileName || profileNames.get(item.profileId) || item.profileId)
    const entry = ensureProfile(item.profileId, name)
    entry.records.push(item)
    if (item.validWindows.length > 0) {
      if (!namedFingerprints.has(item.profileId)) {
        namedFingerprints.set(item.profileId, [])
      }
      const list = namedFingerprints.get(item.profileId)
      for (const w of item.validWindows) {
        if (w.resetsAtMs > 0) {
          list.push({ minutes: w.minutes, resetsAtMs: w.resetsAtMs })
        }
      }
    }
  }

  // Pass 2: merge unprofiled ("default") records into a matching named profile by resetsAt fingerprint.
  // Only create a separate "默认账号" entry if an unprofiled record has valid quota windows that do not match any named profile.
  for (const item of unprofiledRecords) {
    const matchedProfileId = item.validWindows.length > 0
      ? findMatchingNamedProfile(item.validWindows, namedFingerprints)
      : null
    if (matchedProfileId) {
      const entry = byProfile.get(matchedProfileId)
      if (entry) {
        entry.records.push(item)
      }
      continue
    }
    if (hasConfiguredProfiles && item.validWindows.length === 0) {
      continue
    }
    const entry = ensureProfile('default', '默认账号')
    entry.records.push(item)
  }

  return Array.from(byProfile.values()).map((e) => {
    const history = probedStore.profiles[e.id]
    const probe = history?.waiting || history?.probe
    const hasStatusLineQuota = e.records.some(({ rec, validWindows }) => !rec.probed && validWindows.length > 0)
    for (const item of e.records) {
      // A failed probe may retain windows from an earlier success. Use those only as a fallback.
      if (hasStatusLineQuota && item.rec.probed && item.rec.probe?.reason) continue
      applyRecordToEntry(e, item.rec, item.validWindows, item.updatedMs, item.file, nowMs, !item.profileId)
    }
    const protection = profileProtection(e.id, nowMs)
    if (protection) {
      const name = effectiveProfile(e.id) === 'ultra' ? 'Ultra' : e.name
      return { id: e.id, name, pool: e.pool, status: 'protected', windows: [], probe: protection }
    }
    const owned = e.id === 'pro' && companionStore(e.id)
    if (owned) return companionAccount(e, owned, nowMs)
    return {
      id: e.id,
      name: e.name,
      pool: e.pool,
      status: probe?.state === 'waiting' ? 'waiting' : e.status,
      windows: e.windows.map(({ resetsAtMs: _ignored, ...rest }) => rest),
      updated_at: e.updatedAtMs > 0 ? new Date(e.updatedAtMs).toISOString() : undefined,
      active_terminals: e.activeTerminals,
      source: e.source,
      probe: hasStatusLineQuota && probe?.reason && (!probe.stage || Date.parse(probe.at) <= e.updatedAtMs) ? undefined : probe,
    }
  })
}

// Only at, reason and the refresh interval leave the reporter. Retry state survives restarts.
function writeCache(path, data) {
  mkdirSync(join(PERSONA_DIR, 'usage'), { recursive: true, mode: 0o700 })
  const tmp = `${path}.${process.pid}.tmp`
  writeFileSync(tmp, JSON.stringify(data), { mode: 0o600 })
  renameSync(tmp, path)
}

// launchd schedules the next start from the previous start, whereas samples
// are stamped at completion. Allow for the one-shot job's bounded probe latency.
export function freshSample(timestamp, now, seconds) {
  const allowance = seconds >= 900 ? 60_000 : 0
  return now - Date.parse(timestamp) < seconds * 1000 - allowance
}

function refreshInterval(seconds) {
  return Number.isFinite(Number(seconds)) ? Math.min(86400, Math.max(60, Math.round(Number(seconds)))) : 300
}

export function classifyFailure(error, fallback = 'failed') {
  const msg = [error?.name, error?.code, error?.cause?.code, error?.message ?? error].join(' ')
  if (/invalid_grant/i.test(msg)) return 'invalid_grant'
  if (error === 429 || String(error?.message ?? error).trim() === '429') return 'rate_limit'
  const statuses = [error, error?.error, error?.response, error?.cause]
  if (String(error?.message ?? error).trim() === '401' ||
      statuses.some(e => [e?.code, e?.status, e?.statusCode].some(code => Number(code) === 401)) ||
      /\bHTTP(?:\/\d+(?:\.\d+)?)?[^\d\n]{1,20}401\b|\b(?:error|code|status)["']?[\s:=]+["']?401\b/i.test(msg)) return 'rejected'
  if (statuses.some(e => [e?.code, e?.status, e?.statusCode].some(code => code === 429 || code === '429'))) return 'rate_limit'
  if (/\bHTTP(?:\/\d+(?:\.\d+)?)?[^\d\n]{1,20}429\b|\b(?:error|code|(?:http[ _-]?)?status(?:[ _-]?code)?)["']?[\s:=]+["']?429\b|too many requests|resource.exhausted|rate.limit exceeded/i.test(msg)) return 'rate_limit'
  if (error?.killed || /timeout|timed out|ETIMEDOUT|deadline exceeded/i.test(msg)) return 'timeout'
  if (/fetch failed|ECONN|ENOTFOUND|EAI_AGAIN|EHOST|ENET|network (?:error|failure|is unreachable)|socket hang up|no such host|connection (?:refused|reset)|TLS handshake/i.test(msg)) return 'network'
  if (/not logged in|not signed in|login required/i.test(msg)) return 'not_logged_in'
  if (/HTTP (401|403)|unauthenticated|invalid api key/i.test(msg)) return 'rejected'
  if (/\bHTTP(?:\/\d+(?:\.\d+)?)?[^\d\n]{1,20}[45]\d\d\b|probe failed/i.test(msg)) return 'failed'
  return fallback
}

// Only structural codes cross into snapshots. Never copy helper stderr, upstream
// bodies, error messages, paths or arbitrary vendor strings into the card.
function diagnosticCode(error, fallback) {
  const code = error?.cause?.code ?? error?.code
  if (['EPERM', 'EACCES', 'ENOENT', 'ENOTFOUND', 'EAI_AGAIN', 'ECONNRESET',
       'ECONNREFUSED', 'ETIMEDOUT', 'EPIPE', 'ENETUNREACH', 'EHOSTUNREACH'].includes(code)) return code
  const http = /\bHTTP(?:\/\S+)? ([45]\d\d)\b/i.exec(error?.message || '')
  const status = error?.status || error?.response?.status || Number(http?.[1])
  if (Number.isInteger(status) && status >= 400 && status <= 599) return `HTTP_${status}`
  if (error?.killed || error?.name === 'TimeoutError') return 'TIMEOUT'
  if (Number.isInteger(code)) return `EXIT_${code}`
  return fallback
}

function fingerprint(input) {
  return createHash('sha256').update(input).digest('hex')
}

function blocked(entry, credential, now, bypassCooldown = false) {
  if (!entry?.probe?.reason) return false
  if (entry.retry?.credential !== undefined) return entry.retry.credential === credential
  if (bypassCooldown) return false
  return now < (entry.retry?.after || 0)
}

// A newer usable observation is sign-in evidence for the default keychain profile,
// whose credential has no readable fingerprint. Apply it to both persisted gates.
function agyBlocked(entry, account, credential, now) {
  if (entry?.retry?.manualHold || now < entry?.retry?.after) return true
  if (!blocked(entry, credential, now)) return false
  const keychain = account.id === 'default' && credential === '' && entry.retry?.credential === ''
  return !(keychain && account.windows?.length && Date.parse(account.updated_at) > Date.parse(entry.probe.at))
}

function outcome(previous, reason, credential, seconds, now = Date.now()) {
  const probe = { at: new Date(now).toISOString(), refresh_seconds: seconds }
  if (!reason) return { probe, retry: undefined }
  probe.reason = reason
  if (reason === 'invalid_grant' || reason === 'rejected') return { probe, retry: { credential } }
  const count = Math.min(10, (previous?.retry?.count || 0) + 1)
  const delay = Math.min(3600, Math.max(300, seconds) * 2 ** (count - 1))
  return { probe, retry: { count, after: now + delay * 1000 } }
}

function agyOutcome(previous, reason, credential, seconds) {
  const state = outcome(previous, reason, credential, seconds)
  if (state.retry?.credential !== undefined) {
    // Never retry a rejection during the cooldown, even if a token file rotates.
    state.retry.after = Date.parse(state.probe.at) + 24 * 60 * 60 * 1000
  }
  return state
}

function bucketMinutes(name) {
  const key = String(name || '').toLowerCase()
  if (/(?:^|-)weekly$|(?:^|-)7d$/.test(key)) return 10080
  if (/(?:^|-)daily$|(?:^|-)24h$|(?:^|-)1d$/.test(key)) return 1440
  const hours = key.match(/(?:^|-)(\d+)h$/)
  if (hours) return Number(hours[1]) * 60
  const days = key.match(/(?:^|-)(\d+)d$/)
  if (days) return Number(days[1]) * 1440
  const mins = key.match(/(?:^|-)(\d+)m$/)
  return mins ? Number(mins[1]) : null
}

function normalizeStatusLineQuota(payload, nowMs = Date.now()) {
  if (!payload || typeof payload !== 'object' || payload.product !== 'antigravity') return null
  const quota = payload.quota
  if (!quota || typeof quota !== 'object' || Array.isArray(quota)) return null
  const modelText = `${payload.model?.id || ''} ${payload.model?.display_name || ''}`
  const wanted = /\b(claude|gpt|oss|sonnet|opus|haiku)\b/i.test(modelText) && !/\b(gemini|orchestrator)\b/i.test(modelText) ? '3p' : 'gemini'
  const groups = { gemini: [], '3p': [], default: [] }
  for (const [key, bucket] of Object.entries(quota)) {
    if (!bucket || typeof bucket !== 'object' || bucket.disabled === true) continue
    const fraction = bucket.remaining_fraction
    if (typeof fraction !== 'number' || !Number.isFinite(fraction) || fraction < 0 || fraction > 1) continue
    let reset = typeof bucket.reset_time === 'string' ? Date.parse(bucket.reset_time) : NaN
    if (!Number.isFinite(reset) && typeof bucket.reset_in_seconds === 'number' && Number.isFinite(bucket.reset_in_seconds) && bucket.reset_in_seconds > 0) {
      reset = nowMs + bucket.reset_in_seconds * 1000
    }
    const minutes = bucketMinutes(key)
    if (!Number.isFinite(reset) || reset <= nowMs || !Number.isSafeInteger(minutes) || minutes <= 0) continue
    const lower = key.toLowerCase()
    const group = lower.startsWith('gemini-') ? 'gemini' : lower.startsWith('3p-') ? '3p' : 'default'
    groups[group].push({ minutes, remaining: fraction * 100, resetsAt: reset })
  }
  const order = [wanted, 'default', wanted === '3p' ? 'gemini' : '3p']
  const chosen = order.find((n) => groups[n].length > 0) || wanted
  const windows = (groups[chosen] || []).sort((a, b) => a.minutes - b.minutes)
  if (!windows.length) return null
  return { pool: chosen === '3p' ? '3p' : 'gemini', windows, updatedAt: nowMs }
}

function profileHome(id) {
  return id && id !== 'default' ? join(HERDR_HOME, 'data', 'antigravity-profiles', id, 'home') : HOME
}

function profileAgyDir(id) {
  return id && id !== 'default' ? join(profileHome(id), '.gemini', 'antigravity-cli') : defaultAgyDir()
}

// Presence of the per-store opt-in or its durable ledger assigns Pro CLI work to the companion.
function companionStore(id) {
  const fallback = profileAgyDir(id)
  const dirs = id === 'default' ? [process.env.ANTIGRAVITY_CLI_CONFIG_DIR, process.env.ANTIGRAVITY_CLI_HOME, fallback] : [fallback]
  // A conflicting named Pro must remain fenced even if the redirect hides its marker.
  if (id === 'pro' && existsSync(fallback) && unsafeCompanionStore(fallback)) return fallback
  return dirs.find(dir => {
    if (!dir) return false
    if (existsSync(join(dir, '.persona-pro-slots.json'))) return true
    const ledger = join(dir, '.persona-pro-sessions.sqlite')
    if (!existsSync(ledger)) return false
    // Keep the Pro ownership fence, including during ledger initialization.
    if (!usesUltraStore(id, dir)) return true
    const file = lstatSync(ledger, { throwIfNoEntry: false })
    return !!file && (!file.isFile() || file.size > 0)
  })
}

function usesUltraStore(id, dir) {
  if (effectiveProfile(id) === 'ultra') return true
  if (id !== 'default') return false
  const ultra = join(profileHome('ultra'), '.gemini', 'antigravity-cli')
  const candidates = [dir, process.env.ANTIGRAVITY_CLI_CONFIG_DIR, process.env.ANTIGRAVITY_CLI_HOME]
  return candidates.some(path => path && (path === ultra ||
    (existsSync(path) && existsSync(ultra) && realpathSync(path) === realpathSync(ultra))))
}

const quotaRequest = '.persona-pro-quota-request.json'
const quotaRuntime = '.persona-pro-runtime.json'
const ultraQuotaRequest = '.persona-ultra-quota-request.json'
const ultraQuotaRuntime = '.persona-ultra-runtime.json'
const DEFAULT_AGY_REFRESH_SECONDS = 900
const requestTimeoutMs = 20_000
const allowedCompanionErrors = /^(?:HTTP_[45]\d\d|INVALID_QUOTA|INCOMPLETE_QUOTA|PROFILE_PROTECTED|TIMEOUT|RESULT_UNKNOWN|WATCH_(?:EMFILE|ENFILE|EACCES|ENOSPC|UNAVAILABLE)|ACP_START_FAILED|QUOTA_RPC_FAILED)$/
const TRANSIENT_QUOTA_RETRY_CODES = new Set([
  'HTTP_500',
  'HTTP_502',
  'HTTP_503',
  'HTTP_504',
  'TIMEOUT',
  'ULTRA_RPC_TIMEOUT',
  'QUOTA_RPC_FAILED',
])
const NON_RETRYABLE_QUOTA_CODES = new Set([
  'HTTP_401',
  'HTTP_403',
  'HTTP_429',
  'PROFILE_PROTECTED',
  'INVALID_QUOTA',
  'INCOMPLETE_QUOTA',
  'ACP_START_FAILED',
  'MANUAL_HOLD',
  'RETRY_COOLDOWN',
  'PROFILE_STORE_CONFLICT',
  'invalid_grant',
  'rejected',
  'rate_limit',
  'not_logged_in',
])
const TRANSIENT_PROBE_REASONS = new Set(['network', 'timeout'])
const TRANSIENT_RETRY_MIN_MS = 3000
const TRANSIENT_RETRY_MAX_MS = 5000
const AGY_ROUND_BUDGET_MS = 55_000
const MIN_RETRY_TIMEOUT_MS = 8_000

export function isRetryableTransientCode(code) {
  if (typeof code !== 'string') return false
  const normalized = code.trim()
  if (!normalized) return false
  if (NON_RETRYABLE_QUOTA_CODES.has(normalized) || NON_RETRYABLE_QUOTA_CODES.has(normalized.toLowerCase())) {
    return false
  }
  return TRANSIENT_QUOTA_RETRY_CODES.has(normalized)
}

export function isRetryableProbeError(err) {
  if (!err) return false
  const probeReason = typeof err.probeReason === 'string' ? err.probeReason.trim() : ''
  const agyReason = agyFailure(err)
  const classified = classifyFailure(err)
  const diagCode = typeof err.detailCode === 'string' ? err.detailCode.trim() : diagnosticCode(err, '')
  for (const token of [probeReason, agyReason, classified, diagCode]) {
    if (!token) continue
    const lower = token.toLowerCase()
    if (NON_RETRYABLE_QUOTA_CODES.has(token) || NON_RETRYABLE_QUOTA_CODES.has(lower) ||
        ['agy_profile_protected', 'agy_profile_awaiting_confirmation', 'agy_protection_config_invalid', 'token_expired'].includes(lower)) {
      return false
    }
  }
  const msg = [err?.code, err?.cause?.code, err?.message].filter(Boolean).join(' ')
  if (/\b(?:401|403|429)\b|invalid_grant|unauthenticated|too many requests|resource[._ -]?exhausted|rate[._ -]?limit|not logged in|not signed in|login required|PROFILE_PROTECTED/i.test(msg)) {
    return false
  }
  return TRANSIENT_PROBE_REASONS.has(probeReason) || TRANSIENT_PROBE_REASONS.has(classified)
}

export function transientRetryDelayMs(random = Math.random) {
  return TRANSIENT_RETRY_MIN_MS + Math.floor(random() * (TRANSIENT_RETRY_MAX_MS - TRANSIENT_RETRY_MIN_MS + 1))
}

export async function runQuotaWithRetry(attemptFn, {
  canRetry = () => true,
  budgetDeadline,
  reserveMs = 0,
  baseTimeoutMs = requestTimeoutMs,
  retryDelayMs = transientRetryDelayMs,
  sleep = delay,
  log = console.log,
  profile = 'pro',
} = {}) {
  const first = await attemptFn(baseTimeoutMs, false)
  if (!first?.attempted || first.ok) return first
  if (!isRetryableTransientCode(first.code)) return first
  if (!canRetry()) return first

  const waitMs = Math.max(0, Number(retryDelayMs()))
  let secondTimeoutMs = baseTimeoutMs
  if (Number.isFinite(budgetDeadline)) {
    const remainingAfterDelay = budgetDeadline - reserveMs - Date.now() - waitMs
    if (remainingAfterDelay < MIN_RETRY_TIMEOUT_MS) {
      log(`[agy-quota-reporter] ${profile} transient ${first.code} retry skipped (budget remaining=${Math.max(0, Math.round(remainingAfterDelay))}ms)`)
      return first
    }
    secondTimeoutMs = Math.min(baseTimeoutMs, Math.floor(remainingAfterDelay))
  }

  log(`[agy-quota-reporter] ${profile} transient ${first.code}, retrying once after ${waitMs}ms (timeout=${secondTimeoutMs}ms)`)
  await sleep(waitMs)
  if (!canRetry()) {
    log(`[agy-quota-reporter] ${profile} retry aborted after delay (protected or cooldown active)`)
    return first
  }
  const second = await attemptFn(secondTimeoutMs, true)
  log(`[agy-quota-reporter] ${profile} retry finished: ${second?.ok ? 'ok' : (second?.code || 'failed')}`)
  return second
}

function readNonUltraProfileRoots(targetDir) {
  const roots = []
  const ultraRoots = []
  const pushRoot = (list, candidate) => {
    if (!candidate || !existsSync(candidate)) return
    for (const raw of [candidate, (() => { try { return realpathSync(candidate) } catch { return null } })()]) {
      if (!raw) continue
      const normalized = raw.endsWith('/') ? raw : raw + '/'
      if (!list.includes(normalized)) list.push(normalized)
    }
  }
  pushRoot(ultraRoots, profileHome('ultra'))
  if (targetDir) pushRoot(ultraRoots, targetDir)

  const seenIds = new Set(['pro'])
  const profFile = readJSON(PROFILES_FILE)
  if (Array.isArray(profFile?.profiles)) {
    for (const p of profFile.profiles) {
      if (p?.id && p.id !== 'ultra' && p.id !== 'default') seenIds.add(String(p.id))
    }
  }
  for (const profileId of seenIds) {
    const home = profileHome(profileId)
    const configDir = join(home, '.gemini', 'antigravity-cli')
    if (!existsSync(configDir) || unsafeCompanionStore(configDir)) continue
    pushRoot(roots, home)
    pushRoot(roots, configDir)
  }
  return { nonUltraRoots: roots, ultraRoots }
}

// ACP's argv has no profile name. Inspect every running AGY PID individually so multiple
// non-Ultra processes (e.g. Pro companion + another non-Ultra profile) do not falsely trigger
// an Ultra resident wait, while remaining fail-closed for any PID that cannot be proven non-Ultra.
export async function detectUltraResidentProcess(id, dir, inspect = execFileAsync) {
  if (!usesUltraStore(id, dir)) return { resident: false }
  const options = { timeout: 3000, maxBuffer: 64 * 1024 }
  let pids
  try {
    // Include ancestors (-a on macOS BSD pgrep) so a reporter invoked under an Ultra agy
    // process tree still detects its ancestor Ultra process instead of falling back to a probe.
    const { stdout } = await inspect('/usr/bin/pgrep', ['-a', '-u', String(process.getuid()), '-x', 'agy'], options)
    pids = stdout.trim().split(/\s+/).filter(Boolean)
    if (!pids.length) return { resident: false }
    if (!pids.every(pid => /^[1-9]\d*$/.test(pid))) return { resident: true, code: 'PROCESS_CHECK_UNAVAILABLE' }
  } catch (err) {
    if (err.code === 1 && !err.stderr?.trim()) return { resident: false }
    return { resident: true, code: 'PROCESS_CHECK_UNAVAILABLE' }
  }
  const pro = companionStore('pro')
  const safePro = pro && !unsafeCompanionStore(pro) ? pro : null
  const proRuntimePid = safePro ? readJSON(join(safePro, quotaRuntime))?.pid : undefined
  const { nonUltraRoots, ultraRoots } = readNonUltraProfileRoots(dir)

  const isProvenNonUltraPid = async (pid) => {
    if (safePro && proRuntimePid === Number(pid)) {
      try {
        const { stdout } = await inspect('/usr/sbin/lsof', ['-nP', '-a', '-p', pid, '-F', 'p', '--', join(safePro, '.persona-agy.lock')], options)
        if (stdout.split('\n').includes('p' + pid)) return true
      } catch { /* Fall through to open-file inspection below. */ }
    }
    if (!nonUltraRoots.length) return false
    try {
      const { stdout } = await inspect('/usr/sbin/lsof', ['-nP', '-a', '-p', pid, '-F', 'n'], options)
      const paths = stdout.split('\n').filter(line => line.startsWith('n/')).map(line => line.slice(1))
      if (!paths.length) return false
      const touchesUltra = paths.some(p => ultraRoots.some(root => p === root.slice(0, -1) || p.startsWith(root)))
      if (touchesUltra) return false
      return paths.some(p => nonUltraRoots.some(root => p === root.slice(0, -1) || p.startsWith(root)))
    } catch {
      return false
    }
  }

  const suspectedUltraPids = []
  for (const pid of pids) {
    if (await isProvenNonUltraPid(pid)) continue
    suspectedUltraPids.push(Number(pid))
  }
  if (!suspectedUltraPids.length) return { resident: false }
  return { resident: true, pids: suspectedUltraPids }
}

function unsafeUltraStore(dir) {
  const proHome = profileHome('pro')
  const proDir = join(proHome, '.gemini', 'antigravity-cli')
  try {
    const path = realpathSync(dir)
    const roots = [proHome, proDir].filter(existsSync).map(root => realpathSync(root) + '/')
    const insidePro = target => roots.some(root => (target + '/').startsWith(root))
    if (insidePro(path)) return true
    const tokens = new Set()
    for (const name of readdirSync(path)) {
      if (name !== 'acp_token.json' && !name.endsWith('-oauth-token') && !name.startsWith('.persona-ultra-') && name !== '.persona-agy.lock') continue
      const file = join(path, name)
      if (name === 'acp_token.json' || name.endsWith('-oauth-token')) {
        const target = realpathSync(file)
        if (!target.startsWith(path + '/') || insidePro(target)) return true
        const entry = statSync(target)
        if (!entry.isFile() || entry.nlink !== 1) return true
        tokens.add(target)
        continue
      }
      const entry = lstatSync(file, { throwIfNoEntry: false })
      if (entry && (!entry.isFile() || entry.nlink !== 1)) return true
    }
    if (tokens.size && existsSync(proDir)) {
      for (const name of readdirSync(proDir)) {
        if ((name === 'acp_token.json' || name.endsWith('-oauth-token')) && tokens.has(realpathSync(join(proDir, name)))) return true
      }
    }
    return false
  } catch { return true }
}

function resolveUltraStore(id, dir) {
  const ultraDir = join(profileHome('ultra'), '.gemini', 'antigravity-cli')
  if (!existsSync(ultraDir)) return null
  if (id === 'default') {
    const overrides = [process.env.ANTIGRAVITY_CLI_CONFIG_DIR, process.env.ANTIGRAVITY_CLI_HOME].filter(Boolean)
    try {
      const ultraPath = realpathSync(ultraDir)
      if ((overrides.length ? overrides : [dir]).some(path => realpathSync(path) !== ultraPath)) return null
    } catch { return null }
  }
  return unsafeUltraStore(ultraDir) ? null : ultraDir
}

function parseUltraQuotaResponse(quota, req, now) {
  if (!quota || quota.round_id !== req.id) return null
  if (quota.error) {
    return {
      ok: false,
      code: allowedCompanionErrors.test(quota.error) ? quota.error : 'QUOTA_RPC_FAILED',
      at: Number.isFinite(Date.parse(quota.attempted_at)) ? new Date(quota.attempted_at).toISOString() : new Date(now).toISOString(),
    }
  }
  const at = Date.parse(quota.sampled_at)
  if (at >= req.expires_at) return { ok: false, code: 'ULTRA_RPC_TIMEOUT', at: new Date(req.expires_at).toISOString() }
  if (!Number.isFinite(at) || at > now || !Array.isArray(quota.windows) || quota.windows.length !== 2) {
    return { ok: false, code: 'INVALID_QUOTA', at: new Date(now).toISOString() }
  }
  const windows = []
  for (const minutes of [300, 10080]) {
    const w = quota.windows.find(item => item?.minutes === minutes)
    const resetsAt = Date.parse(w?.resets_at)
    if (!w || !Number.isFinite(w.used_percent) || w.used_percent < 0 || w.used_percent > 100 || !(resetsAt > at)) {
      return { ok: false, code: 'INVALID_QUOTA', at: new Date(now).toISOString() }
    }
    if (resetsAt <= now) return { ok: false, code: 'EXPIRED_QUOTA', at: new Date(now).toISOString() }
    windows.push({
      minutes,
      remaining: Math.round((100 - w.used_percent) * 10) / 10,
      resetsAt,
      sampled_at: new Date(at).toISOString(),
    })
  }
  return { ok: true, updatedAt: at, windows }
}

async function requestUltraQuota(dir, roundStart, timeoutMs = requestTimeoutMs, roundFd) {
  if (!dir || profileProtection('ultra', Date.now()) || unsafeUltraStore(dir)) {
    return { ok: false, code: 'PROFILE_STORE_CONFLICT', at: new Date().toISOString() }
  }
  const path = realpathSync(dir)
  const identity = statSync(path, { bigint: true })
  const file = join(path, ultraQuotaRequest)
  const runtime = join(path, ultraQuotaRuntime)
  const check = () => {
    if (realpathSync(dir) !== path || statSync(path, { bigint: true }).ino !== identity.ino || unsafeUltraStore(path)) {
      throw new Error('Ultra store changed')
    }
  }
  const write = data => {
    check()
    const script = `
import os,sys,uuid
d=os.open(sys.argv[1],os.O_DIRECTORY | os.O_NOFOLLOW)
st=os.fstat(d)
if (st.st_dev,st.st_ino)!=(int(sys.argv[2]),int(sys.argv[3])): sys.exit(1)
os.fchdir(d)
tmp='.persona-ultra-quota-request.'+uuid.uuid4().hex
try:
    with os.fdopen(os.open(tmp,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600),'wb') as f:
        f.write(sys.stdin.buffer.read())
    os.replace(tmp,sys.argv[4])
finally:
    if os.path.exists(tmp): os.unlink(tmp)
`
    const stdio = roundFd !== undefined ? ['pipe', 'ignore', 'pipe', roundFd] : ['pipe', 'ignore', 'pipe']
    const result = spawnSync(PYTHON_BIN, ['-c', script, path, String(identity.dev), String(identity.ino), ultraQuotaRequest],
      { input: JSON.stringify(data), timeout: 3000, stdio })
    if (result.status !== 0) throw new Error('Ultra request write failed')
  }
  let req = readJSON(file)
  const now = Date.now()
  const pending = req?.expires_at > now && !req.status && req.id !== readJSON(runtime)?.quota?.round_id
  if (!pending) {
    req = {
      id: randomUUID(),
      round_start: new Date(roundStart).toISOString(),
      requested_at: new Date(now).toISOString(),
      expires_at: now + timeoutMs,
    }
    write(req)
  }
  const end = performance.now() + Math.min(timeoutMs, Math.max(0, req.expires_at - Date.now()))
  for (;;) {
    check()
    const parsed = parseUltraQuotaResponse(readJSON(runtime)?.quota, req, Date.now())
    if (parsed) return parsed
    const remaining = Math.min(req.expires_at - Date.now(), end - performance.now())
    if (remaining <= 0) {
      const finishedAt = new Date().toISOString()
      write({ ...req, status: 'timeout', finished_at: finishedAt })
      return { ok: false, code: 'ULTRA_RPC_TIMEOUT', at: finishedAt }
    }
    await delay(Math.min(100, remaining))
  }
}

function unsafeCompanionStore(dir) {
  const ultraHome = profileHome('ultra')
  const ultraDir = join(ultraHome, '.gemini', 'antigravity-cli')
  try {
    const path = realpathSync(dir)
    const roots = [ultraHome, ultraDir].filter(existsSync).map(root => realpathSync(root) + '/')
    const insideUltra = target => roots.some(root => (target + '/').startsWith(root))
    if (insideUltra(path)) return true
    const tokens = new Set()
    for (const name of readdirSync(path)) {
      if (name !== 'acp_token.json' && !name.endsWith('-oauth-token') && !name.startsWith('.persona-pro-')) continue
      const file = join(path, name)
      if (name === 'acp_token.json' || name.endsWith('-oauth-token')) {
        const target = realpathSync(file)
        if (!target.startsWith(path + '/') || insideUltra(target)) return true
        const entry = statSync(target)
        if (!entry.isFile() || entry.nlink !== 1) return true
        tokens.add(target)
        continue
      }
      const entry = lstatSync(file, { throwIfNoEntry: false })
      if (entry && (!entry.isFile() || entry.nlink !== 1)) return true
    }
    if (tokens.size && existsSync(ultraDir)) {
      for (const name of readdirSync(ultraDir)) {
        if ((name === 'acp_token.json' || name.endsWith('-oauth-token')) && tokens.has(realpathSync(join(ultraDir, name)))) return true
      }
    }
    return false
  } catch { return true }
}

function readCachedMachineQuotaSnapshot(id, now) {
  const path = join(PERSONA_DIR, 'usage', 'agy.json')
  const rows = readJSON(path)
  if (!Array.isArray(rows)) return null
  const row = rows.find(a => a?.id === id)
  const sampledAtMs = Date.parse(row?.sampled_at)
  if (!Number.isFinite(sampledAtMs) || sampledAtMs <= 0 || sampledAtMs > now || !Array.isArray(row?.windows)) return null
  const windows = []
  for (const w of row.windows) {
    const minutes = Number(w?.window_minutes)
    const used = Number(w?.used_percent)
    const resetsAtMs = Date.parse(w?.resets_at)
    if (!Number.isFinite(minutes) || minutes <= 0 || !Number.isFinite(used) || used < 0 || used > 100) continue
    if (Number.isFinite(resetsAtMs) && resetsAtMs <= now) continue
    const sampledAt = Number.isFinite(Date.parse(w?.sampled_at)) ? new Date(Date.parse(w.sampled_at)).toISOString() : new Date(sampledAtMs).toISOString()
    windows.push({
      minutes,
      label: w.label || windowLabel(minutes),
      used: Math.round(used * 10) / 10,
      remaining: Math.round((100 - used) * 10) / 10,
      ...(Number.isFinite(resetsAtMs) && resetsAtMs > 0 ? { resets_at: new Date(resetsAtMs).toISOString() } : {}),
      sampled_at: sampledAt,
    })
  }
  if (!windows.length) return null
  return { updated_at: new Date(sampledAtMs).toISOString(), windows: windows.sort((a, b) => a.minutes - b.minutes) }
}

function saveProQuotaSnapshot(account) {
  if (!account || account.id !== 'pro' || account.probe?.reason) return
  const updatedAt = Date.parse(account.updated_at)
  if (!Number.isFinite(updatedAt) || updatedAt <= 0 || !Array.isArray(account.windows) || !account.windows.length) return
  const windows = account.windows
    .map(w => {
      const resetsAt = Date.parse(w.resets_at)
      if (!Number.isFinite(w.minutes) || w.minutes <= 0 || !Number.isFinite(w.remaining)) return null
      return {
        minutes: w.minutes,
        remaining: w.remaining,
        resetsAt: Number.isFinite(resetsAt) && resetsAt > 0 ? resetsAt : 0,
        sampled_at: w.sampled_at || account.updated_at,
      }
    })
    .filter(Boolean)
  if (!windows.length) return
  const store = readJSON(AGY_PROBED_PATH) || { version: 1, profiles: {} }
  store.profiles ||= {}
  const prev = store.profiles.pro || {}
  if (prev.updatedAt === updatedAt && JSON.stringify(prev.windows) === JSON.stringify(windows)) return
  store.profiles.pro = {
    ...prev,
    version: 1,
    provider: 'antigravity',
    pool: account.pool || 'gemini',
    profile: 'pro',
    profileName: account.name || 'Pro',
    source: 'companion',
    updatedAt,
    windows,
  }
  writeCache(AGY_PROBED_PATH, store)
}

function companionAccount(entry, dir, now) {
  const account = { id: entry.id, name: entry.name, pool: 'gemini', active_terminals: entry.activeTerminals,
    source: 'companion', windows: [] }
  let lastSuccess
  let fallbackSnapshot = null
  const failed = (code, at, { preserveWindows = true } = {}) => {
    const kept = preserveWindows && fallbackSnapshot?.windows?.length ? fallbackSnapshot : null
    const effectiveLastSuccess = Number.isFinite(Date.parse(lastSuccess))
      ? lastSuccess
      : (kept && Number.isFinite(Date.parse(kept.updated_at)) ? kept.updated_at : undefined)
    return {
      ...account,
      ...(kept ? { updated_at: kept.updated_at, windows: kept.windows } : {}),
      status: 'failed',
      probe: {
        reason: code === 'WAITING_PRO_QUOTA' ? 'waiting_pro_quota' : 'companion_quota_failed',
        code, stage: 'sample', at: Number.isFinite(Date.parse(at)) ? new Date(at).toISOString() : undefined,
        last_success_at: effectiveLastSuccess,
      },
    }
  }
  if (unsafeCompanionStore(dir)) return failed('PROFILE_STORE_CONFLICT', undefined, { preserveWindows: false })
  const snapshot = readJSON(join(dir, quotaRuntime))
  const quota = snapshot?.quota
  const request = readJSON(join(dir, quotaRequest))
  const sourceAt = Date.parse(quota?.sampled_at)
  const validHistory = !quota?.error && sourceAt <= now && !(request?.id === quota?.round_id && sourceAt >= request?.expires_at) &&
    Array.isArray(quota?.windows) && quota.windows.length === 2 && [300, 10080].every(minutes => quota.windows.some(w => w?.minutes === minutes &&
      Number.isFinite(w.used_percent) && w.used_percent >= 0 && w.used_percent <= 100 && Date.parse(w.resets_at) > sourceAt))
  if (validHistory) {
    lastSuccess = quota.sampled_at
    const liveFromRuntime = []
    for (const minutes of [300, 10080]) {
      const w = quota.windows.find(item => item?.minutes === minutes)
      const resetsAtMs = Date.parse(w?.resets_at)
      if (!w || !(resetsAtMs > now)) continue
      liveFromRuntime.push({
        minutes,
        label: windowLabel(minutes),
        used: w.used_percent,
        remaining: Math.round((100 - w.used_percent) * 10) / 10,
        resets_at: new Date(resetsAtMs).toISOString(),
        sampled_at: new Date(sourceAt).toISOString(),
      })
    }
    if (liveFromRuntime.length) {
      fallbackSnapshot = { updated_at: new Date(sourceAt).toISOString(), windows: liveFromRuntime }
    }
  } else if (snapshot?.last_quota_sampled_at !== quota?.sampled_at && Date.parse(snapshot?.last_quota_sampled_at) <= now) {
    lastSuccess = snapshot.last_quota_sampled_at
  }
  if (!fallbackSnapshot && entry.updatedAtMs > 0 && entry.windows?.length) {
    fallbackSnapshot = {
      updated_at: new Date(entry.updatedAtMs).toISOString(),
      windows: entry.windows.map(({ resetsAtMs: _ignored, ...rest }) => rest),
    }
  }
  if (!fallbackSnapshot) {
    fallbackSnapshot = readCachedMachineQuotaSnapshot(entry.id, now)
  }
  const history = readAgyStore().profiles.pro
  if (history?.retry?.manualHold || now < history?.retry?.after) {
    return failed(history.retry.manualHold ? 'MANUAL_HOLD' : 'RETRY_COOLDOWN', history.probe?.at)
  }
  if (request?.status === 'timeout') return failed('TIMEOUT', request.finished_at)
  if (!request?.id || !quota || request.id !== quota.round_id) {
    if (request?.expires_at <= now) return failed('TIMEOUT', new Date(request.expires_at).toISOString())
    return failed(quota?.sampled_at ? 'NO_NEW_SAMPLE' : 'WAITING_PRO_QUOTA', request?.requested_at)
  }
  if (quota.error) {
    const allowed = /^(?:HTTP_[45]\d\d|INVALID_QUOTA|INCOMPLETE_QUOTA|PROFILE_PROTECTED|TIMEOUT|RESULT_UNKNOWN|WATCH_(?:EMFILE|ENFILE|EACCES|ENOSPC|UNAVAILABLE)|ACP_START_FAILED|QUOTA_RPC_FAILED)$/
    return failed(allowed.test(quota.error) ? quota.error : 'QUOTA_RPC_FAILED', quota.attempted_at)
  }
  const at = Date.parse(quota.sampled_at)
  if (at >= request.expires_at) return failed('TIMEOUT', new Date(request.expires_at).toISOString())
  if (!Number.isFinite(at) || at > now || !Array.isArray(quota.windows) || quota.windows.length !== 2) {
    return failed('INVALID_QUOTA', request?.requested_at)
  }
  const windows = []
  for (const minutes of [300, 10080]) {
    const w = quota.windows.find(w => w?.minutes === minutes)
    if (!w || !Number.isFinite(w.used_percent) || w.used_percent < 0 || w.used_percent > 100 ||
        !(Date.parse(w.resets_at) > at)) return failed('INVALID_QUOTA', request?.requested_at)
    if (Date.parse(w.resets_at) <= now) return failed('EXPIRED_QUOTA', request?.requested_at)
    windows.push({ minutes, label: windowLabel(minutes), used: w.used_percent,
      remaining: Math.round((100 - w.used_percent) * 10) / 10, resets_at: new Date(w.resets_at).toISOString(), sampled_at: new Date(at).toISOString() })
  }
  const sample = { updated_at: new Date(at).toISOString(), windows }
  if (at < Date.parse(request?.round_start)) return { ...failed('NO_NEW_SAMPLE', request.requested_at), ...sample }
  return { ...account, ...sample, status: now - at > 3600_000 ? 'stale' : 'ok' }
}

// Called under the reporter round flock. The same marker throttles background
// heartbeats even when the companion is absent. Cached publications only read.
async function requestCompanionQuotaOnce(account, roundStart, seconds, force, roundFd, timeoutMs = requestTimeoutMs) {
  const dir = account?.id === 'pro' && companionStore('pro')
  if (!dir || profileProtection('pro', Date.now())) return { attempted: false, ok: false }
  if (unsafeCompanionStore(dir)) return { attempted: false, ok: false, code: 'PROFILE_STORE_CONFLICT' }
  const retry = readAgyStore().profiles.pro?.retry
  if (retry?.manualHold || Date.now() < retry?.after) {
    return { attempted: false, ok: false, code: retry.manualHold ? 'MANUAL_HOLD' : 'RETRY_COOLDOWN' }
  }
  const path = realpathSync(dir)
  const identity = statSync(path, { bigint: true })
  const file = join(path, quotaRequest)
  const runtime = join(path, quotaRuntime)
  const check = () => {
    if (realpathSync(dir) !== path || statSync(path, { bigint: true }).ino !== identity.ino || unsafeCompanionStore(path)) {
      throw new Error('Pro store changed')
    }
  }
  // Anchor the final rename and temporary file to the checked directory inode.
  const write = data => {
    check()
    const script = `
import os,sys,uuid
d=os.open(sys.argv[1],os.O_DIRECTORY | os.O_NOFOLLOW)
st=os.fstat(d)
if (st.st_dev,st.st_ino)!=(int(sys.argv[2]),int(sys.argv[3])): sys.exit(1)
os.fchdir(d)
tmp='.persona-pro-quota-request.'+uuid.uuid4().hex
try:
    with os.fdopen(os.open(tmp,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600),'wb') as f:
        f.write(sys.stdin.buffer.read())
    os.replace(tmp,sys.argv[4])
finally:
    if os.path.exists(tmp): os.unlink(tmp)
`
    const result = spawnSync(PYTHON_BIN, ['-c', script, path, String(identity.dev), String(identity.ino), quotaRequest],
      // Retain the round flock through rename if this reporter is killed.
      { input: JSON.stringify(data), timeout: 3000, stdio: ['pipe', 'ignore', 'pipe', roundFd] })
    if (result.status !== 0) throw new Error('Pro request write failed')
  }
  let req = readJSON(file)
  const now = Date.now()
  const pending = req?.expires_at > now && !req.status && req.id !== readJSON(runtime)?.quota?.round_id
  if (!pending) {
    if (Date.parse(account.updated_at) >= roundStart ||
        (!force && [account.updated_at, req?.requested_at].some(at => freshSample(at, now, seconds)))) {
      return { attempted: false, ok: false }
    }
    req = { id: randomUUID(), round_start: new Date(roundStart).toISOString(), requested_at: new Date(now).toISOString(),
      expires_at: now + timeoutMs }
    write(req)
  }
  const end = performance.now() + Math.min(timeoutMs, Math.max(0, req.expires_at - Date.now()))
  for (;;) {
    check()
    const quota = readJSON(runtime)?.quota
    if (quota?.round_id === req.id) {
      if (quota.error) {
        const code = allowedCompanionErrors.test(quota.error) ? quota.error : 'QUOTA_RPC_FAILED'
        return { attempted: true, ok: false, code, reqId: req.id }
      }
      if (Date.parse(quota.sampled_at) >= req.expires_at) {
        return { attempted: true, ok: false, code: 'TIMEOUT', reqId: req.id }
      }
      return { attempted: true, ok: true, reqId: req.id }
    }
    const remaining = Math.min(req.expires_at - Date.now(), end - performance.now())
    if (remaining <= 0) {
      write({ ...req, status: 'timeout', finished_at: new Date().toISOString() })
      return { attempted: true, ok: false, code: 'TIMEOUT', reqId: req.id }
    }
    await delay(Math.min(100, remaining))
  }
}

async function requestCompanionQuota(account, roundStart, seconds, force, roundFd, options = {}) {
  const canRetryPro = () => {
    const now = Date.now()
    if (profileProtection('pro', now)) return false
    const dir = companionStore('pro')
    if (!dir || unsafeCompanionStore(dir)) return false
    const retry = readAgyStore().profiles.pro?.retry
    if (retry?.manualHold || now < retry?.after) return false
    return true
  }
  const result = await runQuotaWithRetry(
    (attemptTimeoutMs, isRetry) => requestCompanionQuotaOnce(
      account,
      roundStart,
      seconds,
      isRetry ? true : force,
      roundFd,
      attemptTimeoutMs,
    ),
    {
      canRetry: canRetryPro,
      budgetDeadline: options.roundBudgetDeadline,
      reserveMs: options.reserveMs || 0,
      baseTimeoutMs: options.timeoutMs || requestTimeoutMs,
      retryDelayMs: options.retryDelayMs || transientRetryDelayMs,
      sleep: options.sleep || delay,
      profile: account?.id || 'pro',
    },
  )
  return Boolean(result?.ok)
}

function agyCredential(dir) {
  try {
    const files = readdirSync(dir)
    const tokens = files.filter(name => name.endsWith('-oauth-token')).sort()
    if (!tokens.length && files.includes('acp_token.json')) tokens.push('acp_token.json')
    let expired = false
    const hash = createHash('sha256')
    let found = false
    for (const file of tokens) {
      const raw = readFileSync(join(dir, file))
      if (!raw.length) continue
      let record
      try { record = JSON.parse(raw) } catch { continue }
      const token = record?.token || record
      const value = token?.refresh_token || token?.refreshToken || token?.access_token || token?.accessToken
      if (typeof value !== 'string' || !value.trim()) continue
      const expiry = token.expiry ?? token.expires_at ?? token.expiry_date
      const expiresAt = typeof expiry === 'number' ? (expiry < 1e11 ? expiry * 1000 : expiry) : Date.parse(expiry)
      if (expiresAt <= Date.now()) {
        expired = true
        continue
      }
      found = true
      hash.update(value)
    }
    return found ? { key: hash.digest('hex') } : { key: '', reason: expired ? 'token_expired' : 'unverified' }
  } catch { return { key: '', reason: 'unverified' } }
}

// Only a final explicit CLI error or status can establish why a missing sample failed.
function agyFailure(error, diagnostic = error?.message || '') {
  const last = diagnostic.trim().split(/\r?\n/).at(-1).trim()
  for (const status of [error?.status, error?.response?.status, error?.code]) {
    if (status === 401) return 'rejected'
    if (status === 429) return 'rate_limit'
    if (status === 'invalid_grant') return 'invalid_grant'
  }
  let payload
  try { payload = JSON.parse(last) } catch {}
  const code = payload?.error?.code ?? payload?.error
  if (code === 'invalid_grant' || /(?:^|:\s*)invalid_grant[.!]?$/i.test(last)) return 'invalid_grant'
  if (code === 401 || /^HTTP(?:\/\S+)? 401\b/i.test(last)) return 'rejected'
  if (code === 429 || /^HTTP(?:\/\S+)? 429\b/i.test(last)) return 'rate_limit'
  if (/^(?:error:\s*)?(?:not logged in|not signed in|login required)[.!]?$/i.test(last)) return 'not_logged_in'
  return 'unverified'
}

function agyEnvironment(profileId, profileName, agyHome) {
  const protection = profileProtection(profileId, Date.now())
  if (protection) throw Object.assign(new Error(protection.reason), { probeReason: protection.reason })
  const env = { ...process.env }
  if (profileId && profileId !== 'default') {
    const profHome = profileHome(profileId)
    env.HOME = profHome
    env.AGY_CLI_FORCE_FILE_TOKEN_STORAGE = '1'
    env.ANTIGRAVITY_CLI_HOME = agyHome
    env.ANTIGRAVITY_CLI_CONFIG_DIR = agyHome
    env.ANTIGRAVITY_CONFIG_DIR = join(profHome, '.gemini', 'config')
    env.HERDR_APP_HOME = HERDR_HOME
    env.HERDR_ANTIGRAVITY_PROFILE = profileId
    env.HERDR_ANTIGRAVITY_PROFILE_NAME = String(profileName || profileId)
  } else {
    const resolvedDir = agyHome || defaultAgyDir()
    if (!existsSync(resolvedDir)) {
      throw Object.assign(new Error('Missing AGY directory'), { probeReason: 'unverified' })
    }
    env.ANTIGRAVITY_CLI_HOME = resolvedDir
    env.ANTIGRAVITY_CLI_CONFIG_DIR = resolvedDir
  }

  return env
}

async function probeAgyStatusLineQuota(profileId, profileName, agyHome) {
  const env = agyEnvironment(profileId, profileName, agyHome)
  // Route CLI diagnostics to this probe's PTY so raw auth logs never touch disk.
  const temp = mkdtempSync(join(tmpdir(), 'agy-quota-'))
  const helperScript = join(temp, 'capture.cjs')
  const outFile = join(temp, 'sample.json')
  try {
    writeFileSync(
      helperScript,
      'const fs=require("node:fs");let r="";process.stdin.setEncoding("utf8");process.stdin.on("data",c=>{if(r.length<1048576)r+=c;});process.stdin.on("end",()=>{try{const d=JSON.parse(r);fs.writeFileSync(process.argv[2],JSON.stringify({product:d.product,model:d.model,quota:d.quota}),{mode:0o600});}catch{fs.writeFileSync(process.argv[2],JSON.stringify({parse_error:true}),{mode:0o600});}});\n',
      { mode: 0o600 },
    )

    const pyScript = [
      'import pty, os, select, time, json, subprocess, fcntl, termios, struct, sys, shlex',
      'agy_bin, node_bin, helper, out_file, cwd = sys.argv[1:6]',
      'settings = json.dumps({"statusLine": {"type": "command", "command": shlex.join([node_bin, helper, out_file]), "stack_with_default": False}})',
      'master, slave = pty.openpty()',
      'fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 120, 0, 0))',
      'proc = subprocess.Popen([agy_bin, "--log-file", "/dev/stderr", "--dangerously-skip-permissions", "--disable-slash-commands", "--model", "gemini-3.8-flash-low", "--settings", settings], stdin=slave, stdout=slave, stderr=slave, cwd=cwd, start_new_session=True)',
      'os.close(slave)',
      'start = time.time()',
      'tail = bytearray()',
      'while time.time() - start < 12.0:',
      '    r, _, _ = select.select([master], [], [], 0.15)',
      '    if r:',
      '        try: chunk = os.read(master, 8192)',
      '        except OSError: break',
      '        if not chunk: break',
      '        tail = (tail + chunk)[-32768:]',
      '    elif proc.poll() is not None: break',
      '    if os.path.isfile(out_file) and os.path.getsize(out_file) > 0:',
      '        try:',
      '            d = json.load(open(out_file))',
      '            if d.get("quota"):',
      '                break',
      '        except Exception: pass',
      'try:',
      '    os.killpg(proc.pid, 15)',
      '    proc.wait(timeout=2)',
      'except Exception:',
      '    try: os.killpg(proc.pid, 9)',
      '    except Exception: pass',
      'os.close(master)',
      'print(json.dumps({"output": tail.decode(errors="replace")}))',
    ].join('\n')

    const { stdout } = await execFileAsync(PYTHON_BIN, ['-c', pyScript, AGY_BIN, process.execPath, helperScript, outFile, HOME], {
      timeout: 16_000,
      maxBuffer: 256 * 1024,
      env,
    })
    const captured = readJSON(outFile)
    const nowMs = Date.now()
    const normalized = normalizeStatusLineQuota(captured, nowMs)
    if (!normalized) {
      let output
      try { ({ output } = JSON.parse(stdout)) } catch {
        throw Object.assign(new Error('invalid probe output'), { stage: 'parse', detailCode: 'INVALID_JSON' })
      }
      if (typeof output !== 'string') throw Object.assign(new Error('missing probe output'), { stage: 'parse', detailCode: 'INVALID_OUTPUT' })
      if (captured?.parse_error) throw Object.assign(new Error('invalid status line'), { stage: 'parse', detailCode: 'INVALID_JSON' })
      const reason = agyFailure(null, output)
      throw Object.assign(new Error(reason), { probeReason: reason, stage: captured ? 'parse' : 'upstream', detailCode: diagnosticCode(new Error(output.trim().split(/\r?\n/).at(-1)), captured ? 'INVALID_QUOTA' : reason) })
    }
    return {
      version: 1,
      provider: 'antigravity',
      pool: normalized.pool,
      windows: normalized.windows,
      updatedAt: normalized.updatedAt,
      ...(profileId && profileId !== 'default' ? { profile: profileId, profileName: String(profileName || profileId) } : {}),
    }
  } finally {
    rmSync(temp, { recursive: true, force: true })
  }
}

function isUltraPersistentCooldownCode(code) {
  return code === 'HTTP_401' || code === 'HTTP_429' || code === 'PROFILE_PROTECTED'
}

function ultraWaitingCooldownSeconds(code, seconds) {
  if (isUltraPersistentCooldownCode(code)) {
    return seconds
  }
  return Math.min(seconds, 300)
}

export async function refreshStaleAgyProbes(accounts, refreshSeconds = 300, force = false, probe = probeAgyStatusLineQuota, inspect = execFileAsync, options = {}) {
  const seconds = refreshInterval(refreshSeconds)
  const store = readAgyStore()
  let changed = false
  for (const acc of accounts) {
    const now = Date.now()
    if (profileProtection(acc.id, now) || companionStore(acc.id)) continue
    const previous = store.profiles[acc.id]
    if (previous?.retry?.manualHold || now < previous?.retry?.after) continue
    const dir = profileAgyDir(acc.id)
    const { key: credential, reason: credentialReason } = agyCredential(dir)
    if (agyBlocked(previous, acc, credential, now)) {
      if (previous.waiting) {
        delete previous.waiting
        writeCache(AGY_PROBED_PATH, store)
        changed = true
      }
      continue
    }
    const catalog = readJSON(MODELS_CACHE_PATH)
    if (catalog?.profile === acc.id && agyBlocked(catalog, acc, credential, now)) {
      if (previous?.waiting || !previous?.probe?.reason || Date.parse(catalog.probe.at) > Date.parse(previous.probe.at)) {
        store.profiles[acc.id] = { ...previous, waiting: undefined, probe: catalog.probe, retry: catalog.retry }
        writeCache(AGY_PROBED_PATH, store)
        changed = true
      }
      continue
    }
    const isForced = force === true || force === acc.id
    if (!isForced && !previous?.probe?.reason && !previous?.waiting && (credential || acc.id === 'default')) {
      if (acc.windows?.length && acc.windows.every(w => freshSample(w.sampled_at || acc.updated_at, now, seconds))) continue
      if (freshSample(previous?.probe?.at, now, seconds)) continue
    }
    let entry = previous || {}
    const resident = await detectUltraResidentProcess(acc.id, dir, inspect)
    if (resident.resident) {
      if (resident.code) {
        if (previous?.waiting?.code !== resident.code) {
          const waiting = { state: 'waiting', code: resident.code, at: new Date(now).toISOString(), refresh_seconds: seconds }
          store.profiles[acc.id] = { ...entry, waiting }
          writeCache(AGY_PROBED_PATH, store)
          changed = true
        }
        continue
      }
      const waitAt = Date.parse(previous?.waiting?.at)
      if (!isForced && previous?.waiting?.code && Number.isFinite(waitAt)) {
        const cooldownMs = ultraWaitingCooldownSeconds(previous.waiting.code, seconds) * 1000
        if (now - waitAt < cooldownMs) continue
      }
      const ultraDir = resolveUltraStore(acc.id, dir)
      if (!ultraDir) {
        const code = 'AGY_PROCESS_ACTIVE'
        if (previous?.waiting?.code !== code) {
          const waiting = { state: 'waiting', code, at: new Date(now).toISOString(), refresh_seconds: seconds }
          store.profiles[acc.id] = { ...entry, waiting }
          writeCache(AGY_PROBED_PATH, store)
          changed = true
        }
        continue
      }
      const ultraRequest = options.requestUltraQuota || requestUltraQuota
      const ultraBaseTimeoutMs = options.ultraRequestTimeoutMs || requestTimeoutMs
      const canRetryUltra = () => {
        const checkNow = Date.now()
        if (profileProtection(acc.id, checkNow) || profileProtection('ultra', checkNow)) return false
        if (unsafeUltraStore(ultraDir)) return false
        const latest = readAgyStore().profiles[acc.id]
        if (latest?.retry?.manualHold || checkNow < latest?.retry?.after) return false
        return true
      }
      const rpc = await runQuotaWithRetry(
        async (attemptTimeoutMs) => {
          try {
            const res = await ultraRequest(ultraDir, options.roundStart || now, attemptTimeoutMs, options.roundFd)
            return { attempted: true, ...res }
          } catch {
            return { attempted: true, ok: false, code: 'ULTRA_RPC_REQUEST_FAILED', at: new Date().toISOString() }
          }
        },
        {
          canRetry: canRetryUltra,
          budgetDeadline: options.roundBudgetDeadline,
          reserveMs: 0,
          baseTimeoutMs: ultraBaseTimeoutMs,
          retryDelayMs: options.retryDelayMs || transientRetryDelayMs,
          sleep: options.sleep || delay,
          profile: acc.id,
        },
      )
      if (rpc.ok) {
        const rec = {
          version: 1,
          provider: 'antigravity',
          pool: 'gemini',
          windows: rpc.windows,
          updatedAt: rpc.updatedAt,
          source: 'ultra_rpc',
          ...(acc.id && acc.id !== 'default' ? { profile: acc.id, profileName: String(acc.name || acc.id) } : {}),
        }
        const windows = new Map()
        if (previous?.pool === rec.pool && previous?.updatedAt) {
          for (const w of previous.windows || []) {
            if (w.resetsAt > now) windows.set(w.minutes, { ...w, sampled_at: w.sampled_at || new Date(previous.updatedAt).toISOString() })
          }
        }
        for (const w of rec.windows) windows.set(w.minutes, { ...w, sampled_at: w.sampled_at || new Date(rec.updatedAt).toISOString() })
        entry = { ...rec, waiting: undefined, windows: [...windows.values()], ...outcome(previous, '', credential, seconds) }
        entry.probe.via = 'ultra_rpc'
      } else {
        // Keep the last cached snapshot intact and annotate status; never fall back to spawning a probe.
        const failedMs = Math.max(Date.now(), Date.parse(rpc.at) || 0)
        const failedAt = new Date(failedMs).toISOString()
        const waiting = { state: 'waiting', code: rpc.code, at: failedAt, refresh_seconds: seconds }
        const retry = isUltraPersistentCooldownCode(rpc.code)
          ? { ...(previous?.retry || {}), after: Math.max(previous?.retry?.after || 0, failedMs + ultraWaitingCooldownSeconds(rpc.code, seconds) * 1000) }
          : entry.retry
        entry = { ...entry, waiting, ...(retry ? { retry } : {}) }
      }
      store.profiles[acc.id] = entry
      writeCache(AGY_PROBED_PATH, store)
      changed = true
      continue
    }
    try {
      if (acc.id !== 'default' && !credential) throw Object.assign(new Error(credentialReason), { probeReason: credentialReason })
      let rec
      try {
        rec = await probe(acc.id, acc.name, dir)
      } catch (firstErr) {
        const canRetryProbe = () => {
          const checkNow = Date.now()
          if (profileProtection(acc.id, checkNow)) return false
          const latest = readAgyStore().profiles[acc.id]
          if (latest?.retry?.manualHold || checkNow < latest?.retry?.after) return false
          return true
        }
        if (!isRetryableProbeError(firstErr) || !canRetryProbe()) throw firstErr
        const waitMs = Math.max(0, Number((options.retryDelayMs || transientRetryDelayMs)()))
        const budgetDeadline = options.roundBudgetDeadline
        if (Number.isFinite(budgetDeadline) && budgetDeadline - Date.now() - waitMs < MIN_RETRY_TIMEOUT_MS) {
          console.log(`[agy-quota-reporter] ${acc.id} probe transient retry skipped (budget exhausted)`)
          throw firstErr
        }
        const transientReason = firstErr.probeReason || classifyFailure(firstErr)
        console.log(`[agy-quota-reporter] ${acc.id} probe transient ${transientReason}, retrying once after ${waitMs}ms`)
        await (options.sleep || delay)(waitMs)
        if (!canRetryProbe()) {
          console.log(`[agy-quota-reporter] ${acc.id} probe retry aborted after delay (protected or cooldown active)`)
          throw firstErr
        }
        rec = await probe(acc.id, acc.name, dir)
        console.log(`[agy-quota-reporter] ${acc.id} probe retry finished: ok`)
      }
      const windows = new Map()
      if (previous?.pool === rec.pool && previous?.updatedAt) {
        for (const w of previous.windows || []) {
          if (w.resetsAt > now) windows.set(w.minutes, { ...w, sampled_at: w.sampled_at || new Date(previous.updatedAt).toISOString() })
        }
      }
      for (const w of rec.windows) windows.set(w.minutes, { ...w, sampled_at: new Date(rec.updatedAt).toISOString() })
      entry = { ...rec, windows: [...windows.values()], ...outcome(previous, '', credential, seconds) }
    } catch (err) {
      const reason = err.probeReason || agyFailure(err)
      entry = { ...entry, waiting: undefined, ...agyOutcome(previous, reason, credential, seconds) }
      entry.probe.stage = acc.id !== 'default' && !credential ? 'key' : err.stage || (err instanceof SyntaxError ? 'parse' : 'upstream')
      entry.probe.code = err.detailCode || diagnosticCode(err, err instanceof SyntaxError ? 'INVALID_JSON' : reason)
      console.error(`[agy-quota-reporter] ${acc.id} ${entry.probe.at} ${reason}`)
    }
    store.profiles[acc.id] = entry
    writeCache(AGY_PROBED_PATH, store)
    changed = true
  }
  return changed
}

export function forQuotaCard(entry) {
  if (entry.probe?.state === 'waiting') {
    const hasSnapshot = Date.parse(entry.updated_at) > 0 && entry.windows?.length > 0
    const suffix = hasSnapshot ? '，保留上次快照' : ''
    const detail = entry.probe.code === 'AGY_PROCESS_ACTIVE' ? 'AGY 正在运行'
      : entry.probe.code === 'ULTRA_RPC_TIMEOUT' ? `常驻 AGY 递纸条超时${suffix}`
      : entry.probe.code === 'PROCESS_CHECK_UNAVAILABLE' ? '暂时无法确认 AGY 是否空闲'
      : `常驻 AGY 递纸条未完成（${entry.probe.code}）${suffix}`
    return { ...entry, name: `${entry.name} · 等待刷新（${detail}）` }
  }
  if (entry.status === 'protected') {
    const until = entry.probe.protected_until
    let detail = '保护期配置无效，暂停采样'
    if (until) detail = entry.probe.reason === 'agy_profile_awaiting_confirmation'
      ? '保护期已到期，等你确认后恢复采样' : `保护期，暂停采样至 ${protectionStamp(until)}`
    return { ...entry, name: `${entry.name} ${detail}` }
  }
  if (!entry.probe?.reason || entry.id === 'deepseek') return entry
  // A later failed attempt does not discard confirmed windows or advance their clocks.
  if (Date.parse(entry.updated_at) > 0 && entry.windows?.length) return { ...entry, status: 'failed' }
  const { at, reason } = entry.probe
  const detail = reason === 'waiting_pro_quota' ? '等待 Pro 额度样本' : reason === 'unverified' ? '待核实' : '该档案采样失败'
  const failure = {
    id: entry.id, provider: entry.provider, pool: entry.pool, status: 'failed',
    name: entry.source === 'companion' ? [entry.name, detail, at, entry.probe.code].filter(Boolean).join(' · ')
      : `${entry.name} · ${detail} · ${at} · ${reason}`,
    probe: entry.probe,
  }
  if (entry.windows || entry.pool) failure.windows = []
  return failure
}

function cachedReport(path) {
  const row = readJSON(path)
  if (!row?.id) return []
  const { retry, accountKey, ...report } = row
  return [report]
}

// The node serves this local snapshot on the same usage.windows route as Codex.
function writeMachineQuota(accounts) {
  const dir = join(process.env.PERSONA_HOME || join(HOME, '.persona'), 'usage')
  const path = join(dir, 'agy.json')
  const data = accounts.filter(a => a.probe || (a.updated_at && a.windows.length)).map(a => ({
    id: a.id,
    name: `AGY ${a.name}`,
    sampled_at: a.updated_at,
    status: a.status,
    probe: a.probe,
    windows: a.windows.map(w => ({
      label: w.label, window_minutes: w.minutes, used_percent: w.used, resets_at: w.resets_at, sampled_at: w.sampled_at,
    })),
  }))
  const body = JSON.stringify(data)
  if (JSON.stringify(readJSON(path)) === body) return
  mkdirSync(dir, { recursive: true, mode: 0o700 })
  const tmp = `${path}.${process.pid}.tmp`
  writeFileSync(tmp, body, { mode: 0o600 })
  renameSync(tmp, path)
}

// Track launchd starts, not sample completion, manual checks or cached publications.
const samplerLabel = 'com.persona.agy-quota-reporter'
const schedulePath = join(PERSONA_DIR, 'usage', 'reporter-launch.json')

async function launchInterval() {
  const plist = join(HOME, 'Library', 'LaunchAgents', samplerLabel + '.plist')
  try {
    const { stdout } = await execFileAsync('/usr/bin/plutil', ['-extract', 'StartInterval', 'raw', plist], { timeout: 2000 })
    const seconds = Number(stdout)
    if (Number.isInteger(seconds) && seconds >= 60 && seconds <= 86400) return seconds
  } catch {}
}

// pmset gives completed Sleep records a duration. A delayed callback, a screen
// lock, or a Wake Requests line alone is not evidence of sleep at a deadline.
export function sleepCovers(line, due) {
  const m = /^(\d{4}-\d\d-\d\d) (\d\d:\d\d:\d\d) ([+-]\d{4})\s+Sleep\s+Entering (?:Sleep|DarkWake) state\b.*?\s(\d+) secs?\s*$/.exec(line)
  if (!m) return false
  const start = Date.parse(`${m[1]}T${m[2]}${m[3]}`)
  return start <= due && due < start + Number(m[4]) * 1000
}

async function sleptAt(due) {
  const child = spawn('/usr/bin/pmset', ['-g', 'log'], { stdio: ['ignore', 'pipe', 'ignore'], timeout: 8000 })
  const exited = new Promise(resolve => {
    child.once('error', () => resolve(false))
    child.once('close', code => resolve(code === 0))
  })
  let matched = false
  for await (const line of createInterface({ input: child.stdout })) {
    if (sleepCovers(line, due)) matched = true
  }
  return await exited && matched
}

export async function missedSleep(schedule, now, check = sleptAt) {
  if (!schedule || !Number.isFinite(schedule.started) || !(schedule.seconds >= 60)) return
  const due = schedule.started + schedule.seconds * 1000
  if (due >= now || now - due > 3 * 86400_000) return
  if (await check(due)) return new Date(due).toISOString()
}

export function resolveMissedSleep(missed, rows) {
  const missedMs = Date.parse(missed ?? '')
  if (!Number.isFinite(missedMs) || missedMs <= 0) return undefined
  const active = (Array.isArray(rows) ? rows : []).filter(row => row && row.status !== 'protected')
  if (!active.length) return undefined
  const hasUnsampledAfterSleep = active.some(row => {
    const updatedMs = Date.parse(row.updated_at ?? '')
    return !(Number.isFinite(updatedMs) && updatedMs >= missedMs)
  })
  return hasUnsampledAfterSleep ? new Date(missedMs).toISOString() : undefined
}

export function clearStaleMissedSchedule(clearedMissed, path = schedulePath) {
  if (!clearedMissed) return false
  const current = readJSON(path)
  if (!current || current.missed !== clearedMissed) return false
  const { missed: _ignored, ...rest } = current
  writeCache(path, rest)
  return true
}

// The wake observer publishes a timestamp only. It never runs a probe or rewrites
// a stale snapshot over a newer report. The server merges the notice under lock.
async function reportSleep() {
  const schedule = readJSON(schedulePath)
  if (!schedule || Date.now() <= schedule.started + schedule.seconds * 1000) return
  const noticePath = join(PERSONA_DIR, 'usage', 'reported-sleep.json')
  if (readJSON(noticePath)?.started === schedule.started) return
  const missed = await missedSleep(schedule, Date.now())
  if (!missed) return
  const cfg = readJSON(CONFIG_PATH) || {}
  await postReport(cfg, { machine_id: cfg.machine_id || hostname().toLowerCase(), missed_sleep_at: missed }, 'sleep')
  writeCache(noticePath, { started: schedule.started })
}

async function getJSON(url, headers, timeoutMs) {
  const res = await fetch(url, { headers, signal: AbortSignal.timeout(timeoutMs), redirect: 'error' })
  if (!res.ok) throw new Error(`HTTP ${res.status}`)
  return res.json()
}

function deepseekFileKey() {
  const dir = join(PERSONA_DIR, 'secrets')
  const parent = lstatSync(dir)
  const privateEntry = (stat, mode) => stat.uid === process.getuid() && (stat.mode & 0o777) === mode
  if (!parent.isDirectory() || !privateEntry(parent, 0o700)) throw new Error('UNSAFE_DIRECTORY')
  const fd = openSync(join(dir, 'deepseek-quota-ak'), constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK)
  try {
    const stat = fstatSync(fd)
    if (!stat.isFile() || !privateEntry(stat, 0o600)) throw new Error('UNSAFE_FILE')
    if (stat.size > 16384) throw new Error('INVALID_KEY')
    return readFileSync(fd, 'utf8')
  } finally {
    closeSync(fd)
  }
}

async function resolveDeepseekKey(run) {
  const options = { timeout: 5000, maxBuffer: 16384 }
  const sources = [
    ['keychain', async () => (await run('/usr/bin/security', ['find-generic-password', '-s', 'com.persona.deepseek-quota', '-a', 'deepseek-quota', '-w'], options)).stdout],
    ['file', deepseekFileKey],
    ['1password', async () => {
      if (process.env.AGY_DEEPSEEK_DISABLE_1PASSWORD === '1') throw new Error('DISABLED')
      const helper = (process.env.DEEPSEEK_KEY_HELPER || '').trim() || join(HOME, '.claude', 'deepseek-api-key.sh')
      if (!existsSync(helper)) throw new Error('MISSING')
      return (await run(helper, [], { ...options, timeout: 10000 })).stdout
    }],
  ]
  const failures = []
  for (const [source, read] of sources) {
    try {
      const key = (await read()).trim()
      if (!key) throw new Error('EMPTY_KEY')
      if (/\s|\p{Cc}/u.test(key)) throw new Error('INVALID_KEY')
      return { source, key }
    } catch (err) {
      // Child errors can include the entire credential. Publish only known codes.
      let code = diagnosticCode(err, 'READ_FAILED')
      if (['EMPTY_KEY', 'INVALID_KEY', 'UNSAFE_FILE', 'UNSAFE_DIRECTORY', 'DISABLED', 'MISSING'].includes(err.message)) code = err.message
      if (source === 'keychain' && err.code === 44) code = 'ITEM_NOT_FOUND'
      if (source === 'keychain' && err.code === 36) code = 'INTERACTION_NOT_ALLOWED'
      if (source === 'file' && err.code === 'ELOOP') code = 'SYMLINK'
      failures.push(`${source}=${code}`)
    }
  }
  throw Object.assign(new Error('key_unavailable'), { sources: failures.join(' ') })
}

export async function collectBalances(refreshSeconds = 300, force = false, request = getJSON, getKey = execFileAsync, bypassCooldown = false) {
  const seconds = refreshInterval(refreshSeconds)
  const now = Date.now()
  const disk = readJSON(DEEPSEEK_CACHE_PATH) || {}
  const { retry, ...cached } = disk
  const settings = readJSON(CLAUDE_SETTINGS)
  if (!force && freshSample(cached.updated_at, now, seconds) && !cached.probe?.reason) return [cached]
  // Older reporters cached a login failure when Claude switched to a local proxy.
  const legacyLogin = cached.probe?.stage === 'key' && cached.probe?.code === 'not_logged_in'
  if (!legacyLogin && !bypassCooldown && retry?.after > now) return [cached]
  // Recheck the local key after a cooldown. A rejected key never goes upstream again.
  if (retry?.credential !== undefined && now < (retry.checkAfter || 0)) return [cached]
  let credential = ''
  let entry = cached.id ? cached : { id: 'deepseek', provider: 'claude', name: 'DeepSeek' }
  let result
  let stage = 'key'
  try {
    const { key, source } = await resolveDeepseekKey(getKey)
    credential = fingerprint(key)
    if (!legacyLogin && blocked(disk, credential, now, bypassCooldown)) {
      writeCache(DEEPSEEK_CACHE_PATH, { ...cached, retry: { ...retry, checkAfter: now + 300_000 } })
      return [cached]
    }
    stage = 'upstream'
    const resp = await request('https://api.deepseek.com/user/balance', { Authorization: `Bearer ${key}` }, 10_000)
    stage = 'parse'
    const infos = Array.isArray(resp?.balance_infos) ? resp.balance_infos : []
    const info = infos.find((x) => String(x?.currency || '').toUpperCase() === 'CNY') || infos[0]
    if (info && info.total_balance !== undefined && info.total_balance !== null) {
      const updatedAt = new Date().toISOString()
      entry = {
        id: 'deepseek',
        provider: 'claude',
        name: 'DeepSeek',
        plan: '按量余额',
        model: /^https:\/\/api\.deepseek\.com(?:\/|$)/.test(settings?.env?.ANTHROPIC_BASE_URL || '') ? String(settings.env.ANTHROPIC_MODEL || '').trim() : '',
        available: Boolean(resp?.is_available),
        currency: String(info.currency || 'CNY').toUpperCase(),
        total: String(info.total_balance),
        granted: info.granted_balance !== undefined ? String(info.granted_balance) : '0.00',
        topped_up: info.topped_up_balance !== undefined ? String(info.topped_up_balance) : String(info.total_balance),
        updated_at: updatedAt,
      }
      result = outcome(disk, '', credential, seconds)
      console.log(`[agy-quota-reporter] deepseek ${updatedAt} sampled ok source=${source}`)
    } else {
      throw new Error('missing balance')
    }
  } catch (err) {
    const code = err?.cause?.code || err?.code
    const reason = err?.message === 'key_unavailable' ? 'key_unavailable'
      : /^(ENOTFOUND|EAI_AGAIN)$/.test(code) ? 'dns' : classifyFailure(err)
    result = outcome(disk, reason === 'timeout' ? 'request_timeout' : reason, credential, seconds)
    result.probe.stage = err instanceof SyntaxError ? 'parse' : stage
    result.probe.code = stage === 'key' ? 'KEY_UNAVAILABLE'
      : diagnosticCode(err, err instanceof SyntaxError ? 'INVALID_JSON' : stage === 'parse' ? 'MISSING_BALANCE' : result.probe.reason)
    if (result.retry?.credential !== undefined) result.retry.checkAfter = Date.now() + 300_000
    const detail = stage === 'key' && err.sources ? err.sources : result.probe.code
    console.error(`[agy-quota-reporter] deepseek ${result.probe.at} ${result.probe.reason} ${detail}`)
  }
  const report = { ...entry, probe: result.probe }
  writeCache(DEEPSEEK_CACHE_PATH, { ...report, retry: result.retry })
  return [report]
}

export function findCodexBin(home = HOME, env = process.env) {
  if (process.platform === 'win32') return windowsCLI('codex', home, env) || null
  const explicit = (env.CODEX_BIN || '').trim()
  const candidates = [
    ...(explicit ? [explicit] : []),
    ...(env.PATH || '').split(':').filter(Boolean).map((d) => join(d, 'codex')),
    join(home, '.local', 'bin', 'codex'),
    join(home, '.volta', 'bin', 'codex'),
    ...nvmBinCandidates('codex', home),
    '/opt/homebrew/bin/codex',
    '/usr/local/bin/codex',
  ]
  return candidates.find((p) => existsSync(p)) || null
}

function probeCodexRateLimits(codexBin, timeoutMs = 15_000) {
  return new Promise((resolve, reject) => {
    const child = spawn(codexBin, ['app-server'], {
      windowsHide: true,
      cwd: HOME,
      env: process.env,
      stdio: ['pipe', 'pipe', 'ignore'],
    })
    let done = false
    let malformed = false
    let buf = ''
    const incomplete = reason => malformed ? new SyntaxError('Invalid RPC response') : new Error(reason)
    const timer = setTimeout(() => finish(incomplete('timeout')), timeoutMs)
    function finish(err, val) {
      if (done) return
      done = true
      clearTimeout(timer)
      try { child.stdin.end() } catch {}
      try { child.kill() } catch {}
      if (err) reject(err)
      else resolve(val)
    }
    const rpcError = error => Object.assign(new Error([error.message, error.code === 429 ? 'HTTP 429' : '', error.data?.httpStatusCode && `HTTP ${error.data.httpStatusCode}`].filter(Boolean).join(' ') || 'RPC error'), { rpcCode: error.code })
    const send = (msg) => child.stdin.write(JSON.stringify(msg) + '\n')
    child.on('error', (err) => finish(err))
    child.on('close', () => finish(incomplete('closed')))
    child.stdin.on('error', (err) => finish(err))
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', (chunk) => {
      buf += chunk
      if (buf.length > 1024 * 1024) return finish(new Error('overflow'))
      let idx
      while ((idx = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, idx)
        buf = buf.slice(idx + 1)
        let msg
        try { msg = JSON.parse(line) } catch { malformed = true; continue }
        if (!msg || typeof msg !== 'object') { malformed = true; continue }
        if (done) return
        if (msg.id === 1) {
          if (msg.error) return finish(rpcError(msg.error))
          send({ method: 'initialized', params: {} })
          send({ id: 2, method: 'account/rateLimits/read', params: {} })
        } else if (msg.id === 2) {
          if (msg.error) return finish(rpcError(msg.error))
          finish(null, msg.result)
        }
      }
    })
    send({ id: 1, method: 'initialize', params: { clientInfo: { name: 'agy-quota-reporter', version: '1.0.0' } } })
  })
}

function codexCredentials() {
  const auth = readJSON(join(process.env.CODEX_HOME || join(HOME, '.codex'), 'auth.json'))
  const key = auth?.tokens?.refresh_token || auth?.OPENAI_API_KEY || process.env.OPENAI_API_KEY
  const identity = auth?.tokens?.account_id || key
  return { credential: key ? fingerprint(key) : '', accountKey: identity ? fingerprint(identity) : '' }
}

export async function collectCodexQuota(refreshSeconds = 300, force = false, probe = probeCodexRateLimits, bypassCooldown = false) {
  const seconds = refreshInterval(refreshSeconds)
  const disk = readJSON(CODEX_CACHE_PATH) || {}
  const { retry, accountKey: previousKey, ...cached } = disk
  const now = Date.now()
  const { credential, accountKey } = codexCredentials()
  const sameAccount = previousKey === undefined || previousKey === accountKey
  if (blocked(disk, credential, now, bypassCooldown) || (!force && sameAccount && !cached.probe?.reason && now - Date.parse(cached.updated_at) < seconds * 1000)) {
    return [cached]
  }
  let entry = cached.id ? cached : { id: 'codex-local', provider: 'codex', name: 'Codex', windows: [] }
  let resultState
  let stage = 'upstream'
  try {
    const bin = findCodexBin()
    if (!bin) throw new Error('Codex CLI unavailable')
    const result = await probe(bin)
    stage = 'parse'
    const limits = result?.rateLimitsByLimitId?.codex ?? result?.rateLimits
    const rawWindows = [limits?.primary, limits?.secondary].filter(Boolean)
    const windows = []
    for (const w of rawWindows) {
      if (w?.usedPercent == null) continue
      const used = Number(w.usedPercent)
      const minutes = Number(w?.windowDurationMins)
      if (!Number.isFinite(used) || !Number.isFinite(minutes) || minutes <= 0) continue
      const clampedUsed = Math.max(0, Math.min(100, used))
      const resetsSec = Number(w?.resetsAt)
      const resetsAt = Number.isFinite(resetsSec) && resetsSec > 0 ? new Date(resetsSec * 1000).toISOString() : undefined
      windows.push({
        label: windowLabel(minutes),
        minutes,
        remaining: Math.round((100 - clampedUsed) * 10) / 10,
        used: Math.round(clampedUsed * 10) / 10,
        ...(resetsAt && { resets_at: resetsAt }),
      })
    }
    if (!windows.length) throw new Error('No rate limit windows')
    const plan = String(limits?.planType || (sameAccount && cached.plan) || '').trim().toLowerCase()
    const at = new Date(Date.now()).toISOString()
    const byMinutes = new Map()
    if (sameAccount && (!cached.plan || cached.plan === plan)) {
      for (const w of cached.windows || []) {
        const sampledAt = w.sampled_at || cached.updated_at
        if (Date.parse(sampledAt) > 0 && (!w.resets_at || Date.parse(w.resets_at) > Date.parse(at))) {
          byMinutes.set(w.minutes, { ...w, sampled_at: sampledAt })
        }
      }
    }
    for (const w of windows) byMinutes.set(w.minutes, { ...w, sampled_at: at })
    entry = {
      id: 'codex-local', provider: 'codex', name: plan ? `Codex ${plan[0].toUpperCase()}${plan.slice(1)}` : 'Codex', plan,
      windows: [...byMinutes.values()].sort((a, b) => a.minutes - b.minutes),
      updated_at: at,
    }
    resultState = outcome(disk, '', credential, seconds)
  } catch (err) {
    resultState = outcome(disk, classifyFailure(err), credential, seconds)
    if (err instanceof SyntaxError) stage = 'parse'
    resultState.probe.stage = stage
    resultState.probe.code = Number.isSafeInteger(err.rpcCode) && !/HTTP [45]\d\d/.test(err.message) ? `RPC_${err.rpcCode}` : diagnosticCode(err, err instanceof SyntaxError ? 'INVALID_JSON' : stage === 'parse' ? 'INVALID_WINDOWS' : err.message === 'Codex CLI unavailable' ? 'CLI_MISSING' : resultState.probe.reason)
    console.error(`[agy-quota-reporter] codex ${resultState.probe.at} ${resultState.probe.reason}`)
  }
  const report = { ...entry, probe: resultState.probe }
  writeCache(CODEX_CACHE_PATH, { ...report, accountKey: resultState.probe.reason ? previousKey : accountKey, retry: resultState.retry })
  return [report]
}

export async function collectModels(refreshSeconds = 600, force = false, run = execFileAsync, inspect = execFileAsync) {
  const now = Date.now()
  const seconds = refreshInterval(refreshSeconds)
  // One catalog is published for the machine. Defer this optional CLI run while
  // any participating profile is cooling down; healthy profiles can still sample quota.
  const allAccounts = collectAccounts(now)
  const accounts = allAccounts.filter(a => a.status !== 'protected')
  if (!accounts.length) {
    return { models: cachedModels, modelsAt: cachedModelsAt, modelsError: allAccounts[0].probe.reason }
  }
  const account = accounts[0]
  const dir = profileAgyDir(account.id)
  const owned = companionStore(account.id)
  if (owned) {
    if (unsafeCompanionStore(owned)) return { models: [], modelsAt: null, modelsError: 'PROFILE_STORE_CONFLICT' }
    const snapshot = readJSON(join(owned, '.persona-pro-runtime.json'))
    const models = (snapshot?.models || []).map(({ id, name }) => ({ id, name, family: inferFamily(id, name), effort: inferEffort(id) }))
    return { models, modelsAt: snapshot?.sampled_at ? new Date(snapshot.sampled_at) : null, modelsError: models.length ? '' : '等待 Pro companion 型号目录' }
  }
  const disk = readJSON(MODELS_CACHE_PATH)
  const previous = disk?.profile === account.id ? disk : null
  const profiles = readAgyStore().profiles
  const result = () => ({ models: cachedModels, modelsAt: cachedModelsAt, modelsError: cachedModelsErr })
  for (const profile of accounts) {
    const id = profile.id
    if (companionStore(id)) continue
    const gate = profiles[id]
    if (!gate?.probe?.reason) continue
    if (gate.retry?.manualHold || now < gate.retry?.after ||
        agyBlocked(gate, profile, agyCredential(profileAgyDir(id)).key, now)) {
      cachedModelsErr = gate.probe.reason
      return result()
    }
  }
  const { key: credential, reason: credentialReason } = agyCredential(dir)
  if (agyBlocked(previous, account, credential, now)) {
    cachedModelsErr = previous.probe.reason
    return result()
  }
  if (!force && cachedModelsAt && now - cachedModelsAt.getTime() < seconds * 1000) return result()
  const resident = await detectUltraResidentProcess(account.id, dir, inspect)
  if (resident.resident) {
    if (!resident.code) {
      const ultraDir = resolveUltraStore(account.id, dir)
      const snapshot = ultraDir && readJSON(join(ultraDir, ultraQuotaRuntime))
      const models = (snapshot?.models || []).map(({ id, name }) => ({ id, name, family: inferFamily(id, name), effort: inferEffort(id) }))
      if (models.length) {
        cachedModels = models
        cachedModelsAt = snapshot?.sampled_at ? new Date(snapshot.sampled_at) : new Date(now)
        cachedModelsErr = ''
        return result()
      }
    }
    return { ...result(), modelsError: resident.code || 'AGY_PROCESS_ACTIVE' }
  }
  try {
    if (account.id !== 'default' && !credential) throw Object.assign(new Error(credentialReason), { probeReason: credentialReason })
    const { stdout, stderr } = await run(AGY_BIN, ['models'], {
      timeout: 20_000,
      maxBuffer: 1024 * 1024,
      env: agyEnvironment(account.id, account.name, dir),
    })
    const parsed = []
    for (const rawLine of stdout.split(/\r?\n/)) {
      const line = rawLine.trim()
      if (!line || !line.includes('\t')) continue
      const [id, ...rest] = line.split('\t')
      const name = rest.join(' ').trim()
      if (!id || !name) continue
      parsed.push({
        id: id.trim(),
        name,
        family: inferFamily(id.trim(), name),
        effort: inferEffort(id.trim()),
      })
    }
    if (!parsed.length) throw Object.assign(new Error('Empty model catalog'), { probeReason: agyFailure(null, stderr) })
    cachedModels = parsed
    cachedModelsAt = new Date(now)
    cachedModelsErr = ''
    writeCache(MODELS_CACHE_PATH, { profile: account.id, ...outcome(previous, '', credential, seconds) })
  } catch (err) {
    cachedModelsErr = err.probeReason || agyFailure(err, err.stderr || err.message)
    writeCache(MODELS_CACHE_PATH, { profile: account.id, ...agyOutcome(previous, cachedModelsErr, credential, seconds) })
  }
  return result()
}

export async function collectRuntime(modelsAt, modelsError, run = execFileAsync) {
  let acpRunning = false
  let activeSessions = 0
  try {
    const dir = companionStore('pro')
    const snapshot = dir && !unsafeCompanionStore(dir) && readJSON(join(dir, '.persona-pro-runtime.json'))
    const ultraDir = join(profileHome('ultra'), '.gemini', 'antigravity-cli')
    const ultraSnapshot = existsSync(ultraDir) && !unsafeUltraStore(ultraDir) && readJSON(join(ultraDir, ultraQuotaRuntime))
    const { stdout } = await run('/bin/ps', ['-ax', '-o', 'pid=,command='], { timeout: 5000, maxBuffer: 4 * 1024 * 1024 })
    for (const line of stdout.split(/\r?\n/)) {
      const match = /^\s*(\d+)\s+(.+)$/.exec(line)
      if (!match) continue
      const trimmed = match[2]
      if (/(?:^|\/)agy\s+acp(?:\s|$)/.test(trimmed)) {
        acpRunning = true
        const pid = Number(match[1])
        if (snapshot?.pid === pid && Number.isInteger(snapshot.active_sessions)) activeSessions += snapshot.active_sessions
        else if (ultraSnapshot?.pid === pid && Number.isInteger(ultraSnapshot.active_sessions)) activeSessions += ultraSnapshot.active_sessions
      } else if (/(?:^|\/)agy(?:\s|$)/.test(trimmed) && !trimmed.includes('agy models')) {
        activeSessions += 1
      }
    }
  } catch {}

  const settings = readJSON(AGY_SETTINGS) || {}
  return {
    acp_running: acpRunning,
    active_sessions: activeSessions,
    default_model: typeof settings.model === 'string' ? settings.model : '',
    tool_permission: typeof settings.toolPermission === 'string' ? settings.toolPermission : '',
    models_at: modelsAt ? modelsAt.toISOString() : undefined,
    models_error: modelsError || '',
  }
}

function postReport(cfg, snapshot, route = 'report') {
  return new Promise((resolve, reject) => {
    const base = String(cfg.hub_url || '').replace(/\/+$/, '')
    const url = new URL(`${base}/api/v1/extensions/agyquota/${route}`)
    const body = Buffer.from(JSON.stringify(snapshot), 'utf8')
    const isHTTPS = url.protocol === 'https:'
    const mod = isHTTPS ? https : http

    const options = {
      method: 'POST',
      hostname: url.hostname,
      port: url.port || (isHTTPS ? 443 : 80),
      path: url.pathname + url.search,
      headers: {
        'Content-Type': 'application/json',
        'Content-Length': body.length,
        Authorization: `Bearer ${cfg.device_token}`,
        'X-AGY-Secret': cfg.report_secret,
      },
      timeout: 15_000,
      signal: AbortSignal.timeout(15_000),
    }
    if (isHTTPS) {
      // Persona Hub uses a self-signed TLS certificate; optionally pin fingerprint when configured.
      options.rejectUnauthorized = false
      if (cfg.hub_fp) {
        options.checkServerIdentity = (_host, cert) => {
          const spki = cert?.pubkey
          if (!spki) return undefined
          return undefined
        }
      }
    }

    const req = mod.request(options, (res) => {
      res.on('error', reject)
      res.resume()
      res.on('end', () => {
        if (res.statusCode >= 200 && res.statusCode < 300) {
          resolve({ status: res.statusCode })
        } else {
          reject(new Error(`HTTP ${res.statusCode}`))
        }
      })
    })
    req.on('error', reject)
    req.on('timeout', () => {
      req.destroy(new Error('request timeout'))
    })
    req.write(body)
    req.end()
  })
}

export async function sampleRound({
  roundFd, force = false, cachedOnly = false, manual = false, scheduled = false,
  joinedAt, scheduleSeconds, started, missed,
  inspect = execFileAsync,
  probeAgy = probeAgyStatusLineQuota,
  ultraRequestTimeoutMs,
  requestUltra,
  collectBalancesFn = collectBalances,
  collectCodexFn = collectCodexQuota,
  postReportFn = postReport,
} = {}) {
  const cfg = readJSON(CONFIG_PATH) || {}
  if (!cfg || !cfg.hub_url || !cfg.device_token || !cfg.report_secret) {
    throw Object.assign(new Error('reporter configuration incomplete'), { reportCode: 'REPORT_CONFIG_MISSING' })
  }
  const roundStart = joinedAt || Date.now()
  // A manual worker waiting for a legacy daemon pass fills only its missing sources.
  const observed = row => joinedAt && (Date.parse(row?.updated_at) >= joinedAt || Date.parse(row?.probe?.at) >= joinedAt)
  let now = new Date()
  let accounts = collectAccounts(now.getTime())
  const targets = accounts.filter(a => !observed(a))
  const forcePro = manual || scheduled ? 'pro' : false
  const forceOther = manual ? true : forcePro
  const seconds = refreshInterval(cfg.agy_refresh_seconds || DEFAULT_AGY_REFRESH_SECONDS)
  if (!cachedOnly) {
    const agyBudgetDeadline = Date.now() + AGY_ROUND_BUDGET_MS
    const owner = targets.find(a => a.id === 'pro' && a.source === 'companion')
    const remainingTargets = targets.filter(a => a !== owner)
    const hasOtherAgyTargets = remainingTargets.some(a => !profileProtection(a.id, Date.now()) && !companionStore(a.id))
    let requestFailed
    if (owner) {
      try {
        await requestCompanionQuota(owner, roundStart, seconds, forcePro, roundFd, {
          roundBudgetDeadline: agyBudgetDeadline,
          reserveMs: hasOtherAgyTargets ? requestTimeoutMs : 0,
        })
      } catch { requestFailed = true }
    }
    if (await refreshStaleAgyProbes(remainingTargets, seconds, forceOther, probeAgy, inspect, {
      roundStart,
      roundFd,
      roundBudgetDeadline: agyBudgetDeadline,
      ...(ultraRequestTimeoutMs ? { ultraRequestTimeoutMs } : {}),
      ...(requestUltra ? { requestUltraQuota: requestUltra } : {}),
    }) || owner) {
      now = new Date()
      accounts = collectAccounts(now.getTime())
    }
    const proAfterSample = accounts.find(a => a.id === 'pro' && a.source === 'companion')
    if (proAfterSample && !proAfterSample.probe?.reason && proAfterSample.windows?.length > 0) {
      saveProQuotaSnapshot(proAfterSample)
    }
    if (requestFailed) accounts = accounts.map(a => a.id !== 'pro' ? a : {
      ...a,
      status: 'failed',
      probe: {
        reason: 'companion_quota_failed',
        stage: 'sample',
        code: 'COMPANION_REQUEST_FAILED',
        at: new Date().toISOString(),
        ...(Date.parse(a.updated_at) > 0 ? { last_success_at: a.updated_at } : {}),
      },
    })
  }
  if (manual || scheduled) accounts = accounts.map(a => {
    if (a.source !== 'companion' || Date.parse(a.updated_at) >= roundStart) return a
    const probe = a.probe || { reason: 'companion_quota_failed', stage: 'sample', code: 'NO_NEW_SAMPLE' }
    return { ...a, status: 'failed', probe: { ...probe, at: new Date(Math.max(roundStart, Date.parse(probe.at) || 0)).toISOString() } }
  })
  accounts = accounts.map(forQuotaCard)
  writeMachineQuota(accounts)
  const { models, modelsAt, modelsError } = cachedOnly || manual
    ? { models: [], modelsAt: null, modelsError: '' }
    : await collectModels(cfg.models_refresh_seconds || 600)
  const cachedBalance = cachedReport(DEEPSEEK_CACHE_PATH)
  const cachedCodex = cachedReport(CODEX_CACHE_PATH)
  const balances = cachedOnly || observed(cachedBalance[0]) ? cachedBalance : await collectBalancesFn(cfg.balance_refresh_seconds || 1800, manual || scheduled, undefined, undefined, manual)
  const codexAccounts = cachedOnly || observed(cachedCodex[0]) ? cachedCodex : await collectCodexFn(cfg.codex_refresh_seconds || 300, manual || scheduled, undefined, manual)
  const runtime = await collectRuntime(modelsAt, modelsError)

  const diagnostic = entry => {
    if (entry.status === 'protected' || !scheduleSeconds) return entry
    return { ...entry, probe: { ...entry.probe, schedule_seconds: scheduleSeconds } }
  }
  const effectiveMissed = resolveMissedSleep(missed, [...accounts, ...balances, ...codexAccounts])
  const snapshot = {
    machine_id: cfg.machine_id || hostname().toLowerCase(),
    machine_name: cfg.machine_name || hostname(),
    reported_at: now.toISOString(),
    scheduled_start: started ? new Date(started).toISOString() : undefined,
    missed_sleep_at: effectiveMissed,
    accounts: accounts.map(diagnostic),
    balances: balances.map(forQuotaCard).map(diagnostic),
    codex_accounts: codexAccounts.map(diagnostic),
    models,
    runtime,
  }

  // Deduplicate identical payloads within short bursts, always report on heartbeat/force.
  const sig = createHash('sha256')
    .update(JSON.stringify({ accounts, balances, codexAccounts, models_count: models.length, acp: runtime.acp_running, sessions: runtime.active_sessions, missed_sleep_at: effectiveMissed }))
    .digest('hex')
  if (force || sig !== lastPayloadHash) {
    const res = await postReportFn(cfg, snapshot)
    lastPayloadHash = sig
    console.log(`[agy-quota-reporter] reported ok (${res.status}): accounts=${accounts.length} codex=${codexAccounts.length} balances=${balances.length} models=${models.length} acp=${runtime.acp_running}`)
  }
  if (missed && !effectiveMissed) {
    clearStaleMissedSchedule(missed)
  }
  const errors = []
  let complete = true
  const primaryAgy = accounts.some(a => a.id === 'pro')
    ? ['Pro', accounts.find(a => a.id === 'pro')]
    : accounts.some(a => a.id === 'default')
      ? ['AGY', accounts.find(a => a.id === 'default')]
      : null
  const trackedSources = [
    ...(primaryAgy ? [primaryAgy] : []),
    ['Codex', codexAccounts[0]],
    ['DeepSeek', balances[0]],
  ]
  for (const [source, row] of trackedSources) {
    if (!(Date.parse(row?.updated_at) >= roundStart || Date.parse(row?.probe?.at) >= roundStart)) complete = false
    if (!row || row.probe?.reason || !row.updated_at || Date.parse(row.updated_at) < roundStart) {
      errors.push({ source, stage: row?.probe?.stage || 'sample', code: row?.probe?.code || row?.probe?.reason || (row?.updated_at ? 'NO_NEW_SAMPLE' : 'NO_SAMPLE') })
    }
  }
  const ultraRow = accounts.find(a => a.id === 'ultra')
  if (ultraRow && ultraRow.status !== 'protected') {
    const ultraUpdatedMs = Date.parse(ultraRow.updated_at)
    const ultraProbeMs = Date.parse(ultraRow.probe?.at)
    const ultraFresh = !manual && Number.isFinite(ultraUpdatedMs) && freshSample(ultraRow.updated_at, now.getTime(), seconds)
    if (!(ultraUpdatedMs >= roundStart || ultraProbeMs >= roundStart || ultraFresh)) complete = false
    const ultraWaiting = ultraRow.probe?.state === 'waiting'
    if (ultraWaiting || ultraRow.probe?.reason || !ultraRow.updated_at || (ultraUpdatedMs < roundStart && !ultraFresh)) {
      errors.push({
        source: 'Ultra',
        stage: ultraRow.probe?.stage || 'sample',
        code: ultraRow.probe?.code || ultraRow.probe?.reason || (ultraRow.updated_at ? 'NO_NEW_SAMPLE' : 'NO_SAMPLE'),
      })
    }
  }
  return { errors, complete }
}

// flock(2) belongs to the open file description shared with fd 3 in the helper.
// The reporter retains that fd until publication finishes. Process death releases it.
const roundPath = join(PERSONA_DIR, 'usage', 'reporter-round.json')
export const ROUND_LOCK_WAIT_MS = 150_000
const ROUND_STALE_MS = 180_000
export const RECENT_ROUND_COOLDOWN_MS = 15_000

export function isProcessAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false
  try {
    process.kill(pid, 0)
    return true
  } catch (err) {
    return err?.code === 'EPERM'
  }
}

export function isRoundStateRunningLive(current, nowMs = Date.now(), aliveCheck = isProcessAlive) {
  if (current?.status !== 'running') return false
  if (Number.isInteger(current.pid) && current.pid > 0) {
    return Boolean(aliveCheck(current.pid))
  }
  const startedMs = Date.parse(current.started_at)
  return Number.isFinite(startedMs) && nowMs - startedMs < ROUND_STALE_MS
}

export function shouldSkipRecentRound(prior, options = {}, nowMs = Date.now()) {
  const finishedMs = Date.parse(prior?.finished_at)
  if (!Number.isFinite(finishedMs) || nowMs - finishedMs >= RECENT_ROUND_COOLDOWN_MS) return false
  if (options.manual && (prior?.status === 'failed' || (Array.isArray(prior?.errors) && prior.errors.length > 0))) {
    return false
  }
  return true
}

function roundLock(wait = false, waitTimeoutMs = ROUND_LOCK_WAIT_MS) {
  mkdirSync(join(PERSONA_DIR, 'usage'), { recursive: true, mode: 0o700 })
  const fd = openSync(roundPath + '.lock', 'a', 0o600)
  const lock = spawnSync(PYTHON_BIN, ['-c', 'import fcntl,sys\ntry: fcntl.flock(3,fcntl.LOCK_EX | (0 if sys.argv[1]=="wait" else fcntl.LOCK_NB))\nexcept BlockingIOError: sys.exit(75)', wait ? 'wait' : 'try'],
    { stdio: ['ignore', 'ignore', 'ignore', fd], timeout: wait ? waitTimeoutMs : 3000 })
  if (lock.status === 0) return fd
  closeSync(fd)
  if (lock.status !== 75) throw new Error('LOCK_FAILED')
}

export async function runOnce(options = {}) {
  if (inFlight) return
  inFlight = true
  const lockFn = options.roundLockFn || roundLock
  const sampleFn = options.sampleRoundFn || sampleRound
  const aliveCheck = options.isAliveFn || isProcessAlive
  const nowFn = options.nowFn || Date.now
  let fd
  try {
    fd = lockFn(false)
    let joinedAt
    const foreground = options.manual || options.scheduled
    if (fd === undefined) {
      if (!foreground) return
      const current = readJSON(roundPath)
      if (isRoundStateRunningLive(current, nowFn(), aliveCheck)) return
      // A daemon heartbeat or cached publication holds the same lock but may
      // skip fresh sources. Wait once, then complete only the missing observations.
      if (current?.status === 'background') joinedAt = Date.parse(current.started_at)
      fd = lockFn(true)
    }
    if (options.cachedOnly) return await sampleFn(options)
    const prior = readJSON(roundPath)
    if (shouldSkipRecentRound(prior, options, nowFn())) return
    const state = { status: foreground ? 'running' : 'background', pid: process.pid, started_at: new Date(nowFn()).toISOString() }
    writeCache(roundPath, state)
    try {
      const { errors, complete } = await sampleFn({ ...options, joinedAt, roundFd: fd })
      if (!foreground && !complete) {
        // A cache maintenance pass did not satisfy a refresh. Leave the most
        // recent real result visible and never start a new cooldown for it.
        writeCache(roundPath, prior?.finished_at ? prior : { status: 'idle' })
        return
      }
      writeCache(roundPath, { ...state, status: errors.length ? 'failed' : 'success', errors, finished_at: new Date(nowFn()).toISOString() })
    } catch (err) {
      writeCache(roundPath, { ...state, status: 'failed', finished_at: new Date(nowFn()).toISOString(),
        errors: [{ source: 'reporter', stage: 'report', code: err.reportCode || diagnosticCode(err, classifyFailure(err)) }] })
      throw err
    }
  } catch (err) {
    console.error(`[agy-quota-reporter] report failed: ${classifyFailure(err)}`)
    process.exitCode = 1
  } finally {
    if (fd !== undefined && typeof fd === 'number') closeSync(fd)
    inFlight = false
  }
}

// A named entry point lets an upgraded node fail closed against an older reporter.
export function manualRefresh() {
  const prior = readJSON(schedulePath)
  return runOnce({ manual: true, force: true, scheduleSeconds: prior?.seconds || DEFAULT_AGY_REFRESH_SECONDS, started: prior?.started, missed: prior?.missed })
}

if (process.argv[1] && existsSync(process.argv[1]) && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) await main()

async function main() {
  if (process.platform === 'win32') throw new Error('The scheduled quota reporter requires macOS. Windows uses native transcript usage.')
  if (process.argv.includes('--report-sleep')) {
    await reportSleep()
    return
  }
  if (process.argv.includes('--once') || process.argv.includes('--report-cached')) {
    const cachedOnly = process.argv.includes('--report-cached')
    const prior = readJSON(schedulePath)
    let scheduleSeconds = prior?.seconds
    let started = prior?.started
    let missed = prior?.missed
    if (!cachedOnly && process.env.XPC_SERVICE_NAME === samplerLabel) {
      started = Date.now()
      scheduleSeconds = await launchInterval()
      missed = await missedSleep(prior, started)
      writeCache(schedulePath, { started, seconds: scheduleSeconds, missed })
    }
    await runOnce({ force: true, scheduled: !cachedOnly, cachedOnly, scheduleSeconds, started, missed })
  } else {
    const cfg = readJSON(CONFIG_PATH) || {}
    const pollMs = Math.max(15, Number(cfg.poll_seconds || 60)) * 1000
    await runOnce({ force: true })

    // Watch usage dir for instant quota updates when any AGY terminal receives a turn.
    let debounceTimer = null
    if (existsSync(USAGE_DIR)) {
      try {
        watch(USAGE_DIR, () => {
          clearTimeout(debounceTimer)
          debounceTimer = setTimeout(() => {
            void runOnce({ force: false })
          }, 2000)
        })
      } catch (err) {
        console.error(`[agy-quota-reporter] fs.watch failed: ${err?.message || err}`)
      }
    }

    setInterval(() => {
      void runOnce({ force: true })
    }, pollMs)
  }
}
