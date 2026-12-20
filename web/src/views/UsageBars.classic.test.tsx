// @vitest-environment jsdom
// Classic expanded sidebar horizontal quota card tests:
// - Default mode "always" displays all live accounts even when remaining > 20%
// - Static multi-row card with 5h, 7d and per-model horizontal remaining HP bars (>50% green, 21-50% orange, <=20% red)
// - Right-aligned reset time/countdown, in-card manual refresh button with continuous Spinner, no click popover
// - Company-funded launcher rows with badge and hairline divider
// - Probe diagnostics and missed-sleep notice auto-clearing once a newer successful sample arrives
// - Full compatibility with v0.23.0 /usage/windows + agyquota accounts (AGY Pro / Ultra / Codex Prolite / Codex Free / DeepSeek)
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { sidebarUsageMode } from "../lib/sidebar-usage";
import { classicRemainingTone, type UsageAccount } from "../lib/usage-windows";
import { UsageBars } from "./UsageBars";
import { probeText } from "./UsageProbeText";
import type { CompanyQuotaEntry } from "./UsageUnconnected";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const NOW = new Date(2026, 11, 20, 14, 0, 0).getTime();
const H = 3600_000;
const iso = (deltaMs: number) => new Date(NOW + deltaMs).toISOString();

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

