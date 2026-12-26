import { normalizeStepStatus, normalizeStepType } from "./errors.js";

const DEFAULT_LIVE_THROTTLE_MS = 600;
const DEFAULT_LIVE_HEARTBEAT_MS = 5000;

export interface LiveStepLike {
  type?: string;
  step_index?: number;
  status?: string;
  error?: unknown;
  content?: unknown;
  thinking?: unknown;
  tool_calls?: readonly unknown[];
  output_tokens?: number | string;
  usage?: {
    output_tokens?: number | string;
  };
}

/** A model request agy is retrying on its own: its error without agy's "API error (attempt N):" prefix, and the
 *  attempt now running. agy does not say how many attempts it will make, so there is no maximum. */
export interface LiveRetry {
  error: string;
  attempt: number;
}

export interface LivePayload {
  at: string;
  verb?: string;
  elapsed_s?: number;
  tokens_down?: number;
  thinking?: boolean;
  paused?: boolean;
  retry_error?: string;
  retry_attempt?: number;
}

export interface TurnLiveTrackerOptions {
  startedAtMs?: number;
  throttleMs?: number;
  heartbeatMs?: number;
  now?: () => number;
  isWatching?: () => boolean;
  onEmit?: (payload: LivePayload | null) => boolean | void;
}

export interface TurnLiveTracker {
  readonly closed: boolean;
  readonly tokensDown: number;
  readonly paused: boolean;
  readonly thinking: boolean;
  onChunk(kind: string, text: string): void;
  onToolStart(toolCallId?: string): void;
  onToolEnd(toolCallId?: string): void;
  retry(next: LiveRetry | null): boolean;
  calibrate(realTotal: number): boolean;
  syncWatch(): boolean;
  end(): void;
}

export function estimateChunkTokens(text: string): number {
  if (typeof text !== "string" || !text) return 0;
  let total = 0;
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        total += 1;
        i++;
        continue;
      }
    }
    if (
      (c >= 0x3000 && c <= 0x30ff) ||
      (c >= 0x3400 && c <= 0x4dbf) ||
      (c >= 0x4e00 && c <= 0x9fff) ||
      (c >= 0xac00 && c <= 0xd7af) ||
      (c >= 0xf900 && c <= 0xfaff) ||
      (c >= 0xff00 && c <= 0xffef)
    ) {
      total += 0.85;
    } else if (c === 0x0a || c === 0x0d) {
      total += 0.5;
    } else if (c === 0x20 || c === 0x09) {
      total += 0.15;
    } else if ((c >= 0x30 && c <= 0x39) || (c >= 0x41 && c <= 0x5a) || (c >= 0x61 && c <= 0x7a)) {
      total += 0.25;
    } else if (c < 0x80) {
      total += 0.45;
    } else {
      total += 0.6;
    }
  }
  return total;
}

export function turnOutputTokensFromSteps(steps: readonly LiveStepLike[] | undefined | null, baseMax = -1): number {
  if (!Array.isArray(steps) || !steps.length) return 0;
  let total = 0;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i];
    if (!step || normalizeStepType(step.type) !== "PLANNER_RESPONSE") continue;
    const idx = typeof step.step_index === "number" && Number.isInteger(step.step_index) ? step.step_index : i;
    if (idx <= baseMax) continue;
    const topOut = step.output_tokens !== "" && step.output_tokens != null ? Number(step.output_tokens) : NaN;
    const nestedOut = step.usage?.output_tokens !== "" && step.usage?.output_tokens != null ? Number(step.usage.output_tokens) : NaN;
    const out = Number.isFinite(topOut) && topOut > 0 ? topOut : nestedOut;
    if (Number.isFinite(out) && out > 0) total += Math.floor(out);
  }
  return total;
}

// agy's transcript records each failed model request it retries as an ERROR_MESSAGE whose error reads
// "API error (attempt 1): stream reading error: unexpected EOF"; the retry follows a few seconds later.
const AGY_RETRY_RE = /^API error \(attempt (\d+)\):[ \t]*([\s\S]*)$/;

function failedStatus(status: unknown): boolean {
  const norm = normalizeStepStatus(status);
  return norm === "ERROR" || norm === "CANCELLED" || norm === "CANCELED";
}

