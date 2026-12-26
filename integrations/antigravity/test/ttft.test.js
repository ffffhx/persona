import assert from "node:assert/strict";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

import {
  appendTimingSpoolLine,
  computeAgyStepTps,
  createTurnTtftTracker,
} from "../lib/live-tps.js";

test("createTurnTtftTracker emits L1 stream_ttft and enriched TPS aligned with PLANNER_RESPONSE steps", () => {
  let clock = 1000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-1",
    pid: "agy:conv-1",
    seq: 1,
    getModel: () => "demo-thinking-model",
    getMeta: () => ({ launcher: "agy-pro", provider: "antigravity", account: "Pro", endpoint: "cloudcode-pa.googleapis.com" }),
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  tracker.armInitial();
  clock += 3000; // 3s TTFT
  tracker.onChunk("thought");
  clock += 7000; // 7s total output window (hasThought + gen >= 6s + 2*gen >= ttft)
  tracker.onChunk("message");

  assert.equal(emitted.length, 1);
  assert.equal(emitted[0].agent, "agy");
  assert.equal(emitted[0].launcher, "agy-pro");
  assert.equal(emitted[0].account, "Pro");
  assert.equal(emitted[0].ttft_ms, 3000);
  assert.equal(emitted[0].precision, "stream_ttft");

  tracker.reportTps([{ step_index: 5, type: "PLANNER_RESPONSE", output_tokens: 1400 }], 2);
  assert.equal(emitted.length, 2);
  assert.equal(emitted[1].sample_key, emitted[0].sample_key);
  assert.equal(emitted[1].output_tokens, 1400);
  assert.equal(emitted[1].gen_duration_ms, 7000);
  assert.equal(emitted[1].tps, 200);
});

test("computeAgyStepTps rejects short hidden-thinking burst bias", () => {
  const shortBurst = computeAgyStepTps(
    { ttftMs: 10_000, firstOutputAt: 10_000, lastOutputAt: 11_000, hasThought: true },
    { output_tokens: 2000 },
  );
  assert.equal(shortBurst, null);

  const valid = computeAgyStepTps(
    { ttftMs: 8_000, firstOutputAt: 8_000, lastOutputAt: 18_000, hasThought: true },
    { output_tokens: 1800 },
  );
  assert.deepEqual(valid, { outputTokens: 1800, genMs: 10_000, tps: 180 });
});

test("createTurnTtftTracker records tool-only responses after tool completion so reportTps enriches final text", () => {
  let clock = 10_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-multi-tool",
    pid: "agy:conv-multi-tool",
    seq: 2,
    getModel: () => "demo-model",
    getMeta: () => ({ launcher: "agy-ultra", provider: "antigravity", account: "Ultra", endpoint: "cloudcode-pa.googleapis.com" }),
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  // Step 1: initial prompt -> tool A directly (no preceding text/thought).
  tracker.armInitial();
  clock += 900;
  tracker.onToolCall("tool-a", false);
  clock += 400;
  tracker.onToolDone("tool-a");

  // Step 2: tool A completed -> tool B directly (no preceding text/thought).
  clock += 1_200;
  tracker.onToolCall("tool-b", false);
  // Duplicate tool_call event for tool-b must not create a spurious step.
  clock += 50;
  tracker.onToolCall("tool-b", false);
  clock += 350;
  tracker.onToolDone("tool-b");

  // Step 3: tool B completed -> final streamed text answer.
  clock += 1_100;
  tracker.onChunk("message");
  clock += 3_000; // genMs=3000 >= 2 * ttftMs(1100)
  tracker.onChunk("message");

  // All 3 planner steps must be recorded with accurate TTFT.
  assert.equal(emitted.length, 3);
  assert.match(emitted[0].sample_key, /^agy:conv-multi-tool:[0-9a-f]{8}:2:1$/);
  assert.equal(emitted[0].ttft_ms, 900);
  assert.match(emitted[1].sample_key, /^agy:conv-multi-tool:[0-9a-f]{8}:2:2$/);
  assert.equal(emitted[1].ttft_ms, 1_200);
  assert.match(emitted[2].sample_key, /^agy:conv-multi-tool:[0-9a-f]{8}:2:3$/);
  assert.equal(emitted[2].ttft_ms, 1_100);

  // reportTps sees 3 PLANNER_RESPONSE steps matching all 3 tracked steps and enriches step 3's TPS.
  tracker.reportTps(
    [
      { step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 40 },
      { step_index: 3, type: "PLANNER_RESPONSE", output_tokens: 55 },
      { step_index: 5, type: "PLANNER_RESPONSE", output_tokens: 450 },
    ],
    0,
  );
  assert.equal(emitted.length, 4);
  assert.equal(emitted[3].sample_key, emitted[2].sample_key);
  assert.equal(emitted[3].output_tokens, 450);
  assert.equal(emitted[3].gen_duration_ms, 3_000);
  assert.equal(emitted[3].tps, 150);
});

