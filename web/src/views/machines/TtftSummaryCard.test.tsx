// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TtftSummary } from "../../lib/model-ttft";
import { TtftSummaryCard } from "./TtftSummaryCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SAMPLE_TODAY: TtftSummary = {
  range: "today",
  zone: "Asia/Shanghai",
  sample_count: 342,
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
      proxies: [
        { proxy_node: "直连 (DIRECT)", egress_ip: "192.0.2.10", region: "CN · Beijing", routing: "direct", count: 64, p50_ms: 620, p95_ms: 1180, last_ms: 580 },
      ],
    },
    {
      model: "gemini-4-neon-high",
      precision: "stream_ttft",
      count: 118,
      p50_ms: 1480,
      p95_ms: 3120,
      last_ms: 1310,
      proxies: [
        { proxy_node: "JP-Tokyo IEPL 02", egress_ip: "203.0.113.42", region: "JP · Tokyo", routing: "proxy", count: 52, p50_ms: 1290, p95_ms: 2640, last_ms: 1210 },
        { proxy_node: "US-Home 05", egress_ip: "198.51.100.25", region: "US · Illinois", routing: "proxy", active: true, count: 66, p50_ms: 1680, p95_ms: 3410, last_ms: 1590 },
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
      models: [
        { model: "gemini-4-neon-high", precision: "stream_ttft", count: 52, p50_ms: 1290, p95_ms: 2640, last_ms: 1210 },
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
    expect(host.querySelectorAll('[data-testid="machines-ttft-model-group"]').length).toBe(3);

    // Switch to "by proxy IP" view
    const proxyBtn = host.querySelector<HTMLButtonElement>('[data-testid="machines-ttft-view"] button[data-view="proxy"]');
    expect(proxyBtn).not.toBeNull();
    act(() => proxyBtn!.click());
    expect(host.querySelectorAll('[data-testid="machines-ttft-proxy-card"]').length).toBe(2);
    expect(host.textContent).toContain("+55%");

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
});
