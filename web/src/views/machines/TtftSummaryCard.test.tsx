// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { computeHourScaleMax, formatHourSlot, formatTps, formatTpsTooltip, type TtftSummary } from "../../lib/model-ttft";
import { TtftSummaryCard } from "./TtftSummaryCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SAMPLE_TODAY: TtftSummary = {
  range: "today",
  zone: "Asia/Shanghai",
  sample_count: 342,
  tps_sample_count: 182,
  precision_counts: { stream_ttft: 230, first_item: 112 },
  fastest_proxy: {
    proxy_node: "JP-Tokyo IEPL 02",
    egress_ip: "203.0.113.42",
    region: "JP · Tokyo",
    p50_ms: 1240,
    vs_avg_pct: -29,
    vs_active_pct: -26,
  },
  active_egress: {
    machine_id: "mac-1",
    machine_name: "MacBook Pro",
    client: "shadowrocket",
    routing_mode: "config",
    proxy_node: "US-Home 05",
    egress_ip: "198.51.100.25",
    region: "US · Illinois",
    routing: "proxy",
  },
  model_spread: {
    fastest_model: "deepseek-flash",
    fastest_p50_ms: 620,
    slowest_model: "gpt-6.3-astra",
    slowest_p50_ms: 2080,
    ratio: 3.4,
  },
  by_model: [
    {
      model: "deepseek-flash",
      precision: "stream_ttft",
      hub: true,
      count: 64,
      p50_ms: 620,
      p95_ms: 1180,
      last_ms: 580,
      tps_count: 64,
      tps_p50: 84.6,
      tps_p95: 112.3,
      tps_last: 88.0,
      proxies: [
        { proxy_node: "直连 (DIRECT)", egress_ip: "192.0.2.10", region: "CN · Beijing", routing: "direct", count: 64, p50_ms: 620, p95_ms: 1180, last_ms: 580, tps_count: 64, tps_p50: 84.6, tps_p95: 112.3, tps_last: 88.0 },
      ],
    },
    {
      model: "gemini-4-neon-high",
      precision: "stream_ttft",
      count: 118,
      p50_ms: 1480,
      p95_ms: 3120,
      last_ms: 1310,
      tps_count: 118,
      tps_p50: 62.4,
      tps_p95: 89.1,
      tps_last: 65.0,
      proxies: [
        { proxy_node: "JP-Tokyo IEPL 02", egress_ip: "203.0.113.42", region: "JP · Tokyo", routing: "proxy", count: 52, p50_ms: 1290, p95_ms: 2640, last_ms: 1210, tps_count: 52, tps_p50: 68.5, tps_p95: 92.0, tps_last: 70.1 },
        { proxy_node: "US-Home 05", egress_ip: "198.51.100.25", region: "US · Illinois", routing: "proxy", active: true, count: 66, p50_ms: 1680, p95_ms: 3410, last_ms: 1590, tps_count: 66, tps_p50: 57.2, tps_p95: 81.4, tps_last: 59.0 },
      ],
    },
    {
      model: "gpt-6.3-astra",
      precision: "first_item",
      count: 112,
      p50_ms: 2080,
      p95_ms: 4150,
      last_ms: 1880,
      proxies: [
        { proxy_node: "JP-Tokyo IEPL 02", egress_ip: "203.0.113.42", region: "JP · Tokyo", routing: "proxy", count: 46, p50_ms: 1790, p95_ms: 3420, last_ms: 1650 },
        { proxy_node: "US-Home 05", egress_ip: "198.51.100.25", region: "US · Illinois", routing: "proxy", active: true, count: 66, p50_ms: 2290, p95_ms: 4480, last_ms: 2100 },
      ],
    },
  ],
  by_proxy: [
    {
      proxy_node: "JP-Tokyo IEPL 02",
      egress_ip: "203.0.113.42",
      region: "JP · Tokyo",
      routing: "proxy",
      count: 98,
      p50_ms: 1240,
      p95_ms: 2680,
      last_ms: 1210,
      tps_count: 52,
      tps_p50: 68.5,
      tps_p95: 92.0,
      tps_last: 70.1,
      models: [
        { model: "gemini-4-neon-high", precision: "stream_ttft", count: 52, p50_ms: 1290, p95_ms: 2640, last_ms: 1210, tps_count: 52, tps_p50: 68.5, tps_p95: 92.0, tps_last: 70.1 },
        { model: "gpt-6.3-astra", precision: "first_item", count: 46, p50_ms: 1790, p95_ms: 3420, last_ms: 1650 },
      ],
    },
    {
      proxy_node: "US-Home 05",
      egress_ip: "198.51.100.25",
      region: "US · Illinois",
      routing: "proxy",
      active: true,
      count: 132,
      p50_ms: 1920,
      p95_ms: 4120,
      last_ms: 1590,
      models: [
        { model: "gemini-4-neon-high", precision: "stream_ttft", count: 66, p50_ms: 1680, p95_ms: 3410, last_ms: 1590 },
        { model: "gpt-6.3-astra", precision: "first_item", count: 66, p50_ms: 2290, p95_ms: 4480, last_ms: 2100 },
      ],
    },
  ],
  by_hour: [
    { hour: 9, count: 14, p50_ms: 920, p95_ms: 1750, last_ms: 880, tps_count: 14, tps_p50: 74.2, tps_p95: 95.0, tps_last: 76.0 },
    { hour: 21, count: 26, p50_ms: 2380, p95_ms: 4210, last_ms: 2510, tps_count: 20, tps_p50: 51.8, tps_p95: 70.4, tps_last: 49.5 },
  ],
};

