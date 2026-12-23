#!/usr/bin/env node
/**
 * Layer 3 contract validator for Feishu realtime listener -> Main Assistant relays.
 * Ensures background listener never sends raw [larkx-realtime] payloads, local media paths,
 * or open-ended code/draft investigation prompts into the Main Assistant conversation.
 */

const ALLOWED_RELAY_TYPES = new Set([
  'L3_DECISION_NEEDED',
  'COMPLETED_SUMMARY',
  'P0_BLOCKER',
])

const FORBIDDEN_PATTERNS = [
  {
    code: 'raw_larkx_realtime',
    re: /\[larkx-realtime\]/i,
    message: 'Do not relay raw [larkx-realtime] batches into Main; process and filter in background listener.',
  },
  {
    code: 'local_media_path',
    re: /(?:\/\.system_generated\/steps\/\d+\/media_\d+\.[a-z0-9]+|\bmedia_\d+\.(?:jpg|jpeg|png|webp|gif)\b)/i,
    message: 'Do not forward local screenshot/media paths to Main; inspect images with larkx_media inside the background listener.',
  },
  {
    code: 'open_investigation_request',
    re: /(?:请主对话(?:顺带留意|查一下|看下|排查|起草|回复|核查|确认一下代码)|麻烦主对话(?:查|看|写|起草))/i,
    message: 'Do not ask Main to run code investigation or draft replies; dispatch a task_plan worker or create inbox_draft directly in the background listener.',
  },
]

export function validateFeishuRelayPayload(text) {
  const violations = []
  if (typeof text !== 'string' || !text.trim()) {
    return { ok: false, relayType: '', violations: [{ code: 'empty_payload', message: 'Relay payload must be a non-empty string.' }] }
  }

  const typeMatch = /^\s*RELAY_TYPE:\s*([A-Z0-9_]+)\s*$/m.exec(text)
  const relayType = typeMatch ? typeMatch[1] : ''
  if (!relayType || !ALLOWED_RELAY_TYPES.has(relayType)) {
    violations.push({
      code: 'missing_or_invalid_relay_type',
      message: `Relay must declare RELAY_TYPE: ${[...ALLOWED_RELAY_TYPES].join(' | ')}.`,
    })
  }

  if (relayType === 'COMPLETED_SUMMARY' && !/^\s*ACTION_IN_MAIN:\s*NONE\s*$/m.test(text)) {
    violations.push({
      code: 'missing_no_action_marker',
      message: 'COMPLETED_SUMMARY relays must declare ACTION_IN_MAIN: NONE so Main executes 0 tools.',
    })
  }

  for (const rule of FORBIDDEN_PATTERNS) {
    if (rule.re.test(text)) {
      violations.push({ code: rule.code, message: rule.message })
    }
  }

  return { ok: violations.length === 0, relayType, violations }
}
