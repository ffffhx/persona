import { daemonBinary, mcpServers } from './compat.js'
import { contextWrapped, wirePackageName } from '../../runtime-sdk/lib/compat.js'
// Antigravity (agy) runtime for Persona (docs/integrations/runtimes.md).
import { spawnSync } from 'node:child_process'
import { existsSync, lstatSync, mkdirSync, readdirSync, realpathSync, readFileSync, statSync } from 'node:fs'
import { randomUUID } from 'node:crypto'
import { watchQuotaRequests, watchUltraQuotaRequests, writeRuntimeSnapshot } from './pro-quota.js'
import { proSessions, recoveryError, uncertain } from './pro-sessions.js'
import { homedir } from 'node:os'
import { basename, dirname, join, normalize, resolve } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { createRuntime, installCurrent, interactionId, page, RpcError, snippet, summaryOf, verifyPackage } from '../../runtime-sdk/index.js'
import { isAssistantDir } from '../../runtime-sdk/lib/identity.js'
import { AgyAcpClient } from './acp.js'
import { discoverModels, mapModels } from './models.js'
import { nativeErrorStep } from './errors.js'
import {
  agyModeToPersona,
  cleanUserText,
  currentRetry,
  findStepImage,
  LABEL,
  mapToolCall,
  mapToolInput,
  mapToolName,
  nativeWorking,
  personaModeToAgy,
  PREFIX,
  readStepImage,
  readTranscript,
  RUNTIME,
  stepsToItems,
  transcriptStatus,
  workspacePathOf,
} from './map.js'

// agy acp's answer to a model it does not offer, and agy models' answer while the CLI is signed out (#10368).
const UNKNOWN_MODEL = /\bunknown model\b|\bmodel_not_found\b/i
const SIGNED_OUT = /\b(?:sign(?:ed)?|log(?:ged)?)[ -]?in\b/i

export const AGY_TPS_MIN_GEN_MS = 1_500
export const AGY_TPS_THINKING_MIN_GEN_MS = 6_000
const AGY_TPS_MAX_GEN_MS = 3_600_000
const AGY_TPS_MAX_VALUE = 10_000

/**
 * Align AGY's combined PLANNER_RESPONSE.output_tokens (which includes hidden thinking tokens, thought summaries,
 * visible text, and tool call JSON; audited transcripts expose no separate thought_tokens field) with the observed
 * ACP streaming window (firstOutputAt -> lastOutputAt, including agent_thought_chunk).
 *
 * Hidden thinking before firstOutputAt elapses inside ttft_ms (producing measured TPS ~= R + H/T), so short bursts
 * inflate P50 (~196.9 -> ~144.6 tok/s on historical samples). Accept a step for TPS only when either:
 *  - streaming dominates TTFT (genMs >= 1500ms and genMs >= 2 * ttftMs), preserving fast non-thinking streams while
 *    filtering silent-thinking + short-visible-tail bursts; or
 *  - ACP streamed thinking chunks (st.hasThought) across a long enough window (genMs >= 6000ms and 2 * genMs >= ttftMs)
 *    so the denominator covers thinking and pre-first-chunk hidden token bias H/(R*T) stays bounded.
 */
export function computeAgyStepTps(st, ps) {
  const outTokens = Number(ps?.output_tokens)
  const genMs = Number(st?.lastOutputAt) - Number(st?.firstOutputAt)
  const ttftMs = Number(st?.ttftMs)
  if (!Number.isFinite(outTokens) || outTokens <= 0) return null
  if (!Number.isFinite(genMs) || !Number.isFinite(ttftMs) || ttftMs <= 0) return null
  if (genMs < AGY_TPS_MIN_GEN_MS || genMs > AGY_TPS_MAX_GEN_MS) return null
  const streamingDominatesTtft = genMs >= ttftMs * 2
  const alignedThinkingStream = Boolean(st?.hasThought) && genMs >= AGY_TPS_THINKING_MIN_GEN_MS && genMs * 2 >= ttftMs
  if (!streamingDominatesTtft && !alignedThinkingStream) return null
  const tps = Math.round((outTokens / (genMs / 1000)) * 100) / 100
  if (!Number.isFinite(tps) || tps <= 0 || tps > AGY_TPS_MAX_VALUE) return null
  return { outputTokens: Math.trunc(outTokens), genMs, tps }
}

const checkProfileLock = `
import fcntl, os, sys
try:
    directory = os.open(sys.argv[1], os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
except FileNotFoundError:
    sys.exit(0)
try:
    fd = os.open('.persona-agy.lock', os.O_RDONLY | os.O_NOFOLLOW, dir_fd=directory)
except FileNotFoundError:
    os.close(directory)
    sys.exit(0)
try:
    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    fcntl.flock(fd, fcntl.LOCK_UN)
    sys.exit(0)
except BlockingIOError:
    sys.exit(73)
finally:
    os.close(fd)
    os.close(directory)
`

// Resolve existing path components, including a symlinked parent of a not-yet-created CLI directory.
function physicalPath(path) {
  path = resolve(path)
  try {
    return realpathSync.native(path)
  } catch (err) {
    if (err.code !== 'ENOENT' || dirname(path) === path) throw err
    if (lstatSync(path, { throwIfNoEntry: false })?.isSymbolicLink()) throw new Error('Dangling Antigravity CLI directory symlink')
    return join(physicalPath(dirname(path)), basename(path))
  }
}

// Walk existing ancestors by filesystem identity, including the parent of an uncreated path.
function inConfigTree(path, root) {
  const identity = statSync(root, { bigint: true, throwIfNoEntry: false })
  const physicalRoot = physicalPath(root)
  for (let dir = resolve(path); ; dir = dirname(dir)) {
    if (dir === root || dir === physicalRoot) return true
    if (identity) {
      const entry = statSync(dir, { bigint: true, throwIfNoEntry: false })
      if (entry && entry.dev === identity.dev && entry.ino === identity.ino) return true
    } else if (basename(dir).toLowerCase() === basename(root).toLowerCase() &&
        physicalPath(dirname(dir)) === dirname(physicalRoot)) {
      // A missing reserved directory has no inode yet.
      return true
    }
    if (dir === dirname(dir)) return false
  }
}

