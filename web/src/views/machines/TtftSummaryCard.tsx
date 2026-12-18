// Passive Model × Egress IP (Proxy Node) TTFT card on the Machines page:
// compares first-token latency across models and proxy nodes with zero extra LLM token cost.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import {
  computeHourScaleMax,
  computeTtftScaleMax,
  fetchMetricsTtft,
  formatHourSlot,
  formatScaleRuler,
  formatTps,
  formatTpsTooltip,
  formatTtftDelta,
  formatTtftSeconds,
  proxyClientTitle,
  shortModelDisplayName,
  TTFT_VIEW_MODES,
  type TtftHourSummary,
  type TtftModelSummary,
  type TtftProxySummary,
  type TtftSummary,
  type TtftViewMode,
} from "../../lib/model-ttft";
import { classifyModel, TOKEN_CARD_RANGES, type TokenCardRange } from "../../lib/model-usage";
import { documentPage, visiblePoll } from "../../lib/visible-poll";
import { Button, cx, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

function ttftModelLabel(model: string): string {
  if (model === "deepseek-flash") return t("machines-usage.personal_deepseek");
  if (model === "DeepSeek-V4.1-Flash") return t("machines-usage.company_deepseek");
  const cls = classifyModel(model);
  return cls.tier || (model === "unknown" ? t("machines-usage.unknown_model") : model);
}

function rangeOptionLabel(range: TokenCardRange): string {
  if (range === "7d") return t("machines-usage.range_7d");
  if (range === "30d") return t("machines-usage.range_30d");
  return t("machines-usage.range_today");
}

function sampleKpiLabel(range: TokenCardRange): string {
  if (range === "7d") return t("machines-usage.ttft_kpi_samples_7d");
  if (range === "30d") return t("machines-usage.ttft_kpi_samples_30d");
  return t("machines-usage.ttft_kpi_samples_today");
}

function routingModeLabel(mode?: string): string {
  switch ((mode ?? "").toLowerCase()) {
    case "proxy":
      return t("machines-usage.ttft_routing_proxy");
    case "direct":
      return t("machines-usage.ttft_routing_direct");
    case "config":
      return t("machines-usage.ttft_routing_config");
    default:
      return "";
  }
}

function precisionLabel(precision: string): string {
  switch (precision) {
    case "stream_ttft":
      return t("machines-usage.ttft_precision_stream");
    case "first_item":
      return t("machines-usage.ttft_precision_first_item");
    case "first_block":
      return t("machines-usage.ttft_precision_first_block");
    default:
      return precision;
  }
}

function precisionBadgeClass(precision: string): string {
  if (precision === "first_item") {
    return "bg-orange-tint text-orange";
  }
  return "bg-inset text-ink-2 border border-line";
}

function barPercent(ms: number, scaleMax: number): number {
  if (!Number.isFinite(ms) || ms <= 0 || scaleMax <= 0) return 0;
  return Math.max(2, Math.min(100, (ms / scaleMax) * 100));
}

export function TtftSummaryCard({
  manager,
  initialData,
  initialView = "model",
}: {
  manager: string;
  /** Optional static summary for isolated previews/tests (skips network polling when provided). */
  initialData?: TtftSummary;
  initialView?: TtftViewMode;
}) {
  const [view, setView] = useState<TtftViewMode>(initialView);
  const [range, setRange] = useState<TokenCardRange>("today");
  const [hourModel, setHourModel] = useState("");
  const [hourProxy, setHourProxy] = useState("");
  const [cache, setCache] = useState<Record<string, TtftSummary>>(() =>
    initialData ? { [`${manager}:${initialData.range}`]: initialData } : {},
  );
  const [hourCache, setHourCache] = useState<Record<string, TtftHourSummary[]>>({});
  const [hourLoading, setHourLoading] = useState(false);
  const [loading, setLoading] = useState(!initialData);
  const [loadError, setLoadError] = useState("");
  const [unsupported, setUnsupported] = useState(false);
  const [retryTick, setRetryTick] = useState(0);

  const cacheKey = `${manager}:${range}`;
  const summary = initialData && range === initialData.range ? initialData : cache[cacheKey];
  const hourFilterActive = hourModel !== "" || hourProxy !== "";
  const hourCacheKey = `${manager}:${range}:${hourModel}:${hourProxy}`;
  const activeHours = useMemo(() => {
    const raw = hourFilterActive ? hourCache[hourCacheKey] : summary?.by_hour;
    if (!raw || raw.length === 0) return [];
    const byH = new Map<number, TtftHourSummary>();
    for (const h of raw) byH.set(h.hour, h);
    return Array.from({ length: 24 }, (_, hour) => byH.get(hour) ?? { hour, count: 0, p50_ms: 0, p95_ms: 0, last_ms: 0 });
  }, [hourFilterActive, hourCache, hourCacheKey, summary]);

  useEffect(() => {
    setLoadError("");
  }, [range, manager]);

  useEffect(() => {
    if (view !== "hour" || !hourFilterActive) {
      setHourLoading(false);
      return;
    }
    let dead = false;
    setHourLoading(!hourCache[hourCacheKey]);
    fetchMetricsTtft(range, manager, { model: hourModel || undefined, proxy: hourProxy || undefined })
      .then((data) => {
        if (dead) return;
        setHourCache((prev) => ({ ...prev, [hourCacheKey]: data.by_hour ?? [] }));
      })
      .catch(() => {})
      .finally(() => {
        if (!dead) setHourLoading(false);
      });
    return () => {
      dead = true;
    };
  }, [view, range, manager, hourModel, hourProxy, hourFilterActive, hourCacheKey, retryTick]);

  useEffect(() => {
    if (initialData) return;
    let dead = false;
    const load = async () => {
      setLoading((prev) => prev || !cache[cacheKey]);
      try {
        const data = await fetchMetricsTtft(range, manager);
        if (dead) return;
        setUnsupported(false);
        setCache((prev) => ({ ...prev, [cacheKey]: data }));
        setLoadError("");
      } catch (e) {
        if (dead) return;
        if (e instanceof ApiError && e.status === 404) {
          setUnsupported(true);
          setLoadError("");
        } else {
          setLoadError(errorText(e));
        }
      } finally {
        if (!dead) setLoading(false);
      }
    };
    const intervalMs = range === "today" ? 15_000 : 60_000;
    const stop = visiblePoll(() => void load(), intervalMs, documentPage);
    return () => {
      dead = true;
      stop();
    };
  }, [range, manager, cacheKey, retryTick, initialData]);

  const scaleMax = useMemo(
    () => (view === "hour" ? computeHourScaleMax(activeHours) : summary ? computeTtftScaleMax(summary) : 4500),
    [view, activeHours, summary],
  );

  const proxyOptions = useMemo(() => {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const p of summary?.by_proxy ?? []) {
      if (p.proxy_node && !seen.has(p.proxy_node)) {
        seen.add(p.proxy_node);
        out.push(p.proxy_node);
      }
    }
    return out;
  }, [summary]);

  const precisionBreakdownText = useMemo(() => {
    const counts = summary?.precision_counts;
    if (!counts) return t("machines-usage.ttft_zero_extra_sub");
    const parts: string[] = [];
    for (const key of ["stream_ttft", "first_item", "first_block"] as const) {
      const n = counts[key] ?? 0;
      if (n > 0) {
        parts.push(t("machines-usage.ttft_precision_count", { label: precisionLabel(key), count: n }));
      }
    }
    if ((summary?.tps_sample_count ?? 0) > 0) {
      parts.push(`TPS ${summary!.tps_sample_count}`);
    }
    return parts.length > 0 ? parts.join(" · ") : t("machines-usage.ttft_zero_extra_sub");
  }, [summary]);

  const fastestOverseasP50 = useMemo(() => {
    const first = (summary?.by_proxy ?? []).find((p) => p.routing === "proxy");
    return first?.p50_ms ?? 0;
  }, [summary]);

  if (unsupported) return null;

  const clientTitle = proxyClientTitle(summary?.active_egress?.client);
  const activeNodeLabel = clientTitle
    ? t("machines-usage.ttft_kpi_active_node_client", { client: clientTitle })
    : t("machines-usage.ttft_kpi_active_node");

  const activeSubParts = [
    summary?.active_egress?.egress_ip,
    summary?.active_egress?.region,
    routingModeLabel(summary?.active_egress?.routing_mode),
  ].filter(Boolean);

  const fastestProxy = summary?.fastest_proxy;
  const fastestCompareText = fastestProxy
    ? fastestProxy.vs_active_pct != null && fastestProxy.vs_active_pct < 0
      ? t("machines-usage.ttft_faster_than_active", { pct: Math.abs(fastestProxy.vs_active_pct) })
      : fastestProxy.vs_avg_pct != null && fastestProxy.vs_avg_pct < 0
        ? t("machines-usage.ttft_faster_than_avg", { pct: Math.abs(fastestProxy.vs_avg_pct) })
        : ""
    : "";

  const spread = summary?.model_spread;
  const spreadValue = spread
    ? spread.fastest_model === spread.slowest_model
      ? formatTtftSeconds(spread.fastest_p50_ms)
      : `${formatTtftSeconds(spread.fastest_p50_ms)} ~ ${formatTtftSeconds(spread.slowest_p50_ms)}`
    : "—";

  const hasSamples = (summary?.sample_count ?? 0) > 0;

  return (
    <section
      className="rounded-card bg-surface px-4 py-3 shadow-card col-span-full"
      data-testid="machines-ttft"
      aria-busy={loading && !summary}
    >
      {/* Top header: title + view mode segmented + time range segmented */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <h2 className="text-[13px] font-medium text-ink">{t("machines-usage.ttft_title")}</h2>
          <span className="rounded-full bg-inset px-2 py-0.5 text-[10.5px] text-ink-3 whitespace-nowrap">
            {t("machines-usage.ttft_passive_badge")}
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div
            className="flex items-center gap-0.5 rounded-control bg-inset p-0.5 shadow-hairline"
            role="radiogroup"
            aria-label={t("machines-usage.ttft_view_label")}
            data-testid="machines-ttft-view"
          >
            {TTFT_VIEW_MODES.map((m) => (
              <button
                key={m}
                type="button"
                role="radio"
                aria-checked={view === m}
                data-view={m}
                onClick={() => setView(m)}
                style={{ whiteSpace: "nowrap" }}
                className={cx(
                  "flex h-7 items-center rounded-[7px] px-2.5 text-[12px] transition-[background-color,color] duration-150",
                  view === m ? "bg-surface font-medium text-ink shadow-btn" : "text-ink-3 hover:text-ink-2",
                )}
              >
                {m === "model"
                  ? t("machines-usage.ttft_view_model")
                  : m === "proxy"
                    ? t("machines-usage.ttft_view_proxy")
                    : t("machines-usage.ttft_view_hour")}
              </button>
            ))}
          </div>
          <div
            className="flex items-center gap-0.5 rounded-control bg-inset p-0.5 shadow-hairline"
            role="radiogroup"
            aria-label={t("machines-usage.range")}
            data-testid="machines-ttft-range"
          >
            {TOKEN_CARD_RANGES.map((r) => (
              <button
                key={r}
                type="button"
                role="radio"
                aria-checked={range === r}
                data-range={r}
                onClick={() => setRange(r)}
                style={{ whiteSpace: "nowrap" }}
                className={cx(
                  "flex h-7 items-center rounded-[7px] px-2.5 text-[12px] transition-[background-color,color] duration-150",
                  range === r ? "bg-surface font-medium text-ink shadow-btn" : "text-ink-3 hover:text-ink-2",
                )}
              >
                {rangeOptionLabel(r)}
              </button>
            ))}
          </div>
        </div>
      </div>

      {loading && !summary && (
        <div className="mt-2 py-3">
          <Loading />
        </div>
      )}

      {loadError && !summary && (
        <div className="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-[8px] bg-red-tint px-3 py-2 text-[12px] text-red" role="alert">
          <span className="flex min-w-0 items-center gap-1.5">
            <Icon name="warning" size={14} className="shrink-0" />
            <span className="min-w-0 break-words">{t("machines-usage.ttft_load_failed", { error: loadError })}</span>
          </span>
          <Button tone="secondary" icon="retry" onClick={() => setRetryTick((n) => n + 1)}>
            {t("machines-usage.retry")}
          </Button>
        </div>
      )}

      {summary && (
        <>
          {loadError && (
            <p className="mt-2 rounded-[8px] bg-red-tint px-2.5 py-1.5 text-[11.5px] text-red">
              {t("machines-usage.ttft_load_failed", { error: loadError })}
            </p>
          )}

          {/* 4-column KPI strip (2×2 on phones, 4 cols on sm+) */}
          <div className="mt-2.5 grid grid-cols-2 gap-x-4 gap-y-2 sm:grid-cols-4" data-testid="machines-ttft-kpis">
            <KpiStat
              label={t("machines-usage.ttft_kpi_fastest_proxy")}
              value={fastestProxy ? fastestProxy.proxy_node : "—"}
              sub={
                fastestProxy ? (
                  <span>
                    <span className="font-mono">P50 {formatTtftSeconds(fastestProxy.p50_ms)}</span>
                    {fastestProxy.egress_ip ? <span className="font-mono"> · {fastestProxy.egress_ip}</span> : null}
                    {fastestCompareText ? (
                      <>
                        {" · "}
                        <span className="font-medium text-green">{fastestCompareText}</span>
                      </>
                    ) : null}
                  </span>
                ) : (
                  t("machines-usage.ttft_no_data")
                )
              }
            />
            <KpiStat
              label={activeNodeLabel}
              value={summary.active_egress?.proxy_node || "—"}
              sub={activeSubParts.length > 0 ? activeSubParts.join(" · ") : t("machines-usage.ttft_no_data")}
            />
            <KpiStat
              label={t("machines-usage.ttft_kpi_model_spread")}
              value={spreadValue}
              monoValue
              sub={
                spread ? (
                  spread.fastest_model === spread.slowest_model ? (
                    t("machines-usage.ttft_spread_single", { model: shortModelDisplayName(spread.fastest_model) })
                  ) : (
                    <span>
                      {t("machines-usage.ttft_spread_sub", {
                        fast: shortModelDisplayName(spread.fastest_model),
                        slow: shortModelDisplayName(spread.slowest_model),
                        ratio: spread.ratio.toFixed(1),
                      })}
                    </span>
                  )
                ) : (
                  t("machines-usage.ttft_no_data")
                )
              }
            />
            <KpiStat
              label={sampleKpiLabel(range)}
              value={t("machines-usage.ttft_samples_count", { count: summary.sample_count })}
              monoValue
              sub={precisionBreakdownText}
            />
          </div>

          {!hasSamples ? (
            <div
              className="mt-3 rounded-[8px] border border-line bg-inset px-3.5 py-4 text-center"
              data-testid="machines-ttft-empty"
            >
              <div className="text-[12.5px] font-medium text-ink-2">{t("machines-usage.ttft_empty_title")}</div>
              <p className="mx-auto mt-1 text-[11.5px] text-ink-3 leading-relaxed" style={{ maxWidth: 540 }}>
                {t("machines-usage.ttft_empty_body")}
              </p>
            </div>
          ) : (
            <div className="mt-3 border-t border-line pt-2.5">
              {/* Subheader + legend */}
              <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
                <span className="text-[11.5px] font-medium text-ink-2">
                  {view === "model"
                    ? t("machines-usage.ttft_sub_by_model")
                    : view === "proxy"
                      ? t("machines-usage.ttft_sub_by_proxy")
                      : `${t("machines-usage.ttft_view_hour")} (00:00–23:00 · ${summary.zone})`}
                </span>
                <div className="flex flex-wrap items-center gap-3 text-[11px] text-ink-3">
                  <span className="inline-flex items-center gap-1">
                    <span aria-hidden className="inline-block h-1.5 w-3 rounded-full bg-accent" />
                    {t("machines-usage.ttft_legend_p50")}
                  </span>
                  <span className="inline-flex items-center gap-1">
                    <span aria-hidden className="inline-block h-1.5 w-3 rounded-full bg-accent" style={{ opacity: 0.25 }} />
                    {t("machines-usage.ttft_legend_p95")}
                  </span>
                  <span className="inline-flex items-center gap-1">
                    <span aria-hidden className="inline-block size-2 rounded-full bg-green" />
                    {view === "model"
                      ? t("machines-usage.ttft_legend_fastest")
                      : view === "proxy"
                        ? t("machines-usage.ttft_legend_fastest_proxy")
                        : t("machines-usage.ttft_badge_fastest")}
                  </span>
                </div>
              </div>

              {view === "model" ? (
                <ByModelList models={summary.by_model} scaleMax={scaleMax} />
              ) : view === "proxy" ? (
                <ByProxyGrid proxies={summary.by_proxy} fastestOverseasP50={fastestOverseasP50} scaleMax={scaleMax} />
              ) : (
                <ByHourView
                  hours={activeHours}
                  scaleMax={scaleMax}
                  models={summary.by_model}
                  proxyOptions={proxyOptions}
                  hourModel={hourModel}
                  hourProxy={hourProxy}
                  loading={hourLoading}
                  onModelChange={setHourModel}
                  onProxyChange={setHourProxy}
                  onClearFilters={() => {
                    setHourModel("");
                    setHourProxy("");
                  }}
                />
              )}

              {/* Footer note + axis ruler */}
              <div className="mt-2.5 flex flex-wrap items-baseline justify-between gap-2 border-t border-line pt-2 text-[11px] text-ink-3">
                <span className="min-w-0 leading-relaxed">{t("machines-usage.ttft_footnote")}</span>
                <span className="shrink-0 font-mono tabular-nums">
                  {t("machines-usage.ttft_ruler", { max: formatScaleRuler(scaleMax) })}
                </span>
              </div>
            </div>
          )}
        </>
      )}
    </section>
  );
}

function DualLatencyBar({
  p50,
  p95,
  scaleMax,
  color,
  height = 6,
  stackMobile = false,
}: {
  p50: number;
  p95: number;
  scaleMax: number;
  color: string;
  height?: number;
  stackMobile?: boolean;
}) {
  const p50Pct = barPercent(p50, scaleMax);
  const p95Pct = Math.max(p50Pct, barPercent(p95, scaleMax));
  return (
    <span
      aria-hidden
      className={cx(
        "relative block overflow-hidden rounded-full bg-inset",
        stackMobile ? "w-full shrink-0 sm:w-auto sm:flex-1" : "flex-1",
      )}
      style={{ height, minWidth: 64 }}
    >
      {p95Pct > 0 && (
        <span
          className="absolute inset-y-0 left-0 rounded-full"
          style={{ width: `${p95Pct}%`, background: color, opacity: 0.24 }}
        />
      )}
      {p50Pct > 0 && (
        <span
          className="absolute inset-y-0 left-0 rounded-full"
          style={{ width: `${p50Pct}%`, background: color }}
        />
      )}
    </span>
  );
}

function ByModelList({ models, scaleMax }: { models: TtftModelSummary[]; scaleMax: number }) {
  return (
    <div className="flex flex-col gap-2" data-testid="machines-ttft-by-model">
      {models.map((row) => {
        const cls = classifyModel(row.model);
        const fastestProxyP50 = row.proxies.length > 0 ? row.proxies[0]!.p50_ms : 0;
        return (
          <div
            key={row.model}
            data-testid="machines-ttft-model-group"
            data-model={row.model}
            className="overflow-hidden rounded-[8px] border border-line bg-surface"
          >
            {/* Model summary header row */}
            <div className="flex flex-col gap-1.5 bg-inset px-3 py-2 text-[12px] sm:flex-row sm:items-center sm:gap-3">
              <div className="flex min-w-0 w-full items-center gap-1.5 sm:w-52 sm:shrink-0 lg:w-[320px]">
                <span aria-hidden className="inline-block size-2 shrink-0 rounded-full" style={{ background: cls.color }} />
                <span className="shrink-0 font-medium text-ink">{ttftModelLabel(row.model)}</span>
                {row.hub && (
                  <span className="shrink-0 rounded bg-surface px-1 py-px text-[10px] text-ink-2 shadow-hairline">
                    {t("machines-usage.hub_bg")}
                  </span>
                )}
                <span className="min-w-0 truncate font-mono text-[11px] text-ink-3" title={row.model}>
                  {row.model}
                </span>
                <span className={cx("shrink-0 rounded px-1.5 py-px text-[10px] whitespace-nowrap", precisionBadgeClass(row.precision))}>
                  {precisionLabel(row.precision)}
                </span>
              </div>

              <DualLatencyBar p50={row.p50_ms} p95={row.p95_ms} scaleMax={scaleMax} color={cls.color} height={7} stackMobile />

              <div className="flex shrink-0 flex-wrap items-baseline justify-end gap-x-3 gap-y-0.5 font-mono text-[11.5px] tabular-nums">
                <span className="text-ink">
                  <span className="text-[10.5px] font-sans text-ink-3 mr-0.5">P50</span>
                  <span className="font-semibold">{formatTtftSeconds(row.p50_ms)}</span>
                </span>
                <span className="text-ink-2">
                  <span className="text-[10.5px] font-sans text-ink-3 mr-0.5">P95</span>
                  {formatTtftSeconds(row.p95_ms)}
                </span>
                <span className="text-ink-3">{t("machines-usage.ttft_last_label", { v: formatTtftSeconds(row.last_ms) })}</span>
                <span
                  className="text-ink whitespace-nowrap"
                  data-testid="machines-tps-model"
                  title={formatTpsTooltip(row.tps_p50, row.tps_p95, row.tps_last, row.tps_count)}
                >
                  <span className="text-[10.5px] font-sans text-ink-3 mr-0.5">TPS</span>
                  <span className={row.tps_p50 ? "font-semibold" : "text-ink-3"}>{formatTps(row.tps_p50)}</span>
                  {row.tps_count ? <span className="text-[10.5px] text-ink-3"> ({row.tps_count})</span> : null}
                </span>
                <span className="text-right text-ink-3" style={{ minWidth: 34 }}>
                  {t("machines-usage.ttft_samples_short", { count: row.count })}
                </span>
              </div>
            </div>

            {/* Proxy node sub-rows under this model */}
            {row.proxies.length > 0 && (
              <div className="divide-y divide-line px-3">
                {row.proxies.map((px, idx) => {
                  const isDirect = px.routing === "direct";
                  const isFastest = idx === 0 && !isDirect;
                  const delta = idx > 0 ? formatTtftDelta(px.p50_ms, fastestProxyP50) : null;
                  const barColor = isFastest || isDirect ? "var(--green)" : "var(--ink-2)";
                  const metaText = [px.egress_ip, px.region].filter(Boolean).join(" · ");
                  return (
                    <div
                      key={`${px.proxy_node}:${px.egress_ip}:${px.routing}`}
                      data-testid="machines-ttft-model-proxy-row"
                      className="flex flex-col gap-1 py-1.5 text-[11.5px] sm:flex-row sm:items-center sm:gap-3"
                    >
                      <div className="flex min-w-0 w-full items-center gap-1.5 sm:w-52 sm:shrink-0 lg:w-[320px]" style={{ paddingLeft: 8 }}>
                        <span className="truncate font-medium text-ink" title={px.proxy_node}>
                          {px.proxy_node}
                        </span>
                        {px.active && (
                          <span className="shrink-0 rounded bg-accent-tint px-1.5 py-px text-[10px] font-medium text-accent-ink whitespace-nowrap">
                            {t("machines-usage.ttft_badge_current")}
                          </span>
                        )}
                        {metaText && (
                          <span className="min-w-0 truncate font-mono text-[10.5px] text-ink-3" title={metaText}>
                            {metaText}
                          </span>
                        )}
                      </div>

                      <DualLatencyBar p50={px.p50_ms} p95={px.p95_ms} scaleMax={scaleMax} color={barColor} height={5} stackMobile />

                      <div className="flex shrink-0 flex-wrap items-center justify-end gap-x-3 gap-y-0.5 font-mono text-[11.5px] tabular-nums">
                        <span className="text-right" style={{ minWidth: 108 }}>
                          {isDirect ? (
                            <span className="inline-block rounded bg-green-tint px-1.5 py-px font-sans text-[10px] font-medium text-green whitespace-nowrap">
                              {px.region?.startsWith("CN") ? t("machines-usage.ttft_badge_cn_direct") : t("machines-usage.ttft_badge_direct")}
                            </span>
                          ) : isFastest ? (
                            <span className="inline-block rounded bg-green-tint px-1.5 py-px font-sans text-[10px] font-medium text-green whitespace-nowrap">
                              {t("machines-usage.ttft_badge_fastest")}
                            </span>
                          ) : delta ? (
                            <span className="text-[11px] font-medium text-orange whitespace-nowrap">
                              {delta.deltaText} {delta.pctText}
                            </span>
                          ) : null}
                        </span>
                        <span className={cx("text-right font-semibold", isFastest ? "text-green" : "text-ink")} style={{ minWidth: 44 }}>
                          {formatTtftSeconds(px.p50_ms)}
                        </span>
                        <span className="text-right text-ink-3" style={{ minWidth: 44 }}>
                          {formatTtftSeconds(px.p95_ms)}
                        </span>
                        <span
                          className={cx("text-right whitespace-nowrap", px.tps_p50 ? "text-ink-2" : "text-ink-3")}
                          style={{ minWidth: 74 }}
                          title={formatTpsTooltip(px.tps_p50, px.tps_p95, px.tps_last, px.tps_count)}
                        >
                          {formatTps(px.tps_p50)}
                        </span>
                        <span className="text-right text-ink-3" style={{ minWidth: 34 }}>
                          {t("machines-usage.ttft_samples_short", { count: px.count })}
                        </span>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}

function ByProxyGrid({
  proxies,
  fastestOverseasP50,
  scaleMax,
}: {
  proxies: TtftProxySummary[];
  fastestOverseasP50: number;
  scaleMax: number;
}) {
  const firstOverseasKey = useMemo(() => {
    const first = proxies.find((p) => p.routing === "proxy");
    return first ? `${first.proxy_node}:${first.egress_ip}` : "";
  }, [proxies]);

  return (
    <div className="grid grid-cols-1 gap-2.5 lg:grid-cols-2" data-testid="machines-ttft-by-proxy">
      {proxies.map((px) => {
        const key = `${px.proxy_node}:${px.egress_ip}:${px.routing}`;
        const isDirect = px.routing === "direct";
        const isFastestOverseas = !isDirect && `${px.proxy_node}:${px.egress_ip}` === firstOverseasKey;
        const delta = !isDirect && !isFastestOverseas ? formatTtftDelta(px.p50_ms, fastestOverseasP50) : null;
        return (
          <div
            key={key}
            data-testid="machines-ttft-proxy-card"
            className="flex flex-col rounded-[8px] border border-line bg-surface p-3"
          >
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="truncate text-[13px] font-semibold text-ink" title={px.proxy_node}>
                    {px.proxy_node}
                  </span>
                  {isDirect && (
                    <span className="rounded bg-green-tint px-1.5 py-px text-[10px] font-medium text-green whitespace-nowrap">
                      {px.region?.startsWith("CN") ? t("machines-usage.ttft_badge_cn_direct") : t("machines-usage.ttft_badge_direct")}
                    </span>
                  )}
                  {isFastestOverseas && (
                    <span className="rounded bg-green-tint px-1.5 py-px text-[10px] font-medium text-green whitespace-nowrap">
                      {t("machines-usage.ttft_badge_fastest")}
                    </span>
                  )}
                  {px.active && (
                    <span className="rounded bg-accent-tint px-1.5 py-px text-[10px] font-medium text-accent-ink whitespace-nowrap">
                      {t("machines-usage.ttft_badge_current_active")}
                    </span>
                  )}
                </div>
                <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[11px] text-ink-3 tabular-nums">
                  {px.egress_ip && <span>{px.egress_ip}</span>}
                  {px.region && <span>{px.region}</span>}
                  <span>{t("machines-usage.ttft_samples_short", { count: px.count })}</span>
                  {delta && <span className="font-medium text-orange">{delta.pctText.slice(1, -1)}</span>}
                </div>
              </div>
              <div className="shrink-0 text-right font-mono tabular-nums">
                <div className={cx("text-[15px] leading-tight font-semibold", isFastestOverseas ? "text-green" : "text-ink")}>
                  {formatTtftSeconds(px.p50_ms)}
                </div>
                <div className="text-[10.5px] text-ink-3">P95 {formatTtftSeconds(px.p95_ms)}</div>
                <div
                  className={cx("text-[10.5px] whitespace-nowrap", px.tps_p50 ? "text-ink-2" : "text-ink-3")}
                  title={formatTpsTooltip(px.tps_p50, px.tps_p95, px.tps_last, px.tps_count)}
                >
                  TPS {formatTps(px.tps_p50)}
                </div>
              </div>
            </div>

            {px.models.length > 0 && (
              <div className="mt-2.5 flex flex-col gap-1.5 border-t border-line pt-2">
                {px.models.map((m) => {
                  const cls = classifyModel(m.model);
                  return (
                    <div key={m.model} className="flex items-center gap-2 text-[11.5px]">
                      <div className="flex min-w-0 items-center gap-1.5 shrink-0" style={{ width: 132 }}>
                        <span aria-hidden className="inline-block size-2 shrink-0 rounded-full" style={{ background: cls.color }} />
                        <span className="truncate font-medium text-ink" title={m.model}>
                          {ttftModelLabel(m.model)}
                        </span>
                      </div>
                      <DualLatencyBar p50={m.p50_ms} p95={m.p95_ms} scaleMax={scaleMax} color={cls.color} height={5} />
                      <span className="shrink-0 font-mono text-[11px] tabular-nums text-ink whitespace-nowrap">
                        <span className="font-medium">{formatTtftSeconds(m.p50_ms)}</span>
                        <span className="text-ink-3"> / {formatTtftSeconds(m.p95_ms)}</span>
                        <span
                          className={m.tps_p50 ? "text-ink-2" : "text-ink-3"}
                          title={formatTpsTooltip(m.tps_p50, m.tps_p95, m.tps_last, m.tps_count)}
                        >
                          {" · "}
                          {formatTps(m.tps_p50)}
                        </span>
                      </span>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}

function ByHourView({
  hours,
  scaleMax,
  models,
  proxyOptions,
  hourModel,
  hourProxy,
  loading,
  onModelChange,
  onProxyChange,
  onClearFilters,
}: {
  hours: TtftHourSummary[];
  scaleMax: number;
  models: TtftModelSummary[];
  proxyOptions: string[];
  hourModel: string;
  hourProxy: string;
  loading: boolean;
  onModelChange: (v: string) => void;
  onProxyChange: (v: string) => void;
  onClearFilters: () => void;
}) {
  const active = useMemo(() => hours.filter((h) => h.count > 0), [hours]);
  const fastest = useMemo(
    () => (active.length > 0 ? active.reduce((best, cur) => (cur.p50_ms < best.p50_ms ? cur : best)) : undefined),
    [active],
  );
  const slowest = useMemo(
    () => (active.length > 1 ? active.reduce((worst, cur) => (cur.p50_ms > worst.p50_ms ? cur : worst)) : undefined),
    [active],
  );
  const hasFilter = hourModel !== "" || hourProxy !== "";

  return (
    <div className="flex flex-col gap-2.5" data-testid="machines-ttft-by-hour">
      {/* Filter bar (model & proxy node) + fastest/slowest hour comparison */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5">
          <select
            aria-label={t("machines-usage.model")}
            data-testid="machines-ttft-hour-model"
            value={hourModel}
            onChange={(e) => onModelChange(e.target.value)}
            className="h-7 rounded-control border border-line bg-inset px-2 text-[11.5px] text-ink"
          >
            <option value="">{t("machines-usage.all_models")}</option>
            {models.map((m) => (
              <option key={m.model} value={m.model}>
                {ttftModelLabel(m.model)} ({m.model})
              </option>
            ))}
          </select>
          <select
            aria-label={t("machines-usage.ttft_view_proxy")}
            data-testid="machines-ttft-hour-proxy"
            value={hourProxy}
            onChange={(e) => onProxyChange(e.target.value)}
            className="h-7 rounded-control border border-line bg-inset px-2 text-[11.5px] text-ink"
          >
            <option value="">{t("machines-usage.ttft_all_proxies")}</option>
            {proxyOptions.map((px) => (
              <option key={px} value={px}>
                {px}
              </option>
            ))}
          </select>
          {hasFilter && (
            <button
              type="button"
              onClick={onClearFilters}
              className="h-7 rounded-control border border-line bg-surface px-2 text-[11px] text-ink-2 hover:text-ink whitespace-nowrap"
            >
              {t("machines-usage.clear_filters")}
            </button>
          )}
        </div>
        {fastest && slowest && fastest.hour !== slowest.hour && (
          <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 font-mono text-[11px] tabular-nums">
            <span className="text-green whitespace-nowrap">
              {t("machines-usage.ttft_badge_fastest")} {formatHourSlot(fastest.hour)} · {formatTtftSeconds(fastest.p50_ms)}
            </span>
            <span className="text-orange whitespace-nowrap">
              {t("machines-usage.ttft_badge_slowest")} {formatHourSlot(slowest.hour)} · {formatTtftSeconds(slowest.p50_ms)}
            </span>
          </div>
        )}
      </div>

      {loading ? (
        <div className="py-3">
          <Loading />
        </div>
      ) : active.length === 0 ? (
        <div className="rounded-[8px] border border-line bg-inset px-3.5 py-4 text-center text-[11.5px] text-ink-3">
          {t("machines-usage.ttft_no_data")}
        </div>
      ) : (
        <>
          {/* Compact 24-hour visual chart (00..23) */}
          <div className="rounded-[8px] border border-line bg-inset px-2.5 py-2" data-testid="machines-ttft-hour-chart">
            <div className="flex gap-0.5" style={{ alignItems: "flex-end", height: 72 }}>
              {hours.map((h) => {
                const isFastest = fastest?.hour === h.hour;
                const isSlowest = slowest?.hour === h.hour && slowest.hour !== fastest?.hour;
                const color = isFastest ? "var(--green)" : isSlowest ? "var(--orange)" : "var(--accent)";
                const p50H = h.count > 0 ? Math.max(8, barPercent(h.p50_ms, scaleMax)) : 0;
                const p95H = h.count > 0 ? Math.max(p50H, barPercent(h.p95_ms, scaleMax)) : 0;
                const tip =
                  h.count > 0
                    ? `${formatHourSlot(h.hour)} · P50 ${formatTtftSeconds(h.p50_ms)} · P95 ${formatTtftSeconds(h.p95_ms)}${h.tps_p50 ? ` · TPS ${formatTps(h.tps_p50)}` : ""} · ${t("machines-usage.ttft_samples_short", { count: h.count })}`
                    : `${formatHourSlot(h.hour)} · ${t("machines-usage.ttft_no_data")}`;
                return (
                  <div
                    key={h.hour}
                    title={tip}
                    className="relative flex-1 min-w-0 rounded-full"
                    style={{ height: "100%" }}
                  >
                    {h.count > 0 ? (
                      <>
                        <span
                          aria-hidden
                          className="absolute inset-x-0 rounded-full"
                          style={{ bottom: 0, height: `${p95H}%`, background: color, opacity: 0.24 }}
                        />
                        <span
                          aria-hidden
                          className="absolute inset-x-0 rounded-full"
                          style={{ bottom: 0, height: `${p50H}%`, background: color }}
                        />
                      </>
                    ) : (
                      <span
                        aria-hidden
                        className="absolute inset-x-0 rounded-full bg-surface"
                        style={{ bottom: 0, height: 3, opacity: 0.6 }}
                      />
                    )}
                  </div>
                );
              })}
            </div>
            <div className="mt-1 flex justify-between font-mono text-[10px] text-ink-3 tabular-nums">
              <span>00</span>
              <span>04</span>
              <span>08</span>
              <span>12</span>
              <span>16</span>
              <span>20</span>
              <span>23</span>
            </div>
          </div>

          {/* Active hour breakdown rows (00:00 -> 23:00) */}
          <div className="overflow-hidden rounded-[8px] border border-line bg-surface divide-y divide-line px-3">
            {active.map((h) => {
              const isFastest = fastest?.hour === h.hour;
              const isSlowest = slowest?.hour === h.hour && slowest.hour !== fastest?.hour;
              const color = isFastest ? "var(--green)" : isSlowest ? "var(--orange)" : "var(--accent)";
              return (
                <div
                  key={h.hour}
                  data-testid="machines-ttft-hour-row"
                  data-hour={h.hour}
                  className="flex flex-col gap-1 py-1.5 text-[11.5px] sm:flex-row sm:items-center sm:gap-3"
                >
                  <div className="flex items-center gap-1.5 shrink-0" style={{ minWidth: 112 }}>
                    <span className="font-mono font-medium text-ink tabular-nums">{formatHourSlot(h.hour)}</span>
                    {isFastest && (
                      <span className="rounded bg-green-tint px-1.5 py-px text-[10px] font-medium text-green whitespace-nowrap">
                        {t("machines-usage.ttft_badge_fastest")}
                      </span>
                    )}
                    {isSlowest && (
                      <span className="rounded bg-orange-tint px-1.5 py-px text-[10px] font-medium text-orange whitespace-nowrap">
                        {t("machines-usage.ttft_badge_slowest")}
                      </span>
                    )}
                  </div>

                  <DualLatencyBar p50={h.p50_ms} p95={h.p95_ms} scaleMax={scaleMax} color={color} height={5} stackMobile />

                  <div className="flex shrink-0 flex-wrap items-center justify-end gap-x-3 gap-y-0.5 font-mono text-[11.5px] tabular-nums">
                    <span className={cx("text-right font-semibold", isFastest ? "text-green" : isSlowest ? "text-orange" : "text-ink")} style={{ minWidth: 44 }}>
                      {formatTtftSeconds(h.p50_ms)}
                    </span>
                    <span className="text-right text-ink-3" style={{ minWidth: 44 }}>
                      {formatTtftSeconds(h.p95_ms)}
                    </span>
                    <span
                      className={cx("text-right whitespace-nowrap", h.tps_p50 ? "text-ink-2" : "text-ink-3")}
                      style={{ minWidth: 74 }}
                      title={formatTpsTooltip(h.tps_p50, h.tps_p95, h.tps_last, h.tps_count)}
                    >
                      {formatTps(h.tps_p50)}
                    </span>
                    <span className="text-right text-ink-3" style={{ minWidth: 34 }}>
                      {t("machines-usage.ttft_samples_short", { count: h.count })}
                    </span>
                  </div>
                </div>
              );
            })}
          </div>
        </>
      )}
    </div>
  );
}

function KpiStat({
  label,
  value,
  sub,
  monoValue = false,
}: {
  label: string;
  value: string;
  sub?: React.ReactNode;
  monoValue?: boolean;
}) {
  return (
    <div className="min-w-0">
      <div className="truncate text-[11px] text-ink-3">{label}</div>
      <div
        className={cx(
          "truncate text-[15px] leading-snug font-semibold text-ink",
          monoValue && "font-mono tabular-nums",
        )}
        title={value}
      >
        {value}
      </div>
      {sub && <div className="truncate text-[10.5px] text-ink-3 tabular-nums">{sub}</div>}
    </div>
  );
}
