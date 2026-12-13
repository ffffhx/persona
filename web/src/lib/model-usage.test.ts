import { describe, expect, it } from "vitest";
import {
  buildDayModelRows,
  buildFleetTokenBreakdown,
  buildRangeModelRows,
  classifyModel,
  formatDeltaPercent,
  formatSharePercent,
  shortMonthDay,
  type UsageRangeSummary,
} from "./model-usage";
import type { UsageCard } from "./tokens";

describe("classifyModel", () => {
  it("classifies AGY Neon, AGY Carbon, AGY Flash, Codex, DeepSeek, Claude, and unknown models", () => {
    expect(classifyModel("gemini-4-neon-high")).toMatchObject({ family: "agy-neon", tier: "AGY Neon", raw: "gemini-4-neon-high" });
    expect(classifyModel("gemini-4-carbon-medium")).toMatchObject({ family: "agy-carbon", tier: "AGY Carbon", raw: "gemini-4-carbon-medium" });
    expect(classifyModel("gemini-3.8-flash-low")).toMatchObject({ family: "agy-flash", tier: "AGY Flash", raw: "gemini-3.8-flash-low" });
    expect(classifyModel("gpt-6.2-astra")).toMatchObject({ family: "codex", tier: "Codex", raw: "gpt-6.2-astra" });
    expect(classifyModel("gpt-5.3-codex")).toMatchObject({ family: "codex", tier: "Codex" });
    expect(classifyModel("deepseek-flash")).toMatchObject({ family: "deepseek", tier: "DeepSeek", raw: "deepseek-flash" });
    expect(classifyModel("claude-opus-4-6")).toMatchObject({ family: "claude", tier: "Claude Opus" });
    expect(classifyModel("unknown")).toMatchObject({ family: "other", tier: "", raw: "unknown" });
    expect(classifyModel("")).toMatchObject({ family: "other", tier: "", raw: "unknown" });
  });
});

describe("buildFleetTokenBreakdown", () => {
  it("merges per-model today and yesterday usage across multiple machines and computes shares, hit rates, and deltas", () => {
    const cards: UsageCard[] = [
      {
        today: { in: 100, cache_read: 900, out: 100, req: 10 },
        models: [
          { name: "gemini-4-neon-high", in: 50, cache_read: 650, out: 50, req: 6 },
          { name: "deepseek-flash", in: 50, cache_read: 250, out: 50, req: 4 },
        ],
        yesterday: { in: 50, cache_read: 450, out: 50, req: 5 },
        yesterday_models: [
          { name: "gemini-4-neon-high", in: 40, cache_read: 360, out: 40, req: 4 },
          { name: "gemini-4-carbon-high", in: 10, cache_read: 90, out: 10, req: 1 },
        ],
        per_minute: 500,
        recent: [],
      },
      {
        today: { in: 20, cache_read: 180, out: 20, req: 2 },
        models: [
          { name: "gemini-4-neon-high", in: 10, cache_read: 90, out: 10, req: 1 },
          { name: "gpt-6.2-astra", in: 10, cache_read: 90, out: 10, req: 1 },
        ],
        yesterday: { in: 30, cache_read: 270, out: 30, req: 3 },
        yesterday_models: [
          { name: "gpt-6.2-astra", in: 30, cache_read: 270, out: 30, req: 3 },
        ],
        per_minute: 120,
        recent: [],
      },
    ];

    const res = buildFleetTokenBreakdown(cards);
    expect(res.todayTotal).toBe(1320);
    expect(res.yesterdayTotal).toBe(880);
    expect(res.hasYesterday).toBe(true);
    expect(res.yesterdayPartial).toBe(false);
    expect(res.perMinute).toBe(620);
    expect(res.totalDeltaRatio).toBeCloseTo(0.5, 5); // (1320 - 880) / 880 = +50%

    expect(res.models.map((m) => m.model)).toEqual([
      "gemini-4-neon-high",
      "deepseek-flash",
      "gpt-6.2-astra",
      "gemini-4-carbon-high",
    ]);

    const neon = res.models[0]!;
    expect(neon.todayTotal).toBe(860);
    expect(neon.yesterdayTotal).toBe(440);
    expect(neon.share).toBeCloseTo(860 / 1320, 5);
    expect(neon.hitRate).toBeCloseTo(740 / 800, 5);
    expect(neon.deltaRatio).toBeCloseTo((860 - 440) / 440, 5);

    const ds = res.models[1]!;
    expect(ds.todayTotal).toBe(350);
    expect(ds.yesterdayTotal).toBe(0);
    expect(ds.deltaRatio).toBeNull();

    const astra = res.models[2]!;
    expect(astra.todayTotal).toBe(110);
    expect(astra.yesterdayTotal).toBe(330);
    expect(astra.deltaRatio).toBeCloseTo(-2 / 3, 5);

    const carbon = res.models[3]!;
    expect(carbon.todayTotal).toBe(0);
    expect(carbon.yesterdayTotal).toBe(110);
    expect(carbon.deltaRatio).toBeCloseTo(-1, 5);
  });

  it("handles older hub responses without models or yesterday cleanly", () => {
    const res = buildFleetTokenBreakdown([{ today: { in: 500 }, per_minute: 10, recent: [] }]);
    expect(res.todayTotal).toBe(500);
    expect(res.hasYesterday).toBe(false);
    expect(res.totalDeltaRatio).toBeUndefined();
    expect(res.models).toEqual([]);
  });
});