// Resolve the standard (non-Herdr) Antigravity CLI config directory from env overrides or ~/.gemini/antigravity-cli.
export function resolveStandardAgyDir(home = homedir(), env = process.env) {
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

// Profiles share the runtime socket and updates. Each owns its ACP process, model catalog and transcripts.
// When Herdr's multi-profile directory (~/.config/herdr-app/data/antigravity-profiles) is absent and a standard
// Antigravity CLI directory (ANTIGRAVITY_HOME / ANTIGRAVITY_CLI_HOME / ANTIGRAVITY_CLI_CONFIG_DIR / ~/.gemini/antigravity-cli)
// is present, fall back automatically to single-profile standard mode so official AGY CLI users work out of the box.
export function createAgyRuntime(options = {}) {
  const home = options.home || homedir()
  const envSource = options.env || (options.home ? {} : process.env)
  const herdrHome = options.herdrHome
    || (!options.home && envSource.HERDR_APP_HOME)
    || join(envSource.XDG_CONFIG_HOME || (process.platform === 'win32' && envSource.APPDATA) || join(home, '.config'), 'herdr-app')
  const root = join(herdrHome, 'data', 'antigravity-profiles')
  const log = options.log || ((m) => console.error(m))
  const legacyDir = join(home, '.gemini', 'antigravity-cli')
  const hasHerdrProfiles = existsSync(root)
  const explicitStandardEnv = Boolean(
    (envSource.ANTIGRAVITY_CLI_CONFIG_DIR || '').trim()
    || (envSource.ANTIGRAVITY_CLI_HOME || '').trim()
    || (envSource.ANTIGRAVITY_HOME || '').trim(),
  )
  const standardDir = resolveStandardAgyDir(home, envSource)
  // The multi-profile owner uses POSIX flock and process groups. On Windows
  // use the standard CLI profile and never launch the Unix owner wrapper.
  const standardMode = process.platform === 'win32' || options.mode === 'standard'
    || (!options.agyDir && !hasHerdrProfiles && (explicitStandardEnv || existsSync(standardDir)))

  const profiles = new Map()
  const launchers = standardMode
    ? [{
        name: 'agy', agent: RUNTIME, assistant: true, agy_profile_protocol: 1, models: [],
        env: { HOME: normalize(home) },
      }]
    : ['agy', 'agy-pro', 'agy-ultra'].map((name) => ({
        name, agent: RUNTIME, assistant: true, agy_profile_protocol: 1, models: [],
        env: { HOME: join(root, name === 'agy-ultra' ? 'ultra' : 'pro', 'home') },
      }))
  const [alias, pro, ultra] = launchers
  function selected(params) {
    if (standardMode) {
      const def = alias
      const profileHome = params.env?.HOME ?? def.env.HOME
      if (typeof profileHome !== 'string') throw new RpcError('Missing Antigravity profile HOME', 'invalid_params')
      const resolvedHome = normalize(profileHome)
      if (params.launcher === 'agy' && resolvedHome !== def.env.HOME) {
        throw new RpcError('Antigravity launcher HOME conflicts with its profile', 'invalid_params')
      }
      const profile = profiles.get(resolvedHome)
      if (!profile) throw new RpcError('Unknown Antigravity profile HOME', 'invalid_params')
      return profile.driver
    }
    const def = launchers.find((l) => l.name === (params.launcher || 'agy'))
    const profileHome = params.env?.HOME ?? def?.env.HOME
    if (typeof profileHome !== 'string') throw new RpcError('Missing Antigravity profile HOME', 'invalid_params')
    const profileRoot = normalize(profileHome)
    if (def && profileRoot !== def.env.HOME) throw new RpcError('Antigravity launcher HOME conflicts with its profile', 'invalid_params')
    const profile = profiles.get(profileRoot)
    if (!profile) throw new RpcError('Unknown Antigravity profile HOME', 'invalid_params')
    return profile.driver
  }
  // Before profiles, bare IDs belonged to the host store. The first profile release also
  // issued them for Pro. Ultra always issued scoped IDs, but its evidence still vetoes a collision.
  const historicalPro = new Set() // prefer the old ID in inventory once a client has resumed through it
  function bareOwner(raw) {
    if (standardMode) return profiles.get(alias.env.HOME)
    const proStore = profiles.get(pro.env.HOME)
    const hostHas = legacy.hasSession(raw)
    const proHas = proStore.hasSession(raw)
    if (hostHas === proHas || proStore.isNew(raw) || profiles.get(ultra.env.HOME).hasSession(raw)) return undefined
    if (hostHas) return legacy
    return proStore
  }
  function session(id) {
    if (standardMode) {
      const match = /^agy-([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/i.exec(id)
      if (!match) throw new RpcError('Invalid Antigravity session ID', 'not_found')
      return profiles.get(alias.env.HOME).driver
    }
    const match = /^agy-(?:(pro|ultra)-)?([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/i.exec(id)
    if (!match) throw new RpcError('Invalid Antigravity session ID', 'not_found')
    const [, profile, raw] = match
    const owner = profile ? profiles.get((profile === 'pro' ? pro : ultra).env.HOME) : bareOwner(raw)
    if (!owner) throw new RpcError('Cannot establish a unique original Antigravity session owner', 'not_found')
    if (!profile && owner !== legacy && !historicalPro.has(raw)) {
      historicalPro.add(raw)
      rt.sessionsChanged(0)
    }
    return owner.driver
  }
  const driver = {
    async listSessions() {
      if (standardMode) {
        return profiles.get(alias.env.HOME).driver.listSessions()
      }
      const proStore = profiles.get(pro.env.HOME)
      const [hostRows, proRows, ultraRows] = await Promise.all(
        [legacy, proStore, profiles.get(ultra.env.HOME)].map((p) => p.driver.listSessions()))
      const rows = [...ultraRows]
      const ownsBare = (store, raw) => {
        try { return bareOwner(raw) === store } catch { return false }
      }
      for (const row of proRows) {
        const raw = row.session_id.slice('agy-pro-'.length)
        if (historicalPro.has(raw) && ownsBare(proStore, raw)) rows.push({ ...row, session_id: PREFIX + raw })
        else rows.push(row)
      }
      for (const row of hostRows) {
        if (ownsBare(legacy, row.session_id.slice(PREFIX.length))) rows.push(row)
      }
      return rows
    },
    start(p) {
      if (p.resume) throw new RpcError('Use the original Antigravity session ID to continue', 'invalid_params')
      return selected(p).start(p)
    },
    models: (p) => selected(p).models(p),
    check: (p) => selected(p).check(p),
    cursor: (id) => session(id).cursor(id),
    watchChanged(id, watching, options) {
      if (watching) return session(id).watchChanged(id, true, options)
      // Ownership can change while watched. Release the timer in its original driver.
      const stores = standardMode ? [...profiles.values()] : [legacy, ...profiles.values()]
      for (const store of stores) store.driver.watchChanged(id, false, options)
    },
  }
  for (const method of ['items', 'item', 'image', 'send', 'interrupt', 'rename', 'close', 'modes', 'rewind']) {
    driver[method] = (p) => session(p.session_id)[method](p)
  }

  const update = options.update?.store && typeof options.update.name === 'string' && typeof options.update.hash === 'string'
    ? { ...options.update, name: wirePackageName(options.update.name) }
    : undefined
  const idleCheckMs = options.idleCheckMs ?? 5000
  let want = ''
  const bad = new Set()
  let installing = false
  let exiting = false
  let idleTimer
  let stopped = false
  let catalogTimer
  const rt = createRuntime(driver, {
    runtime: RUNTIME,
    name: LABEL,
    agent: RUNTIME,
    version: '0.2.0',
    requires: ['agy_profiles_v1'],
    onHub(online) {
      if (online && rt.nodeHas('agy_profiles_v1')) void selected({}).models().catch((err) => log(`agy model discovery error: ${err.message}`))
    },
    launcher: 'agy',
    modelSwitch: true,
    launchers,
    assistant: true,
    socketPath: options.socketPath,
    log,
    ...(update ? { package: { name: update.name, hash: update.hash }, onUpdate: (offer) => void takeUpdate(offer) } : {}),
    retryMs: options.retryMs,
  })
  let legacy
  if (standardMode) {
    const profileHome = alias.env.HOME
    const path = physicalPath(standardDir)
    const env = { HOME: profileHome, ANTIGRAVITY_CLI_CONFIG_DIR: path, ANTIGRAVITY_CLI_HOME: path }
    const profile = createProfile(options, rt, 'agy', env, PREFIX, (catalog) => {
      Object.assign(alias, catalog)
      rt.launchersChanged(launchers)
    }, () => { if (want) void maybeExit() }, (id) => session(id) === profile.driver)
    profiles.set(profileHome, profile)
  } else {
    for (const def of [pro, ultra]) {
      const profileHome = def.env.HOME
      const agyDir = (def === pro && options.agyDir) || join(profileHome, '.gemini', 'antigravity-cli')
      const path = physicalPath(agyDir)
      const hostConfig = dirname(legacyDir)
      if (inConfigTree(agyDir, hostConfig) || inConfigTree(path, hostConfig) || inConfigTree(path, legacyDir)) {
        throw new Error('Antigravity profile cannot use the legacy host CLI directory')
      }
      if (def === pro && (inConfigTree(path, ultra.env.HOME) ||
          inConfigTree(path, join(ultra.env.HOME, '.gemini', 'antigravity-cli')))) {
        throw new Error('Antigravity profiles must use distinct CLI directories')
      }
      const env = { HOME: profileHome, ANTIGRAVITY_CLI_CONFIG_DIR: path, AGY_CLI_FORCE_FILE_TOKEN_STORAGE: '1' }
      const profile = createProfile(options, rt, def.name, env, def.name + '-', (catalog) => {
        Object.assign(def, catalog)
        if (def === pro) Object.assign(alias, catalog)
        rt.launchersChanged(launchers)
      }, () => { if (want) void maybeExit() }, (id) => session(id) === profile.driver)
      if (def === pro && profile.sharedPro) {
        pro.agy_shared_sessions = true
        alias.agy_shared_sessions = true
      }
      profiles.set(profileHome, profile)
    }

    // Legacy IDs can resume only in the original store. This driver is never offered for starts or probes.
    legacy = createProfile(options, rt, 'agy', { HOME: home, ANTIGRAVITY_CLI_CONFIG_DIR: legacyDir },
      PREFIX, () => {}, () => { if (want) void maybeExit() })
  }

  function idle() {
    return (!legacy || legacy.idle()) && [...profiles.values()].every((p) => p.idle())
  }
  function stop() {
    stopped = true
    clearInterval(idleTimer)
    clearInterval(catalogTimer)
    rt.stop()
    const stores = legacy ? [legacy, ...profiles.values()] : [...profiles.values()]
    return Promise.all(stores.map((p) => p.stop()))
  }
  async function maybeExit() {
    if (!want || !update?.exit || stopped || exiting || !idle()) return
    exiting = true
    const target = want
    clearInterval(idleTimer)
    await stop()
    update.exit(target)
  }

  async function takeUpdate(offer) {
    if (!update || installing || stopped || exiting || offer?.name !== update.name ||
        offer.hash === update.hash || offer.hash === want || bad.has(offer.hash)) return
    installing = true
    try {
      const { hash, files } = verifyPackage(await rt.fetchPackage(update.name), update.name)
      if (stopped || exiting || hash === update.hash || bad.has(hash)) return
      installCurrent(update.store, hash, files)
      log(`installed ${update.name} ${hash.slice(0, 12)} from the node (running ${update.hash.slice(0, 12)})`)
      if (!update.exit) return
      want = hash
      clearInterval(idleTimer)
      idleTimer = setInterval(() => { void maybeExit() }, idleCheckMs)
      idleTimer.unref?.()
      await maybeExit()
    } catch (err) {
      bad.add(offer.hash)
      log(`${update.name} update to ${String(offer?.hash || '').slice(0, 12)} failed: ${err.message}`)
    } finally {
      installing = false
    }
  }

  return {
    start() {
      const refresh = () => selected({}).models({ refresh: true }).catch((err) => log(`agy model discovery error: ${err.message}`))
      catalogTimer = setInterval(() => { if (rt.nodeHas('agy_profiles_v1')) void refresh() }, 300_000)
      catalogTimer.unref?.()
      return rt.start()
    },
    stop,
    idle,
  }
}

function createProfile(options, rt, launcher, env, prefix, publishCatalog, onIdle, sessionOwner) {
  const agyDir = env.ANTIGRAVITY_CLI_CONFIG_DIR
  const toPersonaId = (rawId) => prefix + rawId
  const toAgyId = (pid) => pid.startsWith(prefix) ? pid.slice(prefix.length) : pid.slice(PREFIX.length)
  const home = options.home || homedir()
  const profile = launcher === 'agy' ? 'default' : launcher.slice(4)
  const personadBin = daemonBinary(home, options)
  const agyBin = options.agyBin || options.env?.AGY_BIN || process.env.AGY_BIN ||
    join(home, '.local', 'bin', process.platform === 'win32' ? 'agy.exe' : 'agy')
  const log = options.log || ((m) => console.error(m))
  const listDays = options.listDays ?? 14
  const maxSessions = options.maxSessions ?? 80

  const activeTurns = new Map() // personaId -> { streamingText, startedAt }
  // Retain the last observed key after ACP progress so polling a lagging export cannot
  // resurrect the same retry. The map is bounded by the watched sessions.
  const retries = new Map()
  function clearRetry(pid) {
    const prev = retries.get(pid)
    if (prev?.live) {
      rt.live(pid, null)
      prev.live = null
    }
  }
  function updateRetry(pid, steps, working) {
    const turn = promptTurns.get(pid)
    const address = turn?.address || pid
    if (!rt.watching(address)) return
    const next = working && !turn?.settled && currentRetry(steps, turn?.exportedBaseMax)
    if (!next) {
      clearRetry(address)
      if (!working) retries.delete(address)
      return
    }
    const prev = retries.get(address)
    if (prev?.key === next.key) return
    const at = new Date().toISOString()
    const live = { ...next.live, at, retry_since: prev?.live?.retry_since || at, turn_id: turn?.startedIso }
    retries.set(address, { key: next.key, live })
    rt.live(address, live)
  }
  const promptTurns = new Map() // the prompt executing, before any queued successor
  const unexportedTurns = new Map() // agyId -> { baseMaxIndex, seq, steps } settled turns awaiting native transcript export
  const pendingTpsTurns = new Map() // agyId -> { pid, baseMax, steps, at } settled turns awaiting transcript output_tokens
  const sentMsgIds = new Map() // `${agyId}:${stepIndex}` -> { text, clientMsgId }
  let nextTurnSeq = 1
  const createdAt = new Map() // owned sessions remain discoverable before their first transcript export
  const completedTurns = new Set() // owned ACP turns that ended before a native transcript was available
  const sessionTitles = new Map() // agyId -> title
  const sessionCwds = new Map() // agyId -> cwd
  const sessionModels = new Map() // agyId -> modelId
  const sessionModes = new Map() // agyId -> { mode, effort }
  const archived = new Set() // agyId
  const lastPushedSeq = new Map() // personaId -> number
  const lastPushedHistory = new Map()
  const watchedPolls = new Map()
  const rewinding = new Set()
  const nativeCuts = new Map()
  const cutChecks = new Map()
  const nativeTails = new Map()
  const promptFailures = new Map()
  const assistants = new Set() // personaId
  const checkTurns = new Map() // availability probes collect text without appearing in user conversations
  const permissionAsks = new Map() // agyId -> Set of AbortControllers, one per permission card still on the phone
  const cancelling = new Set() // agyId: interrupted, its turn has not ended yet

  const ultraHome = join(home, '.config/herdr-app/data/antigravity-profiles/ultra/home')
  const proHome = join(home, '.config/herdr-app/data/antigravity-profiles/pro/home')
  const proDir = (options.agyDir && physicalPath(options.agyDir)) || join(proHome, '.gemini', 'antigravity-cli')
  const isUltra = launcher === 'agy-ultra'
  let storeIdentity
  function checkDirectory() {
    const stat = statSync(agyDir, { bigint: true })
    if (physicalPath(agyDir) !== agyDir || inConfigTree(agyDir, ultraHome) ||
        inConfigTree(agyDir, join(ultraHome, '.gemini', 'antigravity-cli')) ||
        (storeIdentity && (stat.dev !== storeIdentity.dev || stat.ino !== storeIdentity.ino))) {
      throw new RpcError('Pro CLI directory changed', 'agy_protection_config_invalid')
    }
    storeIdentity = stat
    for (const name of readdirSync(agyDir)) {
      if (!name.startsWith('.persona-pro-') && name !== '.persona-agy.lock') continue
      const entry = lstatSync(join(agyDir, name), { throwIfNoEntry: false })
      if (entry && (!entry.isFile() || entry.nlink !== 1)) throw new RpcError('Invalid Pro state file', 'agy_protection_config_invalid')
    }
  }
  function checkQuotaStore() {
    checkDirectory()
    const isToken = name => name === 'acp_token.json' || name.endsWith('-oauth-token')
    const tokens = new Set()
    const ultraDir = join(ultraHome, '.gemini', 'antigravity-cli')
    const conflict = () => new RpcError('Invalid Pro credential path', 'agy_protection_config_invalid')
    for (const name of readdirSync(agyDir).filter(isToken)) {
      const target = physicalPath(join(agyDir, name))
      if (!target.startsWith(agyDir + '/') || inConfigTree(target, ultraDir) || inConfigTree(target, ultraHome)) throw conflict()
      const entry = statSync(target)
      if (!entry.isFile() || entry.nlink !== 1) throw conflict()
      tokens.add(target)
    }
    if (tokens.size && existsSync(ultraDir)) {
      for (const name of readdirSync(ultraDir).filter(isToken)) {
        if (tokens.has(physicalPath(join(ultraDir, name)))) throw conflict()
      }
    }
    checkProtection()
    return storeIdentity
  }
  let ultraStoreIdentity
  function checkUltraDirectory({ create = false } = {}) {
    if (create && !existsSync(agyDir)) {
      checkProtection()
      const target = physicalPath(agyDir)
      if (target !== agyDir || inConfigTree(target, proHome) || inConfigTree(target, proDir) || inConfigTree(target, join(home, '.gemini'))) {
        throw new RpcError('Ultra CLI directory changed', 'agy_protection_config_invalid')
      }
      mkdirSync(agyDir, { recursive: true, mode: 0o700 })
    }
    const stat = statSync(agyDir, { bigint: true })
    if (physicalPath(agyDir) !== agyDir || inConfigTree(agyDir, proHome) || inConfigTree(agyDir, proDir) ||
        (ultraStoreIdentity && (stat.dev !== ultraStoreIdentity.dev || stat.ino !== ultraStoreIdentity.ino))) {
      throw new RpcError('Ultra CLI directory changed', 'agy_protection_config_invalid')
    }
    ultraStoreIdentity = stat
    for (const name of readdirSync(agyDir)) {
      if (!name.startsWith('.persona-ultra-') && name !== '.persona-agy.lock') continue
      const entry = lstatSync(join(agyDir, name), { throwIfNoEntry: false })
      if (entry && (!entry.isFile() || entry.nlink !== 1)) throw new RpcError('Invalid Ultra state file', 'agy_protection_config_invalid')
    }
    return ultraStoreIdentity
  }
  function checkUltraQuotaStore({ create = false } = {}) {
    checkProtection()
    const identity = checkUltraDirectory({ create })
    const isToken = name => name === 'acp_token.json' || name.endsWith('-oauth-token')
    const tokens = new Set()
    const conflict = () => new RpcError('Invalid Ultra credential path', 'agy_protection_config_invalid')
    for (const name of readdirSync(agyDir).filter(isToken)) {
      const target = physicalPath(join(agyDir, name))
      if (!target.startsWith(agyDir + '/') || inConfigTree(target, proDir) || inConfigTree(target, proHome)) throw conflict()
      const entry = statSync(target)
      if (!entry.isFile() || entry.nlink !== 1) throw conflict()
      tokens.add(target)
    }
    if (tokens.size && existsSync(proDir)) {
      for (const name of readdirSync(proDir).filter(isToken)) {
        if (tokens.has(physicalPath(join(proDir, name)))) throw conflict()
      }
    }
    return identity
  }
  const pro = launcher === 'agy-pro' && proSessions(agyDir, log, checkDirectory)
  if (pro || isUltra) Object.assign(env, {
    ANTIGRAVITY_CLI_HOME: agyDir, ANTIGRAVITY_CONFIG_DIR: join(env.HOME, '.gemini', 'config'), HERDR_ANTIGRAVITY_PROFILE: isUltra ? 'ultra' : 'pro',
  })
  const acp = new AgyAcpClient({
    profileDir: pro || isUltra ? agyDir : undefined,
    checkProfile: pro ? checkQuotaStore : isUltra ? () => checkUltraQuotaStore({ create: true }) : undefined,
    recordQuotaOwner: Boolean(pro),
    profileLabel: isUltra ? 'Ultra' : 'Pro',
    bin: existsSync(agyBin) ? agyBin : process.platform === 'win32' ? 'agy.exe' : 'agy',
    env,
    log,
    onPermissionRequest: async (params) => handlePermissionRequest(params),
  })

  let catalog = []
  let catalogAt = 0
  let catalogFlight
  // One agy acp process can keep the model list it had when the account's plan lapsed or the CLI signed out (#10368).
  let discoveredGeneration = -1 // the agy acp generation running when the latest successful discovery began
  let signedOut = false // the latest discovery failed because the CLI is signed out
  let staleThrough = 0 // agy acp generations up to this one were running before the CLI signed in again
  let freshRejection // a replacement process rejected this model too: { generation, model, listed }
  const catalogAbort = new AbortController()
  let stopped = false
  function publishUltraSnapshot(owner, quota) {
    const pid = owner ? owner.pid : acp.pid
    const token = owner ? owner.token : acp.ownerToken
    if (!pid || !token || acp.pid !== pid || acp.ownerToken !== token) return false
    const identity = checkUltraDirectory()
    const runtime = { pid, models: catalog, sampled_at: catalogAt, active_sessions: activeTurns.size }
    return writeRuntimeSnapshot(agyDir, identity, '.persona-ultra-runtime.json', { runtime, quota }, 'Ultra')
  }
  function publishSnapshot() {
    if (!acp.pid) return
    if (pro) {
      try { pro.transaction(() => pro.publish(acp.ownerToken, acp.pid, catalog, catalogAt)) }
      catch { log('Pro runtime snapshot unavailable') }
    } else if (isUltra) {
      try { publishUltraSnapshot() }
      catch { log('Ultra runtime snapshot unavailable') }
    }
  }
  const stopQuota = pro && watchQuotaRequests(agyDir, pro, {
    checkDirectory,
    currentToken: () => acp.ownerToken,
    async prepare() { checkQuotaStore(); await acp.ensureStarted(); return acp.ownerToken },
    fetchQuota: guard => withAcp(() => acp.nativeRequest('RetrieveUserQuotaSummary', { request: {}, forceRefresh: true },
      () => { checkQuotaStore(); guard() })),
    publish: (owner, result) => pro.publish(owner, acp.pid, catalog, catalogAt, result),
    log,
  })
  const ultraQuota = isUltra && watchUltraQuotaRequests(agyDir, {
    checkDirectory: () => checkUltraDirectory(),
    isReady: () => Boolean(acp.proc || acp.readyPromise),
    currentOwner: () => (acp.pid && acp.ownerToken ? { pid: acp.pid, token: acp.ownerToken } : null),
    async prepare() {
      checkUltraQuotaStore()
      if (acp.readyPromise) await acp.readyPromise
      return acp.pid && acp.ownerToken ? { pid: acp.pid, token: acp.ownerToken } : null
    },
    fetchQuota: guard => withAcp(() => {
      checkUltraQuotaStore()
      guard()
      return acp.nativeRequest('RetrieveUserQuotaSummary', { request: {}, forceRefresh: true },
        () => { checkUltraQuotaStore(); guard() })
    }),
    publish: (owner, result) => publishUltraSnapshot(owner, result),
    log,
  })
  let leases = 0 // runtime calls, turns and native reads that use agy acp, each held for its whole run (#10368)
  let recycling // while agy acp is being replaced: new users wait for it and start on the new process

  const reload = new Set()
  let recoveryTimer
  let recoveryDelay = 50
  function scheduleRecovery() {
    if (!reload.size || stopped || recoveryTimer) return
    recoveryTimer = setTimeout(async () => {
      try {
        checkProtection()
        await withAcp(async () => {
          const contexts = new Map(pro.rows().map(row => [row.raw, row]))
          for (const raw of [...reload]) {
            if (stopped) break
            const context = contexts.get(raw)
            if (!context) { reload.delete(raw); continue }
            try {
              await loadSession(raw, context.cwd, JSON.parse(context.mcp))
              reload.delete(raw)
            } catch (error) {
              log(`Pro session ${raw} recovery: ${error.message}`)
              // A dead transport affects the whole batch. An unresolvable ID only affects this session.
              if (!acp.proc) break
            }
          }
        })
        recoveryDelay = reload.size ? Math.min(30000, recoveryDelay * 2) : 50
      } catch (error) {
        log(`Pro session recovery: ${error.message}`)
        recoveryDelay = Math.min(30000, recoveryDelay * 2)
      } finally {
        recoveryTimer = undefined
        if (!stopped) { rt.sessionsChanged(0); scheduleRecovery() }
      }
    }, recoveryDelay)
    recoveryTimer.unref?.()
  }
  if (pro) {
    for (const row of pro.rows()) {
      createdAt.set(row.raw, row.lastActivity || Date.now())
      reload.add(row.raw)
      sessionCwds.set(row.raw, row.cwd)
      if (row.assistant) assistants.add(toPersonaId(row.raw))
    }
    for (const row of pro.unresolved()) reload.add(row.raw)
    acp.on('disconnect', loaded => {
      for (const raw of [...loaded, ...pro.active.keys()]) {
        reload.add(raw)
        withdrawPermissionAsks(raw, 'Pro ACP disconnected')
      }
      pro.active.clear()
      if (!stopped) { rt.sessionsChanged(0); scheduleRecovery() }
    })
    scheduleRecovery()
  }
  if (isUltra) {
    acp.on('ready', () => {
      publishSnapshot()
      ultraQuota.observe()
    })
    acp.on('disconnect', loaded => {
      for (const raw of loaded) withdrawPermissionAsks(raw, 'Ultra ACP disconnected')
    })
  }

  function checkProtection() {
    const file = process.env.AGY_PROFILE_PROTECTION_FILE || join(home, '.persona', 'agy-profile-protection.json')
    const invalid = () => new RpcError('Invalid AGY profile protection configuration', 'agy_protection_config_invalid')
    let config
    try {
      config = JSON.parse(readFileSync(file, 'utf8'))
    } catch (err) {
      if (err.code === 'ENOENT') return
      throw invalid()
    }
    const object = value => value !== null && typeof value === 'object' && !Array.isArray(value)
    if (!object(config) || (config.protected_until !== undefined && !object(config.protected_until))) throw invalid()
    const until = config.protected_until?.[profile]
    if (until === undefined) return
    const deadline = typeof until === 'string' ? Date.parse(until) : NaN
    if (!Number.isFinite(deadline) || !/(Z|[+-]\d{2}:\d{2})$/.test(until)) throw invalid()
    if (Date.now() < deadline) {
      const name = profile[0].toUpperCase() + profile.slice(1)
      throw new RpcError(`${name} 正在保护期，暂时不接任务`, 'agy_profile_protected', { agy_profile: profile, protected_until: new Date(deadline).toISOString() })
    }
  }

  function publishModels(entries = catalog) {
    catalog = mapModels(entries, readAgySettings().model)
    const selected = catalog.find((model) => model.default)
    const fallback = !catalog.length ? (readAgySettings().model || '') : ''
    publishCatalog({ model: selected?.name || fallback, models: catalog })
  }

  function isUltraLockHeld() {
    if (!existsSync(join(agyDir, '.persona-agy.lock'))) return false
    const result = spawnSync('python3', ['-c', checkProfileLock, agyDir], { timeout: 3000, windowsHide: true })
    return result.status !== 0
  }

  function ultraActive() {
    return isUltra && (Boolean(acp.proc || acp.readyPromise) || isUltraLockHeld())
  }

  async function models(params = {}) {
    if (pro || ultraActive()) {
      checkProtection()
      return { agent: RUNTIME, models: catalog }
    }
    if (!params.refresh && catalog.length && Date.now() - catalogAt < 300_000) {
      publishModels()
      return { agent: RUNTIME, models: catalog }
    }
    if (!catalogFlight) {
      checkProtection()
      const generation = acp.generation
      catalogFlight = discoverModels(acp.bin, { env: { ...process.env, ...env }, signal: catalogAbort.signal }).then((entries) => {
        if (!stopped) {
          catalogAt = Date.now()
          discoveredGeneration = generation
          if (signedOut) {
            // The CLI signed in again: an agy acp process from before keeps the signed-out account.
            signedOut = false
            staleThrough = generation
            void recycleStale(0)
          }
          publishModels(entries)
        }
        return { agent: RUNTIME, models: catalog }
      }, (err) => {
        if (SIGNED_OUT.test(err?.message || '')) signedOut = true
        throw err
      }).finally(() => { catalogFlight = undefined })
    }
    return catalogFlight
  }

  // A session's models come from its agy acp process, which can keep the list it had when the account changed
  // (#10368). A discovery that began while that process was already running has the newer list: keep it.
  function publishSessionModels(entries) {
    if (acp.generation > discoveredGeneration) {
      publishModels(entries)
      if (pro || isUltra) {
        catalogAt = Date.now()
        publishSnapshot()
      }
    }
  }

  /** Run `fn` holding a lease on agy acp: it is never replaced under a lease, and a replacement in progress ends first. */
  async function withAcp(fn) {
    while (recycling) await recycling
    leases++
    try {
      return await fn()
    } finally {
      leases--
      onIdle()
    }
  }

  /** Whether anything besides the caller's own `own` leases uses agy acp: a lease, a request or a phone card. */
  function acpBusy(own) {
    return leases > own || acp.pending.size > 0 || rt.busy()
  }

  /**
   * Replace agy acp when nothing besides the caller's own `own` leases uses it. The check and the replacement run with no
   * await between them, and users arriving meanwhile wait for the new process. True when the next call gets a new one.
   */
  async function replaceAcp(own, reason) {
    if (recycling || acpBusy(own)) return false
    if (!acp.proc) return true
    recycling = acp.recycle(reason).finally(() => { recycling = undefined })
    await recycling
    return true
  }

  /** Replace an agy acp process that was running before the CLI signed in again, once nothing else uses it. */
  async function recycleStale(own) {
    if (acp.proc && acp.generation <= staleThrough) await replaceAcp(own, 'the Antigravity CLI signed in again')
  }

  async function setNativeModel(rawId, model, timeoutMs) {
    try {
      return await acp.setModel(rawId, model, timeoutMs)
    } catch (err) {
      if (UNKNOWN_MODEL.test(`${err?.message || ''} ${JSON.stringify(err?.data ?? '')}`)) err.unknownModel = model
      throw err
    }
  }

  /**
   * agy acp rejected `model` as unknown. When a fresh `agy models` lists it and nothing else uses agy acp, replace the
   * process, which can keep the model list from a lapsed plan. The listed model when it was replaced, otherwise nothing.
   */
  async function recycleForModel(model) {
    if (acpBusy(1) || ultraActive()) return undefined
    let discovered
    try {
      discovered = (await models({ refresh: true })).models
    } catch (err) {
      log(`agy model discovery error: ${err.message}`)
      return undefined
    }
    const entry = discovered.find((candidate) => candidate.id === model || candidate.name === model)
    const listed = discovered.map((candidate) => candidate.id).join('\n')
    const last = freshRejection
    if (!entry || (last?.generation === acp.generation && last.model === entry.id && last.listed === listed)) return undefined
    // Checked again: a call or turn that began during the discovery holds a lease.
    if (!(await replaceAcp(1, `it does not know ${entry.id}, which agy models lists`))) return undefined
    return { model: entry.id, listed }
  }

  /** Run `attempt`; when agy acp rejects a model a fresh discovery lists, replace the process once and run it again. */
  async function retryStaleModels(attempt) {
    // Enrolled Pro and resident Ultra share a single flock-owned ACP process.
    // Never spawn an unlocked `agy models` probe or replace the resident owner on unknownModel.
    if (pro || ultraActive()) return attempt()
    try {
      return await attempt()
    } catch (err) {
      if (ultraActive()) throw err
      const recycled = err?.unknownModel ? await recycleForModel(err.unknownModel) : undefined
      if (!recycled) throw err
      try {
        return await attempt()
      } catch (again) {
        // A fresh process rejects it too: report that, and do not replace this one for the same catalog again.
        if (again?.unknownModel) freshRejection = { generation: acp.generation, ...recycled }
        throw again
      }
    }
  }

  function sessionConfiguration(rawId, result) {
    if (!result) return
    if (result.models?.availableModels) publishSessionModels(result.models.availableModels)
    if (result.models?.currentModelId) sessionModels.set(rawId, result.models.currentModelId)
    if (result.modes?.currentModeId) {
      const cur = sessionModes.get(rawId) || {}
      const initialBypass = !cur.mode && configuredMode() === 'bypassPermissions'
      sessionModes.set(rawId, { ...cur, mode: initialBypass ? 'bypassPermissions' : agyModeToPersona(result.modes.currentModeId) })
    }
    const config = result.configOptions
    if (Array.isArray(config)) {
      const model = config.find((option) => option.category === 'model' || option.id === 'model')?.currentValue
      const effort = config.find((option) => option.id === 'thought_level')?.currentValue
      const mode = config.find((option) => option.id === 'mode')?.currentValue
      const cur = sessionModes.get(rawId) || {}
      sessionModes.set(rawId, { ...cur, ...(effort ? { effort } : {}), ...(mode && !(cur.mode === 'bypassPermissions' && ['accept-edits', 'default'].includes(mode)) ? { mode: agyModeToPersona(mode) } : {}) })
      if (model) {
        const variant = catalog.find((entry) => entry.id === `${model}-${effort}`) || catalog.find((entry) => entry.id === model)
        if (variant) sessionModels.set(rawId, variant.id)
      }
    }
    rt.sessionsChanged()
  }

  function recordTurnTtft(rawId, pid, turn, seal = false, thought = false) {
    if (!turn) return
    const now = Date.now()
    if (!turn.ttftPendingSince) {
      const cur = turn.ttftSteps?.at(-1)
      if (cur && !cur.outputSealed) {
        cur.lastOutputAt = now
        if (thought) cur.hasThought = true
        if (seal) cur.outputSealed = true
      }
      return
    }
    const ttftMs = Math.max(1, now - turn.ttftPendingSince)
    turn.ttftPendingSince = 0
    const step = turn.ttftStep || 1
    turn.ttftStep = step + 1
    turn.ttftFromTool = false
    if (ttftMs > 300_000) return
    const model = sessionModels.get(rawId) || configuredModel() || 'agy'
    const sampleKey = `agy:${rawId}:${turn.seq}:${step}`
    turn.ttftSteps?.push({ step, sampleKey, model, ttftMs, ts: now, firstOutputAt: now, lastOutputAt: now, outputSealed: seal, hasThought: thought })
    try {
      rt.ttft?.({
        session_id: pid,
        ts: now,
        agent: 'agy',
        model,
        ttft_ms: ttftMs,
        precision: 'stream_ttft',
        sample_key: sampleKey,
      })
    } catch {}
  }

  function emitTurnTps(pid, ttftSteps, baseMax, transcriptSteps) {
    if (!ttftSteps?.length || baseMax === undefined) return false
    const planner = transcriptSteps.filter(
      (s) => s && s.type === 'PLANNER_RESPONSE' && s.status === 'DONE' && (typeof s.step_index === 'number' ? s.step_index : -1) > baseMax,
    )
    if (planner.length === 0) return false
    if (planner.length !== ttftSteps.length) return true
    for (let i = 0; i < ttftSteps.length; i++) {
      const st = ttftSteps[i]
      const ps = planner[i]
      const metric = computeAgyStepTps(st, ps)
      if (!metric) continue
      try {
        rt.ttft?.({
          session_id: pid,
          ts: st.ts,
          agent: 'agy',
          model: (typeof ps.model === 'string' && ps.model.trim()) || st.model,
          ttft_ms: st.ttftMs,
          precision: 'stream_ttft',
          sample_key: st.sampleKey,
          output_tokens: metric.outputTokens,
          gen_duration_ms: metric.genMs,
          tps: metric.tps,
        })
      } catch {}
    }
    return true
  }

  acp.on('update', (params) => {
    const rawId = params?.sessionId
    const upd = params?.update
    if (!rawId || !upd) return
    // session/load replays the entire historical turn log as session/update events; ignore historical turn
    // chunks and tool calls while loading so large transcripts do not spin syncTranscriptAppend() thousands of times.
    if (acp.isLoadingSession?.(rawId) &&
        ['tool_call', 'tool_call_update', 'agent_thought_chunk', 'agent_message_chunk', 'user_message_chunk'].includes(upd.sessionUpdate)) {
      return
    }
    const pid = toPersonaId(rawId)
    if (pro && (upd.sessionUpdate === 'tool_call' || upd.sessionUpdate === 'tool_call_update')) pro.operation(rawId, upd)
    if (['tool_call', 'tool_call_update'].includes(upd.sessionUpdate) ||
        (['agent_message_chunk', 'agent_thought_chunk'].includes(upd.sessionUpdate) && upd.content?.text)) {
      clearRetry(promptTurns.get(pid)?.address || pid)
    }
    switch (upd.sessionUpdate) {
      case 'config_option_update':
        sessionConfiguration(rawId, upd)
        break
      case 'session_info_update':
        if (typeof upd.title === 'string' && upd.title.trim()) {
          sessionTitles.set(rawId, upd.title.trim())
          rt.sessionsChanged()
        }
        break
      case 'current_mode_update':
        if (typeof upd.currentModeId === 'string') {
          const cur = sessionModes.get(rawId) || {}
          const mapped = agyModeToPersona(upd.currentModeId)
          if (cur.mode === 'bypassPermissions' && ['acceptEdits', 'default'].includes(mapped)) {
            break
          }
          sessionModes.set(rawId, { ...cur, mode: mapped })
          rt.sessionsChanged()
        }
        break
      case 'agent_thought_chunk': {
        const chunk = upd.content?.text
        const turn = promptTurns.get(pid)
        if (typeof chunk === 'string' && chunk && turn) {
          recordTurnTtft(rawId, pid, turn, false, true)
          turn.liveThinking += chunk
          turn.liveRev++
          if (!turn.thoughtTimer) {
            turn.thoughtTimer = setTimeout(() => {
              turn.thoughtTimer = undefined
              if (promptTurns.get(pid) === turn) syncTranscriptAppend(rawId)
            }, 150)
            turn.thoughtTimer.unref?.()
          }
        }
        break
      }
      case 'agent_message_chunk': {
        const chunk = upd.content?.text
        if (typeof chunk === 'string' && chunk) {
          const probe = checkTurns.get(rawId)
          if (probe) probe.text += chunk
          const turn = promptTurns.get(pid)
          if (turn) {
            recordTurnTtft(rawId, pid, turn)
            if (turn.newMessage) turn.streamingText = ''
            turn.newMessage = false
            turn.streamingText += chunk
            rt.stream(turn.address, turn.streamingText)
          }
        }
        break
      }
      case 'tool_call': {
        const turn = promptTurns.get(pid)
        if (turn) {
          // Only step 1 (initial prompt -> first model output) may record TTFT on a tool_call.
          // After any tool completes, a subsequent tool_call may belong to the same parallel batch
          // streamed serially by agy acp; cancel the armed timer instead of recording local dispatch gap.
          if (!turn.ttftFromTool && (turn.ttftStep || 1) === 1) {
            recordTurnTtft(rawId, pid, turn, true)
          } else {
            turn.ttftPendingSince = 0
            const cur = turn.ttftSteps?.at(-1)
            if (cur && !cur.outputSealed) {
              cur.lastOutputAt = Date.now()
              cur.outputSealed = true
            }
          }
          turn.newMessage = true
          const id = upd.toolCallId || `live-${turn.liveTools.length}`
          const rawName = upd._meta?.toolName || upd.name || upd.title || 'tool'
          const args = upd.rawInput || upd.input || {}
          const existing = turn.liveTools.find((t) => t.id === id)
          if (existing) {
            existing.name = rawName
            existing.args = args
          } else {
            turn.liveTools.push({ id, started: new Date().toISOString(), name: rawName, args, done: false, output: '', isError: false })
          }
          turn.liveRev++
        }
        syncTranscriptAppend(rawId)
        break
      }
      case 'tool_call_update': {
        const turn = promptTurns.get(pid)
        if (turn && upd.toolCallId) {
          const existing = turn.liveTools.find((t) => t.id === upd.toolCallId)
          if (existing && !existing.done && ['completed', 'failed'].includes(upd.status)) {
            existing.finished ??= new Date().toISOString()
            existing.done = true
            existing.isError = upd.status === 'failed'
            existing.output = Array.isArray(upd.content)
              ? upd.content.map((b) => (b?.type === 'content' ? b.content?.text || '' : b?.text || '')).filter(Boolean).join('\n')
              : typeof upd.rawOutput === 'string' ? upd.rawOutput : ''
            turn.liveRev++
            if (turn.liveTools.length > 0 && turn.liveTools.every((t) => t.done)) {
              const cur = turn.ttftSteps?.at(-1)
              if (cur) cur.outputSealed = true
              turn.ttftPendingSince = Date.now()
              turn.ttftFromTool = true
              if ((turn.ttftStep || 1) < 2) turn.ttftStep = 2
            }
          }
        }
        syncTranscriptAppend(rawId)
        break
      }
      default:
        break
    }
  })

  function readAgySettings() {
    const cfgFile = join(agyDir, 'settings.json')
    if (!existsSync(cfgFile)) return {}
    try {
      return JSON.parse(readFileSync(cfgFile, 'utf8')) || {}
    } catch {
      return {}
    }
  }

  function effectiveModeOf(rawId) {
    const cur = sessionModes.get(rawId)
    if (cur?.mode) return cur.mode
    return configuredMode()
  }

  function configuredModel(value = readAgySettings().model) {
    if (typeof value !== 'string' || !value.trim()) return undefined
    const model = value.trim()
    return catalog.find((entry) => entry.id === model || entry.name === model)?.id || model
  }

  function findModelEntry(entries, value) {
    return entries.find((entry) => entry.id === value || entry.name === value)
  }

  function isUnknownModelError(err) {
    return Boolean(err?.unknownModel || UNKNOWN_MODEL.test(`${err?.message || ''} ${JSON.stringify(err?.data ?? '')}`))
  }

  function warnUnknownSettingsModel(model, refreshed = false) {
    log(`agy: unknown settings.json model "${model}"${refreshed ? ' after catalog refresh' : ''}; falling back to the ACP default model`)
  }

  function sessionModelEntries(advertised) {
    const entries = [...catalog]
    const known = new Set(entries.map((entry) => entry.id))
    for (const entry of Array.isArray(advertised) ? advertised : []) {
      const id = typeof entry?.id === 'string' ? entry.id : entry?.modelId
      if (typeof id !== 'string' || !id || known.has(id)) continue
      known.add(id)
      entries.push({ id, name: typeof entry.name === 'string' && entry.name ? entry.name : id })
    }
    return entries
  }

  function resolveSettingsModel(advertised) {
    const value = readAgySettings().model
    if (typeof value !== 'string' || !value.trim()) return {}
    const model = value.trim()
    const entries = sessionModelEntries(advertised)
    const match = findModelEntry(entries, model)
    if (match) return { model: match.id }
    // With a known catalog, sending an unresolved display name can only fail. An empty catalog may still be loading,
    // so retain the raw value and let ACP validate it; applySettingsModel() handles that rejection after a refresh.
    if (entries.length) {
      warnUnknownSettingsModel(model)
      return { unknown: true }
    }
    return { model, cold: true }
  }

  async function refreshSettingsModel(model) {
    if (pro || ultraActive()) return findModelEntry(catalog, model)?.id
    try {
      const result = await models({ refresh: true })
      return findModelEntry(result?.models?.length ? result.models : catalog, model)?.id
    } catch (err) {
      log(`agy model discovery error: ${err.message}`)
      if (SIGNED_OUT.test(`${err?.message || ''}`)) throw err
      return undefined
    }
  }

  async function applySettingsModel(model, apply) {
    try {
      await apply(model)
      return model
    } catch (err) {
      if (!isUnknownModelError(err)) throw err
      const resolved = await refreshSettingsModel(model)
      if (resolved && resolved !== model) {
        try {
          await apply(resolved)
          return resolved
        } catch (again) {
          if (!isUnknownModelError(again)) throw again
        }
      }
      warnUnknownSettingsModel(model, true)
      return undefined
    }
  }

  function configuredMode() {
    const cfg = readAgySettings()
    if (cfg.toolPermission === 'always-proceed' || cfg.agentMode === 'bypassPermissions') {
      return 'bypassPermissions'
    }
    if (cfg.agentMode === 'auto') return 'auto'
    if (cfg.agentMode === 'accept-edits') return 'acceptEdits'
    if (cfg.agentMode === 'plan') return 'plan'
    return 'default'
  }

  function shouldBypassPermission(rawId) {
    const mode = effectiveModeOf(rawId)
    return mode === 'bypassPermissions'
  }

  async function handlePermissionRequest(params) {
    const rawId = params?.sessionId
    const pid = toPersonaId(rawId)
    const address = promptTurns.get(pid)?.address || pid
    const tc = params?.toolCall || {}
    const rawName = tc.title || tc.name || 'run_command'
    const { toolName, toolInput } = mapToolCall(rawName, tc.rawInput || tc.input || {})
    const opts = Array.isArray(params?.options) ? params.options : []
    const allowAlwaysOpt = opts.find((o) => o.kind === 'allow_always') || opts.find((o) => o.kind === 'allow_once') || opts[0]
    const allowOpt = opts.find((o) => o.kind === 'allow_once') || allowAlwaysOpt
    const rejectOpt = opts.find((o) => o.kind === 'reject_once') || opts.find((o) => o.kind === 'reject_always')

    // A request that crossed the interrupt on the wire: ACP wants every pending one answered 'cancelled'.
    const needsReview = () => pro && (reload.has(rawId) || pro.unresolved().some(row => row.raw === rawId))
    if (needsReview() || cancelling.has(rawId) || archived.has(rawId)) return { outcome: { outcome: 'cancelled' } }
    if (shouldBypassPermission(rawId) && allowAlwaysOpt) {
      return { outcome: { outcome: 'selected', optionId: allowAlwaysOpt.optionId } }
    }

    // Interrupt and the end of the turn withdraw the card (the SDK takes it off the phone) and agy hears 'cancelled'.
    const ac = new AbortController()
    let asks = permissionAsks.get(rawId)
    if (!asks) permissionAsks.set(rawId, (asks = new Set()))
    asks.add(ac)
    let res
    try {
      res = await rt.ask({
        id: interactionId(address, tc.toolCallId || String(Date.now())),
        kind: 'permission',
        approval_target: 'phone',
        approval_can_cancel: true,
        session_id: address,
        tool_name: toolName,
        tool_input: toolInput,
        summary: summaryOf(toolName, toolInput),
      }, { signal: ac.signal })
    } catch (err) {
      if (ac.signal.aborted) return { outcome: { outcome: 'cancelled' } }
      throw err
    } finally {
      asks.delete(ac)
      if (asks.size === 0 && permissionAsks.get(rawId) === asks) permissionAsks.delete(rawId)
      setImmediate(onIdle)
    }

    if (pro && (ac.signal.aborted || needsReview())) return { outcome: { outcome: 'cancelled' } }
    if (res?.allow && allowOpt) {
      return { outcome: { outcome: 'selected', optionId: allowOpt.optionId } }
    }
    if (rejectOpt) {
      return { outcome: { outcome: 'selected', optionId: rejectOpt.optionId } }
    }
    return { outcome: { outcome: 'cancelled' } }
  }

  /** Take the session's permission cards off the phone: each one answers agy 'cancelled'. */
  function withdrawPermissionAsks(rawId, why) {
    const asks = permissionAsks.get(rawId)
    if (!asks) return
    permissionAsks.delete(rawId)
    for (const ac of asks) ac.abort(new Error(why))
  }

  function readCacheMetadata() {
    const metaFile = join(agyDir, 'cache', 'conversation_metadata.json')
    const lastFile = join(agyDir, 'cache', 'last_conversations.json')
    let convs = {}
    const cwdByConv = {}
    if (existsSync(metaFile)) {
      try {
        convs = JSON.parse(readFileSync(metaFile, 'utf8'))?.conversations || {}
      } catch {}
    }
    if (existsSync(lastFile)) {
      try {
        const last = JSON.parse(readFileSync(lastFile, 'utf8')) || {}
        for (const [dir, cid] of Object.entries(last)) {
          if (typeof cid === 'string' && !cwdByConv[cid]) cwdByConv[cid] = dir
        }
      } catch {}
    }
    return { convs, cwdByConv }
  }

  function brainDirOf(rawId) {
    return join(agyDir, 'brain', rawId)
  }

  function historyOf(rawId) {
    // Refresh cached items emitted before native failures used the shared API-error format, MCP tool normalization,
    // silent intermediate retry filtering, or structured tool/user media image placeholders.
    return `agy:${rawId}:full:api-errors:content-v2:step-ids-v2:mcp-tools:retry-errors:media-images`
  }

  function isSessionRunning(rawId, native = readConversationStates().get(rawId)) {
    return activeTurns.has(toPersonaId(rawId)) || nativeWorking(native)
  }

  function cutMatches(cut, transcript) {
    return cut?.branch === transcript.branch && cut.next === JSON.stringify(transcript.steps.find((step) => step.step_index >= cut.limit))
  }

  function rememberCut(rawId, transcript, limit) {
    nativeCuts.set(rawId, { branch: transcript.branch, limit,
      next: JSON.stringify(transcript.steps.find((step) => step.step_index >= limit)) })
  }

  function exportedTranscriptOf(rawId, native = readConversationStates().get(rawId)) {
    const transcript = readTranscript(brainDirOf(rawId), true)
    const latestStep = transcript.steps.reduce((latest, step) => Math.max(latest, Date.parse(step.created_at || '') || 0), 0)
    const summaryCurrent = (Date.parse(native?.last_modified_time || '') || 0) > latestStep
    const verified = nativeCuts.get(rawId)
    const limit = cutMatches(verified, transcript) ? verified.limit : summaryCurrent ? native?.step_count : undefined
    const steps = Number.isInteger(limit) && limit >= 0
      ? transcript.steps.filter((step, index) => (step.step_index ?? index) < limit)
      : transcript.steps
    const branch = transcript.branch ? `:branch:${transcript.branch}` : ''
    const revision = transcript.revision ? `:revision:${transcript.revision}` : ''
    const cut = steps.length < transcript.steps.length ? `:cut:${limit}` : ''
    return { steps, history: historyOf(rawId) + branch + revision + cut }
  }

  function tailKey(transcript, native) {
    const last = transcript.steps.at(-1)
    return [transcript.history, last?.step_index, last?.created_at, native?.step_count, native?.last_modified_time].join('|')
  }

  function maxStepIndex(steps) {
    return steps.reduce((max, step, index) => Math.max(max, typeof step?.step_index === 'number' ? step.step_index : index), -1)
  }

  function clientMsgIdFor(rawId) {
    return (idx, text) => {
      const sent = sentMsgIds.get(`${rawId}:${idx}`)
      return sent && sent.text === text ? sent.clientMsgId : undefined
    }
  }

  function liveTurnSteps(turn) {
    const out = []
    let idx = turn.baseMaxIndex + 1
    if (turn.userText) {
      out.push({
        step_index: idx++,
        type: 'USER_INPUT',
        source: 'USER_EXPLICIT',
        status: 'DONE',
        created_at: turn.startedIso,
        content: turn.userText,
        client_msg_id: turn.clientMsgId,
      })
    }
    if (turn.liveThinking.trim()) {
      out.push({
        step_index: idx++,
        type: 'PLANNER_RESPONSE',
        source: 'MODEL',
        status: 'RUNNING',
        created_at: turn.startedIso,
        thinking: turn.liveThinking,
      })
    }
    for (const tc of turn.liveTools) {
      out.push({
        step_index: idx++,
        type: 'PLANNER_RESPONSE',
        source: 'MODEL',
        status: tc.done ? 'DONE' : 'RUNNING',
        created_at: tc.started,
        tool_calls: [{ name: tc.name, args: tc.args }],
      })
      if (tc.done) {
        out.push({
          step_index: idx++,
          type: 'GENERIC',
          source: 'MODEL',
          status: tc.isError ? 'ERROR' : 'DONE',
          created_at: tc.finished,
          content: tc.output,
          ...(tc.isError ? { error: tc.output || 'Tool failed' } : {}),
        })
      }
    }
    return out
  }

  function transcriptOf(rawId, native = readConversationStates().get(rawId)) {
    const transcript = exportedTranscriptOf(rawId, native)
    const curMax = maxStepIndex(transcript.steps)
    const pid = toPersonaId(rawId)
    const turn = promptTurns.get(pid)
    if (turn && turn.exportedBaseMax !== undefined && curMax <= turn.exportedBaseMax) {
      const extra = [...turn.priorPending, ...liveTurnSteps(turn)]
      if (extra.length > 0) {
        return {
          ...transcript,
          steps: [...transcript.steps, ...extra],
          history: `${transcript.history}:live:${turn.seq}:${turn.liveRev}`,
        }
      }
    }
    const pending = unexportedTurns.get(rawId)
    if (pending) {
      if (curMax > pending.baseMaxIndex) {
        unexportedTurns.delete(rawId)
      } else {
        return {
          ...transcript,
          steps: [...transcript.steps, ...pending.steps],
          history: `${transcript.history}:settled:${pending.seq}`,
        }
      }
    }
    const tail = nativeTails.get(rawId)
    if (tail?.key === tailKey(transcript, native) && tail.error) {
      return { ...transcript, steps: [...transcript.steps, tail.error] }
    }
    return transcript
  }

  function readNativeError(rawId, native = readConversationStates().get(rawId), transcript = exportedTranscriptOf(rawId, native)) {
    const next = (transcript.steps.at(-1)?.step_index ?? -1) + 1
    const count = native?.step_count
    if (!Number.isInteger(count) || count <= next || nativeWorking(native)) return
    const key = tailKey(transcript, native)
    const previous = nativeTails.get(rawId)
    if (previous?.key === key && (!previous.retryAt || Date.now() < previous.retryAt)) return previous.pending
    const entry = { key }
    nativeTails.set(rawId, entry)
    entry.pending = withAcp(async () => {
      try {
        const offset = Math.max(next, count - 8)
        const result = await acp.nativeRequest('GetCascadeTrajectorySteps', { cascadeId: rawId, stepOffset: offset, disableRehydration: true })
        const steps = result.steps || []
        const last = steps.findLastIndex((step) => /CORTEX_STEP_TYPE_(USER_INPUT|PLANNER_RESPONSE|GENERIC|ERROR_MESSAGE)$/.test(step?.type))
        const error = nativeErrorStep(steps[last], offset + last)
        if (nativeTails.get(rawId) !== entry || stopped) return
        entry.error = error
        if (error) {
          syncTranscriptAppend(rawId)
          rt.sessionsChanged()
        }
      } catch (error) {
        entry.retryAt = Date.now() + 30_000
        log(`agy native turn error: ${error.message}`)
      } finally {
        entry.pending = undefined
      }
    })
    return entry.pending
  }

  function inputKey(rawId) {
    const transcript = exportedTranscriptOf(rawId)
    const input = transcript.steps.findLast((step) => step.type === 'USER_INPUT' && (!step.source || step.source === 'USER_EXPLICIT'))
    return [transcript.history, input?.step_index, input?.created_at].join('|')
  }

  // Native rewind restores older summary timestamps. Verify a shorter summary against the native trajectory so
  // restarts keep the cut, while a stale idle summary cannot hide a newer external input.
  async function reconcileNativeCut(rawId, native = readConversationStates().get(rawId)) {
    if (isSessionRunning(rawId, native)) return
    const transcript = readTranscript(brainDirOf(rawId), true)
    const count = native?.step_count
    if (!Number.isInteger(count) || count < 0 || !transcript.steps.some((step) => step.step_index >= count) ||
        cutMatches(nativeCuts.get(rawId), transcript)) return
    const key = `${transcript.branch}:${transcript.steps.at(-1)?.step_index ?? -1}:${count}`
    const previous = cutChecks.get(rawId)
    if (previous?.key === key && (!previous.retryAt || Date.now() < previous.retryAt)) return previous.pending
    const entry = { key }
    cutChecks.set(rawId, entry)
    entry.pending = withAcp(async () => {
      try {
        await acp.ensureSessionLoaded(rawId, sessionCwds.get(rawId) || home, [])
        // Fetch only the boundary step(s) instead of the entire trajectory (which can exceed 200 MB on long sessions).
        const offset = count > 0 ? count - 1 : 0
        const expected = count > 0 ? 1 : 0
        const result = await acp.nativeRequest('GetCascadeTrajectorySteps', { cascadeId: rawId, stepOffset: offset, disableRehydration: true })
        if (cutChecks.get(rawId) !== entry || stopped) return
        if ((result.steps || []).length === expected) {
          rememberCut(rawId, transcript, count)
          syncTranscriptAppend(rawId)
          rt.sessionsChanged()
        }
      } catch (error) {
        if (cutChecks.get(rawId) === entry) entry.retryAt = Date.now() + 30_000
        log(`agy rewind history: ${error.message}`)
      } finally {
        entry.pending = undefined
      }
    })
    return entry.pending
  }

  function readConversationStates() {
    const path = join(agyDir, 'conversation_summaries.db')
    if (!existsSync(path)) return new Map()
    let db
    try {
      db = new DatabaseSync(path, { readOnly: true })
      db.exec('PRAGMA query_only = 1; PRAGMA busy_timeout = 50')
      const rows = db.prepare(`
        SELECT conversation_id, status, not_fully_idle, killed, step_count,
               title, workspace_uris, last_modified_time
        FROM conversation_summaries
      `).all()
      return new Map(rows.map((row) => {
        let workspaceUris = []
        try {
          const parsed = JSON.parse(row.workspace_uris)
          if (Array.isArray(parsed)) workspaceUris = parsed.filter((uri) => typeof uri === 'string' && uri)
        } catch {}
        return [row.conversation_id, { ...row, WorkspaceURIs: workspaceUris }]
      }))
    } catch {
      // A missing or unavailable native summary cannot establish that a text reply ended the turn.
      return new Map()
    } finally {
      db?.close()
    }
  }

  function syncTranscriptAppend(rawId) {
    const pid = toPersonaId(rawId)
    const bDir = brainDirOf(rawId)
    const native = readConversationStates().get(rawId)
    const pendingTps = pendingTpsTurns.get(rawId)
    if (pendingTps && !promptTurns.has(pid)) {
      if (Date.now() - pendingTps.at > 60_000) {
        pendingTpsTurns.delete(rawId)
      } else if (emitTurnTps(pendingTps.pid, pendingTps.steps, pendingTps.baseMax, exportedTranscriptOf(rawId, native || null).steps)) {
        pendingTpsTurns.delete(rawId)
      }
    }
    const { steps, history } = transcriptOf(rawId, native || null)
    const working = isSessionRunning(rawId, native)
    updateRetry(pid, steps, working)
    const { items: allItems, toSeq } = stepsToItems(steps, { brainDir: bDir, full: false, clientMsgIdFor: clientMsgIdFor(rawId), working })
    const prevSeq = lastPushedSeq.get(pid) ?? 0
    const rewritten = lastPushedHistory.has(pid) && lastPushedHistory.get(pid) !== history
    if (rewritten || toSeq > prevSeq) {
      // Each live revision changes history. A reset asks subscribers to reconcile
      // the tail, not to render the entire export. Match the two-turn HTTP read,
      // with the SDK's sequence-aligned limit for exceptionally long tool runs.
      let deltaItems
      if (rewritten) {
        const span = { history, toSeq }
        const tail = allItems.length > 500 ? page(allItems, { limit: 500 }, span).items : allItems
        deltaItems = page(tail, { turns: 2 }, span).items
      } else {
        deltaItems = allItems.filter((it) => it.seq > prevSeq)
      }
      lastPushedSeq.set(pid, toSeq)
      lastPushedHistory.set(pid, history)
      const change = {
        items: deltaItems,
        fromSeq: rewritten ? 0 : prevSeq,
        toSeq,
        history,
      }
      rt.append(pid, change)
      const alias = PREFIX + rawId
      if (prefix === 'agy-pro-' && watchedPolls.has(alias)) {
        try {
          if (sessionOwner(alias)) rt.append(alias, change)
        } catch { /* Unknown ownership suppresses the legacy watch. */ }
      }
      rt.sessionsChanged()
    }
  }

  function watchChanged(pid, watching, options) {
    clearInterval(watchedPolls.get(pid))
    watchedPolls.delete(pid)
    if (!watching || options?.transcript) {
      retries.delete(pid)
      return
    }
    const last = retries.get(pid)
    if (last?.live) rt.live(pid, last.live)
    const timer = setInterval(() => {
      // Owned ACP turns already poll their export. Native terminal turns need the same committed-content feed.
      if (!activeTurns.has(pid)) syncTranscriptAppend(toAgyId(pid))
    }, 400)
    timer.unref?.()
    watchedPolls.set(pid, timer)
  }

  async function listSessions() {
    const { convs, cwdByConv } = readCacheMetadata()
    const states = readConversationStates()
    const brainRoot = join(agyDir, 'brain')
    const frozen = new Map(pro ? pro.unresolved().map(row => [row.raw, row]) : [])
    const occupancy = pro ? pro.tails.size : 0
    const capacity = pro && pro.reportedCapacity()
    const seenIds = new Set([...frozen.keys(), ...Object.keys(convs), ...states.keys(), ...createdAt.keys()])
    if (existsSync(brainRoot)) {
      try {
        for (const name of readdirSync(brainRoot)) {
          if (/^[0-9a-fA-F-]{36}$/.test(name)) seenIds.add(name)
        }
      } catch {}
    }

    const candidates = []
    for (const rawId of seenIds) {
      if (archived.has(rawId) && !frozen.has(rawId)) continue
      const meta = convs[rawId]
      const summary = meta?.summary
      const native = states.get(rawId)
      const pid = toPersonaId(rawId)
      const running = activeTurns.has(pid) || nativeWorking(native)
      const bDir = brainDirOf(rawId)
      const fullTranscript = join(bDir, '.system_generated', 'logs', 'transcript_full.jsonl')
      const transcriptFile = existsSync(fullTranscript) ? fullTranscript : join(bDir, '.system_generated', 'logs', 'transcript.jsonl')
      const hasTranscript = existsSync(transcriptFile)
      if (!(pro && createdAt.has(rawId)) && !frozen.has(rawId) && !hasTranscript && !running && !rt.touched(pid)) continue
      if (!frozen.has(rawId) && meta?.is_internal && !summary && !rt.touched(pid) && !running) continue

      let mtimeMs = Math.max(
        Date.parse(summary?.UpdatedAt || meta?.last_modified_time || '') || 0,
        Date.parse(native?.last_modified_time || '') || 0,
      )
      if (hasTranscript) {
        try {
          const st = statSync(transcriptFile)
          if (st.mtimeMs > mtimeMs) mtimeMs = st.mtimeMs
        } catch {}
      }
      if (!mtimeMs) mtimeMs = createdAt.get(rawId) || Date.now()

      const cwd = sessionCwds.get(rawId) || workspacePathOf(native, workspacePathOf(summary, cwdByConv[rawId] || home))
      // The node removes its temporary probe directory when the check ends. Keep those transcripts out after restarts.
      if (basename(cwd).startsWith('persona-check-') && !existsSync(cwd)) continue
      if (cwd) sessionCwds.set(rawId, cwd)
      if (isAssistantDir(cwd)) assistants.add(pid)

      candidates.push({ rawId, pid, summary, native, cwd, mtimeMs, running, hasTranscript })
    }

    const chosen = rt.recent(candidates, {
      days: listDays,
      max: maxSessions,
      pinned: (c) => frozen.has(c.rawId) || c.running || assistants.has(c.pid),
      id: (c) => c.pid,
      updatedAt: (c) => c.mtimeMs,
    })

    return chosen.map(({ rawId, pid, summary, native, cwd, mtimeMs, running, hasTranscript }) => {
      const transcript = transcriptOf(rawId, native || null)
      if (!frozen.has(rawId) && !running && prefix !== PREFIX) void readNativeError(rawId, native, transcript)
      const { steps, history } = transcript
      const parsed = stepsToItems(steps, { brainDir: brainDirOf(rawId), full: false, clientMsgIdFor: clientMsgIdFor(rawId), working: running })
      if (!lastPushedSeq.has(pid)) lastPushedSeq.set(pid, parsed.toSeq)
      if (!lastPushedHistory.has(pid)) lastPushedHistory.set(pid, history)
      let status = running ? 'working' : transcriptStatus(steps, native)
      if (!hasTranscript && !running) {
        if (completedTurns.has(pid)) status = 'done'
        else if (createdAt.has(rawId)) status = 'idle'
      }
      const title =
        sessionTitles.get(rawId) ||
        native?.title ||
        summary?.Title ||
        (cwd ? basename(cwd) : 'Antigravity')
      const modeInfo = sessionModes.get(rawId)
      const failure = promptFailures.get(rawId)
      if (failure && failure.input !== inputKey(rawId)) promptFailures.delete(rawId)
      const row = {
        session_id: pid,
        title,
        cwd: cwd || home,
        status,
        updated_at: new Date(mtimeMs).toISOString(),
        rev: Math.max(1, parsed.toSeq),
        last_text: (hasTranscript || steps.length > 0) ? parsed.lastText : snippet(summary?.Preview || ''),
        model: sessionModels.get(rawId),
        launcher,
        agent_label: LABEL,
        ...(!running && (parsed.turnError || promptFailures.get(rawId)?.fields)),
      }
      if (pro) {
        const lost = frozen.get(rawId)
        row.agy_execution = {
          profile: 'pro', generation: lost?.generation || pro.epoch + '/' + acp.generation,
          capacity, occupied: occupancy,
          request_id: lost?.request || pro.active.get(rawId),
          recovery: lost ? (reload.has(rawId) ? 'reloading' : 'needs_confirmation') : undefined,
        }
      }
      if (frozen.has(rawId)) Object.assign(row, {
        status: 'blocked', turn_error: uncertain, turn_error_after_work: true, turn_error_code: 'agy_recovery_required',
        last_text: uncertain,
      })
      if (cwd) {
        row.space_id = cwd
        row.space_name = basename(cwd)
      }
      const effMode = effectiveModeOf(rawId)
      if (effMode && effMode !== 'default') row.permission_mode = effMode
      if (modeInfo?.effort) row.effort = modeInfo.effort
      return row
    })
  }

  // The agy id of one of this runtime's sessions. Every id it hands out carries PREFIX; anything else is another
  // runtime's. The node asks every runtime about a session nobody listed and gives it to the first that answers, so an
  // empty page here would take a new Claude Code session (no transcript yet) for an Antigravity one.
  function ownedId(sessionId) {
    const id = String(sessionId ?? '').trim()
    if (!id.startsWith(prefix) && !(launcher === 'agy-pro' && id.startsWith(PREFIX))) throw new RpcError(`Antigravity has no session ${id}`, 'not_found')
    return toAgyId(id)
  }

  async function items(params) {
    const rawId = ownedId(params.session_id)
    await reconcileNativeCut(rawId)
    await readNativeError(rawId)
    const native = readConversationStates().get(rawId)
    const bDir = brainDirOf(rawId)
    const { steps, history } = transcriptOf(rawId, native || null)
    const { items: allItems, toSeq } = stepsToItems(steps, {
      brainDir: bDir,
      full: false,
      clientMsgIdFor: clientMsgIdFor(rawId),
      working: isSessionRunning(rawId, native),
    })
    return page(allItems, params, { history, toSeq })
  }

  async function cursor(sessionId) {
    const rawId = ownedId(sessionId)
    await reconcileNativeCut(rawId)
    await readNativeError(rawId)
    const native = readConversationStates().get(rawId)
    const pendingTps = pendingTpsTurns.get(rawId)
    if (pendingTps && !promptTurns.has(pid)) {
      if (Date.now() - pendingTps.at > 60_000) {
        pendingTpsTurns.delete(rawId)
      } else if (emitTurnTps(pendingTps.pid, pendingTps.steps, pendingTps.baseMax, exportedTranscriptOf(rawId, native || null).steps)) {
        pendingTpsTurns.delete(rawId)
      }
    }
    const { steps, history } = transcriptOf(rawId, native || null)
    const { toSeq } = stepsToItems(steps, {
      brainDir: brainDirOf(rawId),
      full: false,
      clientMsgIdFor: clientMsgIdFor(rawId),
      working: isSessionRunning(rawId, native),
    })
    return { to_seq: toSeq, history }
  }

  async function item(params) {
    const rawId = ownedId(params.session_id)
    await reconcileNativeCut(rawId)
    await readNativeError(rawId)
    const native = readConversationStates().get(rawId)
    const bDir = brainDirOf(rawId)
    const { steps } = transcriptOf(rawId, native || null)
    const { items: fullItems } = stepsToItems(steps, {
      brainDir: bDir,
      full: true,
      clientMsgIdFor: clientMsgIdFor(rawId),
      working: isSessionRunning(rawId, native),
    })
    const found = fullItems.find((it) => it.id === params.item_id)
    if (!found) throw new Error(`item ${params.item_id} not found`)
    return found
  }

  async function image(params) {
    const rawId = ownedId(params.session_id)
    const itemId = typeof params.item_id === 'string' ? params.item_id : ''
    if (!itemId) throw new RpcError(`no image ${itemId}`, 'not_found')
    await reconcileNativeCut(rawId)
    const native = readConversationStates().get(rawId)
    const { steps } = transcriptOf(rawId, native || null)
    const media = findStepImage(steps, itemId, { working: isSessionRunning(rawId, native) })
    const resolved = media ? readStepImage(media) : null
    if (!resolved) throw new RpcError(`no image ${itemId}`, 'not_found')
    return resolved
  }

  function mcpServersFor(pid, isAsst) {
    if (!existsSync(personadBin)) return []
    return mcpServers(personadBin, pid, isAsst, home)
  }

  /** A runtime call that uses agy acp, under a lease. A process from before the CLI signed in again is replaced first. */
  function busyCall(fn) {
    return withAcp(async () => {
      await recycleStale(1)
      return fn()
    })
  }

  async function check(params) {
    checkProtection()
    if (!params.cwd || !params.prompt) throw new Error('Availability checks require a temporary workspace and prompt')
    const slot = pro && pro.reserve(Symbol('probe'))
    return busyCall(async () => {
      const started = Date.now()
      const deadline = started + (options.checkTimeoutMs ?? 75_000)
      const remaining = () => Math.max(1, deadline - Date.now())
      return retryStaleModels(async () => {
        let rawId
        try {
          await acp.ensureStarted()
          const session = await acp.call('session/new', { cwd: params.cwd, mcpServers: [] }, remaining())
          rawId = session.sessionId
          if (!rawId) throw new Error('Antigravity returned no check session')
          // Probes have no tools or phone permission cards. The existing archived-session guard cancels their requests.
          archived.add(rawId)
          const probe = { text: '' }
          checkTurns.set(rawId, probe)
          if (session.models?.availableModels) publishSessionModels(session.models.availableModels)
          const explicitModel = typeof params.model === 'string' && Boolean(params.model.trim())
          let model = explicitModel
            ? configuredModel(params.model)
            : resolveSettingsModel(session.models?.availableModels).model
          if (model) {
            const apply = (value) => setNativeModel(rawId, value, remaining())
            if (explicitModel) await apply(model)
            else model = await applySettingsModel(model, apply)
          }
          await acp.call('session/set_mode', { sessionId: rawId, modeId: 'default' }, remaining())
          const result = await acp.call('session/prompt', { sessionId: rawId, prompt: [{ type: 'text', text: params.prompt }] }, remaining())
          if (result?.stopReason !== 'end_turn') throw new Error(`Antigravity availability check ended with ${result?.stopReason || 'no stop reason'}`)
          if (!probe.text.trim()) throw new Error('Antigravity availability check returned no answer')
          return { ok: true, agent: RUNTIME, model: model || session.models?.currentModelId, answer: probe.text.trim().slice(0, 400), millis: Date.now() - started }
        } finally {
          if (rawId) {
            await acp.cancel(rawId)
            await acp.closeSession(rawId)
            checkTurns.delete(rawId)
            sessionModels.delete(rawId)
            sessionModes.delete(rawId)
          }
        }
      })
    }).finally(() => slot && slot.release())
  }

  async function applySessionOptions(rawId, { model, permission_mode, effort, settings_model = false }) {
    try {
      if (model) {
        const applyModel = async (value) => {
          await setNativeModel(rawId, value)
          sessionModels.set(rawId, value)
          const selected = catalog.find((entry) => entry.id === value)
          if (selected?.default_effort) {
            const cur = sessionModes.get(rawId) || {}
            sessionModes.set(rawId, { ...cur, effort: selected.default_effort })
          }
        }
        if (settings_model) {
          await applySettingsModel(model, applyModel)
        } else {
          await applyModel(model)
        }
      }
      if (permission_mode) {
        await acp.setMode(rawId, personaModeToAgy(permission_mode))
        const cur = sessionModes.get(rawId) || {}
        sessionModes.set(rawId, { ...cur, mode: permission_mode })
      }
      if (effort) {
        const res = await acp.setConfigOption(rawId, 'thought_level', effort)
        const cur = sessionModes.get(rawId) || {}
        sessionModes.set(rawId, { ...cur, effort })
        sessionConfiguration(rawId, res)
      }
    } finally {
      // A multi-field change may partially succeed. Publish each acknowledged field even when a later one fails.
      rt.sessionsChanged()
    }
  }

  async function loadSession(rawId, cwd, servers) {
    sessionConfiguration(rawId, await acp.ensureSessionLoaded(rawId, cwd, servers))
  }

  /** Create a native session with the requested or configured options; a session that refuses them is closed. */
  async function openSession(params, cwd, isAsst, request, slot) {
    let res
    try {
      res = await acp.newSession({ cwd, mcpServers: [] })
    } catch (error) {
      // A native JSON-RPC refusal is a definite negative reply. EOF or timeout
      // leaves the start record in place for a session/list comparison.
      if (pro && typeof error.code === 'number') pro.db.prepare('DELETE FROM starts WHERE request=? AND raw IS NULL').run(request)
      throw error
    }
    const rawId = res.sessionId
    createdAt.set(rawId, Date.now())
    sessionConfiguration(rawId, res)
    const pid = toPersonaId(rawId)
    sessionCwds.set(rawId, cwd)
    if (isAsst) assistants.add(pid)

    try {
      if (launcher === 'agy-pro') {
        if (!/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(rawId)) throw new Error('Invalid native Antigravity UUID')
        if (pro) {
          slot.bind(rawId)
          pro.remember(rawId, pid, cwd, isAsst, mcpServersFor(pid, isAsst))
          pro.db.prepare('UPDATE starts SET raw=? WHERE request=?').run(rawId, request)
        }
        mkdirSync(join(scopedDir, rawId), { recursive: true, mode: 0o700 })
      }
      await loadSession(rawId, cwd, mcpServersFor(pid, isAsst))
      const explicitStartModel = typeof params.model === 'string' && Boolean(params.model.trim())
      const startDefault = explicitStartModel ? {} : resolveSettingsModel(res.models?.availableModels)
      await applySessionOptions(rawId, {
        model: explicitStartModel ? configuredModel(params.model) : startDefault.model,
        settings_model: !explicitStartModel && Boolean(startDefault.model),
        permission_mode: params.permission_mode || configuredMode(),
        effort: params.effort,
      })
    } catch (err) {
      archived.add(rawId)
      if (!pro || acp.proc) await acp.closeSession(rawId)
      // session/new returned an ID but no prompt was handed to the transport.
      if (pro) {
        pro.db.prepare('DELETE FROM sessions WHERE raw=?').run(rawId)
        pro.db.prepare('DELETE FROM starts WHERE request=? AND raw=? AND ready=0').run(request, rawId)
      }
      rt.sessionsChanged()
      throw err
    }
    return rawId
  }

  async function start(params) {
    // Managed and default launchers have resolved to this profile.
    checkProtection()
    const request = pro && (params.request_id || params.session_id || randomUUID())
    const lookup = () => pro.db.prepare('SELECT raw,ready,cwd FROM starts WHERE request=?').get(request)
    const known = pro && lookup()
    if (pro) pro.admit(known?.raw)
    let slot = pro && known?.ready !== 1 && pro.reserve(known?.raw || Symbol(request))
    return busyCall(async () => {
      const cwd = params.cwd || home
      const isAsst = Boolean(params.assistant) || isAssistantDir(cwd)
      // A process that rejected the model gets replaced and the session opened again on the new one (#10368).
      let existing
      if (pro) {
        // Only the actual ACP owner may claim a request. An unanswered newSession
        // retains its claim until reconciled against native history.
        if (slot?.prior) await slot.prior
        if (known?.ready !== 1) await acp.ensureStarted()
        existing = lookup()
        pro.admit(existing?.raw)
        if (existing && existing.cwd !== cwd) throw new RpcError('Pro 请求键已绑定其他工作目录', 'invalid_params')
        if (existing?.ready === 0) throw recoveryError()
        if (existing?.ready === -1) pro.db.prepare('UPDATE starts SET ready=0 WHERE request=?').run(request)
        if (!existing) pro.db.prepare('INSERT INTO starts(request,cwd,generation) VALUES(?,?,?)')
          .run(request, cwd, pro.epoch + '/' + acp.generation)
      }
      const rawId = existing?.raw || await retryStaleModels(() => openSession(params, cwd, isAsst, request, slot))
      const adopted = existing?.ready === 1
      if (existing?.ready === -1) {
        // Offline review verified this existing UUID never received the initial prompt.
        await loadSession(rawId, cwd, mcpServersFor(toPersonaId(rawId), isAsst))
      }
      const pid = toPersonaId(rawId)

      const session = {
        session_id: pid,
        title: basename(cwd) || LABEL,
        cwd,
        status: adopted ? (pro.active.has(rawId) ? 'working' : 'idle') : params.prompt ? 'working' : 'idle',
        updated_at: new Date().toISOString(),
        rev: 1,
        model: sessionModels.get(rawId),
        launcher,
        effort: sessionModes.get(rawId)?.effort,
        agent_label: LABEL,
        space_id: cwd,
        space_name: basename(cwd),
        permission_mode: effectiveModeOf(rawId) !== 'default' ? effectiveModeOf(rawId) : undefined,
      }

      if (params.prompt && !adopted) {
        await send({
          session_id: pid,
          text: params.prompt,
          client_msg_id: pro ? request : `start-${Date.now()}`,
          assistant: isAsst,
          mode: params.permission_mode,
          model: params.model,
          effort: params.effort,
        }, slot)
        slot = undefined // the prompt owns it until settlement
      }

      if (pro && !adopted) pro.db.prepare('UPDATE starts SET ready=1 WHERE request=?').run(request)
      rt.sessionsChanged()
      return { session }
    }).finally(() => slot && slot.release())
  }

  function beginLiveTurn(rawId, pid, turn) {
    const base = exportedTranscriptOf(rawId)
    const curMax = maxStepIndex(base.steps)
    const pending = unexportedTurns.get(rawId)
    const priorPending = pending && curMax <= pending.baseMaxIndex ? pending.steps : []
    const baseMax = maxStepIndex([...base.steps, ...priorPending])
    turn.priorPending = priorPending
    turn.exportedBaseMax = curMax
    turn.baseMaxIndex = baseMax
    turn.startedIso = new Date().toISOString()
    if (turn.clientMsgId && turn.userText) {
      sentMsgIds.set(`${rawId}:${baseMax + 1}`, { text: turn.userText, clientMsgId: turn.clientMsgId })
      while (sentMsgIds.size > 512) sentMsgIds.delete(sentMsgIds.keys().next().value)
    }
    promptFailures.delete(rawId)
    pendingTpsTurns.delete(rawId)
    clearRetry(turn.address)
    retries.delete(turn.address)
    promptTurns.set(pid, turn)
    rt.streamEnd(turn.address)
    syncTranscriptAppend(rawId)
  }

  async function send(params, inherited) {
    checkProtection()
    const slot = inherited || (pro && pro.reserve(ownedId(params.session_id)))
    let handedOff = false
    return busyCall(async () => {
      const rawId = ownedId(params.session_id)
      const pid = toPersonaId(rawId)
      if (slot?.prior) await slot.prior
      if (pro) {
        checkProtection()
        pro.admit(rawId)
        if (reload.has(rawId)) throw recoveryError()
      }
      if (rewinding.has(pid)) throw new RpcError('The conversation is being rewound', 'rewind_busy')
      const request = pro && (params.client_msg_id || randomUUID())
      if (pro && pro.db.prepare('SELECT 1 FROM turns WHERE raw=? AND request=?').get(rawId, request)) return
      completedTurns.delete(pid)
      if (archived.has(rawId)) throw new Error('Antigravity session is closed')
      const cwd = sessionCwds.get(rawId) || home
      const isAsst = Boolean(params.assistant) || assistants.has(pid) || isAssistantDir(cwd)
      if (isAsst) assistants.add(pid)

      await retryStaleModels(async () => {
        await loadSession(rawId, cwd, mcpServersFor(params.session_id, isAsst))
        await applySessionOptions(rawId, {
          model: params.model,
          permission_mode: params.mode,
          effort: params.effort,
        })
      })

      if (rewinding.has(pid)) throw new RpcError('The conversation is being rewound', 'rewind_busy')

      const blocks = []
      let fullText = params.text || ''
      if (typeof params.context === 'string' && params.context.trim()) {
        const ctx = params.context.trim()
        const wrapped =
          contextWrapped(ctx)
            ? ctx
            : `<persona-context>\n${ctx}\n</persona-context>`
        fullText = `${wrapped}\n\n${fullText}`
      }
      if (fullText) {
        blocks.push({ type: 'text', text: fullText })
      }
      if (Array.isArray(params.images)) {
        for (const img of params.images) {
          if (img?.data) {
            blocks.push({
              type: 'image',
              data: img.data,
              mimeType: img.media_type || img.mime || 'image/png',
            })
          }
        }
      }

      const generation = acp.generation
      if (pro) {
        pro.remember(rawId, params.session_id, cwd, isAsst, mcpServersFor(params.session_id, isAsst))
      }
      const prevTurn = activeTurns.get(pid)
      if (prevTurn?.pollTimer) clearInterval(prevTurn.pollTimer)
      const pollTimer = setInterval(() => syncTranscriptAppend(rawId), 400)
      const turnToken = Symbol('turn')
      const turn = {
        address: params.session_id,
        seq: nextTurnSeq++,
        userText: cleanUserText(params.text || ''),
        clientMsgId: typeof params.client_msg_id === 'string' && params.client_msg_id ? params.client_msg_id : undefined,
        streamingText: '',
        liveThinking: '',
        liveTools: [],
        liveRev: 0,
        thoughtTimer: undefined,
        priorPending: [],
        exportedBaseMax: undefined,
        baseMaxIndex: undefined,
        startedIso: '',
        failed: false,
        newMessage: false,
        startedAt: Date.now(),
        ttftSteps: [],
        pollTimer,
        token: turnToken,
      }
      try {
        if (!prevTurn && !archived.has(rawId)) beginLiveTurn(rawId, pid, turn)
        if (pro) {
          pro.begin(rawId, request, generation)
          publishSnapshot()
        }
      } catch (error) {
        clearInterval(pollTimer)
        if (promptTurns.get(pid) === turn) promptTurns.delete(pid)
        throw error
      }
      const prevPromise = prevTurn?.promise || Promise.resolve()
      leases++ // the turn's own lease, until it ends
      const promise = prevPromise
        .catch(() => {})
        .then(() => {
          if (pro && (!acp.proc || acp.generation !== generation)) throw recoveryError()
          if (archived.has(rawId)) return
          if (promptTurns.get(pid) !== turn) beginLiveTurn(rawId, pid, turn)
          turn.ttftPendingSince = Date.now()
          turn.ttftStep = 1
          turn.ttftFromTool = false
          if (pro) return acp.promptLoaded(rawId, blocks, generation)
          return acp.prompt(rawId, blocks)
        })
        .then(() => { if (pro) pro.complete(rawId, request) })
        .catch((err) => {
          turn.failed = true
          if (pro) {
            // Even a transport error after visible output can leave a child running.
            pro.active.delete(rawId)
            reload.add(rawId)
            scheduleRecovery()
          }
          if (!stopped && !cancelling.has(rawId)) {
            promptFailures.set(rawId, { input: inputKey(rawId), fields: {
              turn_error: err.message, turn_error_after_work: Boolean(turn.streamingText || turn.newMessage),
            } })
          }
          log(`agy prompt error (${pid}): ${err.message}`)
        })
        .finally(async () => {
          try {
            turn.settled = true
            if (promptTurns.get(pid) === turn) clearRetry(turn.address)
            clearTimeout(turn.thoughtTimer)
            turn.thoughtTimer = undefined
            if (!stopped && !(pro && turn.failed)) await readNativeError(rawId)
            // The turn is over: a card still waiting has nothing to answer for any more.
            const wasCancelled = cancelling.has(rawId)
            cancelling.delete(rawId)
            withdrawPermissionAsks(rawId, 'the turn ended')
            if (!stopped && !turn.failed && !wasCancelled && !archived.has(rawId) && turn.exportedBaseMax !== undefined) {
              const lastStep = turn.ttftSteps?.at(-1)
              if (lastStep) lastStep.outputSealed = true
              const exportedSteps = exportedTranscriptOf(rawId).steps
              if (turn.ttftSteps?.length && !emitTurnTps(pid, turn.ttftSteps, turn.exportedBaseMax, exportedSteps)) {
                pendingTpsTurns.set(rawId, { pid, baseMax: turn.exportedBaseMax, steps: turn.ttftSteps, at: Date.now() })
              }
              const curMax = maxStepIndex(exportedSteps)
              if (curMax <= turn.exportedBaseMax) {
                const settled = [...turn.priorPending, ...liveTurnSteps(turn)]
                if (turn.streamingText.trim()) {
                  settled.push({
                    step_index: (settled.length ? maxStepIndex(settled) : turn.baseMaxIndex) + 1,
                    type: 'PLANNER_RESPONSE',
                    source: 'MODEL',
                    status: 'DONE',
                    created_at: new Date().toISOString(),
                    content: turn.streamingText.trim(),
                  })
                }
                if (settled.length > 0) {
                  unexportedTurns.set(rawId, { baseMaxIndex: turn.exportedBaseMax, seq: turn.seq, steps: settled })
                }
              } else {
                unexportedTurns.delete(rawId)
              }
            }
            if (promptTurns.get(pid) === turn) {
              promptTurns.delete(pid)
              rt.streamEnd(turn.address)
            }
            if (activeTurns.get(pid)?.token === turnToken) {
              clearInterval(pollTimer)
              activeTurns.delete(pid)
              if (!(pro && turn.failed)) completedTurns.add(pid)
              syncTranscriptAppend(rawId)
              rt.sessionsChanged(0)
            }
          } finally {
            if (slot) slot.release()
            if (pro || isUltra) publishSnapshot()
            leases--
            onIdle()
          }
        })
      handedOff = true
      turn.promise = promise
      activeTurns.set(pid, turn)
      if (isUltra) publishSnapshot()
      rt.sessionsChanged(0)
    }).finally(() => { if (slot && !handedOff) slot.release() })
  }

  async function interrupt(params) {
    const rawId = ownedId(params.session_id)
    return busyCall(async () => {
      if (activeTurns.has(toPersonaId(rawId))) cancelling.add(rawId)
      withdrawPermissionAsks(rawId, 'interrupted')
      await acp.cancel(rawId)
    })
  }

  async function rename(params) {
    const rawId = ownedId(params.session_id)
    if (typeof params.title === 'string' && params.title.trim()) {
      sessionTitles.set(rawId, params.title.trim())
      rt.sessionsChanged()
    }
  }

  async function close(params) {
    const rawId = ownedId(params.session_id)
    return busyCall(async () => {
      if (pro) pro.admit(rawId)
      archived.add(rawId)
      unexportedTurns.delete(rawId)
      await interrupt(params)
      if (pro) await activeTurns.get(toPersonaId(rawId))?.promise
      if (pro) {
        try { pro.admit(rawId) } catch (error) { archived.delete(rawId); throw error }
        pro.db.prepare('DELETE FROM sessions WHERE raw=?').run(rawId)
        createdAt.delete(rawId)
        reload.delete(rawId)
      }
      await acp.closeSession(rawId)
      rt.sessionsChanged()
    })
  }

  async function rewind(params) {
    if (pro) pro.admit(ownedId(params.session_id))
    return busyCall(() => rewindConversation(params))
  }

  async function rewindConversation(params) {
    const rawId = ownedId(params.session_id)
    const pid = toPersonaId(rawId)
    if (params.restore !== 'conversation' || assistants.has(pid) || isAssistantDir(sessionCwds.get(rawId) || '')) {
      throw new RpcError('This session supports conversation rewind', 'rewind_unsupported')
    }
    if (typeof params.prompt !== 'string' || !params.prompt.trim() || !Number.isInteger(params.occurrence) || params.occurrence < 1 ||
        (params.prompts_after !== undefined && (!Number.isInteger(params.prompts_after) || params.prompts_after < 0))) {
      throw new RpcError('A rewind needs the message and its current position', 'bad_params')
    }
    if (rewinding.has(pid) || activeTurns.has(pid) || permissionAsks.get(rawId)?.size || nativeWorking(readConversationStates().get(rawId))) {
      throw new RpcError('Wait for the current turn to finish before rewinding', 'rewind_busy')
    }
    if (archived.has(rawId)) throw new RpcError('The session is closed', 'rewind_unsupported')
    rewinding.add(pid)
    try {
      const cwd = sessionCwds.get(rawId) || home
      await loadSession(rawId, cwd, mcpServersFor(pid, false))
      const snapshot = await acp.nativeRequest('GetCascadeTrajectory', { cascadeId: rawId,
        verbosity: 'CLIENT_TRAJECTORY_VERBOSITY_PROD_UI', trajectoryVerbosity: 'CLIENT_TRAJECTORY_VERBOSITY_PROD_UI', disableRehydration: true })
      if (snapshot.trajectory?.cascadeId !== rawId) throw new RpcError('The native conversation changed', 'rewind_mismatch')
      if (snapshot.status !== 'CASCADE_RUN_STATUS_IDLE') throw new RpcError('The native conversation is busy', 'rewind_busy')
      const squash = (text) => text.replace(/\s+/g, '')
      const exported = readTranscript(brainDirOf(rawId), true).steps
      const inputs = (snapshot.trajectory.steps || []).flatMap((step, index) =>
        step.type === 'CORTEX_STEP_TYPE_USER_INPUT' && step.metadata?.source === 'CORTEX_STEP_SOURCE_USER_EXPLICIT'
          ? [{ index, text: cleanUserText((step.userInput?.items || []).map((item) => item.text || '').join('\n')),
              shown: cleanUserText(exported.find((entry) => entry.step_index === index)?.content) }] : [])
      const matches = inputs.filter((input) => {
        const shown = input.shown || input.text
        // Plan mode exports its /plan command, while the trajectory keeps the original words.
        return squash(shown) === squash(params.prompt) && squash(shown.replace(/^\/plan\s+/, '')) === squash(input.text)
      })
      const target = matches.at(-params.occurrence)
      if (!target || (params.prompts_after !== undefined && inputs.length - 1 - inputs.indexOf(target) !== params.prompts_after)) {
        throw new RpcError('The selected message moved. Reload the conversation before rewinding', 'rewind_mismatch')
      }
      const before = transcriptOf(rawId)
      unexportedTurns.delete(rawId)
      for (const k of sentMsgIds.keys()) if (k.startsWith(`${rawId}:`)) sentMsgIds.delete(k)
      lastPushedHistory.set(pid, before.history)
      lastPushedSeq.set(pid, stepsToItems(before.steps).toSeq)
      await acp.nativeRequest('RevertToCascadeStep', { cascadeId: rawId, stepIndex: target.index - 1,
        conversationOnly: true, suppressErrorStep: true })
      const after = await acp.nativeRequest('GetCascadeTrajectory', { cascadeId: rawId, disableRehydration: true })
      if (after.trajectory?.cascadeId !== rawId || (after.trajectory.steps || []).length !== target.index) {
        throw new RpcError('The native conversation changed during rewind. Reload its history', 'rewind_failed')
      }
      rememberCut(rawId, readTranscript(brainDirOf(rawId), true), target.index)
      // Native exports retain the old branch until replacement steps arrive. Its durable summary supplies the cut.
      const deadline = Date.now() + 5000
      while (readConversationStates().get(rawId)?.step_count !== target.index) {
        if (Date.now() >= deadline) throw new RpcError('The native rewind completed and its history is still synchronizing', 'rewind_failed')
        await new Promise((resolve) => setTimeout(resolve, 50))
      }
      rt.streamEnd(params.session_id)
      syncTranscriptAppend(rawId)
      rt.sessionsChanged()
      return { prompt: target.text, restore: 'conversation', code_restored: false, input_cleared: true }
    } finally {
      rewinding.delete(pid)
      onIdle()
    }
  }

  async function modes(params) {
    if (pro) pro.admit(ownedId(params.session_id))
    return busyCall(async () => {
      const rawId = ownedId(params.session_id)
      if (archived.has(rawId)) throw new Error('Antigravity session is closed')
      if (params.model && (activeTurns.has(toPersonaId(rawId)) || nativeWorking(readConversationStates().get(rawId)))) {
        throw new Error('Antigravity session is busy')
      }
      const cwd = sessionCwds.get(rawId) || home
      await retryStaleModels(async () => {
        await loadSession(rawId, cwd, mcpServersFor(toPersonaId(rawId), assistants.has(toPersonaId(rawId))))
        await applySessionOptions(rawId, {
          model: params.model,
          permission_mode: params.permission_mode,
          effort: params.effort,
        })
      })
      rt.sessionsChanged()
    })
  }

  /** No lease, replacement, owned ACP turn, probe, rewind or phone card is in flight. */
  function idle() {
    return !(pro && pro.tails.size) && leases === 0 && !recycling && activeTurns.size === 0 && rewinding.size === 0 && checkTurns.size === 0 && !rt.busy()
  }

  /** Resolves once agy is gone. */
  function stop() {
    if (stopped) return acp.stop()
    stopped = true
    if (stopQuota) stopQuota()
    if (ultraQuota) ultraQuota.stop()
    clearTimeout(recoveryTimer)
    catalogAbort.abort()
    // A turn's transcript poll would otherwise keep running; acp.stop() fails the prompts themselves.
    for (const turn of activeTurns.values()) {
      clearInterval(turn.pollTimer)
      clearTimeout(turn.thoughtTimer)
    }
    const settling = pro ? [...pro.tails.values(), ...[...activeTurns.values()].map(turn => turn.promise)] : []
    activeTurns.clear()
    promptTurns.clear()
    unexportedTurns.clear()
    pendingTpsTurns.clear()
    const gone = acp.stop()
    return pro ? Promise.allSettled([gone, ...settling]).then(() => pro.db.close()) : gone
  }

  // The two older releases used different spellings in the same Pro store. Remember
  // newly issued scoped IDs across restarts so they never acquire a historical alias.
  const scopedDir = join(agyDir, '.persona-scoped-ids')
  function isNew(raw) {
    return createdAt.has(raw) || !!statSync(join(scopedDir, raw), { throwIfNoEntry: false })
  }

  function hasSession(raw) {
    if (createdAt.has(raw)) return true
    const logs = join(brainDirOf(raw), '.system_generated', 'logs')
    for (const name of ['transcript_full.jsonl', 'transcript.jsonl']) {
      if (statSync(join(logs, name), { throwIfNoEntry: false })?.isFile()) return true
    }
    const path = join(agyDir, 'conversation_summaries.db')
    if (!statSync(path, { throwIfNoEntry: false })) return false
    // Any failure to inspect a store must refuse delivery rather than treating that store as empty.
    const db = new DatabaseSync(path, { readOnly: true })
    try {
      return !!db.prepare('SELECT 1 FROM conversation_summaries WHERE conversation_id = ? LIMIT 1').get(raw)
    } finally {
      db.close()
    }
  }

  return {
    sharedPro: Boolean(pro),
    hasSession,
    isNew,
    driver: { listSessions, items, cursor, item, image, send, interrupt, start, rename, close, modes, models, check, rewind, watchChanged },
    idle,
    stop,
  }
}