/** The retry agy is in after the turn's newest steps (those past `baseMax`), or null. An ERROR_MESSAGE with agy's
 *  retry prefix starts one; the failed model step written with it does not end it; any other step does (the retry
 *  produced something), and so does an error without the prefix (agy gave up). */
export function turnRetryFromSteps(steps: readonly LiveStepLike[] | undefined | null, baseMax = -1): LiveRetry | null {
  if (!Array.isArray(steps) || !steps.length) return null;
  let retry: LiveRetry | null = null;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i];
    if (!step) continue;
    const idx = typeof step.step_index === "number" && Number.isInteger(step.step_index) ? step.step_index : i;
    if (idx <= baseMax) continue;
    const type = normalizeStepType(step.type);
    if (type === "ERROR_MESSAGE") {
      const text = typeof step.error === "string" && step.error ? step.error : typeof step.content === "string" ? step.content : "";
      const m = AGY_RETRY_RE.exec(text.trim());
      const failed = m ? Number(m[1]) : 0;
      retry = m && Number.isSafeInteger(failed) && failed >= 1 ? { error: (m[2] ?? "").trim(), attempt: failed + 1 } : null;
      continue;
    }
    if (type === "PLANNER_RESPONSE" && failedStatus(step.status)) continue;
    retry = null;
  }
  return retry;
}

