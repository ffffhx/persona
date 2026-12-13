const GENERIC_AGENT_ERROR_RE = /^agent execution terminated due to error\.?$/i
const STREAMED_ERROR_RE = /^⚠ ([A-Z][A-Z_]* \(code (\d{3})\): [^\n]+)$/
// The model service's bare HTTP 400: its whole generic message and nothing that names a cause (no ErrorInfo reason, no
// BadRequest field violation, no other words). Seen ending a turn that planned tool calls none of which ran; the same
// conversation usually goes on when asked again, so it is not the user's to fix like a 400 that names its cause.
const BARE_INVALID_ARGUMENT_RE = /^(?:INVALID_ARGUMENT \(code 400\): )?Request contains an invalid argument\.?$/

function isObjectRecord(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function bareInvalidArgument(text, details, providerMessage) {
  if (!BARE_INVALID_ARGUMENT_RE.test(text.trim())) return false
  if (providerMessage !== undefined && !(typeof providerMessage === 'string' && BARE_INVALID_ARGUMENT_RE.test(providerMessage.trim()))) {
    return false
  }
  return details.every(
    (entry) =>
      isObjectRecord(entry) &&
      !(typeof entry.reason === 'string' && entry.reason) &&
      (Array.isArray(entry.fieldViolations) ? entry.fieldViolations.length === 0 : entry.fieldViolations == null),
  )
}

function applyHttpErrorClassification(info, errorCode, entries = [], providerMessage) {
  if (errorCode === 400 && !info.turn_error_kind && !info.turn_error_code && bareInvalidArgument(info.turn_error, entries, providerMessage)) {
    info.turn_error_kind = 'transient'
    info.turn_error_code = 'upstream_invalid_argument'
    return
  }
  if (errorCode === 429) info.turn_error_code = 'rate_limited'
  if (errorCode >= 400 && errorCode < 500 && ![401, 408, 429].includes(errorCode) && !info.turn_error_kind) {
    info.turn_error_kind = 'user'
    const reason = entries.find((entry) => typeof entry?.reason === 'string' && entry.reason)?.reason
    if (typeof reason === 'string' && !info.turn_error.includes(reason)) {
      info.turn_error += ` (${reason})`
    }
  }
}

// Native JSONL exports can omit error steps that remain in the conversation service.
export function nativeErrorStep(step, index, recoverOpts) {
  if (step?.type !== 'CORTEX_STEP_TYPE_ERROR_MESSAGE') return null
  if (['CORTEX_STEP_STATUS_CANCELLED', 'CORTEX_STEP_STATUS_CANCELED'].includes(step.status)) return null
  const error = step.errorMessage?.error
  if (!error) return null
  const specificFallback = [error.shortError, error.modelErrorMessage].find(
    (candidate) => typeof candidate === 'string' && Boolean(candidate.trim()),
  )
  let text = error.userErrorMessage || error.modelErrorMessage || error.shortError
  if (typeof text === 'string' && GENERIC_AGENT_ERROR_RE.test(text.trim()) && specificFallback) {
    text = specificFallback
  }
  if (typeof text !== 'string' || !text.trim()) return null
  const info = { turn_error: text.trim() }
  let details
  try { details = typeof error.details === 'string' ? JSON.parse(error.details) : error.details } catch {}
  const errorContainer = isObjectRecord(details) && isObjectRecord(details.error) ? details.error : undefined
  const entries = Array.isArray(errorContainer?.details) ? errorContainer.details : []
  const quota = entries.find((entry) => entry?.reason === 'QUOTA_EXHAUSTED')
  const reset = quota?.metadata?.quotaResetTimeStamp
  if (typeof reset === 'string' && Number.isFinite(Date.parse(reset))) {
    info.turn_error_kind = 'usage_limit'
    info.turn_error_resets_at = new Date(reset).toISOString()
  }
  applyHttpErrorClassification(info, Number(error.errorCode), entries, errorContainer?.message)
  if (recoverOpts?.recover && recoverOpts.tools?.length && info.turn_error_code === 'upstream_invalid_argument') {
    info.turn_error += ` (not run: ${recoverOpts.tools.join(', ')})`
  }
  return {
    step_index: index,
    type: 'ERROR_MESSAGE',
    status: 'DONE',
    created_at: step.metadata?.createdAt,
    content: info.turn_error,
    turn_error: info,
  }
}

export function streamedErrorInfo(text) {
  const trimmed = typeof text === 'string' ? text.trim() : ''
  const match = trimmed ? STREAMED_ERROR_RE.exec(trimmed) : null
  if (!match?.[1]) return null
  const info = { turn_error: match[1] }
  applyHttpErrorClassification(info, Number(match[2]))
  return info
}
