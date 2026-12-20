import { describe, it } from "node:test";
import assert from "node:assert/strict";
import {
  AGY_TPS_MIN_GEN_MS,
  AGY_TPS_THINKING_MIN_GEN_MS,
  computeAgyStepTps,
  createTurnTtftTracker,
} from "../lib/live-tps.js";

describe("AGY passive TTFT & TPS sampling", () => {
  it("aligns TPS with hidden thinking and filters burst bias", () => {
    // Non-thinking burst where genMs < 2 * ttftMs is filtered out (prevents silent-thinking burst bias).
    assert.equal(
      computeAgyStepTps(
        { ttftMs: 4000, firstOutputAt: 10_000, lastOutputAt: 12_000, hasThought: false },
        { output_tokens: 400 },
      ),
      null,
    );

    // Non-thinking stream dominating TTFT (genMs >= 1500 && genMs >= 2 * ttftMs) is accepted.
    const fast = computeAgyStepTps(
      { ttftMs: 800, firstOutputAt: 10_000, lastOutputAt: 12_000, hasThought: false },
      { output_tokens: 200 },
    );
    assert.deepEqual(fast, { outputTokens: 200, genMs: 2000, tps: 100 });

    // Thinking stream shorter than 6000ms is rejected when genMs < 2 * ttftMs.
    assert.equal(
      computeAgyStepTps(
        { ttftMs: 5000, firstOutputAt: 10_000, lastOutputAt: 14_500, hasThought: true },
        { output_tokens: 500 },
      ),
      null,
    );

    // Thinking stream >= 6000ms and 2 * genMs >= ttftMs is accepted.
    const aligned = computeAgyStepTps(
      { ttftMs: 10_000, firstOutputAt: 10_000, lastOutputAt: 16_000, hasThought: true },
      { output_tokens: 900 },
    );
    assert.deepEqual(aligned, { outputTokens: 900, genMs: 6000, tps: 150 });
    assert.equal(AGY_TPS_MIN_GEN_MS, 1500);
    assert.equal(AGY_TPS_THINKING_MIN_GEN_MS, 6000);
  });

  it("prevents multi-tool parallel batches from recording false TTFT samples and enriches TPS on turn finish", () => {
    let clock = 1000;
    const emitted = [];
    const tracker = createTurnTtftTracker({
      rawId: "raw-1",
      pid: "agy:raw-1",
      seq: 3,
      getModel: () => "gemini-4-neon-high",
      now: () => clock,
      onEmit: (s) => emitted.push(s),
    });

    // Step 1: prompt sent at t=1000, thought chunk at t=2200 (TTFT=1200ms), tool call at t=3000.
    tracker.armInitial();
    clock = 2200;
    tracker.onChunk("thought");
    assert.equal(emitted.length, 1);
    assert.equal(emitted[0].ttft_ms, 1200);
    assert.equal(emitted[0].sample_key, "agy:raw-1:3:1");

    // Two parallel tools start and complete serially.
    clock = 3000;
    tracker.onToolCall("tool-a", false);
    clock = 3050;
    tracker.onToolDone("tool-a"); // all known tools done -> rearms fromTool=true
    // Second tool from same parallel batch arrives 10ms later -> MUST NOT record false 10ms TTFT!
    clock = 3060;
    tracker.onToolCall("tool-b", false);
    assert.equal(emitted.length, 1);

    clock = 3500;
    tracker.onToolDone("tool-b"); // rearms fromTool=true for step 2
    clock = 4300;
    tracker.onChunk("message"); // step 2 TTFT = 800ms
    assert.equal(emitted.length, 2);
    assert.equal(emitted[1].ttft_ms, 800);
    assert.equal(emitted[1].sample_key, "agy:raw-1:3:2");

    // Stream text for 2000ms (genMs=2000 >= 2 * 800 = 1600).
    clock = 6300;
    tracker.onChunk("message");

    // Report TPS from exported transcript steps (2 PLANNER_RESPONSE steps after baseMax=0).
    tracker.reportTps(
      [
        { step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 120 }, // step 1: genMs=800 < 1500 -> filtered
        { step_index: 2, type: "PLANNER_RESPONSE", output_tokens: 250 }, // step 2: genMs=2000 -> 125 tok/s
      ],
      0,
    );
    assert.equal(emitted.length, 3);
    assert.equal(emitted[2].sample_key, "agy:raw-1:3:2");
    assert.equal(emitted[2].output_tokens, 250);
    assert.equal(emitted[2].gen_duration_ms, 2000);
    assert.equal(emitted[2].tps, 125);
  });
});