export function createTurnLiveTracker({
  startedAtMs = Date.now(),
  throttleMs = DEFAULT_LIVE_THROTTLE_MS,
  heartbeatMs = DEFAULT_LIVE_HEARTBEAT_MS,
  now = Date.now,
  isWatching = () => true,
  onEmit = () => false,
}: TurnLiveTrackerOptions = {}): TurnLiveTracker {
  let estFloat = 0;
  let calibratedTotal = 0;
  let tokensDown = 0;
  let thinking = false;
  let paused = false;
  let verb = "";
  let retrying: LiveRetry | null = null;
  let hasActivity = false;
  let hasEmitted = false;
  let closed = false;
  let lastEmitMs = -Infinity;
  let lastEmitAtIso = "";
  let emitTimer: ReturnType<typeof setTimeout> | undefined;
  let heartbeatTimer: ReturnType<typeof setTimeout> | undefined;
  const activeTools = new Set<string>();

  function clearTimers(): void {
    if (emitTimer) {
      clearTimeout(emitTimer);
      emitTimer = undefined;
    }
    if (heartbeatTimer) {
      clearTimeout(heartbeatTimer);
      heartbeatTimer = undefined;
    }
  }

  function scheduleHeartbeat(): void {
    if (heartbeatTimer) {
      clearTimeout(heartbeatTimer);
      heartbeatTimer = undefined;
    }
    if (closed || !paused || !hasEmitted || !(heartbeatMs > 0) || !isWatching()) return;
    heartbeatTimer = setTimeout(() => {
      heartbeatTimer = undefined;
      if (closed || !paused || !isWatching()) return;
      emitNow({ reuseAt: false });
    }, heartbeatMs);
    heartbeatTimer.unref?.();
  }

  function buildPayload(tNow: number, reuseAt: boolean): LivePayload {
    const elapsedS = Math.max(0, Math.floor((tNow - startedAtMs) / 1000));
    const at = reuseAt && lastEmitAtIso ? lastEmitAtIso : new Date(tNow).toISOString();
    const payload: LivePayload = { at };
    if (verb) payload.verb = verb;
    if (elapsedS > 0) payload.elapsed_s = elapsedS;
    if (tokensDown > 0) payload.tokens_down = tokensDown;
    if (retrying) {
      // A retry keeps the counters; it is not thinking while it waits for the model again (docs/protocol "Live status").
      payload.retry_error = retrying.error;
      payload.retry_attempt = retrying.attempt;
    } else if (thinking) payload.thinking = true;
    if (paused) payload.paused = true;
    return payload;
  }

  function emitNow({ reuseAt = false }: { reuseAt?: boolean } = {}): boolean {
    if (closed || !hasActivity) return false;
    if (emitTimer) {
      clearTimeout(emitTimer);
      emitTimer = undefined;
    }
    if (!isWatching()) {
      if (heartbeatTimer) {
        clearTimeout(heartbeatTimer);
        heartbeatTimer = undefined;
      }
      return false;
    }
    const tNow = now();
    const payload = buildPayload(tNow, reuseAt);
    const sent = onEmit(payload) !== false;
    if (sent) {
      hasEmitted = true;
      lastEmitMs = tNow;
      lastEmitAtIso = payload.at;
    }
    if (paused) scheduleHeartbeat();
    else if (heartbeatTimer) {
      clearTimeout(heartbeatTimer);
      heartbeatTimer = undefined;
    }
    return sent;
  }

  function scheduleEmit(): void {
    if (closed || !hasActivity || !isWatching()) return;
    const elapsed = now() - lastEmitMs;
    const wait = elapsed < 0 || elapsed >= throttleMs ? 0 : throttleMs - elapsed;
    if (wait === 0) {
      emitNow();
      return;
    }
    if (emitTimer) return;
    emitTimer = setTimeout(() => {
      emitTimer = undefined;
      emitNow();
    }, wait);
    emitTimer.unref?.();
  }

  return {
    get closed(): boolean {
      return closed;
    },
    get tokensDown(): number {
      return tokensDown;
    },
    get paused(): boolean {
      return paused;
    },
    get thinking(): boolean {
      return thinking;
    },
    onChunk(kind: string, text: string): void {
      if (closed || typeof text !== "string" || !text) return;
      hasActivity = true;
      const wasPaused = paused;
      const nextThinking = kind === "thought";
      const phaseChanged = wasPaused || thinking !== nextThinking || !hasEmitted || retrying !== null;
      retrying = null;
      activeTools.clear();
      paused = false;
      thinking = nextThinking;
      verb = nextThinking ? "Thinking" : "Generating";
      estFloat += estimateChunkTokens(text);
      const nextTokens = Math.max(tokensDown, calibratedTotal, Math.floor(estFloat));
      const becamePositive = tokensDown === 0 && nextTokens > 0;
      tokensDown = nextTokens;
      if (phaseChanged || becamePositive) emitNow();
      else scheduleEmit();
    },
    onToolStart(toolCallId?: string): void {
      if (closed) return;
      hasActivity = true;
      activeTools.add(toolCallId || "__tool__");
      const changed = !paused || thinking || verb !== "Working" || retrying !== null;
      retrying = null;
      paused = true;
      thinking = false;
      verb = "Working";
      if (changed) emitNow();
    },
    onToolEnd(toolCallId?: string): void {
      if (closed) return;
      if (toolCallId) activeTools.delete(toolCallId);
      else activeTools.clear();
    },
    retry(next: LiveRetry | null): boolean {
      if (closed) return false;
      const error = next && typeof next.error === "string" ? next.error.trim() : "";
      const attempt = next && Number.isSafeInteger(next.attempt) && next.attempt > 0 ? next.attempt : 0;
      const value = attempt > 0 ? { error: error || "API Error", attempt } : null;
      if (value?.error === retrying?.error && value?.attempt === retrying?.attempt) return false;
      retrying = value;
      if (value) hasActivity = true;
      return emitNow();
    },
    calibrate(realTotal: number): boolean {
      if (closed || !Number.isFinite(realTotal) || realTotal <= 0) return false;
      const total = Math.floor(realTotal);
      if (total <= calibratedTotal) return false;
      calibratedTotal = total;
      if (total > estFloat) estFloat = total;
      if (total <= tokensDown) return false;
      hasActivity = true;
      tokensDown = total;
      if (!verb) verb = paused ? "Working" : thinking ? "Thinking" : "Generating";
      // Reuse lastEmitAtIso so token-rate.ts applies the correction with gap <= 0 (zero TPS spike).
      emitNow({ reuseAt: Boolean(lastEmitAtIso) });
      return true;
    },
    syncWatch(): boolean {
      if (closed || !hasActivity) return false;
      return emitNow();
    },
    end(): void {
      if (closed) return;
      closed = true;
      clearTimers();
      if (hasEmitted) {
        hasEmitted = false;
        onEmit(null);
      }
    },
  };
}

import { randomBytes } from "node:crypto";
import { appendFileSync, mkdirSync, renameSync, statSync } from "node:fs";
import { dirname } from "node:path";

