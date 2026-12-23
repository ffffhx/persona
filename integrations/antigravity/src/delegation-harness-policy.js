import { readFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { dirname, join } from 'node:path'

export const HARNESS_PLUGIN = 'persona-delegation-harness'
export const PASS = Object.freeze({ decision: 'ask' })
export const REGISTRY_FILE = 'main-sessions.json'
export const HARNESS_DEFAULTS = Object.freeze({
  enabled: true,
  maxLocalReads: 3,
  maxTurnDurationMs: 25_000,
  exemptSkillAndMcpReads: true,
  maxExemptReads: 12,
})

const CONV_ID_RE = /^[a-z0-9_-]{8,80}$/i
const BRAIN_UUID_RE = /[/\\]brain[/\\]([\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12})[/\\]/i

const BLOCKED_LOCAL_TOOLS = new Set([
  'run_command', 'bash', 'execute_command', 'shell', 'send_command_input',
  'terminal', 'command_status', 'read_terminal', 'powershell',
  'write_file', 'write_to_file', 'edit_file', 'edit', 'multiedit',
  'replace_file_content', 'multi_replace_file_content', 'notebook_edit', 'notebookedit',
])

const LOCAL_READ_TOOLS = new Set([
  'read_file', 'view_file', 'view_file_outline', 'view_code_item', 'view_content_chunk',
  'grep_search', 'grep', 'glob', 'find_by_name', 'find_files', 'search_files',
  'list_dir', 'list_directory', 'search_web', 'read_url_content', 'web_fetch', 'web_search',
])

const ALWAYS_ALLOWED_PREFIXES = [
  'mcp__persona__', 'mcp_persona_', 'mcp__jarvis__', 'mcp_jarvis_',
  'task_', 'agent_', 'agents_', 'kb_', 'larkx_', 'inbox_', 'ask_user',
  'notify_user', 'phone_', 'mail_', 'todo_', 'schedule_', 'conversation_',
  'persona_', 'supervision_', 'interaction_', 'view_', 'health', 'extension_',
]

const ALWAYS_ALLOWED_EXACT = new Set([
  'list_followups', 'cancel_followup', 'watch_source', 'list_places', 'save_place',
  'secret_run', 'update_steps', 'ask_question', 'manage_task', 'manage_subagents',
  'send_message', 'schedule',
])

const PERSONA_MCP_SERVER_RE = /^(?:persona(?:_[0-9a-f]{8,16})?|persona_a2a|jarvis(?:_[0-9a-f]{8,16})?)$/i
const EXEMPT_MCP_PATH_RE = /(?:^|\/)(?:\.gemini\/)?antigravity-cli\/mcp\//i
const EXEMPT_SKILL_PATH_RE = /(?:(?:^|\/)(?:\.agents|\.agent|builtin)\/skills\/|\/skill\.md$)/i

export function parseBoolEnv(raw) {
  if (typeof raw !== 'string') return undefined
  const s = raw.trim().toLowerCase()
  if (!s) return undefined
  if (s === '0' || s === 'false' || s === 'off' || s === 'no') return false
  if (s === '1' || s === 'true' || s === 'on' || s === 'yes') return true
  return undefined
}

function posInt(value, fallback) {
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : fallback
}

export function normalizeToolName(raw) {
  if (typeof raw !== 'string') return ''
  let s = raw.trim().toLowerCase()
  if (s.startsWith('default_api:')) s = s.slice('default_api:'.length)
  if (s.startsWith('cortex_step_type_')) s = s.slice('cortex_step_type_'.length)
  return s
}

export function normalizeId(raw) {
  if (typeof raw !== 'string') return ''
  const s = raw.trim().toLowerCase()
  return CONV_ID_RE.test(s) ? s : ''
}

function normalizeToolList(list) {
  if (!Array.isArray(list)) return []
  const out = []
  for (const item of list) {
    const t = normalizeToolName(item)
    if (t && !out.includes(t)) out.push(t)
  }
  return out
}

export function readJsonSafe(filePath) {
  if (!filePath) return null
  try {
    const parsed = JSON.parse(readFileSync(filePath, 'utf8'))
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : null
  } catch {
    return null
  }
}

export function conversationKey(payload, env) {
  const transcript = payload?.transcriptPath || payload?.transcript_path
  for (const cand of [
    payload?.conversationId,
    payload?.conversation_id,
    payload?.cascadeId,
    payload?.sessionId,
    payload?.session_id,
    typeof transcript === 'string' && BRAIN_UUID_RE.exec(transcript)?.[1],
    env?.ANTIGRAVITY_CONVERSATION_ID,
  ]) {
    const id = normalizeId(cand)
    if (id) return id
  }
  return ''
}

function defaultConfigPath(env) {
  const explicit = typeof env?.PERSONA_MAIN_ASSISTANT_HARNESS_CONFIG === 'string'
    ? env.PERSONA_MAIN_ASSISTANT_HARNESS_CONFIG.trim()
    : ''
  if (explicit) return explicit
  const personaHome = typeof env?.PERSONA_HOME === 'string' && env.PERSONA_HOME.trim()
    ? env.PERSONA_HOME.trim()
    : join(env?.HOME || homedir(), '.persona')
  return join(personaHome, 'main-assistant-harness.json')
}

export function loadHarnessConfig(opts = {}) {
  const env = opts.env ?? process.env
  const fileCfg = readJsonSafe(opts.configPath || defaultConfigPath(env)) || {}
  const sessionCfg = opts.sessionConfig && typeof opts.sessionConfig === 'object' ? opts.sessionConfig : {}
  const pick = (sk, fk, fb) =>
    sessionCfg[sk] !== undefined ? sessionCfg[sk]
      : sessionCfg[fk] !== undefined ? sessionCfg[fk]
        : fileCfg[sk] !== undefined ? fileCfg[sk]
          : fileCfg[fk] !== undefined ? fileCfg[fk]
            : fb

  let enabled = Boolean(pick('enabled', 'enabled', HARNESS_DEFAULTS.enabled))
  const envEnabled = parseBoolEnv(env?.PERSONA_MAIN_ASSISTANT_HARNESS)
  if (envEnabled !== undefined) enabled = envEnabled

  const envExempt = parseBoolEnv(env?.PERSONA_MAIN_ASSISTANT_EXEMPT_SKILL_MCP)
  return {
    enabled,
    maxLocalReads: posInt(
      env?.PERSONA_MAIN_ASSISTANT_MAX_LOCAL_READS ?? pick('maxLocalReads', 'max_local_reads', HARNESS_DEFAULTS.maxLocalReads),
      HARNESS_DEFAULTS.maxLocalReads,
    ),
    maxTurnDurationMs: posInt(
      env?.PERSONA_MAIN_ASSISTANT_MAX_TURN_DURATION_MS ?? pick('maxTurnDurationMs', 'max_turn_duration_ms', HARNESS_DEFAULTS.maxTurnDurationMs),
      HARNESS_DEFAULTS.maxTurnDurationMs,
    ),
    exemptSkillAndMcpReads: envExempt !== undefined
      ? envExempt
      : Boolean(pick('exemptSkillAndMcpReads', 'exempt_skill_and_mcp_reads', HARNESS_DEFAULTS.exemptSkillAndMcpReads)),
    maxExemptReads: posInt(
      env?.PERSONA_MAIN_ASSISTANT_MAX_EXEMPT_READS ?? pick('maxExemptReads', 'max_exempt_reads', HARNESS_DEFAULTS.maxExemptReads),
      HARNESS_DEFAULTS.maxExemptReads,
    ),
    extraBlockedTools: normalizeToolList(pick('extraBlockedTools', 'extra_blocked_tools', [])),
    extraAllowedTools: normalizeToolList(pick('extraAllowedTools', 'extra_allowed_tools', [])),
  }
}

function readSupervisionMeta(stateDir, conversationId) {
  if (!stateDir || !conversationId) return null
  const agyDir = dirname(stateDir)
  if (!agyDir || agyDir === stateDir) return null
  return readJsonSafe(join(agyDir, 'persona-supervision', conversationId, '.policy-meta.json'))
}

export function identifySession(payload, stateDir, opts = {}) {
  const env = opts.env ?? process.env
  const id = conversationKey(payload, env)
  if (parseBoolEnv(env?.PERSONA_AGENT) === true || parseBoolEnv(env?.PERSONA_GUEST) === true) {
    return { isMain: false, source: 'worker_or_guest_env', conversationId: id }
  }
  if (id && stateDir) {
    const entry = readJsonSafe(join(stateDir, REGISTRY_FILE))?.sessions?.[id]
    if (entry && typeof entry === 'object') {
      return entry.role === 'main'
        ? { isMain: true, source: 'registry', conversationId: id, sessionConfig: entry.harness }
        : { isMain: false, source: `registry_${entry.role || 'non_main'}`, conversationId: id }
    }
    const meta = readSupervisionMeta(stateDir, id)
    if (meta) {
      const role = typeof meta.role === 'string' ? meta.role.trim().toLowerCase() : ''
      const key = typeof meta.key === 'string' ? meta.key.trim().toLowerCase() : ''
      if (role === 'main' || key.endsWith(':main')) return { isMain: true, source: 'supervision_meta', conversationId: id }
      if (role || key) return { isMain: false, source: 'supervision_meta_non_main', conversationId: id }
    }
  }
  if (parseBoolEnv(env?.PERSONA_MAIN_ASSISTANT) === true) {
    const pinned = normalizeId(env?.PERSONA_MAIN_ASSISTANT_CONVERSATION_ID)
    if (!pinned || (id && pinned === id)) return { isMain: true, source: 'env', conversationId: id }
    return { isMain: false, source: 'env_conversation_mismatch', conversationId: id }
  }
  return { isMain: false, source: 'not_main', conversationId: id }
}

function extractTargetPath(args) {
  if (!args || typeof args !== 'object') return ''
  for (const key of ['Path', 'AbsolutePath', 'path', 'file_path', 'TargetFile', 'FilePath', 'DirectoryPath', 'SearchPath']) {
    if (typeof args[key] === 'string' && args[key].trim()) return args[key].trim()
  }
  return ''
}

function isExemptReadPath(filePath) {
  if (!filePath) return false
  const normalized = filePath.replace(/\\/g, '/')
  return EXEMPT_MCP_PATH_RE.test(normalized) || EXEMPT_SKILL_PATH_RE.test(normalized)
}

export function classifyTool(rawToolName, toolArgs, config) {
  const tool = normalizeToolName(rawToolName)
  if (!tool) return { kind: 'passthrough', tool: '' }
  if (config.extraAllowedTools?.includes(tool)) return { kind: 'allow_delegation', tool }
  if (tool === 'call_mcp_tool' || tool === 'list_resources' || tool === 'read_resource') {
    const server = String(toolArgs?.ServerName ?? toolArgs?.server_name ?? toolArgs?.server ?? '').trim()
    if (PERSONA_MCP_SERVER_RE.test(server)) return { kind: 'allow_delegation', tool }
  }
  if (ALWAYS_ALLOWED_EXACT.has(tool) || ALWAYS_ALLOWED_PREFIXES.some((prefix) => tool.startsWith(prefix))) {
    return { kind: 'allow_delegation', tool }
  }
  if (BLOCKED_LOCAL_TOOLS.has(tool) || config.extraBlockedTools?.includes(tool)) {
    return { kind: 'block_layer1', tool }
  }
  if (LOCAL_READ_TOOLS.has(tool)) {
    const targetPath = extractTargetPath(toolArgs)
    if (config.exemptSkillAndMcpReads && (tool === 'read_file' || tool === 'view_file') && isExemptReadPath(targetPath)) {
      return { kind: 'exempt_read', tool, path: targetPath }
    }
    return { kind: 'budget_read', tool, path: targetPath }
  }
  return { kind: 'passthrough', tool }
}
