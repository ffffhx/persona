// Per-model token aggregation, tier classification, and Today vs Yesterday / 7d / 30d breakdown for the Machines page Token card.
import { api } from "./api";
import { withManager } from "./manager-choice";
import { addTokens, hitRate, totalTokens, type UsageCard, type UsageShare, type UsageTokens } from "./tokens";

export type TokenCardRange = "today" | "7d" | "30d";
export const TOKEN_CARD_RANGES: readonly TokenCardRange[] = ["today", "7d", "30d"];

export interface UsageRangeMachine extends UsageTokens {
  id: string;
  name: string;
  hub?: boolean;
}

export interface UsageRangeModel extends UsageTokens {
  name: string;
  hub?: boolean;
  previous?: UsageTokens;
}

export interface UsageRangeDay extends UsageTokens {
  /** Calendar date in the hub's configured user timezone (YYYY-MM-DD). */
  date: string;
  models?: UsageShare[];
}

/** GET /api/v1/metrics/usage?range=today|7d|30d. */
export interface UsageRangeSummary {
  range: TokenCardRange;
  days: number;
  zone: string;
  stored?: boolean;
  active_days: number;
  total: UsageTokens;
  previous_total?: UsageTokens;
  machines: UsageRangeMachine[];
  models: UsageRangeModel[];
  daily: UsageRangeDay[];
}

export async function fetchMetricsUsageRange(range: TokenCardRange, manager?: string): Promise<UsageRangeSummary> {
  const res = await api<{ usage: UsageRangeSummary }>(withManager(`/metrics/usage?range=${range}`, manager));
  return res.usage;
}

export type ModelFamily = "agy-neon" | "agy-carbon" | "agy-flash" | "agy" | "codex" | "deepseek" | "claude" | "other";

export interface ModelClassification {
  family: ModelFamily;
  /** Human-readable model family / tier (e.g. "AGY Neon", "AGY Carbon", "Codex", "DeepSeek"); "" for unknown/other. */
  tier: string;
  /** Raw model identifier as recorded by the session transcript/rollout. */
  raw: string;
  /** CSS color token for the model's dot and normalized bar. */
  color: string;
}

/** Classify a raw model ID from machine_usage into its model family / tier for display. */
export function classifyModel(modelId: string): ModelClassification {
  const raw = modelId.trim() || "unknown";
  const bare = raw.slice(raw.lastIndexOf("/") + 1).toLowerCase();
  if (!bare || bare === "unknown") {
    return { family: "other", tier: "", raw: "unknown", color: "var(--ink-3)" };
  }
  if (bare.includes("neon")) {
    return { family: "agy-neon", tier: "AGY Neon", raw, color: "var(--accent)" };
  }
  if (bare.includes("carbon")) {
    return { family: "agy-carbon", tier: "AGY Carbon", raw, color: "var(--ai)" };
  }
  if (bare.startsWith("deepseek")) {
    return { family: "deepseek", tier: "DeepSeek", raw, color: "var(--usage-cache-read)" };
  }
  if (bare.startsWith("gemini") || bare.startsWith("agy") || bare.includes("antigravity")) {
    if (bare.includes("flash")) {
      return { family: "agy-flash", tier: "AGY Flash", raw, color: "var(--green)" };
    }
    return { family: "agy", tier: "AGY", raw, color: "var(--accent)" };
  }
  if (bare.startsWith("gpt") || bare === "codex" || bare.includes("codex") || /^o[134](?:$|[-.])/.test(bare)) {
    return { family: "codex", tier: "Codex", raw, color: "var(--orange)" };
  }
  if (bare.startsWith("claude") || bare.startsWith("opus") || bare.startsWith("sonnet") || bare.startsWith("haiku")) {
    const tier = bare.includes("opus")
      ? "Claude Opus"
      : bare.includes("sonnet")
        ? "Claude Sonnet"
        : bare.includes("haiku")
          ? "Claude Haiku"
          : "Claude";
    return { family: "claude", tier, raw, color: "var(--usage-output)" };
  }
  return { family: "other", tier: "", raw, color: "var(--ink-3)" };
}

