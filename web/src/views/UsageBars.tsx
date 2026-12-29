// Sidebar bottom classic expanded horizontal quota card (#2432, docs/server/usage-windows.md):
// Default desktop ("summary") view renders a static multi-row card showing every live account's 5h, 7d and per-model
// horizontal remaining HP bars (>50% green, 21-50% orange, <=20% red), right-aligned reset time/countdown, in-card manual
// refresh with continuous spinner, company-funded launcher badges, and probe/missed-sleep diagnostics (auto-clearing
// once a newer successful sample arrives) — without a redundant click popover.
// Collapsed rail ("compact" / "icon") variants retain the compact trigger + UsagePopover for narrow spaces.
import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { formatDate, t as tr } from "../i18n";
import { markId } from "../lib/agent-kind";
import { useSidebarUsageMode, useUsageAlertAt } from "../lib/sidebar-usage";
import { setSidebarUsageCollapsed, useSidebarUsageCollapsed } from "../lib/usage-classic";
import {
  canonicalUsageProvider,
  classicBalanceTone,
  classicRemainingTone,
  displayUsageAccounts,
  formatClassicBalance,
  isBalanceAccount,
  isHistoricalCodexReading,
  protectReserve,
  remainingPercent,
  remainingTone,
  resetLabel,
  selectSidebarUsageItems,
  sidebarUsageAccountNeedsAttention,
  sidebarUsageNeedsAttention,
  sidebarWindowTitle,
  sidebarWindows,
  sourceNames,
  tightestRemaining,
  usageCanRefresh,
  usedPercent,
  usePinnedUsageAccounts,
  useUsagePercentScale,
  useUsageWindows,
  windowKey,
  type RemainingTone,
  type UnconnectedProvider,
  type UsageAccount,
} from "../lib/usage-windows";
import { AgentMark } from "../ui/AgentMark";
import { cx, Spinner, useNow } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { useEscapeClose } from "../ui/overlay";
import { lazyDialog } from "./LazyOverlay";
import type { RootOverlayProps } from "./shell/root-overlays";
import type { SidebarUsageVariant } from "./sidebar-placements";
import type { CompanyQuotaEntry } from "./UsageUnconnected";
import { UsageUnconnectedLoader } from "./UsageUnconnectedLoader";

const UsagePopover = lazyDialog<RootOverlayProps<"core/shell.usage-popover"> & { open: boolean; onClose: () => void }>(
  () => import("./UsagePopover").then((m) => m.UsagePopover),
);

const clamp = (p: number) => Math.min(100, Math.max(0, p));
const shown = (p: number) => `${Math.round(p)}%`;
const RING_MASK = "radial-gradient(farthest-side, transparent calc(100% - 2.3px), #000 calc(100% - 1.9px))";
export const TONE_BG: Record<RemainingTone, string> = { green: "bg-green", orange: "bg-orange", red: "bg-red" };
export const TONE_TEXT: Record<RemainingTone, string> = { green: "text-green", orange: "text-orange", red: "text-red" };
const ITEM_NAME = "min-w-0 flex-1 truncate text-submeta text-ink-2";
const ITEM_VALUE = "shrink-0 whitespace-nowrap text-submeta tabular-nums";
const COMPANY_BADGE_STYLE = { backgroundColor: "color-mix(in srgb, currentColor 12%, transparent)" } as const;

/** Classic horizontal HP-style bar: fills with remaining share (>50% green, 21-50% orange, <=20% red). */
export function Meter({ used, expected, label, tall }: { used: number; expected?: number; label: string; tall?: boolean }) {
  const rem = remainingPercent(used);
  const tone = classicRemainingTone(rem);
  return (
    <div
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(rem)}
      data-usage-meter
      data-tone={tone}
      className={cx("relative w-full rounded-full bg-inset", tall ? "h-1.5" : "h-1")}
    >
      <div className={cx("h-full rounded-full transition-[width] duration-300", TONE_BG[tone])} style={{ width: `${rem}%` }} />
      {expected !== undefined && (
        <span
          aria-hidden
          data-pace-tick
          className="absolute -top-0.5 -bottom-0.5 w-0.5 -translate-x-1/2 rounded-full bg-ink-2"
          style={{ left: `${clamp(100 - expected)}%` }}
        />
      )}
    </div>
  );
}

const protectionReasonSet = new Set(["agy_profile_protected", "agy_profile_awaiting_confirmation", "agy_protection_config_invalid"]);

