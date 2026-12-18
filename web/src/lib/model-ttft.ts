// Passive Model × Egress IP (Proxy Node) TTFT types, API fetcher, and formatting helpers for the Machines page.
import { api } from "./api";
import { withManager } from "./manager-choice";
import { classifyModel, type TokenCardRange } from "./model-usage";

export type TtftViewMode = "model" | "proxy" | "hour";
export const TTFT_VIEW_MODES: readonly TtftViewMode[] = ["model", "proxy", "hour"];

export type TtftPrecision = "stream_ttft" | "first_item" | "first_block";

export interface TtftFastestProxy {
  proxy_node: string;
  egress_ip: string;
  region?: string;
  p50_ms: number;
  vs_avg_pct?: number;
  vs_active_pct?: number;
}

export interface TtftActiveEgress {
  machine_id: string;
  machine_name?: string;
  client?: string;
  routing_mode?: string;
  proxy_node: string;
  egress_ip?: string;
  region?: string;
  routing: string;
  direct_egress_ip?: string;
  direct_region?: string;
}

export interface TtftModelSpread {
  fastest_model: string;
  fastest_p50_ms: number;
  slowest_model: string;
  slowest_p50_ms: number;
  ratio: number;
}

export interface TtftModelProxyRow {
  proxy_node: string;
  egress_ip: string;
  region?: string;
  routing: string;
  active?: boolean;
  count: number;
  p50_ms: number;
  p95_ms: number;
  last_ms: number;
  tps_count?: number;
  tps_p50?: number;
  tps_p95?: number;
  tps_last?: number;
}

export interface TtftModelSummary {
  model: string;
  precision: TtftPrecision | string;
  hub?: boolean;
  count: number;
  p50_ms: number;
  p95_ms: number;
  last_ms: number;
  tps_count?: number;
  tps_p50?: number;
  tps_p95?: number;
  tps_last?: number;
  proxies: TtftModelProxyRow[];
}

export interface TtftProxyModelRow {
  model: string;
  precision: TtftPrecision | string;
  hub?: boolean;
  count: number;
  p50_ms: number;
  p95_ms: number;
  last_ms: number;
  tps_count?: number;
  tps_p50?: number;
  tps_p95?: number;
  tps_last?: number;
}

export interface TtftProxySummary {
  proxy_node: string;
  egress_ip: string;
  region?: string;
  routing: string;
  active?: boolean;
  count: number;
  p50_ms: number;
  p95_ms: number;
  last_ms: number;
  tps_count?: number;
  tps_p50?: number;
  tps_p95?: number;
  tps_last?: number;
  models: TtftProxyModelRow[];
}

export interface TtftHourSummary {
  hour: number;
  count: number;
  p50_ms: number;
  p95_ms: number;
  last_ms: number;
  tps_count?: number;
  tps_p50?: number;
  tps_p95?: number;
  tps_last?: number;
}

/** GET /api/v1/metrics/ttft?range=today|7d|30d[&model=...&proxy=...]. */
export interface TtftSummary {
  range: TokenCardRange;
  zone: string;
  sample_count: number;
  tps_sample_count?: number;
  precision_counts?: Record<string, number>;
  fastest_proxy?: TtftFastestProxy;
  active_egress?: TtftActiveEgress;
  model_spread?: TtftModelSpread;
  by_model: TtftModelSummary[];
  by_proxy: TtftProxySummary[];
  by_hour?: TtftHourSummary[];
}

export async function fetchMetricsTtft(
  range: TokenCardRange,
  manager?: string,
  filter?: { model?: string; proxy?: string },
): Promise<TtftSummary> {
  const qs = new URLSearchParams({ range });
  if (filter?.model) qs.set("model", filter.model);
  if (filter?.proxy) qs.set("proxy", filter.proxy);
  const res = await api<{ ttft: TtftSummary }>(withManager(`/metrics/ttft?${qs.toString()}`, manager));
  return res.ttft;
}

/** Format latency in ms as "0.62s" / "1.48s" / "12.4s" (or "480ms" below 100ms). */
export function formatTtftSeconds(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "—";
  if (ms < 100) return `${Math.round(ms)}ms`;
  const sec = ms / 1000;
  if (sec >= 10) return `${sec.toFixed(1)}s`;
  return `${sec.toFixed(2)}s`;
}