export interface ModelBreakdownRow {
  model: string;
  classification: ModelClassification;
  today: UsageTokens;
  todayTotal: number;
  /** Fraction of today's total tokens across the fleet (0..1). */
  share: number;
  hitRate: number | undefined;
  yesterday?: UsageTokens;
  yesterdayTotal?: number;
  /** Relative change vs yesterday: (today - yesterday) / yesterday; null if yesterday is 0; undefined if yesterday unavailable. */
  deltaRatio?: number | null;
}

export interface FleetTokenBreakdown {
  today: UsageTokens;
  todayTotal: number;
  perMinute: number;
  hasYesterday: boolean;
  yesterday: UsageTokens;
  yesterdayTotal: number;
  yesterdayPartial: boolean;
  totalDeltaRatio: number | null | undefined;
  models: ModelBreakdownRow[];
}

function deltaRatio(today: number, yesterday: number): number | null {
  if (yesterday <= 0) return null;
  return (today - yesterday) / yesterday;
}

function accumulateShares(target: Map<string, UsageTokens>, list: readonly UsageShare[] | undefined): void {
  if (!list) return;
  for (const s of list) {
    const key = s.name.trim() || "unknown";
    const prev = target.get(key);
    target.set(key, prev ? addTokens(prev, s) : { in: s.in ?? 0, cache_write: s.cache_write ?? 0, cache_read: s.cache_read ?? 0, out: s.out ?? 0, req: s.req ?? 0 });
  }
}

/** Aggregate per-model today & yesterday usage across all scoped machines' UsageCard snapshots. */
export function buildFleetTokenBreakdown(cards: readonly UsageCard[]): FleetTokenBreakdown {
  let today: UsageTokens = {};
  let yesterday: UsageTokens = {};
  let perMinute = 0;
  let hasYesterday = false;
  let yesterdayPartial = false;
  const todayByModel = new Map<string, UsageTokens>();
  const yesterdayByModel = new Map<string, UsageTokens>();

  for (const card of cards) {
    today = addTokens(today, card.today);
    perMinute += card.per_minute;
    accumulateShares(todayByModel, card.models);
    if (card.yesterday !== undefined) {
      hasYesterday = true;
      yesterday = addTokens(yesterday, card.yesterday);
      if (card.yesterday_partial) yesterdayPartial = true;
      accumulateShares(yesterdayByModel, card.yesterday_models);
    }
  }

  const todayTotal = totalTokens(today);
  const yesterdayTotal = totalTokens(yesterday);
  const names = new Set<string>([...todayByModel.keys(), ...(hasYesterday ? yesterdayByModel.keys() : [])]);
  const models: ModelBreakdownRow[] = [];

  for (const model of names) {
    const t = todayByModel.get(model) ?? {};
    const tTotal = totalTokens(t);
    const y = hasYesterday ? (yesterdayByModel.get(model) ?? {}) : undefined;
    const yTotal = y ? totalTokens(y) : undefined;
    if (tTotal <= 0 && (yTotal ?? 0) <= 0) continue;
    models.push({
      model,
      classification: classifyModel(model),
      today: t,
      todayTotal: tTotal,
      share: todayTotal > 0 ? tTotal / todayTotal : 0,
      hitRate: hitRate(t),
      yesterday: y,
      yesterdayTotal: yTotal,
      deltaRatio: yTotal !== undefined ? deltaRatio(tTotal, yTotal) : undefined,
    });
  }

  models.sort((a, b) => {
    if (b.todayTotal !== a.todayTotal) return b.todayTotal - a.todayTotal;
    const by = b.yesterdayTotal ?? 0;
    const ay = a.yesterdayTotal ?? 0;
    if (by !== ay) return by - ay;
    return a.model.localeCompare(b.model);
  });

  return {
    today,
    todayTotal,
    perMinute,
    hasYesterday,
    yesterday,
    yesterdayTotal,
    yesterdayPartial,
    totalDeltaRatio: hasYesterday ? deltaRatio(todayTotal, yesterdayTotal) : undefined,
    models,
  };
}