test("createTurnTtftTracker seals active streamed text step when followed by tool call and omits unaligned tool-step TPS", () => {
  let clock = 20_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-text-then-tool",
    pid: "agy:conv-text-then-tool",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  tracker.armInitial();
  clock += 1_000;
  tracker.onChunk("thought");
  clock += 2_500;
  tracker.onToolCall("tool-1", false);
  // Parallel tool call in the same step must not extend or double-record.
  clock += 500;
  tracker.onToolCall("tool-2", false);
  assert.equal(emitted.length, 1);

  // Tool-containing step keeps its L1 TTFT sample, while TPS enrichment is skipped because tool-call JSON
  // tokens are not streamed through ACP text/thought chunks.
  assert.equal(
    tracker.reportTps([{ step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 4500, tool_calls: [{ name: "write_file" }] }], 0),
    true,
  );
  assert.equal(emitted.length, 1);

  // Direct computeAgyStepTps check also rejects tool_calls even if outputSealed was not set.
  assert.equal(
    computeAgyStepTps(
      { ttftMs: 1_000, firstOutputAt: 1_000, lastOutputAt: 4_000, outputSealed: false, hasThought: false },
      { output_tokens: 4500, tool_calls: [{ name: "write_file" }] },
    ),
    null,
  );
});

test("reportTps retries cleanly after incomplete transcript export settles", () => {
  let clock = 30_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-lag",
    pid: "agy:conv-lag",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  tracker.armInitial();
  clock += 1_000;
  tracker.onChunk("message");
  clock += 2_500;
  tracker.onChunk("message");
  assert.equal(emitted.length, 1);

  // Lagging transcript export has 0 new PLANNER_RESPONSE steps yet -> must return false and stay retryable.
  assert.equal(tracker.reportTps([], 0), false);
  assert.equal(emitted.length, 1);

  // Once transcript export settles with the completed planner step -> reports TPS and returns true.
  assert.equal(tracker.reportTps([{ step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 500 }], 0), true);
  assert.equal(emitted.length, 2);
  assert.equal(emitted[1].tps, 200);

  // Subsequent duplicate call is idempotent no-op.
  assert.equal(tracker.reportTps([{ step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 500 }], 0), false);
  assert.equal(emitted.length, 2);
});