describe("classic sidebar always-on horizontal quota card", () => {
  it("defaults sidebar usage mode to always", () => {
    expect(sidebarUsageMode()).toBe("always");
  });

  it("maps classic HP-bar remaining tones: >50% green, 21-50% orange, <=20% red", () => {
    expect(classicRemainingTone(100)).toBe("green");
    expect(classicRemainingTone(51)).toBe("green");
    expect(classicRemainingTone(50)).toBe("orange");
    expect(classicRemainingTone(21)).toBe("orange");
    expect(classicRemainingTone(20)).toBe("red");
    expect(classicRemainingTone(0)).toBe("red");
  });

  it("renders AGY Pro/Ultra, Codex Prolite/Free, DeepSeek balance and company-funded rows statically without popover", () => {
    const accounts: UsageAccount[] = [
      {
        id: "agy-pro",
        provider: "antigravity",
        name: "AGY Pro",
        sampled_at: iso(-2 * 60_000),
        windows: [
          { label: "5h", window_minutes: 300, used_percent: 20, model: "Gemini 3.1 Pro", resets_at: iso(2 * H) },
          { label: "5h", window_minutes: 300, used_percent: 60, model: "Claude/GPT", resets_at: iso(3 * H) },
        ],
      },
      {
        id: "agy-ultra",
        provider: "antigravity",
        name: "AGY Ultra",
        sampled_at: iso(-60_000),
        windows: [
          { label: "5h", window_minutes: 300, used_percent: 10, model: "Gemini 3.1 Pro", resets_at: iso(4 * H) },
        ],
      },
      {
        id: "codex-prolite",
        provider: "codex",
        name: "Codex Prolite",
        sampled_at: iso(-60_000),
        windows: [
          { label: "5h", window_minutes: 300, used_percent: 82, resets_at: iso(45 * 60_000) },
          { label: "7d", window_minutes: 10080, used_percent: 35, resets_at: iso(48 * H) },
        ],
      },
      {
        id: "codex-free",
        provider: "codex",
        name: "Codex Free",
        sampled_at: iso(-60_000),
        windows: [
          { label: "5h", window_minutes: 300, used_percent: 15, resets_at: iso(4 * H) },
        ],
      },
      {
        id: "deepseek",
        provider: "deepseek",
        name: "DeepSeek",
        sampled_at: iso(-60_000),
        windows: [],
        balance: { amount: "66.37", currency: "CNY" },
      },
    ];
    const company: CompanyQuotaEntry[] = [
      { id: "cc-byted", badge: t("usage.company_badge"), note: "Company funded" },
    ];

    act(() => {
      root.render(<UsageBars accounts={accounts} company={company} now={NOW} />);
    });

    // No redundant popover trigger wrapping the card.
    expect(host.querySelector('[aria-haspopup="dialog"]')).toBeNull();
    expect(host.querySelector('[data-usage-variant="classic"]')).not.toBeNull();

    // All accounts rendered directly with their horizontal HP meters.
    for (const id of ["agy-pro", "agy-ultra", "codex-prolite", "codex-free"]) {
      expect(host.querySelector(`[data-usage-account="${id}"]`)).not.toBeNull();
    }
    expect(host.querySelector('[data-usage-balance="deepseek"]')?.textContent).toContain("¥66.37");

    // Per-model and 5h/7d meters carry classic >50% green, 21-50% orange, <=20% red tones.
    const meters = [...host.querySelectorAll<HTMLElement>("[data-usage-meter]")];
    expect(meters).toHaveLength(6);
    const byLabel = (sub: string) => meters.find((m) => (m.getAttribute("aria-label") ?? "").includes(sub))!;
    expect(byLabel("Gemini 3.1 Pro").getAttribute("data-tone")).toBe("green"); // 80% remaining
    expect(byLabel("Claude/GPT").getAttribute("data-tone")).toBe("orange"); // 40% remaining
    expect(byLabel("Codex Prolite 5h").getAttribute("data-tone")).toBe("red"); // 18% remaining
    expect(byLabel("Codex Prolite 7d").getAttribute("data-tone")).toBe("green"); // 65% remaining

    // Reset countdowns appear directly on the window rows.
    const codexRow = host.querySelector('[data-usage-account="codex-prolite"]')!;
    expect(codexRow.textContent).toContain("45 分钟后重置");
    expect(codexRow.textContent).toContain("2 天后重置");

    // Company-funded row with badge and hairline top divider.
    const comp = host.querySelector('[data-usage-company="cc-byted"]')!;
    expect(comp.textContent).toContain("cc-byted");
    expect(comp.textContent).toContain(t("usage.company_badge"));
    expect(comp.className).toContain("border-t");
  });

  it("runs in-card manual refresh with continuous spinner and shows completion status", async () => {
    let finish!: () => void;
    const onRefresh = vi.fn(() => new Promise<void>((resolve) => { finish = resolve; }));
    const accounts: UsageAccount[] = [{
      id: "codex-1",
      provider: "codex",
      name: "Codex",
      sampled_at: iso(-60_000),
      windows: [{ label: "5h", window_minutes: 300, used_percent: 25, resets_at: iso(3 * H) }],
    }];

    act(() => {
      root.render(<UsageBars accounts={accounts} now={NOW} onRefresh={onRefresh} />);
    });

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="usage-card-refresh"]')!;
    expect(btn.disabled).toBe(false);

    await act(async () => {
      btn.click();
    });
    expect(onRefresh).toHaveBeenCalledTimes(1);
    expect(btn.disabled).toBe(true);
    expect(btn.getAttribute("aria-busy")).toBe("true");
    expect(btn.textContent).toContain(t("usage.refresh_loading"));

    await act(async () => {
      finish();
      await Promise.resolve();
    });
    expect(btn.disabled).toBe(false);
    expect(host.querySelector('[data-usage-refresh-status="success"]')).not.toBeNull();
  });

  it("shows missed-sleep diagnostic and clears it automatically after a newer successful sample", () => {
    const missed: UsageAccount = {
      id: "codex-sleep",
      provider: "codex",
      name: "Codex",
      sampled_at: iso(-30 * 60_000),
      windows: [{ label: "5h", window_minutes: 300, used_percent: 30, resets_at: iso(2 * H) }],
      probe: { missed_sleep_at: iso(-10 * 60_000) },
    };
    const textWhileMissed = probeText(missed, NOW);
    expect(textWhileMissed).toContain("机器睡眠中");

    const recovered: UsageAccount = {
      ...missed,
      sampled_at: iso(-2 * 60_000), // newer than missed_sleep_at
    };
    const textAfterRecovery = probeText(recovered, NOW);
    expect(textAfterRecovery).not.toContain("机器睡眠中");
  });
});