let loadedProbeHelpers: typeof import("./UsageProbeText") | undefined;

function basicAccountStatus(a: UsageAccount): string {
  if (isHistoricalCodexReading(a)) return tr("usage.codex_local_reading");
  if (a.notice?.trim()) return a.notice.trim();
  if (a.headline?.trim() && a.windows.length === 0) return a.headline.trim();
  return a.stale || a.problem ? tr("usage.stale_title") : "";
}

/** Dot colour when an account has no quota windows: never green on missing/failed/not-ready states. */
export function emptyWindowDotClass(a: UsageAccount): string {
  const r = a.probe?.reason;
  if (!r && !a.problem) return a.stale ? "bg-orange" : "bg-ink-3";
  if (r && (protectionReasonSet.has(r) || r === "waiting_pro_quota" || r === "unverified")) return "bg-ink-3";
  return "bg-red";
}

/** Resolve the brand/model mark shown inside a compact/icon sidebar ring. */
function stripMarkAgent(provider: string, model?: string): string {
  const m = model?.trim().toLowerCase();
  if (m) {
    if (m.includes("gemini")) return "gemini";
    if (m.includes("claude")) return "claude";
    if (m.includes("codex") || m.includes("gpt")) return "codex";
  }
  return canonicalUsageProvider(provider);
}

/** Inline circular ring for compact/icon rail variants. */
function StripRing({
  value,
  tone,
  stale,
  label,
  agent,
  markLabel,
  compact,
}: {
  value?: number;
  tone?: RemainingTone;
  stale?: boolean;
  label?: string;
  agent?: string;
  markLabel?: string;
  compact?: boolean;
}) {
  if (value === undefined || !tone) {
    return <span className="inline-block h-4 w-4 shrink-0 rounded-full border border-dashed border-ink-3" aria-hidden="true" />;
  }
  const v = clamp(value);
  const size = compact ? 18 : 22;
  const track = v === 0 && tone === "red" && !stale ? "color-mix(in srgb, var(--red) 35%, transparent)" : "var(--line-strong)";
  return (
    <span
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(v)}
      data-usage-ring
      data-tone={tone}
      className={cx("relative inline-flex shrink-0 items-center justify-center", stale && "opacity-60")}
      style={{ width: size, height: size }}
    >
      <span
        aria-hidden="true"
        className={cx("pointer-events-none absolute inset-0 rounded-full", stale ? "text-ink-3" : TONE_TEXT[tone])}
        style={{ background: `conic-gradient(currentColor ${v}%, ${track} 0)`, WebkitMaskImage: RING_MASK, maskImage: RING_MASK }}
      />
      <AgentMark agent={agent} label={markLabel} size={compact ? 9 : 11} decorative className="text-ink" />
    </span>
  );
}

/** Order accounts for the classic expanded card: active windowed accounts first (tightest first), then balance/notice/probe accounts, stale last. */
function sortClassicAccounts(accounts: UsageAccount[]): UsageAccount[] {
  return [...accounts].sort((a, b) => {
    const staleDiff = Number(Boolean(a.stale)) - Number(Boolean(b.stale));
    if (staleDiff !== 0) return staleDiff;
    const aHasWin = a.windows.length > 0 ? 0 : 1;
    const bHasWin = b.windows.length > 0 ? 0 : 1;
    if (aHasWin !== bHasWin) return aHasWin - bHasWin;
    if (aHasWin === 0) {
      const ta = tightestRemaining(a);
      const tb = tightestRemaining(b);
      const remDiff = Math.round(ta.remaining) - Math.round(tb.remaining);
      if (remDiff !== 0) return remDiff;
    }
    return canonicalUsageProvider(a.provider).localeCompare(canonicalUsageProvider(b.provider)) || a.name.localeCompare(b.name) || a.id.localeCompare(b.id);
  });
}

const EMPTY_UNCONNECTED: readonly UnconnectedProvider[] = [];
const EMPTY_COMPANY: readonly CompanyQuotaEntry[] = [];