const EMPTY_SUMMARY: TtftSummary = {
  range: "7d",
  zone: "Asia/Shanghai",
  sample_count: 0,
  active_egress: SAMPLE_TODAY.active_egress,
  by_model: [],
  by_proxy: [],
};

const jsonResp = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("TtftSummaryCard", () => {
  it("renders KPI strip, model view, proxy view, and switches range via /api/v1/metrics/ttft", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("range=7d")) return jsonResp({ ttft: EMPTY_SUMMARY });
      return jsonResp({ ttft: SAMPLE_TODAY });
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<TtftSummaryCard manager="" />));
    await flush();

    // KPIs and by_model view rendered by default
    expect(host.querySelector('[data-testid="machines-ttft"]')).not.toBeNull();
    expect(host.textContent).toContain("JP-Tokyo IEPL 02");
    expect(host.textContent).toContain("US-Home 05");
    expect(host.textContent).toContain("0.62s ~ 2.08s");
    expect(host.textContent).toContain("342");
    expect(host.textContent).toContain("+390ms (+30%)");
    expect(host.textContent).toContain("84.6 tok/s");
    expect(host.textContent).toContain("62.4 tok/s");
    expect(host.textContent).toContain("TPS 182");
    expect(host.querySelectorAll('[data-testid="machines-ttft-model-group"]').length).toBe(3);
    // Model without TPS renders "—" gracefully.
    const tpsBadges = [...host.querySelectorAll('[data-testid="machines-tps-model"]')];
    expect(tpsBadges.length).toBe(3);
    expect(tpsBadges[2]!.textContent).toContain("—");

    // Switch to "by proxy IP" view
    const proxyBtn = host.querySelector<HTMLButtonElement>('[data-testid="machines-ttft-view"] button[data-view="proxy"]');
    expect(proxyBtn).not.toBeNull();
    act(() => proxyBtn!.click());
    expect(host.querySelectorAll('[data-testid="machines-ttft-proxy-card"]').length).toBe(2);
    expect(host.textContent).toContain("+55%");
    expect(host.textContent).toContain("68.5 tok/s");

    // Switch to "by hour" view and verify 00..23 chart, fastest/slowest hours, and model/proxy filters
    const hourBtn = host.querySelector<HTMLButtonElement>('[data-testid="machines-ttft-view"] button[data-view="hour"]');
    expect(hourBtn).not.toBeNull();
    act(() => hourBtn!.click());
    expect(host.querySelector('[data-testid="machines-ttft-by-hour"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="machines-ttft-hour-chart"]')).not.toBeNull();
    const hourRows = host.querySelectorAll('[data-testid="machines-ttft-hour-row"]');
    expect(hourRows.length).toBe(2);
    expect(host.textContent).toContain("09:00");
    expect(host.textContent).toContain("21:00");
    expect(host.textContent).toContain("74.2 tok/s");
    expect(host.textContent).toContain("51.8 tok/s");
    expect(hourRows[0]!.textContent).toContain("最快");
    expect(hourRows[1]!.textContent).toContain("最慢");

    // Change model + proxy filters in "by hour" view -> triggers filtered /metrics/ttft?range=today&model=...&proxy=...
    const modelSel = host.querySelector<HTMLSelectElement>('[data-testid="machines-ttft-hour-model"]');
    const proxySel = host.querySelector<HTMLSelectElement>('[data-testid="machines-ttft-hour-proxy"]');
    expect(modelSel).not.toBeNull();
    expect(proxySel).not.toBeNull();
    act(() => {
      modelSel!.value = "gemini-4-neon-high";
      modelSel!.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(fetchMock.mock.calls.some(([u]) => String(u).includes("/metrics/ttft?range=today&model=gemini-4-neon-high"))).toBe(true);
    act(() => {
      proxySel!.value = "JP-Tokyo IEPL 02";
      proxySel!.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(
      fetchMock.mock.calls.some(([u]) => {
        const s = String(u);
        return s.includes("/metrics/ttft?range=today") && s.includes("model=gemini-4-neon-high") && s.includes("proxy=JP-Tokyo");
      }),
    ).toBe(true);

    // Switch to 7d range -> fetches /metrics/ttft?range=7d and shows friendly empty state
    const btn7d = host.querySelector<HTMLButtonElement>('[data-testid="machines-ttft-range"] button[data-range="7d"]');
    expect(btn7d).not.toBeNull();
    act(() => btn7d!.click());
    await flush();

    expect(fetchMock.mock.calls.some(([u]) => String(u).includes("/metrics/ttft?range=7d"))).toBe(true);
    expect(host.querySelector('[data-testid="machines-ttft-empty"]')).not.toBeNull();
  });

  it("hides cleanly on 404 (older hub without TTFT endpoint)", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => jsonResp({ error: "not found" }, 404)));
    act(() => root.render(<TtftSummaryCard manager="" />));
    await flush();
    expect(host.querySelector('[data-testid="machines-ttft"]')).toBeNull();
  });

  it("formats TPS values and tooltips safely across missing/invalid inputs", () => {
    expect(formatTps(undefined)).toBe("—");
    expect(formatTps(0)).toBe("—");
    expect(formatTps(-12)).toBe("—");
    expect(formatTps(Number.NaN)).toBe("—");
    expect(formatTps(68.44)).toBe("68.4 tok/s");
    expect(formatTps(124.96)).toBe("125.0 tok/s");
    expect(formatTpsTooltip(undefined, undefined, undefined, 0)).toBeUndefined();
    expect(formatTpsTooltip(68.5, 92.0, 70.1, 52)).toBe("TPS P50 68.5 tok/s · P95 92.0 tok/s · Last 70.1 tok/s · 52×");
    expect(formatHourSlot(0)).toBe("00:00");
    expect(formatHourSlot(9)).toBe("09:00");
    expect(formatHourSlot(23)).toBe("23:00");
    expect(computeHourScaleMax([{ hour: 21, count: 5, p50_ms: 2100, p95_ms: 4200, last_ms: 2000 }])).toBe(4500);
  });
});