export const AGY_TPS_MIN_GEN_MS = 1_500;
export const AGY_TPS_THINKING_MIN_GEN_MS = 6_000;
const AGY_TPS_MAX_GEN_MS = 3_600_000;
const AGY_TPS_MAX_VALUE = 10_000;
const DEFAULT_TIMING_SPOOL_MAX_BYTES = 4 * 1024 * 1024;

export interface AgyTtftStep {
  step: number;
  sampleKey: string;
  model: string;
  ttftMs: number;
  ts: number;
  firstOutputAt: number;
  lastOutputAt: number;
  outputSealed: boolean;
  hasThought: boolean;
}

export interface AgyStepTpsMetric {
  outputTokens: number;
  genMs: number;
  tps: number;
}

/**
 * Align AGY's PLANNER_RESPONSE.output_tokens with the observed ACP streaming window (firstOutputAt -> lastOutputAt,
 * including agent_thought_chunk). Tool-containing responses are excluded from TPS enrichment because tool-call JSON
 * arguments are not streamed through ACP text/thought chunks; hidden-thinking burst bias is also filtered out.
 */
export function computeAgyStepTps(
  st: Partial<AgyTtftStep> | null | undefined,
  ps: LiveStepLike | null | undefined,
): AgyStepTpsMetric | null {
  if (
    st?.outputSealed ||
    (Array.isArray(ps?.tool_calls) && ps.tool_calls.length > 0) ||
    failedStatus(ps?.status) ||
    Boolean(ps?.error)
  ) {
    return null;
  }
  const outTokens = Number(ps?.output_tokens ?? ps?.usage?.output_tokens);
  const genMs = Number(st?.lastOutputAt) - Number(st?.firstOutputAt);
  const ttftMs = Number(st?.ttftMs);
  if (!Number.isFinite(outTokens) || outTokens <= 0) return null;
  if (!Number.isFinite(genMs) || !Number.isFinite(ttftMs) || ttftMs <= 0) return null;
  if (genMs < AGY_TPS_MIN_GEN_MS || genMs > AGY_TPS_MAX_GEN_MS) return null;
  const streamingDominatesTtft = genMs >= ttftMs * 2;
  const alignedThinkingStream =
    Boolean(st?.hasThought) && genMs >= AGY_TPS_THINKING_MIN_GEN_MS && genMs * 2 >= ttftMs;
  if (!streamingDominatesTtft && !alignedThinkingStream) return null;
  const tps = Math.round((outTokens / (genMs / 1000)) * 100) / 100;
  if (!Number.isFinite(tps) || tps <= 0 || tps > AGY_TPS_MAX_VALUE) return null;
  return { outputTokens: Math.trunc(outTokens), genMs, tps };
}

export interface TtftSamplePayload {
  session_id: string;
  ts: number;
  agent: string;
  launcher?: string;
  provider?: string;
  account?: string;
  endpoint?: string;
  model: string;
  ttft_ms: number;
  precision: string;
  sample_key: string;
  output_tokens?: number;
  gen_duration_ms?: number;
  tps?: number;
}

export interface TurnTtftTrackerOptions {
  rawId: string;
  pid: string;
  seq: number;
  runNonce?: string;
  getModel: () => string;
  getMeta?: () => { launcher?: string; provider?: string; account?: string; endpoint?: string };
  now?: () => number;
  onEmit?: (sample: TtftSamplePayload) => void;
}

export interface TurnTtftTracker {
  armInitial(): void;
  onChunk(kind: "thought" | "message"): void;
  onToolCall(toolCallId?: string, done?: boolean): void;
  onToolDone(toolCallId?: string): void;
  reportTps(steps: readonly LiveStepLike[] | undefined | null, baseMax?: number): boolean;
}

const SAME_RESPONSE_TOOL_BURST_MS = 100;

