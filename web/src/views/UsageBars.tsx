// The sidebar's bottom (#2432, docs/server/usage-windows.md): the two fullest subscription accounts as thin bars; a click opens
// a popover with every window of every account, its reset countdown, when it was sampled and whether use is ahead of or
// behind an even pace. Hidden entirely while the hub has no data.
import { useEffect, useRef, useState } from "react";
import { formatDate, t as tr } from "../i18n";
import { balanceTone, formatBalanceAmount, liveAccounts, remainingPercent, remainingTone, resetLabel, sampleAge, sidebarWindows, sourceNames, topAccounts, useUsageWindows, windowKey, type RemainingTone, type UnconnectedProvider, type UsageAccount, type UsageWindow } from "../lib/usage-windows";
import { cx, useNow } from "../ui/atoms";
import { lazyOverlay } from "./LazyOverlay";

const UsagePopover = lazyOverlay<{ accounts: UsageAccount[]; now?: number; unconnected?: readonly UnconnectedProvider[]; onClose: () => void }>(() => import("./UsagePopover").then((m) => m.UsagePopover));
let loadedExtras: typeof import("./UsageUnconnected") | undefined;

const percent = (p: number) => Math.min(100, Math.max(0, p));
const shown = (p: number) => `${Math.round(p)}%`;
const TONE_BG: Record<RemainingTone, string> = { green: "bg-green", orange: "bg-orange", red: "bg-red" };
const TONE_TEXT: Record<RemainingTone, string> = { green: "text-green", orange: "text-orange", red: "text-red" };
export const remainingTextClass = (tone: RemainingTone) => TONE_TEXT[tone];

/** An HP-style bar: fills with the remaining share (>50% green, 21-50% orange/yellow, <=20% red) and, with `expected`
 *  (expected used%), marks where an even pace's remaining share would sit. */
export function Meter({ used, expected, label, tall }: { used: number; expected?: number; label: string; tall?: boolean }) {
  const rem = remainingPercent(used);
  const tone = remainingTone(rem);
  return (
    <div role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(rem)} className={cx("relative w-full rounded-full bg-inset", tall ? "h-1.5" : "h-1")}>
      <div className={cx("h-full rounded-full transition-[width] duration-300", TONE_BG[tone])} style={{ width: `${rem}%` }} />
      {expected !== undefined && <span aria-hidden data-pace-tick className="absolute -top-0.5 -bottom-0.5 w-0.5 -translate-x-1/2 rounded-full bg-ink-2" style={{ left: `${percent(100 - expected)}%` }} />}
    </div>
  );
}