test("reportTps waits for RUNNING planner exports and missing usage to settle before finalizing", () => {
  let clock = 35_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-unsettled",
    pid: "agy:conv-unsettled",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  tracker.armInitial();
  clock += 1_000;
  tracker.onChunk("message");
  clock += 2_500;
  tracker.onChunk("message");
  assert.equal(emitted.length, 1);

  // Step count matches, but step is still RUNNING with partial tokens -> stay retryable.
  assert.equal(
    tracker.reportTps([{ step_index: 1, type: "PLANNER_RESPONSE", status: "RUNNING", output_tokens: 120 }], 0),
    false,
  );
  assert.equal(emitted.length, 1);

  // Step is DONE, but output_tokens has not been populated yet -> stay retryable.
  assert.equal(
    tracker.reportTps([{ step_index: 1, type: "PLANNER_RESPONSE", status: "DONE" }], 0),
    false,
  );
  assert.equal(emitted.length, 1);

  // Final settled export with DONE status and final token usage -> emits TPS once and finalizes.
  assert.equal(
    tracker.reportTps([{ step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", output_tokens: 500 }], 0),
    true,
  );
  assert.equal(emitted.length, 2);
  assert.equal(emitted[1].output_tokens, 500);
  assert.equal(emitted[1].tps, 200);
});

test("reportTps ignores failed empty retry planner attempts so successful retry still enriches TPS", () => {
  let clock = 38_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-retry",
    pid: "agy:conv-retry",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  tracker.armInitial();
  // First attempt failed before producing any chunks; retry succeeded 1.2s later and streamed for 3s.
  clock += 1_200;
  tracker.onChunk("message");
  clock += 3_000;
  tracker.onChunk("message");
  assert.equal(emitted.length, 1);

  assert.equal(
    tracker.reportTps(
      [
        { step_index: 1, type: "PLANNER_RESPONSE", status: "CORTEX_STEP_STATUS_ERROR", error: "EOF" },
        { step_index: 2, type: "ERROR_MESSAGE", error: "API error (attempt 1): stream reading error: unexpected EOF" },
        { step_index: 3, type: "PLANNER_RESPONSE", status: "DONE", content: "recovered answer", output_tokens: 600 },
      ],
      0,
    ),
    true,
  );
  assert.equal(emitted.length, 2);
  assert.equal(emitted[1].sample_key, emitted[0].sample_key);
  assert.equal(emitted[1].output_tokens, 600);
  assert.equal(emitted[1].tps, 200);
});

test("createTurnTtftTracker keeps multiple already-completed tools in one planner response from splitting steps", () => {
  let clock = 40_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-completed-tools",
    pid: "agy:conv-completed-tools",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  // Step 1: two parallel tools whose initial ACP events both already carry status=completed.
  tracker.armInitial();
  clock += 900;
  tracker.onToolCall("done-1", true);
  clock += 5;
  tracker.onToolCall("done-2", true);

  // Step 2: model replies with streamed text after those completed tools.
  clock += 1_100;
  tracker.onChunk("message");
  clock += 2_600;
  tracker.onChunk("message");

  // Exactly 2 planner responses (not 3), so reportTps enriches step 2 cleanly.
  assert.equal(emitted.length, 2);
  assert.match(emitted[0].sample_key, /^agy:conv-completed-tools:[0-9a-f]{8}:1:1$/);
  assert.equal(emitted[0].ttft_ms, 900);
  assert.match(emitted[1].sample_key, /^agy:conv-completed-tools:[0-9a-f]{8}:1:2$/);
  assert.equal(emitted[1].ttft_ms, 1_100);

  assert.equal(
    tracker.reportTps(
      [
        { step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 30 },
        { step_index: 4, type: "PLANNER_RESPONSE", output_tokens: 520 },
      ],
      0,
    ),
    true,
  );
  assert.equal(emitted.length, 3);
  assert.equal(emitted[2].sample_key, emitted[1].sample_key);
  assert.equal(emitted[2].tps, 200);
});

test("createTurnTtftTracker disarms immediate rearm when an in-progress sibling tool follows a completed tool in the same response", () => {
  let clock = 50_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-mixed-tools",
    pid: "agy:conv-mixed-tools",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  tracker.armInitial();
  clock += 800;
  tracker.onToolCall("fast-1", true);
  clock += 2;
  tracker.onToolCall("slow-2", false);
  // slow-2 finishes 500ms later, then model responds 1000ms after slow-2 completes.
  clock += 500;
  tracker.onToolDone("slow-2");
  clock += 1_000;
  tracker.onChunk("message");
  clock += 2_400;
  tracker.onChunk("message");

  assert.equal(emitted.length, 2);
  assert.equal(emitted[0].ttft_ms, 800);
  assert.equal(emitted[1].ttft_ms, 1_000);
  assert.equal(
    tracker.reportTps(
      [
        { step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 25 },
        { step_index: 4, type: "PLANNER_RESPONSE", output_tokens: 480 },
      ],
      0,
    ),
    true,
  );
  assert.equal(emitted.length, 3);
  assert.equal(emitted[2].tps, 200);
});

test("createTurnTtftTracker still records a subsequent tool-only planner response after an LLM roundtrip following a completed tool", () => {
  let clock = 60_000;
  const emitted = [];
  const tracker = createTurnTtftTracker({
    rawId: "conv-seq-completed-tools",
    pid: "agy:conv-seq-completed-tools",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => emitted.push(s),
  });

  tracker.armInitial();
  clock += 700;
  tracker.onToolCall("round1-tool", true);
  // Real LLM roundtrip -> round 2 tool-only planner response.
  clock += 950;
  tracker.onToolCall("round2-tool", false);
  clock += 200;
  tracker.onToolDone("round2-tool");
  clock += 800;
  tracker.onChunk("message");
  clock += 2_000;
  tracker.onChunk("message");

  assert.equal(emitted.length, 3);
  assert.equal(emitted[0].ttft_ms, 700);
  assert.equal(emitted[1].ttft_ms, 950);
  assert.equal(emitted[2].ttft_ms, 800);
});

test("createTurnTtftTracker emits restart-unique sample_key while keeping initial TTFT and TPS enrichment keys identical", () => {
  let clock = 70_000;
  const run1 = [];
  const run2 = [];
  const t1 = createTurnTtftTracker({
    rawId: "conv-resumed",
    pid: "agy:conv-resumed",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => run1.push(s),
  });
  t1.armInitial();
  clock += 1_000;
  t1.onChunk("message");
  clock += 2_500;
  t1.onChunk("message");
  t1.reportTps([{ step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 500 }], 0);

  // Simulated runtime restart resuming the same conversation with seq reset to 1.
  const t2 = createTurnTtftTracker({
    rawId: "conv-resumed",
    pid: "agy:conv-resumed",
    seq: 1,
    getModel: () => "demo-model",
    now: () => clock,
    onEmit: (s) => run2.push(s),
  });
  t2.armInitial();
  clock += 1_200;
  t2.onChunk("message");
  clock += 3_000;
  t2.onChunk("message");
  t2.reportTps([{ step_index: 3, type: "PLANNER_RESPONSE", output_tokens: 600 }], 2);

  assert.equal(run1.length, 2);
  assert.equal(run2.length, 2);
  assert.equal(run1[0].sample_key, run1[1].sample_key);
  assert.equal(run2[0].sample_key, run2[1].sample_key);
  assert.notEqual(run1[0].sample_key, run2[0].sample_key);
});

test("appendTimingSpoolLine writes bounded JSONL and rotates cleanly", () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-ttft-spool-"));
  try {
    const path = join(dir, "telemetry", "agy-ttft.jsonl");
    const rec = {
      session_id: "agy:s1",
      ts: 1798250000000,
      agent: "agy",
      model: "demo-model",
      ttft_ms: 1200,
      precision: "stream_ttft",
      sample_key: "agy:s1:1:1",
    };
    assert.equal(appendTimingSpoolLine(path, rec, 200), true);
    assert.equal(appendTimingSpoolLine(path, { ...rec, sample_key: "agy:s1:1:2" }, 200), true);
    assert.equal(appendTimingSpoolLine(path, { ...rec, sample_key: "agy:s1:1:3" }, 200), true);
    assert.equal(existsSync(`${path}.1`), true);
    const lines = readFileSync(path, "utf8").trim().split("\n");
    assert.ok(lines.length >= 1);
    const parsed = JSON.parse(lines[lines.length - 1]);
    assert.equal(parsed.sample_key, "agy:s1:1:3");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