export function createTurnTtftTracker({
  rawId,
  pid,
  seq,
  runNonce,
  getModel,
  getMeta,
  now = Date.now,
  onEmit = () => {},
}: TurnTtftTrackerOptions): TurnTtftTracker {
  const turnNonce = (typeof runNonce === "string" && runNonce.trim()) || randomBytes(4).toString("hex");
  let pendingSince = 0;
  let rearmedByImmediateTool = false;
  let rearmedAt = 0;
  let stepNum = 1;
  let tpsReported = false;
  const steps: AgyTtftStep[] = [];
  const tools = new Map<string, boolean>();
  let toolAnonSeq = 0;

  function metaFields(): { launcher?: string; provider?: string; account?: string; endpoint?: string } {
    try {
      const m = getMeta?.();
      if (!m) return {};
      const out: { launcher?: string; provider?: string; account?: string; endpoint?: string } = {};
      if (m.launcher) out.launcher = m.launcher;
      if (m.provider) out.provider = m.provider;
      if (m.account) out.account = m.account;
      if (m.endpoint) out.endpoint = m.endpoint;
      return out;
    } catch {
      return {};
    }
  }

  function record(seal: boolean, thought: boolean): void {
    const tNow = now();
    if (!pendingSince) {
      const cur = steps[steps.length - 1];
      if (cur && !cur.outputSealed) {
        cur.lastOutputAt = tNow;
        if (thought) cur.hasThought = true;
        if (seal) cur.outputSealed = true;
      }
      return;
    }
    const ttftMs = Math.max(1, tNow - pendingSince);
    pendingSince = 0;
    rearmedByImmediateTool = false;
    rearmedAt = 0;
    const step = stepNum || 1;
    stepNum = step + 1;
    if (ttftMs > 300_000) return;
    const model = getModel() || "agy";
    const sampleKey = `agy:${rawId}:${turnNonce}:${seq}:${step}`;
    steps.push({
      step,
      sampleKey,
      model,
      ttftMs,
      ts: tNow,
      firstOutputAt: tNow,
      lastOutputAt: tNow,
      outputSealed: seal,
      hasThought: thought,
    });
    try {
      onEmit({
        session_id: pid,
        ts: tNow,
        agent: "agy",
        ...metaFields(),
        model,
        ttft_ms: ttftMs,
        precision: "stream_ttft",
        sample_key: sampleKey,
      });
    } catch {}
  }

  function maybeRearmAfterTools(fromImmediateTool = false): void {
    if (tools.size > 0) {
      for (const done of tools.values()) {
        if (!done) return;
      }
      const tNow = now();
      pendingSince = tNow;
      rearmedByImmediateTool = fromImmediateTool;
      rearmedAt = fromImmediateTool ? tNow : 0;
      if (stepNum < 2) stepNum = 2;
    }
  }

  function isUnsettledPlannerStatus(status: unknown): boolean {
    if (typeof status !== "string" || !status.trim()) return false;
    const norm = status.trim().toUpperCase().replace(/^CORTEX_STEP_STATUS_/, "");
    return norm === "RUNNING" || norm === "PENDING" || norm === "GENERATING" || norm === "UNSPECIFIED";
  }

  function isFailedEmptyPlannerStep(s: LiveStepLike): boolean {
    if (!failedStatus(s.status) && !s.error) return false;
    const hasText = typeof s.content === "string" && s.content.trim().length > 0;
    const hasThinking = typeof s.thinking === "string" && s.thinking.trim().length > 0;
    const hasTools = Array.isArray(s.tool_calls) && s.tool_calls.length > 0;
    return !hasText && !hasThinking && !hasTools;
  }

  function stepWindowEligibleForTps(st: AgyTtftStep, ps: LiveStepLike): boolean {
    if (
      st.outputSealed ||
      (Array.isArray(ps.tool_calls) && ps.tool_calls.length > 0) ||
      failedStatus(ps.status) ||
      Boolean(ps.error)
    ) {
      return false;
    }
    const genMs = st.lastOutputAt - st.firstOutputAt;
    if (!Number.isFinite(genMs) || !Number.isFinite(st.ttftMs) || st.ttftMs <= 0) return false;
    if (genMs < AGY_TPS_MIN_GEN_MS || genMs > AGY_TPS_MAX_GEN_MS) return false;
    const streamingDominatesTtft = genMs >= st.ttftMs * 2;
    const alignedThinkingStream =
      st.hasThought && genMs >= AGY_TPS_THINKING_MIN_GEN_MS && genMs * 2 >= st.ttftMs;
    return streamingDominatesTtft || alignedThinkingStream;
  }

  return {
    armInitial(): void {
      pendingSince = now();
      rearmedByImmediateTool = false;
      rearmedAt = 0;
      stepNum = 1;
    },
    onChunk(kind: "thought" | "message"): void {
      rearmedByImmediateTool = false;
      rearmedAt = 0;
      record(false, kind === "thought");
    },
    onToolCall(toolCallId?: string, done = false): void {
      if (toolCallId && tools.has(toolCallId)) {
        if (done && tools.get(toolCallId) !== true) {
          tools.set(toolCallId, true);
          maybeRearmAfterTools(false);
        }
        return;
      }
      const tNow = now();
      const sameResponseImmediateSibling =
        rearmedByImmediateTool && tNow - rearmedAt < SAME_RESPONSE_TOOL_BURST_MS;
      if (!sameResponseImmediateSibling) {
        rearmedByImmediateTool = false;
        rearmedAt = 0;
        record(true, false);
      }
      const id = toolCallId || `live-${toolAnonSeq++}`;
      tools.set(id, Boolean(done));
      if (done) {
        maybeRearmAfterTools(true);
      } else if (sameResponseImmediateSibling) {
        pendingSince = 0;
        rearmedByImmediateTool = false;
        rearmedAt = 0;
      }
    },
    onToolDone(toolCallId?: string): void {
      if (!toolCallId) return;
      if (tools.get(toolCallId) === true) return;
      tools.set(toolCallId, true);
      maybeRearmAfterTools(false);
    },
    reportTps(exportedSteps: readonly LiveStepLike[] | undefined | null, baseMax = -1): boolean {
      if (tpsReported || !steps.length || !Array.isArray(exportedSteps)) return false;
      const planner = exportedSteps.filter((s, i) => {
        if (!s || s.type !== "PLANNER_RESPONSE") return false;
        if (isFailedEmptyPlannerStep(s)) return false;
        const idx = typeof s.step_index === "number" && Number.isInteger(s.step_index) ? s.step_index : i;
        return idx > baseMax;
      });
      if (planner.length !== steps.length) return false;
      // Keep reporting retryable until exported planner steps are no longer running and
      // TPS-eligible steps have final output_tokens populated.
      for (let i = 0; i < steps.length; i++) {
        const st = steps[i]!;
        const ps = planner[i]!;
        if (isUnsettledPlannerStatus(ps.status)) return false;
        if (stepWindowEligibleForTps(st, ps)) {
          const outTokens = Number(ps.output_tokens ?? ps.usage?.output_tokens);
          if (!Number.isFinite(outTokens) || outTokens <= 0) return false;
        }
      }
      tpsReported = true;
      const meta = metaFields();
      for (let i = 0; i < steps.length; i++) {
        const st = steps[i]!;
        const ps = planner[i]!;
        const metric = computeAgyStepTps(st, ps);
        if (!metric) continue;
        try {
          onEmit({
            session_id: pid,
            ts: st.ts,
            agent: "agy",
            ...meta,
            model: st.model,
            ttft_ms: st.ttftMs,
            precision: "stream_ttft",
            sample_key: st.sampleKey,
            output_tokens: metric.outputTokens,
            gen_duration_ms: metric.genMs,
            tps: metric.tps,
          });
        } catch {}
      }
      return true;
    },
  };
}

/**
 * Append one passive timing JSONL record to a bounded local spool file (rotated once at maxBytes).
 * Non-blocking best-effort: silently ignores filesystem errors so it never disrupts agent turns.
 */
export function appendTimingSpoolLine(
  filePath: string | null | undefined,
  record: TtftSamplePayload,
  maxBytes = DEFAULT_TIMING_SPOOL_MAX_BYTES,
): boolean {
  const target = typeof filePath === "string" ? filePath.trim() : "";
  if (!target) return false;
  try {
    mkdirSync(dirname(target), { recursive: true, mode: 0o700 });
    try {
      const st = statSync(target);
      if (st.size >= maxBytes) {
        renameSync(target, `${target}.1`);
      }
    } catch {}
    appendFileSync(target, `${JSON.stringify(record)}\n`, { encoding: "utf8", mode: 0o600 });
    return true;
  } catch {
    return false;
  }
}