/** Format a 0..1 share as a compact percentage (e.g. "67.4%", "2.7%", "<0.1%", "100%", "0%"). */
export function formatSharePercent(share: number): string {
  if (!Number.isFinite(share) || share <= 0) return "0%";
  const pct = share * 100;
  if (pct < 0.1) return "<0.1%";
  if (pct >= 99.95) return "100%";
  return `${pct.toFixed(1)}%`;
}

/** Format a relative change ratio as a signed percentage ("+22%", "-84%", "0%"), or null when there is no baseline. */
export function formatDeltaPercent(ratio: number | null | undefined): string | null {
  if (ratio === null || ratio === undefined || !Number.isFinite(ratio)) return null;
  const pct = Math.round(ratio * 100);
  if (pct > 0) return `+${pct}%`;
  return `${pct}%`;
}

/** Convert a UsageRangeSummary's models into ModelBreakdownRow[] for the shared per-model list UI. */
export function buildRangeModelRows(summary: UsageRangeSummary): {
  total: number;
  previousTotal: number;
  hasPrevious: boolean;
  totalDeltaRatio: number | null | undefined;
  hubModels: Set<string>;
  models: ModelBreakdownRow[];
} {
  const total = totalTokens(summary.total);
  const previousTotal = summary.previous_total ? totalTokens(summary.previous_total) : 0;
  const hasPrevious = summary.previous_total !== undefined && previousTotal > 0;
  const hubModels = new Set<string>();
  const models: ModelBreakdownRow[] = [];

  for (const m of summary.models ?? []) {
    const key = m.name.trim() || "unknown";
    if (m.hub) hubModels.add(key);
    const currTotal = totalTokens(m);
    const prevTotal = m.previous ? totalTokens(m.previous) : undefined;
    if (currTotal <= 0 && (!hasPrevious || (prevTotal ?? 0) <= 0)) continue;
    models.push({
      model: key,
      classification: classifyModel(key),
      today: m,
      todayTotal: currTotal,
      share: total > 0 ? currTotal / total : 0,
      hitRate: hitRate(m),
      yesterday: hasPrevious ? (m.previous ?? {}) : undefined,
      yesterdayTotal: hasPrevious ? (prevTotal ?? 0) : undefined,
      deltaRatio: hasPrevious ? deltaRatio(currTotal, prevTotal ?? 0) : undefined,
    });
  }

  models.sort((a, b) => {
    if (b.todayTotal !== a.todayTotal) return b.todayTotal - a.todayTotal;
    const by = b.yesterdayTotal ?? 0;
    const ay = a.yesterdayTotal ?? 0;
    if (by !== ay) return by - ay;
    return a.model.localeCompare(b.model);
  });

  return {
    total,
    previousTotal,
    hasPrevious,
    totalDeltaRatio: hasPrevious ? deltaRatio(total, previousTotal) : undefined,
    hubModels,
    models,
  };
}

/** Convert a single day's models from UsageRangeDay into ModelBreakdownRow[]. */
export function buildDayModelRows(day: UsageRangeDay): ModelBreakdownRow[] {
  const dayTot = totalTokens(day);
  const rows: ModelBreakdownRow[] = [];
  for (const m of day.models ?? []) {
    const key = m.name.trim() || "unknown";
    const t = totalTokens(m);
    if (t <= 0) continue;
    rows.push({
      model: key,
      classification: classifyModel(key),
      today: m,
      todayTotal: t,
      share: dayTot > 0 ? t / dayTot : 0,
      hitRate: hitRate(m),
    });
  }
  rows.sort((a, b) => (b.todayTotal !== a.todayTotal ? b.todayTotal - a.todayTotal : a.model.localeCompare(b.model)));
  return rows;
}

/** Compact "MM-DD" display from an ISO date "YYYY-MM-DD". */
export function shortMonthDay(date: string): string {
  const m = /^\d{4}-(\d{2}-\d{2})$/.exec(date);
  return m ? m[1]! : date;
}