/** Keep the attempt clock separate from the last usable numbers, including pre-probe snapshots. */
export function probeText(a: UsageAccount, now: number, sample = a.sampled_at, stale = a.stale): string {
  const p = a.probe;
  if (!p) return stale ? tr("usage.stale_title") : "";
  if (p.reason && protectionReasons[p.reason]) return tr(protectionReasons[p.reason]);
  const sampled = Date.parse(sample);
  const clock = (at: string) => formatDate(at, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  const parts: string[] = [];
  if (sampled > 0) {
    const minutes = Math.floor((now - sampled) / 60_000);
    const age = minutes >= 1 && minutes < 60 ? tr("usage.probe_minutes_ago", { minutes }) : sampleAge(sample, now);
    parts.push(tr("usage.probe_sample", { time: clock(sample), age }));
  }
  if (stale && sampled > 0) parts.push(tr("usage.probe_expired"));
  const missed = Date.parse(p.missed_sleep_at ?? "");
  const attempt = Date.parse(p.at ?? "");
  const failed = p.reason && !(attempt < sampled) && !(missed > (attempt || 0));
  if (failed) {
    if (p.at) parts.push(tr("usage.probe_failure", { time: clock(p.at) }));
    parts.push(tr(probeReasons[p.reason!] ?? "usage.probe_error"));
  }
  if (stale && !failed && !(missed > sampled)) parts.push(tr("usage.probe_waiting"));
  if (missed > 0) parts.push(tr("usage.probe_sleep", { time: clock(p.missed_sleep_at!) }));
  return parts.join(" · ") || tr("usage.probe_unknown");
}

export function windowProbeText(a: UsageAccount, w: UsageWindow, now: number): string {
  const stale = !!w.stale_at && now > Date.parse(w.stale_at);
  if (w.sampled_at && Date.parse(w.sampled_at) !== Date.parse(a.sampled_at)) {
    return probeText(a, now, w.sampled_at, stale);
  }
  return stale && !a.stale ? probeText(a, now, w.sampled_at, true) : "";
}

const protectionReasons: Record<string, string> = {
  agy_profile_protected: "usage.probe_protected", agy_profile_awaiting_confirmation: "usage.probe_awaiting", agy_protection_config_invalid: "usage.probe_invalid_policy",
};

const probeReasons: Readonly<Record<string, string>> = {
  invalid_grant: "usage.probe_invalid_grant",
  rejected: "usage.probe_rejected",
  network: "usage.probe_network",
  rate_limit: "usage.probe_rate_limit",
  timeout: "usage.probe_timeout",
  request_timeout: "usage.probe_request_timeout",
  unknown_stage: "usage.probe_unknown_stage",
  key_unavailable: "usage.probe_key",
  dns: "usage.probe_dns",
  not_logged_in: "usage.probe_not_logged_in",
};

const EMPTY_UNCONNECTED: readonly UnconnectedProvider[] = [];

/** The sidebar's strip. `accounts` as the hub gave them; `unconnected` lists active providers without usage data yet. */
export function UsageBars({ accounts, unconnected = EMPTY_UNCONNECTED, now: fixed }: { accounts: UsageAccount[]; unconnected?: readonly UnconnectedProvider[]; now?: number }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  const tick = useNow(30_000, fixed === undefined);
  const now = fixed ?? tick;
  const live = liveAccounts(accounts, now);
  const top = topAccounts(live, 4);

  useEffect(() => {
    if (!open) return;
    const down = (e: PointerEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false);
    };
    const key = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    addEventListener("pointerdown", down, true);
    addEventListener("keydown", key);
    return () => {
      removeEventListener("pointerdown", down, true);
      removeEventListener("keydown", key);
    };
  }, [open]);

  if (!top.length && !unconnected.length) return null;
  return (
    <div ref={ref} className="relative shrink-0 px-2.5 pb-2.5 pt-1" data-usage-bars>
      {open && <UsagePopover accounts={accounts} now={fixed} unconnected={unconnected} onClose={() => setOpen(false)} />}
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-haspopup="dialog"
        aria-expanded={open}
        title={tr("usage.title")}
        className="touch-hit flex w-full flex-col gap-2 rounded-control px-2.5 py-2 text-left shadow-hairline transition-colors hover:bg-hover"
      >
        {top.map((a) => {
          const from = sourceNames(a);
          const status = probeText(a, now);
          const title = [from.length ? tr("usage.sources_title", { sources: from.join(" · ") }) : "", a.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
          if (!a.windows.length && a.balance) {
            const amount = formatBalanceAmount(a.balance, a.balance.total);
            const tone = balanceTone(a.balance);
            return (
              <span key={a.id} data-usage-balance={a.id} className={cx("flex flex-col gap-1", a.stale && "opacity-60")} title={title || undefined}>
                <span className="flex items-baseline gap-2">
                  <span className="min-w-0 flex-1 truncate text-[11.5px] text-ink-3">{a.name}</span>
                  <span className={cx("shrink-0 text-[11.5px] tabular-nums", TONE_TEXT[tone])}>
                    {a.balance.available ? tr("usage.balance_remaining", { amount }) : tr("usage.balance_unavailable")}
                  </span>
                </span>
                {status && <small>{status}</small>}
              </span>
            );
          }
          const wins = sidebarWindows(a);
          return (
            <span key={a.id} data-usage-account={a.id} className={cx("flex flex-col gap-1", a.stale && "opacity-60")} title={title || undefined}>
              <span className="truncate text-[11.5px] font-medium leading-tight text-ink-2">{a.name}</span>
              {status && <small>{status}</small>}
              <span className="flex flex-col gap-1">
                {wins.map((w) => {
                  const rem = remainingPercent(w.used_percent);
                  const tone = remainingTone(rem);
                  const reset = resetLabel(w.resets_at, now);
                  const label = w.model
                    ? tr("usage.window_model_remaining_label", { name: a.name, window: w.label, model: w.model, percent: shown(rem), used: shown(w.used_percent) })
                    : tr("usage.window_remaining_label", { name: a.name, window: w.label, percent: shown(rem), used: shown(w.used_percent) });
                  const detail = windowProbeText(a, w, now);
                  const windowText = w.model ? `${w.label} · ${w.model}` : w.label;
                  return (
                    <span key={windowKey(w)} data-usage-window={w.label} data-usage-model={w.model || undefined} className="flex flex-col gap-0.5">
                      <span className="flex items-baseline gap-1.5 text-[11px] leading-tight">
                        <span className="min-w-0 truncate text-ink-3" title={w.model ? windowText : undefined}>
                          {windowText}
                        </span>
                        <span className={cx("shrink-0 tabular-nums", TONE_TEXT[tone])}>{tr("usage.remaining_compact", { percent: shown(rem) })}</span>
                        {reset && <span className="ml-auto shrink-0 text-right text-[10.5px] text-ink-3">{reset}</span>}
                      </span>
                      {detail && <small>{detail}</small>}
                      <Meter used={w.used_percent} label={label} />
                    </span>
                  );
                })}
              </span>
            </span>
          );
        })}
        {unconnected.slice(0, Math.max(0, 4 - top.length)).map((p) => (
          <span key={`_${p.id}`} data-usage-unconnected={p.id} className="flex items-baseline gap-2 text-xs text-ink-3">
            <span className="min-w-0 flex-1 truncate">{p.title}</span>
            <span className="shrink-0">{tr("usage.not_connected")}</span>
          </span>
        ))}
      </button>
    </div>
  );
}

/** The sidebar mounts. */
export function SidebarUsage() {
  return <SidebarUsageInner accounts={useUsageWindows()} />;
}

function SidebarUsageInner({ accounts }: { accounts: UsageAccount[] }) {
  const [extras, setExtras] = useState(loadedExtras);
  const [unconnected, setUnconnected] = useState(EMPTY_UNCONNECTED);
  useEffect(() => {
    if (extras) return;
    void import("./UsageUnconnected").then((m) => {
      loadedExtras = m;
      setExtras(m);
    });
  }, [extras]);
  return (
    <>
      {extras && <extras.UsageUnconnected accounts={accounts} onChange={setUnconnected} />}
      <UsageBars accounts={accounts} unconnected={unconnected} />
      {extras && <extras.UsageRefresh />}
    </>
  );
}
