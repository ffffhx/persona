import { describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { countdown, fullest, liveAccounts, pace, planNote, resetLabel, sampleAge, sidebarWindows, sourceNames, topAccounts, windowKey, windowMinutes, type UsageAccount, type UsageWindow } from "./usage-windows";

const NOW = new Date(2026, 10, 5, 10, 0, 0).getTime(); // local time, so same-day checks do not depend on the zone
const at = (ms: number) => new Date(NOW + ms).toISOString();
const H = 3600_000;
const win = (label: string, minutes: number, used: number, resetsIn?: number): UsageWindow => ({ label, window_minutes: minutes, used_percent: used, resets_at: resetsIn === undefined ? undefined : at(resetsIn) });

describe("window length", () => {
  it("reads the label", () => {
    expect(windowMinutes({ label: "5h", window_minutes: 0 })).toBe(300);
    expect(windowMinutes({ label: "7d", window_minutes: 0 })).toBe(10080);
    expect(windowMinutes({ label: "45m", window_minutes: 0 })).toBe(45);
    expect(windowMinutes({ label: "1w", window_minutes: 0 })).toBe(10080);
  });
  it("falls back to the given minutes", () => {
    expect(windowMinutes({ label: "月", window_minutes: 600 })).toBe(600);
    expect(windowMinutes({ label: "月", window_minutes: 0 })).toBe(0);
  });
});

describe("pace", () => {
  it("is over when use is more than 5 points above an even spread", () => {
    // 5h window, 2h elapsed = 40% expected
    expect(pace(win("5h", 300, 50, 3 * H), NOW)).toEqual({ expected: 40, state: "over" });
  });
  it("is under when more than 5 below", () => {
    expect(pace(win("5h", 300, 30, 3 * H), NOW)?.state).toBe("under");
  });
  it("is on pace within 5 points, edges included", () => {
    expect(pace(win("5h", 300, 45, 3 * H), NOW)?.state).toBe("on");
    expect(pace(win("5h", 300, 35, 3 * H), NOW)?.state).toBe("on");
    expect(pace(win("5h", 300, 45.1, 3 * H), NOW)?.state).toBe("over");
  });
  it("says nothing in the first 5% of the window", () => {
    // 7d window: 5% is 8.4h
    expect(pace(win("7d", 10080, 90, 7 * 24 * H - 8 * H), NOW)).toBeNull();
    expect(pace(win("7d", 10080, 90, 7 * 24 * H - 9 * H), NOW)?.state).toBe("over");
  });
  it("needs a reset time and a length, and a time inside the window", () => {
    expect(pace(win("5h", 300, 50), NOW)).toBeNull();
    expect(pace(win("?", 0, 50, H), NOW)).toBeNull();
    expect(pace(win("5h", 300, 50, 6 * H), NOW)).toBeNull(); // not started: the reset is further than the length
    expect(pace(win("5h", 300, 50, -H), NOW)).toBeNull(); // already reset
  });
});

describe("countdown", () => {
  it("is minutes within the hour", () => {
    expect(countdown(at(45 * 60_000), NOW)).toBe("45 分钟");
    expect(countdown(at(30_000), NOW)).toBe("1 分钟");
  });
  it("is the clock time later the same day", () => {
    expect(countdown(at(3 * H + 5 * 60_000), NOW)).toBe("13:05");
  });
  it("is days and hours beyond today, in the language's own units", () => {
    expect(countdown(at(2 * 24 * H + 3 * H), NOW)).toBe("2 天 3 小时");
    expect(countdown(at(15 * H), NOW)).toBe("15 小时"); // tomorrow, under a day
  });
  it("leaves out a zero hour", () => {
    expect(countdown(at(5 * 24 * H), NOW)).toBe("5 天");
    expect(countdown(at(5 * 24 * H + 30 * 60_000), NOW)).toBe("5 天"); // the hours are whole: 30 minutes over is still 5 days
  });
  it("handles a due or missing time", () => {
    expect(countdown(at(-1000), NOW)).toBe("即将重置");
    expect(countdown(undefined, NOW)).toBe("");
    expect(countdown("soon", NOW)).toBe("");
  });
});

describe("reset phrase", () => {
  it("is relative for minutes and days, a clock time for later today", () => {
    expect(resetLabel(at(45 * 60_000), NOW)).toBe("45 分钟后重置");
    expect(resetLabel(at(3 * H + 5 * 60_000), NOW)).toBe("13:05 重置");
    expect(resetLabel(at(2 * 24 * H + 3 * H), NOW)).toBe("2 天 3 小时后重置");
    expect(resetLabel(at(5 * 24 * H), NOW)).toBe("5 天后重置");
    expect(resetLabel(at(-1), NOW)).toBe("即将重置");
    expect(resetLabel(undefined, NOW)).toBe("");
  });
  // each language its own units: no Latin unit letters in Chinese ("55m", "2d 3h") and no zero hour ("5d 0h")
  it.each([
    ["en", ["Resets in 45m", "Resets in 2d 3h", "Resets in 5d", "Resets in 15h"]],
    ["ja", ["45分後にリセット", "2日3時間後にリセット", "5日後にリセット", "15時間後にリセット"]],
    ["zh-Hans", ["45 分钟后重置", "2 天 3 小时后重置", "5 天后重置", "15 小时后重置"]],
  ])("reads naturally in %s", async (lang, want) => {
    await initI18n(lang);
    try {
      expect([45 * 60_000, 2 * 24 * H + 3 * H, 5 * 24 * H, 15 * H].map((ms) => resetLabel(at(ms), NOW))).toEqual(want);
    } finally {
      await initI18n("zh-Hans");
    }
  });
});

describe("sample age", () => {
  it("counts seconds first", () => {
    expect(sampleAge(at(-12_000), NOW)).toBe("12秒钟前");
    expect(sampleAge(at(5_000), NOW)).toBe("0秒钟前"); // a clock a little ahead
    expect(sampleAge(at(-5 * 60_000), NOW)).toBe("5分钟前");
    expect(sampleAge(at(-2 * H), NOW)).toBe("2小时前");
    expect(sampleAge(at(-50 * H), NOW)).toBe("2天前");
    expect(sampleAge("x", NOW)).toBe("");
  });
});

const account = (id: string, used: number, o: Partial<UsageAccount> = {}): UsageAccount => ({ id, provider: "codex", name: id, windows: [win("7d", 10080, used, 24 * H)], sampled_at: at(-60_000), ...o });

describe("which accounts show", () => {
  it("drops samples older than three days and windows that reset", () => {
    const got = liveAccounts(
      [account("old", 10, { sampled_at: at(-73 * H) }), account("ok", 10), { ...account("mixed", 10), windows: [win("5h", 300, 99, -H), win("7d", 10080, 3, 24 * H)] }, { ...account("none", 1), windows: [win("5h", 300, 99, -H)] }],
      NOW,
    );
    expect(got.map((a) => a.id)).toEqual(["ok", "mixed"]);
    expect(got[1].windows.map((w) => w.label)).toEqual(["7d"]);
  });
  it("ages kept numbers by stale_at, whatever the hub said when it answered (#1905)", () => {
    const kept = account("kept", 10, { stale_at: at(-H) }); // fresh when the hub answered, an hour past its time now
    const fresh = account("fresh", 10, { stale_at: at(H) });
    const older = account("older", 10); // an older hub sends no stale_at: its own mark stands
    const got = liveAccounts([kept, fresh, older], NOW);
    expect(got.map((a) => Boolean(a.stale))).toEqual([true, false, false]);
    expect(topAccounts(got).map((a) => a.id)).toEqual(["fresh", "older"]); // stale last
    expect(liveAccounts([account("flagged", 10, { stale: true, stale_at: at(H) })], NOW)[0].stale).toBe(true);
  });
  it("takes the two fullest, stale last", () => {
    const list = [account("a", 20), account("b", 90, { stale: true }), account("c", 60), account("d", 40)];
    expect(topAccounts(list).map((a) => a.id)).toEqual(["c", "d"]);
    expect(topAccounts([account("a", 20), account("b", 90, { stale: true })]).map((a) => a.id)).toEqual(["a", "b"]);
    expect(fullest({ ...account("x", 1), windows: [win("5h", 300, 30), win("7d", 10080, 70)] })).toBe(70);
  });
});

describe("accounts with several sources and per-model windows (#2595)", () => {
  const account = (o: Partial<UsageAccount> = {}): UsageAccount => ({ id: "a", provider: "claude", name: "seat", sampled_at: at(-1000), windows: [win("5h", 300, 30, 2 * H), win("7d", 10080, 40, 24 * H)], ...o });
  it("sorts by the plan's own fullest window, not a model's that ran out", () => {
    const scoped = { ...win("7d", 10080, 100, 24 * H), model: "Fable" };
    const a = account({ windows: [win("7d", 10080, 40, 24 * H), scoped] });
    expect(fullest(a)).toBe(40);
    expect(fullest(account({ windows: [scoped] }))).toBe(100); // nothing else to go by
    expect(topAccounts([account({ id: "x", windows: [scoped, win("7d", 10080, 10, 24 * H)] }), account({ id: "y" })], 1)[0].id).toBe("y");
  });
  it("names where an account was seen", () => {
    expect(sourceNames(account({ local: true, machines: ["MacBook", "Studio"], sources: ["Relay"] }))).toEqual(["MacBook", "Studio", "Relay"]);
    expect(sourceNames(account({ local: true, sources: ["Relay"] }))).toEqual(["电脑", "Relay"]); // an older hub: no names, never "this computer" (#1907)
    expect(sourceNames(account({ sources: ["Relay", "Team pool"] }))).toEqual(["Relay", "Team pool"]);
    expect(sourceNames(account())).toEqual([]); // an older hub says nothing about it
  });
  it("shows the plan unless the name has it", () => {
    expect(planNote(account({ name: "Codex Pro", plan: "pro" }))).toBe("");
    expect(planNote(account({ name: "work seat", plan: "Pro" }))).toBe("Pro");
    expect(planNote(account({ plan: " " }))).toBe("");
  });
  it("tells windows of one length apart by model", () => {
    expect(windowKey(win("7d", 10080, 1))).not.toBe(windowKey({ ...win("7d", 10080, 1), model: "Fable" }));
  });
  it("lists every live window (plan and per-model) in ascending duration order for the sidebar", () => {
    const scoped = { ...win("7d", 10080, 100, 24 * H), model: "Fable" };
    const mixed = account({ windows: [scoped, win("7d", 10080, 49, 24 * H), win("5h", 300, 42, 2 * H)] });
    expect(sidebarWindows(mixed).map((w) => (w.model ? `${w.label}:${w.model}` : w.label))).toEqual(["5h", "7d", "7d:Fable"]);
    expect(sidebarWindows(account({ windows: [win("7d", 10080, 6, 24 * H)] })).map((w) => w.label)).toEqual(["7d"]);
    const twoModels = account({
      windows: [
        { ...win("7d", 10080, 75, 24 * H), model: "Beta" },
        { ...win("7d", 10080, 20, 24 * H), model: "Alpha" },
      ],
    });
    expect(sidebarWindows(twoModels).map((w) => `${w.label}:${w.model}`)).toEqual(["7d:Alpha", "7d:Beta"]);
  });
});

it("expires offline balances by sample time even with synthetic or newer probes", () => {
  const base = account("balance", 0);
  const balance = { available: true, total: "7", currency: "USD" };
  const report = (id: string, sampled_at: string, probe: UsageAccount["probe"]): UsageAccount => ({
    ...base, id, windows: [], balance, sampled_at, probe,
  });
  const legacy = { refresh_seconds: 300 };
  const failed = { ...legacy, reason: "timeout", at: at(0) };
  const missing = "0001-01-01T00:00:00Z";
  const data = [
    report("legacy", at(-30 * 24 * H), legacy), report("failed", at(-30 * 24 * H), failed),
    report("boundary", at(-72 * H), failed),
    { ...report("recent failure", missing, failed), balance: undefined },
    { ...report("undated", missing, legacy), retain_until: at(72 * H) },
  ];
  expect(liveAccounts(data, NOW).map(a => a.id)).toEqual(["boundary", "recent failure", "undated"]);
  expect(liveAccounts(data, NOW + 1).map(a => a.id)).toEqual(["recent failure", "undated"]);
  expect(liveAccounts(data, NOW + 72 * H + 1)).toEqual([]);
});
