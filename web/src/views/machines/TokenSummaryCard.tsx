// Fleet Token Usage card on the Machines page: supports "Today" (live 10s metrics + TPM + yesterday comparison)
// and "7 days" / "30 days" (server-aggregated range totals, daily avg, cache hit rate, interactive daily bar chart
// with click-to-inspect per-day model breakdown, and previous-period comparisons).
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  buildDayModelRows,
  buildFleetTokenBreakdown,
  buildRangeModelRows,
  fetchMetricsUsageRange,
  formatDeltaPercent,
  formatSharePercent,
  shortMonthDay,
  TOKEN_CARD_RANGES,
  type ModelBreakdownRow,
  type TokenCardRange,
  type UsageRangeDay,
  type UsageRangeSummary,
} from "../../lib/model-usage";
import { formatTokens, hitRate, percentText, totalTokens, type UsageCard } from "../../lib/tokens";
import type { Machine, MachineMetrics } from "../../lib/types";
import { Button, cx, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const DEFAULT_VISIBLE_MODELS = 4;

function machineModelLabel(model: string, tier: string): string {
  if (model === "deepseek-flash") return t("machines-usage.personal_deepseek");
  if (model === "DeepSeek-V4.1-Flash") return t("machines-usage.company_deepseek");
  return tier;
}

function deltaToneClass(ratio: number | null | undefined): string {
  if (ratio == null || Math.round(ratio * 100) === 0) return "text-ink-3";
  return ratio > 0 ? "text-orange" : "text-green";
}

function rangeTitle(range: TokenCardRange): string {
  if (range === "7d") return t("machines-usage.title_7d");
  if (range === "30d") return t("machines-usage.title_30d");
  return t("machines-usage.today_title");
}

function rangeOptionLabel(range: TokenCardRange): string {
  if (range === "7d") return t("machines-usage.range_7d");
  if (range === "30d") return t("machines-usage.range_30d");
  return t("machines-usage.range_today");
}

export function TokenSummaryCard({
  machines,
  metrics,
  hubUsage = [],
  manager,
}: {
  machines: Machine[];
  metrics: MachineMetrics[] | null;
  hubUsage?: UsageCard[];
  manager: string;
}) {
  const [range, setRange] = useState<TokenCardRange>("today");
  const [expanded, setExpanded] = useState(false);
  const [selectedDate, setSelectedDate] = useState<string | null>(null);
  const [hoveredDate, setHoveredDate] = useState<string | null>(null);
  const [cache, setCache] = useState<Record<string, UsageRangeSummary>>({});
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [retryTick, setRetryTick] = useState(0);

  const cacheKey = `${manager}:${range}`;
  const rangeSummary = range !== "today" ? cache[cacheKey] : undefined;

  useEffect(() => {
    setSelectedDate(null);
    setHoveredDate(null);
    setExpanded(false);
    setLoadError("");
  }, [range, manager]);

  useEffect(() => {
    if (range === "today") return;
    let dead = false;
    const load = async () => {
      setLoading(true);
      try {
        const data = await fetchMetricsUsageRange(range, manager);
        if (dead) return;
        setCache((prev) => ({ ...prev, [cacheKey]: data }));
        setLoadError("");
      } catch (e) {
        if (dead) return;
        setLoadError(errorText(e));
      } finally {
        if (!dead) setLoading(false);
      }
    };
    void load();
    const onVisible = () => {
      if (document.visibilityState === "visible") void load();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      dead = true;
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [range, manager, cacheKey, retryTick]);

  // Live "today" breakdown from /api/v1/metrics.
  const todayShares = useMemo(
    () =>
      machines
        .map((m) => ({ id: m.id, name: m.name, usage: metrics?.find((x) => x.machine_id === m.id)?.usage }))
        .filter((s): s is { id: string; name: string; usage: NonNullable<MachineMetrics["usage"]> } => !!s.usage),
    [machines, metrics],
  );
  const allTodayCards = useMemo(() => [...todayShares.map((s) => s.usage), ...hubUsage], [todayShares, hubUsage]);
  const todayBreakdown = useMemo(() => buildFleetTokenBreakdown(allTodayCards), [allTodayCards]);

  const todayHubModels = useMemo(() => {
    const set = new Set<string>();
    for (const u of hubUsage) {
      for (const m of u.models ?? []) if (totalTokens(m) > 0) set.add(m.name.trim() || "unknown");
      for (const m of u.yesterday_models ?? []) if (totalTokens(m) > 0) set.add(m.name.trim() || "unknown");
    }
    return set;
  }, [hubUsage]);

  const todayRankedSources = useMemo(() => {
    const hubTodayTotal = hubUsage.reduce((sum, u) => sum + totalTokens(u.today), 0);
    const sources = [
      ...todayShares.map((s) => ({ id: s.id, name: s.name, tokens: totalTokens(s.usage.today) })),
      ...(hubTodayTotal > 0 ? [{ id: "__hub__", name: t("machines-usage.hub_bg"), tokens: hubTodayTotal }] : []),
    ];
    return sources.filter((s) => s.tokens > 0).sort((a, b) => b.tokens - a.tokens);
  }, [todayShares, hubUsage]);

  const rangeBreakdown = useMemo(() => (rangeSummary ? buildRangeModelRows(rangeSummary) : null), [rangeSummary]);

  const rangeRankedSources = useMemo(() => {
    if (!rangeSummary) return [];
    const nameById = new Map(machines.map((m) => [m.id, m.name]));
    return (rangeSummary.machines ?? [])
      .map((m) => ({
        id: m.id,
        name: m.hub ? t("machines-usage.hub_bg") : m.name || nameById.get(m.id) || m.id,
        tokens: totalTokens(m),
      }))
      .filter((s) => s.tokens > 0)
      .sort((a, b) => b.tokens - a.tokens);
  }, [rangeSummary, machines]);

  const selectedDay = useMemo(
    () => (selectedDate && rangeSummary ? rangeSummary.daily.find((d) => d.date === selectedDate) ?? null : null),
    [selectedDate, rangeSummary],
  );
  const selectedDayModels = useMemo(() => (selectedDay ? buildDayModelRows(selectedDay) : []), [selectedDay]);

  if (range === "today" && !allTodayCards.length) return null;

  const header = (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h2 className="text-[13px] font-medium text-ink">{rangeTitle(range)}</h2>
      <div
        className="flex items-center gap-0.5 rounded-control bg-inset p-0.5 shadow-hairline"
        role="radiogroup"
        aria-label={t("machines-usage.range")}
        data-testid="machines-tokens-range"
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
  );

  if (range === "today") {
    const all = todayBreakdown.todayTotal;
    const totalDelta = formatDeltaPercent(todayBreakdown.totalDeltaRatio);
    const yesterdayHit = todayBreakdown.hasYesterday ? hitRate(todayBreakdown.yesterday) : undefined;
    return (
      <section className="rounded-card bg-surface px-4 py-3 shadow-card col-span-full" data-testid="machines-tokens">
        {header}
        <div className="mt-2 flex flex-wrap items-start gap-x-8 gap-y-2">
          <Stat
            label={t("machines-usage.total")}
            value={formatTokens(all)}
            sub={
              todayBreakdown.hasYesterday ? (
                <span data-testid="machines-tokens-yesterday">
                  {t(todayBreakdown.yesterdayPartial ? "machines-usage.yesterday_compare_partial" : "machines-usage.yesterday_compare", {
                    n: formatTokens(todayBreakdown.yesterdayTotal),
                  })}
                  {totalDelta && (
                    <>
                      {" · "}
                      <span className={cx("font-medium", deltaToneClass(todayBreakdown.totalDeltaRatio))}>{totalDelta}</span>
                    </>
                  )}
                </span>
              ) : undefined
            }
          />
          <Stat label={t("machines-usage.now")} value={t("machines-usage.per_minute_value", { n: formatTokens(todayBreakdown.perMinute) })} />
          <Stat
            label={t("machines-usage.hit_rate_title")}
            value={percentText(hitRate(todayBreakdown.today))}
            sub={yesterdayHit !== undefined ? t("machines-usage.yesterday_hit", { rate: percentText(yesterdayHit) }) : undefined}
          />
          {all > 0 && <MachineShareBar ranked={todayRankedSources} />}
        </div>
        {todayBreakdown.models.length > 0 && (
          <ModelBreakdownList
            title={t("machines-usage.by_model")}
            models={todayBreakdown.models}
            hubModels={todayHubModels}
            hasCompare={todayBreakdown.hasYesterday}
            compareShortKey="machines-usage.yesterday_short"
            expanded={expanded}
            onToggleExpand={() => setExpanded((v) => !v)}
          />
        )}
      </section>
    );
  }

  // 7d / 30d range view
  const total = rangeBreakdown?.total ?? 0;
  const totalDelta = formatDeltaPercent(rangeBreakdown?.totalDeltaRatio);
  const dailyAvg = rangeSummary && rangeSummary.active_days > 0 ? total / rangeSummary.active_days : 0;
  const prevHit = rangeBreakdown?.hasPrevious && rangeSummary?.previous_total ? hitRate(rangeSummary.previous_total) : undefined;
  const prevCompareKey = range === "7d" ? "machines-usage.prev_compare_7d" : "machines-usage.prev_compare_30d";

  return (
    <section className="rounded-card bg-surface px-4 py-3 shadow-card col-span-full" data-testid="machines-tokens" aria-busy={loading}>
      {header}
      {loading && !rangeSummary && (
        <div className="mt-2 py-3">
          <Loading />
        </div>
      )}
      {loadError && !rangeSummary && (
        <div className="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-[8px] bg-red-tint px-3 py-2 text-[12px] text-red" role="alert">
          <span className="flex min-w-0 items-center gap-1.5">
            <Icon name="warning" size={14} className="shrink-0" />
            <span className="min-w-0 break-words">{t("machines-usage.range_load_failed", { error: loadError })}</span>
          </span>
          <Button tone="secondary" icon="retry" onClick={() => setRetryTick((n) => n + 1)}>
            {t("machines-usage.retry")}
          </Button>
        </div>
      )}
      {rangeSummary && rangeBreakdown && (
        <>
          {loadError && (
            <p className="mt-2 rounded-[8px] bg-red-tint px-2.5 py-1.5 text-[11.5px] text-red">
              {t("machines-usage.range_load_failed", { error: loadError })}
            </p>
          )}
          <div className="mt-2 flex flex-wrap items-start gap-x-8 gap-y-2">
            <Stat
              label={t("machines-usage.total")}
              value={formatTokens(total)}
              sub={
                rangeBreakdown.hasPrevious ? (
                  <span data-testid="machines-tokens-prev">
                    {t(prevCompareKey, { n: formatTokens(rangeBreakdown.previousTotal) })}
                    {totalDelta && (
                      <>
                        {" · "}
                        <span className={cx("font-medium", deltaToneClass(rangeBreakdown.totalDeltaRatio))}>{totalDelta}</span>
                      </>
                    )}
                  </span>
                ) : undefined
              }
            />
            <Stat
              label={t("machines-usage.daily_avg")}
              value={formatTokens(dailyAvg)}
              sub={t("machines-usage.active_days", { active: rangeSummary.active_days, days: rangeSummary.days })}
            />
            <Stat
              label={t("machines-usage.hit_rate_title")}
              value={percentText(hitRate(rangeSummary.total))}
              sub={prevHit !== undefined ? t("machines-usage.prev_hit", { rate: percentText(prevHit) }) : undefined}
            />
            {total > 0 && <MachineShareBar ranked={rangeRankedSources} />}
          </div>
          {rangeSummary.daily.length > 0 && (
            <DailyBarChart
              daily={rangeSummary.daily}
              range={range}
              selectedDate={selectedDate}
              hoveredDate={hoveredDate}
              onSelect={(date) => {
                setSelectedDate((prev) => (prev === date ? null : date));
                setExpanded(false);
              }}
              onHover={setHoveredDate}
              onClear={() => {
                setSelectedDate(null);
                setExpanded(false);
              }}
            />
          )}
          {selectedDay ? (
            selectedDayModels.length > 0 ? (
              <ModelBreakdownList
                title={t("machines-usage.day_models_title", { date: selectedDay.date })}
                models={selectedDayModels}
                hubModels={rangeBreakdown.hubModels}
                hasCompare={false}
                compareShortKey="machines-usage.prev_short"
                expanded={expanded}
                onToggleExpand={() => setExpanded((v) => !v)}
              />
            ) : (
              <div className="mt-3 border-t border-line pt-2.5 text-[12px] text-ink-3" data-testid="machines-tokens-day-empty">
                {t("machines-usage.day_no_usage", { date: selectedDay.date })}
              </div>
            )
          ) : rangeBreakdown.models.length > 0 ? (
            <ModelBreakdownList
              title={t("machines-usage.by_model")}
              models={rangeBreakdown.models}
              hubModels={rangeBreakdown.hubModels}
              hasCompare={rangeBreakdown.hasPrevious}
              compareShortKey="machines-usage.prev_short"
              expanded={expanded}
              onToggleExpand={() => setExpanded((v) => !v)}
            />
          ) : (
            <div className="mt-3 border-t border-line pt-2.5 text-[12px] text-ink-3" data-testid="machines-tokens-range-empty">
              {t("machines-usage.empty_range")}
            </div>
          )}
        </>
      )}
    </section>
  );
}

function MachineShareBar({ ranked }: { ranked: { id: string; name: string; tokens: number }[] }) {
  const shade = (i: number) => Math.max(0.85 - i * 0.2, 0.2);
  return (
    <div className="min-w-[220px] flex-1 self-center">
      <div className="flex h-2 gap-0.5 overflow-hidden rounded-full" aria-hidden>
        {ranked.map((s, i) => (
          <div key={s.id} className="h-2 bg-ink" style={{ flexGrow: s.tokens, opacity: shade(i) }} />
        ))}
      </div>
      <div className="mt-1.5 flex flex-wrap gap-x-3 gap-y-0.5 text-[11.5px]">
        {ranked.map((s, i) => (
          <span key={s.id} className="flex items-center gap-1 whitespace-nowrap">
            <span aria-hidden className="inline-block size-2 rounded-full bg-ink" style={{ opacity: shade(i) }} />
            <span className="text-ink-2">{s.name}</span>
            <span className="text-ink-3 tabular-nums">{formatTokens(s.tokens)}</span>
          </span>
        ))}
      </div>
    </div>
  );
}

function DailyBarChart({
  daily,
  range,
  selectedDate,
  hoveredDate,
  onSelect,
  onHover,
  onClear,
}: {
  daily: UsageRangeDay[];
  range: TokenCardRange;
  selectedDate: string | null;
  hoveredDate: string | null;
  onSelect: (date: string) => void;
  onHover: (date: string | null) => void;
  onClear: () => void;
}) {
  const totals = daily.map((d) => totalTokens(d));
  const maxDay = Math.max(0, ...totals);
  const inspectedDate = hoveredDate ?? selectedDate;
  const inspected = inspectedDate ? daily.find((d) => d.date === inspectedDate) ?? null : null;
  const inspectedTotal = inspected ? totalTokens(inspected) : 0;
  const lastIdx = daily.length - 1;
  const is7d = range === "7d";

  // Evenly spaced tick indices for 30d so x-axis labels stay crisp on narrow phones and wide screens.
  const tickIndices = is7d
    ? daily.map((_, i) => i)
    : [...new Set([0, Math.floor(lastIdx * 0.25), Math.floor(lastIdx * 0.5), Math.floor(lastIdx * 0.75), lastIdx])];

  return (
    <div className="mt-3 border-t border-line pt-2.5" data-testid="machines-tokens-daily">
      <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-baseline gap-2">
          <span className="text-[11.5px] font-medium text-ink-2">{t("machines-usage.daily_breakdown")}</span>
          {inspected ? (
            <span className="font-mono text-[11.5px] text-ink tabular-nums" data-testid="machines-tokens-daily-readout">
              {inspected.date} · {formatTokens(inspectedTotal)} · {t("machines-usage.hit", { rate: percentText(hitRate(inspected)) })}
            </span>
          ) : maxDay > 0 ? (
            <span className="text-[11px] text-ink-3 tabular-nums">
              {t("machines-usage.daily_peak", { n: formatTokens(maxDay) })} · {t("machines-usage.daily_hint")}
            </span>
          ) : null}
        </div>
        {selectedDate && (
          <button
            type="button"
            onClick={onClear}
            className="text-[11.5px] text-accent-ink hover:underline"
            data-testid="machines-tokens-day-clear"
          >
            {t("machines-usage.back_to_range")}
          </button>
        )}
      </div>
      <div
        style={{
          display: "flex",
          alignItems: "flex-end",
          gap: is7d ? 8 : 3,
          height: is7d ? 86 : 68,
          paddingTop: is7d ? 16 : 6,
        }}
      >
        {daily.map((d, i) => {
          const tot = totals[i]!;
          const isSelected = selectedDate === d.date;
          const isHovered = hoveredDate === d.date;
          const isToday = i === lastIdx;
          const barMax = is7d ? 56 : 54;
          const barHeight = tot > 0 && maxDay > 0 ? Math.max(4, Math.round((tot / maxDay) * barMax)) : 2;
          let bg = "var(--line)";
          let opacity = 0.7;
          if (tot > 0) {
            if (isSelected) {
              bg = "var(--accent)";
              opacity = 1;
            } else if (isHovered) {
              bg = "var(--accent)";
              opacity = 0.8;
            } else if (isToday && !selectedDate) {
              bg = "var(--accent)";
              opacity = 0.85;
            } else {
              bg = "var(--ink)";
              opacity = selectedDate ? 0.22 : 0.45;
            }
          } else if (isSelected) {
            bg = "var(--accent)";
            opacity = 0.55;
          }
          return (
            <button
              key={d.date}
              type="button"
              data-testid="machines-tokens-day-bar"
              data-date={d.date}
              aria-pressed={isSelected}
              aria-label={`${d.date} ${formatTokens(tot)}`}
              title={`${d.date} · ${formatTokens(tot)} · ${t("machines-usage.hit", { rate: percentText(hitRate(d)) })}`}
              onClick={() => onSelect(d.date)}
              onMouseEnter={() => onHover(d.date)}
              onMouseLeave={() => onHover(null)}
              style={{
                flex: 1,
                minWidth: 0,
                height: "100%",
                display: "flex",
                flexDirection: "column",
                justifyContent: "flex-end",
                alignItems: "center",
                gap: 4,
                padding: 0,
                background: "transparent",
                border: 0,
                cursor: "pointer",
              }}
            >
              {is7d && tot > 0 && (
                <span
                  className={cx("font-mono text-[10px] tabular-nums max-sm:hidden", isSelected ? "font-medium text-ink" : "text-ink-3")}
                  style={{ lineHeight: 1 }}
                >
                  {formatTokens(tot)}
                </span>
              )}
              <span
                style={{
                  display: "block",
                  width: is7d ? "min(100%, 36px)" : "100%",
                  height: barHeight,
                  borderRadius: "3px 3px 1px 1px",
                  background: bg,
                  opacity,
                  transition: "opacity 150ms, background-color 150ms",
                }}
              />
            </button>
          );
        })}
      </div>
      {is7d ? (
        <div style={{ display: "flex", gap: 8, marginTop: 4 }}>
          {daily.map((d, i) => {
            const active = selectedDate === d.date || (!selectedDate && i === lastIdx);
            return (
              <span
                key={d.date}
                className={cx("text-[10.5px] tabular-nums", active ? "font-medium text-ink" : "text-ink-3")}
                style={{ flex: 1, minWidth: 0, textAlign: "center", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}
              >
                {shortMonthDay(d.date)}
              </span>
            );
          })}
        </div>
      ) : (
        <div style={{ display: "flex", justifyContent: "space-between", marginTop: 4 }} className="text-[10.5px] text-ink-3 tabular-nums">
          {tickIndices.map((idx) => (
            <span key={daily[idx]!.date}>{shortMonthDay(daily[idx]!.date)}</span>
          ))}
        </div>
      )}
    </div>
  );
}

function ModelBreakdownList({
  title,
  models,
  hubModels,
  hasCompare,
  compareShortKey,
  expanded,
  onToggleExpand,
}: {
  title: string;
  models: ModelBreakdownRow[];
  hubModels: Set<string>;
  hasCompare: boolean;
  compareShortKey: string;
  expanded: boolean;
  onToggleExpand: () => void;
}) {
  const visibleModels = expanded ? models : models.slice(0, DEFAULT_VISIBLE_MODELS);
  const topModel = Math.max(1, ...models.map((m) => m.todayTotal));
  return (
    <div className="mt-3 border-t border-line pt-2.5" data-testid="machines-tokens-models">
      <div className="mb-1.5 flex items-center justify-between gap-2">
        <span className="text-[11.5px] font-medium text-ink-2">{title}</span>
        {models.length > DEFAULT_VISIBLE_MODELS && (
          <button
            type="button"
            aria-expanded={expanded}
            onClick={onToggleExpand}
            className="text-[11.5px] text-accent-ink hover:underline"
            data-testid="machines-tokens-toggle"
          >
            {expanded ? t("machines-usage.collapse_models") : t("machines-usage.expand_models", { count: models.length })}
          </button>
        )}
      </div>
      <div className="flex flex-col gap-1.5">
        {visibleModels.map((row) => {
          const barPct = row.todayTotal > 0 ? Math.max(2, (100 * row.todayTotal) / topModel) : 0;
          const dText = formatDeltaPercent(row.deltaRatio);
          return (
            <div
              key={row.model}
              data-testid="machines-tokens-model-row"
              data-model={row.model}
              className="flex flex-col gap-1 text-[12px] sm:flex-row sm:items-center sm:gap-3"
            >
              <div className="flex min-w-0 items-center gap-1.5 sm:shrink-0" style={{ flexBasis: "15rem" }}>
                <span aria-hidden className="inline-block size-2 shrink-0 rounded-full" style={{ background: row.classification.color }} />
                {row.classification.tier ? (
                  <>
                    <span className="shrink-0 font-medium text-ink">{machineModelLabel(row.model, row.classification.tier)}</span>
                    {hubModels.has(row.model) && <span className="shrink-0 rounded bg-inset px-1 py-px text-[10px] text-ink-2">{t("machines-usage.hub_bg")}</span>}
                    <span className="min-w-0 truncate font-mono text-[11px] text-ink-3" title={row.model}>
                      {row.model}
                    </span>
                  </>
                ) : (
                  <>
                    <span className="min-w-0 truncate font-mono text-ink" title={row.model}>
                      {row.model === "unknown" ? t("machines-usage.unknown_model") : row.model}
                    </span>
                    {hubModels.has(row.model) && <span className="shrink-0 rounded bg-inset px-1 py-px text-[10px] text-ink-2">{t("machines-usage.hub_bg")}</span>}
                  </>
                )}
              </div>
              <span aria-hidden className="flex h-1.5 flex-1 overflow-hidden rounded-full bg-inset" style={{ minWidth: 64 }}>
                {barPct > 0 && <span className="h-1.5 rounded-full" style={{ width: `${barPct}%`, background: row.classification.color }} />}
              </span>
              <div className="flex shrink-0 flex-wrap items-baseline justify-end gap-x-3 gap-y-0.5 tabular-nums">
                <span className="text-right font-mono font-medium text-ink" style={{ minWidth: 52 }}>
                  {formatTokens(row.todayTotal)}
                </span>
                <span className="text-right text-[11.5px] text-ink-2" style={{ minWidth: 42 }}>
                  {formatSharePercent(row.share)}
                </span>
                <span className="text-right text-[11.5px] text-ink-3" style={{ minWidth: 60 }}>
                  {t("machines-usage.hit", { rate: percentText(row.hitRate) })}
                </span>
                {hasCompare && (
                  <span className="text-right text-[11px] text-ink-3" style={{ minWidth: 96 }} data-testid="model-yesterday">
                    {t(compareShortKey, { n: formatTokens(row.yesterdayTotal ?? 0) })}
                    {dText ? (
                      <>
                        {" "}
                        <span className={cx("font-medium", deltaToneClass(row.deltaRatio))}>{dText}</span>
                      </>
                    ) : row.todayTotal > 0 ? (
                      <>
                        {" "}
                        <span className="font-medium text-accent-ink">{t("machines-usage.new_today")}</span>
                      </>
                    ) : null}
                  </span>
                )}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

function Stat({ label, value, sub, warn }: { label: string; value: string; sub?: React.ReactNode; warn?: boolean }) {
  return (
    <div className="min-w-0">
      <div className="text-[11px] text-ink-3">{label}</div>
      <div className={cx("font-mono text-[18px] leading-tight font-medium tabular-nums", warn ? "text-red" : "text-ink")}>{value}</div>
      {sub && <div className="truncate text-[10.5px] text-ink-3 tabular-nums">{sub}</div>}
    </div>
  );
}