export function UsageBars({
  accounts,
  unconnected = EMPTY_UNCONNECTED,
  company = EMPTY_COMPANY,
  now: fixedNow,
  attentionOnly = false,
  variant = "summary",
  onRefresh,
}: {
  accounts: UsageAccount[];
  unconnected?: readonly UnconnectedProvider[];
  company?: readonly CompanyQuotaEntry[];
  now?: number;
  attentionOnly?: boolean;
  variant?: SidebarUsageVariant;
  /** Optional custom refresh handler for tests; defaults to Hub refreshUsageWindows + checkAGYQuota/readUsageWindows. */
  onRefresh?: () => Promise<void>;
}) {
  useNow(30_000, fixedNow === undefined);
  const now = fixedNow ?? Date.now();
  const [open, setOpen] = useState(false);
  const collapsed = useSidebarUsageCollapsed();
  const bodyId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  useEscapeClose(open, () => setOpen(false));
  const pinnedIds = usePinnedUsageAccounts();
  const percentScale = useUsagePercentScale();
  const [probeHelpers, setProbeHelpers] = useState(loadedProbeHelpers);
  const [refreshState, setRefreshState] = useState<{ status: "idle" | "running" | "success" | "error"; at?: number }>({ status: "idle" });
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const live = displayUsageAccounts(accounts, now);
  const hasProbeMeta = live.some((a) => Boolean(a.probe) || a.windows.some((w) => Boolean(w.sampled_at || w.stale_at)));
  useEffect(() => {
    if (!hasProbeMeta || probeHelpers) return;
    let active = true;
    void import("./UsageProbeText").then((m) => {
      loadedProbeHelpers = m;
      if (active) setProbeHelpers(m);
    });
    return () => {
      active = false;
    };
  }, [hasProbeMeta, probeHelpers]);

  const handleRefresh = useCallback(async () => {
    if (refreshState.status === "running") return;
    setRefreshState({ status: "running" });
    try {
      if (onRefresh) {
        await onRefresh();
      } else {
        const [{ refreshUsageWindows }, { checkAGYQuota, readUsageWindows }] = await Promise.all([
          import("../lib/usage-refresh"),
          import("../lib/manual-quota"),
        ]);
        const hasAGY = live.some((a) => canonicalUsageProvider(a.provider) === "antigravity");
        const tasks: Promise<unknown>[] = [];
        if (usageCanRefresh()) {
          tasks.push(refreshUsageWindows(() => {}));
        } else {
          tasks.push(readUsageWindows());
        }
        if (hasAGY) {
          tasks.push(checkAGYQuota().catch(() => {}));
        }
        const results = await Promise.allSettled(tasks);
        const primary = results[0];
        if (primary && primary.status === "rejected") {
          throw primary.reason;
        }
        if (hasAGY && !usageCanRefresh()) {
          await readUsageWindows().catch(() => {});
        }
      }
      if (mountedRef.current) setRefreshState({ status: "success", at: Date.now() });
    } catch {
      if (mountedRef.current) setRefreshState({ status: "error", at: Date.now() });
    }
  }, [live, onRefresh, refreshState.status]);

  // Compact / icon rail variants preserve popover trigger and alert indicators.
  if (variant === "compact" || variant === "icon") {
    const { items } = selectSidebarUsageItems(live, pinnedIds, attentionOnly);
    const notices = live.filter((a) => !isBalanceAccount(a) && a.windows.length === 0 && Boolean(a.notice?.trim() || a.headline?.trim())).slice(0, 2);
    const showHistorical = !items.length && live.some(isHistoricalCodexReading);
    const showUnconnected = !items.length && !notices.length && !showHistorical && unconnected.length > 0;
    if (!items.length && !notices.length && !showUnconnected && !showHistorical) return null;

    const unconnectedTip = showUnconnected
      ? tr("usage.sidebar_unconnected_tip", { names: unconnected.map((p) => p.title).join(", ") })
      : undefined;
    const totalCount = items.length + notices.length;
    const resolvedAgents = items.map((item) => {
      const agent = stripMarkAgent(item.account.provider, item.kind === "window" ? item.window.model : undefined);
      const id = markId(agent, item.account.name);
      return { agent, id };
    });

    const primary = items[0];
    const primaryNotice = !primary ? notices[0] : undefined;
    let triggerLabel = unconnectedTip ?? tr("usage.title");
    let compactBody: ReactNode;
    let iconBody: ReactNode;

    if (primary) {
      const { agent } = resolvedAgents[0];
      if (primary.kind === "balance") {
        const a = primary.account;
        const amount = a.balance ? `${a.balance.currency} ${a.balance.amount}`.trim() : "—";
        const warn = !a.balance || Number(a.balance.amount) === 0;
        triggerLabel = `${tr("usage.title")} · ${a.name} · ${amount}`;
        compactBody = (
          <span data-usage-item="balance" className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
            <AgentMark agent={agent} label={a.name} size={12} decorative className={cx("text-ink", a.stale && "opacity-60")} />
            <span className={cx(ITEM_VALUE, "font-medium", warn && !a.stale ? "text-orange" : "text-ink-2")}>{amount}</span>
            {warn && <Icon name="warning" size={11} stroke={2.1} className={cx("shrink-0 text-orange", a.stale && "opacity-60")} aria-hidden="true" />}
          </span>
        );
        iconBody = (
          <span className="relative inline-flex items-center justify-center">
            <AgentMark agent={agent} label={a.name} size={14} decorative className={cx("text-ink", a.stale && "opacity-60")} />
            {warn && !a.stale && <span aria-hidden="true" data-usage-alert="orange" className="absolute -top-1 -right-1 size-1.5 rounded-full bg-orange ring-1 ring-surface" />}
          </span>
        );
      } else {
        const a = primary.account;
        const w = primary.kind === "window" ? primary.window : undefined;
        const tightestWin = w ?? (a.windows.length > 0
          ? a.windows.reduce((best, cur) => {
              const curHeadroom = remainingPercent(cur.used_percent) - (protectReserve(cur.protect_percent) ?? 0);
              const bestHeadroom = remainingPercent(best.used_percent) - (protectReserve(best.protect_percent) ?? 0);
              return curHeadroom < bestHeadroom ? cur : best;
            })
          : undefined);
        const { remaining, reserve } = w ? { remaining: remainingPercent(w.used_percent), reserve: protectReserve(w.protect_percent) ?? 0 } : tightestRemaining(a);
        const used = w ? usedPercent(w.used_percent) : usedPercent(100 - remaining);
        const displayValue = percentScale === "used" ? used : remaining;
        const tone = remainingTone(remaining, reserve);
        const name = w ? sidebarWindowTitle(a, w) : a.name;
        const fullName = w ? `${name} ${w.label}` : tightestWin ? `${a.name} ${tightestWin.label}` : a.name;
        const metricText = percentScale === "used" ? tr("usage.used_short", { percent: shown(used) }) : tr("usage.left_short", { percent: shown(remaining) });
        const ringLabel = percentScale === "used" ? tr("usage.used_label", { name: fullName, percent: shown(used) }) : tr("usage.remaining_label", { name: fullName, percent: shown(remaining) });
        const alertTone = !a.stale && (tone === "red" || tone === "orange") ? tone : undefined;
        triggerLabel = [tr("usage.title"), fullName, metricText, a.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
        compactBody = (
          <span data-usage-item="quota" data-usage-window={w ? primary.key : undefined} className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
            <StripRing value={displayValue} tone={tone} stale={a.stale} label={ringLabel} agent={agent} markLabel={a.name} compact />
            {tightestWin?.label && <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">{tightestWin.label}</span>}
            <span className={cx(ITEM_VALUE, "font-medium", a.stale ? "text-ink-2" : TONE_TEXT[tone])}>{shown(displayValue)}</span>
            {alertTone && (
              <span aria-hidden="true" data-usage-alert={alertTone} className={cx("inline-flex shrink-0", TONE_TEXT[alertTone])}>
                <Icon name={alertTone === "red" ? "alertCircle" : "warning"} size={11} stroke={2.1} />
              </span>
            )}
          </span>
        );
        iconBody = (
          <span className="relative inline-flex items-center justify-center">
            <StripRing value={displayValue} tone={tone} stale={a.stale} label={ringLabel} agent={agent} markLabel={a.name} compact />
            {alertTone && (
              <span
                aria-hidden="true"
                data-usage-alert={alertTone}
                className={cx("absolute -top-0.5 -right-0.5 size-1.5 rounded-full ring-1 ring-surface", TONE_BG[alertTone])}
              />
            )}
          </span>
        );
      }
    } else if (primaryNotice) {
      const text = primaryNotice.notice?.trim() || primaryNotice.headline?.trim() || "";
      triggerLabel = `${tr("usage.title")} · ${primaryNotice.name} · ${text}`;
      compactBody = (
        <span data-usage-notice-strip={primaryNotice.id} className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <Icon name="warning" size={12} stroke={2.1} className={cx("shrink-0 text-orange", primaryNotice.stale && "opacity-60")} aria-hidden="true" />
          <span className="min-w-0 truncate text-submeta text-ink-2">{primaryNotice.name}</span>
        </span>
      );
      iconBody = <Icon name="warning" size={14} stroke={2} className={cx("text-orange", primaryNotice.stale && "opacity-60")} aria-hidden="true" />;
    } else if (showHistorical) {
      triggerLabel = `${tr("usage.title")} · ${tr("usage.codex_local_reading")}`;
      compactBody = (
        <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <StripRing />
          <span className={ITEM_NAME}>{tr("usage.codex_local_reading")}</span>
        </span>
      );
      iconBody = <Icon name="gauge" size={14} stroke={1.8} className="text-ink-2" aria-hidden="true" />;
    } else {
      compactBody = (
        <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <StripRing />
          <span data-usage-unconnected={unconnected[0]?.id} className={ITEM_NAME}>{tr("usage.sidebar_unconnected")}</span>
        </span>
      );
      iconBody = <Icon name="gauge" size={14} stroke={1.8} className="text-ink-2" aria-hidden="true" />;
    }

    const extraCount = totalCount > 1 ? totalCount - 1 : 0;
    return (
      <div
        className={cx("relative shrink-0 px-2.5 pb-2 pt-1", variant === "icon" && "flex items-center")}
        data-usage-bars
        data-usage-variant={variant}
        data-ui-placement="core/navigation.sidebar-usage"
      >
        <UsagePopover open={open} accounts={live} unconnected={unconnected} anchor={triggerRef.current} fitAnchor onClose={() => setOpen(false)} />
        <button
          ref={triggerRef}
          type="button"
          onClick={() => setOpen((o) => !o)}
          aria-haspopup="dialog"
          aria-expanded={open}
          aria-label={triggerLabel}
          title={triggerLabel}
          className={cx(
            "touch-hit flex items-center rounded-control shadow-hairline transition-colors hover:bg-hover",
            variant === "icon"
              ? "size-7 shrink-0 justify-center"
              : "w-full flex-nowrap gap-1.5 overflow-hidden whitespace-nowrap px-2 py-1 text-left",
            open ? "bg-hover/80 ring-1 ring-accent" : "bg-surface",
          )}
        >
          {variant === "icon" ? (
            iconBody
          ) : (
            <>
              {compactBody}
              {extraCount > 0 && <span className="shrink-0 text-submeta text-ink-3 tabular-nums">+{extraCount}</span>}
            </>
          )}
        </button>
      </div>
    );
  }

  // Classic static expanded desktop sidebar quota card (no click popover).
  const nonHistorical = live.filter((a) => !isHistoricalCodexReading(a));
  const candidates = nonHistorical.length > 0 ? nonHistorical : live;
  const pinnedSet = new Set(pinnedIds);
  const filtered = attentionOnly
    ? candidates.filter((a) => pinnedSet.has(a.id) || sidebarUsageAccountNeedsAttention(a))
    : candidates;
  const visibleAccounts = sortClassicAccounts(filtered);
  const showUnconnected = visibleAccounts.length === 0 && company.length === 0 && unconnected.length > 0;

  if (!visibleAccounts.length && !company.length && !showUnconnected) return null;

  const refreshing = refreshState.status === "running";
  const refreshedClock = refreshState.at ? formatDate(refreshState.at, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }) : "";
  const toggleLabel = collapsed ? tr("usage.card_expand") : tr("usage.card_collapse");

  return (
    <div
      className="relative shrink-0 px-2.5 pb-2 pt-1"
      data-usage-bars
      data-usage-variant="classic"
      data-usage-collapsed={collapsed ? "true" : "false"}
      data-ui-placement="core/navigation.sidebar-usage"
    >
      <div
        title={tr("usage.title")}
        className={cx(
          "flex w-full flex-col rounded-control bg-surface px-2.5 text-left shadow-hairline",
          collapsed ? "py-1.5" : "max-h-[45vh] gap-1.5 overflow-y-auto py-2",
        )}
      >
        <div className="flex items-center gap-1.5">
          <span className="min-w-0 flex-1 truncate text-[11px] font-medium text-ink-3">{tr("usage.title")}</span>
          {refreshState.status === "success" && (
            <span data-usage-refresh-status="success" className="shrink-0 text-[10.5px] text-ink-3 tabular-nums">
              {refreshedClock ? `${tr("usage.refresh_success")} · ${refreshedClock}` : tr("usage.refresh_success")}
            </span>
          )}
          {refreshState.status === "error" && (
            <span data-usage-refresh-status="error" className="shrink-0 text-[10.5px] text-orange">
              {tr("usage.refresh_error")}
            </span>
          )}
          <button
            type="button"
            data-testid="usage-card-refresh"
            disabled={refreshing}
            aria-busy={refreshing || undefined}
            aria-label={refreshing ? tr("usage.refresh_loading") : tr("usage.refresh_now")}
            title={refreshing ? tr("usage.refresh_loading") : tr("usage.refresh_now")}
            onClick={() => void handleRefresh()}
            className="touch-hit inline-flex h-5 shrink-0 items-center gap-1 rounded-control px-1.5 text-[10.5px] font-medium text-accent-ink transition-colors hover:bg-hover disabled:text-ink-3"
          >
            {refreshing ? <Spinner size={12} /> : <Icon name="rotate-cw" size={11} stroke={2.1} aria-hidden="true" />}
            <span>{refreshing ? tr("usage.refresh_loading") : tr("usage.refresh_now")}</span>
          </button>
          <button
            type="button"
            data-testid="usage-card-toggle"
            aria-expanded={!collapsed}
            aria-controls={!collapsed ? bodyId : undefined}
            aria-label={toggleLabel}
            title={toggleLabel}
            onClick={() => setSidebarUsageCollapsed(!collapsed)}
            className="touch-hit inline-flex size-5 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon
              name="chevron"
              size={12}
              stroke={2.1}
              aria-hidden="true"
              className={cx("transition-transform duration-150", collapsed && "rotate-180")}
            />
          </button>
        </div>

        {!collapsed && (
          <div id={bodyId} data-usage-card-body className="flex shrink-0 flex-col gap-1.5">
            {visibleAccounts.map((a, i) => {
              const from = sourceNames(a);
              const status = probeHelpers ? probeHelpers.probeText(a, now) : basicAccountStatus(a);
              const title = [from.length ? tr("usage.sources_title", { sources: from.join(" · ") }) : "", a.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
              const rowClass = cx("flex flex-col gap-1", i > 0 && "border-t border-line pt-1.5", a.stale && "opacity-60");
              const statusEl = status ? (
                <small data-usage-probe={a.id} className={cx("block text-[10.5px] leading-tight text-ink-3", !a.stale && !a.probe?.reason && !a.problem && "truncate")}>
                  {status}
                </small>
              ) : null;

              if (!a.windows.length && isBalanceAccount(a)) {
                const amount = a.balance ? formatClassicBalance(a.balance) : "—";
                const available = a.balance ? a.balance.available !== false && Boolean((a.balance.amount || a.balance.total || "").trim()) : false;
                const tone: RemainingTone = a.balance ? classicBalanceTone(a.balance) : "red";
                return (
                  <div key={a.id} data-usage-balance={a.id} data-usage-item="balance" className={rowClass} title={title || undefined}>
                    <div className="flex items-center gap-1.5">
                      <span aria-hidden className={cx("h-2 w-2 shrink-0 rounded-full", TONE_BG[tone])} />
                      <span className="min-w-0 flex-1 truncate text-[11.5px] font-medium text-ink">{a.name}</span>
                      <span className={cx("shrink-0 text-[11.5px] font-medium tabular-nums", TONE_TEXT[tone])}>
                        {available ? tr("usage.balance_remaining", { amount }) : tr("usage.balance_unavailable")}
                      </span>
                    </div>
                    {statusEl}
                  </div>
                );
              }

              const wins = sidebarWindows(a);
              const dotClass = wins.length
                ? TONE_BG[classicRemainingTone(Math.min(...wins.map((w) => remainingPercent(w.used_percent))))]
                : emptyWindowDotClass(a);

              return (
                <div
                  key={a.id}
                  data-usage-account={a.id}
                  data-usage-notice-strip={wins.length === 0 && Boolean(a.notice?.trim() || a.headline?.trim()) ? a.id : undefined}
                  data-usage-item={wins.length > 0 ? "quota" : undefined}
                  className={rowClass}
                  title={title || undefined}
                >
                  <div className="flex items-center gap-1.5">
                    <span aria-hidden className={cx("h-2 w-2 shrink-0 rounded-full", dotClass)} />
                    <span className="min-w-0 flex-1 truncate text-[11.5px] font-medium leading-tight text-ink">{a.name}</span>
                  </div>
                  {statusEl}
                  {wins.length > 0 && (
                    <div className="flex flex-col gap-1">
                      {wins.map((w) => {
                        const rem = remainingPercent(w.used_percent);
                        const tone = classicRemainingTone(rem);
                        const reset = resetLabel(w.resets_at, now);
                        const label = w.model
                          ? tr("usage.window_model_remaining_label", { name: a.name, window: w.label, model: w.model, percent: shown(rem) })
                          : tr("usage.window_remaining_label", { name: a.name, window: w.label, percent: shown(rem) });
                        const detail = (probeHelpers ? probeHelpers.windowProbeText(a, w, now) : "") || w.note?.trim() || "";
                        const windowText = w.title?.trim() || (w.model ? `${w.label} · ${w.model}` : w.label);
                        return (
                          <div key={windowKey(w)} data-usage-window={w.label} data-usage-model={w.model || undefined} className="flex flex-col gap-0.5">
                            <div className="flex items-baseline gap-1.5 text-[11px] leading-tight">
                              <span className="min-w-0 truncate font-mono text-[10.5px] text-ink-3" title={windowText}>
                                {windowText}
                              </span>
                              <span className={cx("shrink-0 font-medium tabular-nums", TONE_TEXT[tone])}>
                                {tr("usage.left_short", { percent: shown(rem) })}
                              </span>
                              {reset && <span className="ml-auto shrink-0 text-right text-[10.5px] tabular-nums text-ink-3">{reset}</span>}
                            </div>
                            {detail && <small className="block text-[10.5px] leading-tight text-ink-3">{detail}</small>}
                            <Meter used={w.used_percent} label={label} />
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              );
            })}

            {company.map((entry, i) => (
              <div
                key={`c:${entry.id}`}
                data-usage-company={entry.id}
                className={cx("flex items-center gap-1.5", (visibleAccounts.length > 0 || i > 0) && "border-t border-line pt-1.5")}
                title={entry.note || undefined}
              >
                <span aria-hidden className="h-2 w-2 shrink-0 rounded-full bg-accent" />
                <span className="min-w-0 flex-1 truncate text-[11.5px] font-medium text-ink">{entry.id}</span>
                {entry.badge && (
                  <span className="shrink-0 rounded-full px-1.5 py-0.5 text-[10.5px] font-medium text-accent-ink" style={COMPANY_BADGE_STYLE}>
                    {entry.badge}
                  </span>
                )}
              </div>
            ))}

            {showUnconnected && unconnected.slice(0, 4).map((p, i) => (
              <div
                key={`_${p.id}`}
                data-usage-unconnected={p.id}
                className={cx("flex items-baseline gap-2 text-xs text-ink-3", i > 0 && "border-t border-line pt-1.5")}
              >
                <span className="min-w-0 flex-1 truncate">{p.title}</span>
                <span className="shrink-0">{tr("usage.not_connected")}</span>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

/** The sidebar mounts. */
export function SidebarUsage({ variant, synced }: { variant?: SidebarUsageVariant; synced?: boolean }) {
  // Off in Settings (lib/sidebar-usage.ts): nothing mounts, so the usage windows are not even read.
  const mode = useSidebarUsageMode(synced ? true : undefined);
  return mode === "off" ? null : <SidebarUsageShown always={mode === "always"} variant={variant} />;
}

/** `always`: the card shows all live accounts whenever there is a reading, not only once one needs attention. */
function SidebarUsageShown({ always, variant }: { always: boolean; variant?: SidebarUsageVariant }) {
  useUsageAlertAt(); // draws again when the alert level changes: it decides the tones and whether the card shows
  const accounts = useUsageWindows();
  const pinned = usePinnedUsageAccounts();
  const [unconnected, setUnconnected] = useState(EMPTY_UNCONNECTED);
  const [company, setCompany] = useState(EMPTY_COMPANY);
  const hasLiveAccounts = displayUsageAccounts(accounts).length > 0;
  const shown = (always && (hasLiveAccounts || company.length > 0)) || sidebarUsageNeedsAttention(accounts, pinned) || (!hasLiveAccounts && unconnected.length > 0);
  return (
    <>
      <UsageUnconnectedLoader accounts={accounts} onChange={setUnconnected} onCompany={setCompany} />
      {shown && <UsageBars accounts={accounts} unconnected={unconnected} company={company} attentionOnly={!always} variant={variant} />}
    </>
  );
}