/** Format output generation speed as "68.4 tok/s" (or "—" when unavailable). */
export function formatTps(tps?: number): string {
  if (tps == null || !Number.isFinite(tps) || tps <= 0) return "—";
  return `${tps.toFixed(1)} tok/s`;
}

/** Format a compact TPS breakdown tooltip (P50 / P95 / Last / sample count). */
export function formatTpsTooltip(p50?: number, p95?: number, last?: number, count?: number): string | undefined {
  if (!count || count <= 0 || !p50 || p50 <= 0) return undefined;
  const parts = [`TPS P50 ${formatTps(p50)}`];
  if (p95 && p95 > 0) parts.push(`P95 ${formatTps(p95)}`);
  if (last && last > 0) parts.push(`Last ${formatTps(last)}`);
  parts.push(`${count}×`);
  return parts.join(" · ");
}

/** Format positive latency delta vs fastest peer: "+390ms (+30%)" or "+1.25s (+62%)". */
export function formatTtftDelta(valueMs: number, fastestMs: number): { deltaText: string; pctText: string } | null {
  if (!Number.isFinite(valueMs) || !Number.isFinite(fastestMs) || fastestMs <= 0) return null;
  const diff = Math.round(valueMs - fastestMs);
  if (diff <= 0) return null;
  const pct = Math.round((diff / fastestMs) * 100);
  const deltaText = diff >= 1000 ? `+${(diff / 1000).toFixed(2)}s` : `+${diff}ms`;
  return { deltaText, pctText: `(+${pct}%)` };
}

/** Compute a clean rounded horizontal axis ceiling (in ms) across all visible P50/P95 bars. */
export function computeTtftScaleMax(summary: TtftSummary): number {
  let maxMs = 0;
  for (const m of summary.by_model ?? []) {
    maxMs = Math.max(maxMs, m.p95_ms, m.p50_ms);
    for (const p of m.proxies ?? []) {
      maxMs = Math.max(maxMs, p.p95_ms, p.p50_ms);
    }
  }
  for (const p of summary.by_proxy ?? []) {
    maxMs = Math.max(maxMs, p.p95_ms, p.p50_ms);
    for (const m of p.models ?? []) {
      maxMs = Math.max(maxMs, m.p95_ms, m.p50_ms);
    }
  }
  if (maxMs <= 0) return 4500;
  // Round up to a neat 0.5s or 1.0s step so the axis ruler looks clean (e.g. 4.5s, 5.0s, 8.0s).
  const step = maxMs <= 5000 ? 500 : 1000;
  return Math.max(1500, Math.ceil(maxMs / step) * step);
}

/** Short display label for a model in summary KPIs (e.g. "DeepSeek", "AGY Neon", "Codex"). */
export function shortModelDisplayName(model: string): string {
  const cls = classifyModel(model);
  return cls.tier || model;
}

/** Format proxy client identifier into a human-friendly title. */
export function proxyClientTitle(client?: string): string {
  switch ((client ?? "").toLowerCase()) {
    case "shadowrocket":
      return "Shadowrocket";
    case "clash":
      return "Clash / Mihomo";
    case "surge":
      return "Surge";
    default:
      return "";
  }
}

/** Format an hour bucket (0..23) as "00:00" .. "23:00". */
export function formatHourSlot(hour: number): string {
  const h = Math.max(0, Math.min(23, Math.trunc(hour)));
  return `${String(h).padStart(2, "0")}:00`;
}

/** Compute a clean rounded axis ceiling (ms) across hourly buckets. */
export function computeHourScaleMax(hours: readonly TtftHourSummary[]): number {
  let maxMs = 0;
  for (const h of hours) {
    if (h.count > 0) {
      maxMs = Math.max(maxMs, h.p95_ms, h.p50_ms);
    }
  }
  if (maxMs <= 0) return 4500;
  const step = maxMs <= 5000 ? 500 : 1000;
  return Math.max(1500, Math.ceil(maxMs / step) * step);
}

/** Format an axis ceiling (ms) as "4.5s" or "6s". */
export function formatScaleRuler(maxMs: number): string {
  const sec = maxMs / 1000;
  return Number.isInteger(sec) ? `${sec}s` : `${sec.toFixed(1)}s`;
}
