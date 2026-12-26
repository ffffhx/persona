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