describe("formatSharePercent & formatDeltaPercent", () => {
  it("formats share and delta percentages concisely", () => {
    expect(formatSharePercent(0)).toBe("0%");
    expect(formatSharePercent(0.0004)).toBe("<0.1%");
    expect(formatSharePercent(0.046)).toBe("4.6%");
    expect(formatSharePercent(0.674)).toBe("67.4%");
    expect(formatSharePercent(0.9998)).toBe("100%");

    expect(formatDeltaPercent(undefined)).toBeNull();
    expect(formatDeltaPercent(null)).toBeNull();
    expect(formatDeltaPercent(0.224)).toBe("+22%");
    expect(formatDeltaPercent(-0.842)).toBe("-84%");
    expect(formatDeltaPercent(0.001)).toBe("0%");
  });
});

describe("buildRangeModelRows & buildDayModelRows", () => {
  it("converts UsageRangeSummary and per-day models into sorted ModelBreakdownRow lists", () => {
    const summary: UsageRangeSummary = {
      range: "7d",
      days: 7,
      zone: "Asia/Shanghai",
      stored: true,
      active_days: 3,
      total: { in: 100, cache_read: 900, out: 100, req: 10 },
      previous_total: { in: 50, cache_read: 450, out: 50, req: 5 },
      machines: [
        { id: "mac", name: "HK22PR246R", in: 80, cache_read: 800, out: 80, req: 8 },
        { id: "__hub__", name: "", hub: true, in: 20, cache_read: 100, out: 20, req: 2 },
      ],
      models: [
        { name: "gemini-4-neon-high", in: 80, cache_read: 800, out: 80, req: 8, previous: { in: 50, cache_read: 450, out: 50, req: 5 } },
        { name: "deepseek-flash", hub: true, in: 20, cache_read: 100, out: 20, req: 2, previous: {} },
      ],
      daily: [
        {
          date: "2026-12-14",
          in: 100,
          cache_read: 900,
          out: 100,
          req: 10,
          models: [
            { name: "deepseek-flash", in: 20, cache_read: 100, out: 20, req: 2 },
            { name: "gemini-4-neon-high", in: 80, cache_read: 800, out: 80, req: 8 },
          ],
        },
      ],
    };

    const res = buildRangeModelRows(summary);
    expect(res.total).toBe(1100);
    expect(res.previousTotal).toBe(550);
    expect(res.hasPrevious).toBe(true);
    expect(res.totalDeltaRatio).toBeCloseTo(1, 5);
    expect(res.hubModels.has("deepseek-flash")).toBe(true);
    expect(res.hubModels.has("gemini-4-neon-high")).toBe(false);
    expect(res.models.map((m) => m.model)).toEqual(["gemini-4-neon-high", "deepseek-flash"]);
    expect(res.models[1]!.deltaRatio).toBeNull();

    const dayRows = buildDayModelRows(summary.daily[0]!);
    expect(dayRows.map((r) => r.model)).toEqual(["gemini-4-neon-high", "deepseek-flash"]);
    expect(dayRows[0]!.share).toBeCloseTo(960 / 1100, 5);
    expect(shortMonthDay("2026-12-14")).toBe("12-14");
  });
});
