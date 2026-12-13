// The account windows and error details behind a click on the sidebar's usage bars (#10082): these are not needed
// for the cold first screen, so the overlay and its long strings load on intent.
import { useEffect, useState } from "react";
import { t as tr } from "../i18n";
import { sendDraft } from "../lib/drafts";
import { navigate } from "../lib/router";
import { getState, useStore } from "../lib/store";
import { balanceTone, liveAccounts, formatBalanceAmount, pace, planNote, remainingPercent, remainingTone, resetLabel, sampleAge, sourceNames, windowKey, type PaceState, type RemainingTone, type UnconnectedProvider, type UsageAccount, type UsageBalance, type UsageWindow } from "../lib/usage-windows";
import { cx, EASE } from "../ui/atoms";
import { stageName } from "./UsageRefresh";
import { emptyWindowDotClass, Meter, probeText, windowProbeText, remainingTextClass } from "./UsageBars";

const PACE_BADGE: Record<PaceState, string> = {
  over: "text-orange",
  under: "text-green",
  on: "text-ink-3",
};
const TINT_STYLE = { backgroundColor: "color-mix(in srgb, currentColor 12%, transparent)" } as const;
const DOT_BG: Record<RemainingTone, string> = { green: "bg-green", orange: "bg-orange", red: "bg-red" };
const paceLabel = (s: PaceState) => (s === "over" ? tr("usage.pace_over") : s === "under" ? tr("usage.pace_under") : tr("usage.pace_on"));
const shown = (p: number) => `${Math.round(p)}%`;

export interface CompanyQuotaEntry {
  id: string;
  note?: string;
}

function fundingBase(): string {
  const href = typeof document !== "undefined" ? document.querySelector("base")?.getAttribute("href") : null;
  if (!href) return "";
  try {
    return new URL(href, "http://x").pathname.replace(/\/+$/, "");
  } catch {
    return "";
  }
}

function useCompanyQuotaEntries(): CompanyQuotaEntry[] {
  const mid = useStore((s) => s.assistant?.machine_id || s.machines.find((m) => m.online)?.id || s.machines[0]?.id || "");
  const [saved, setSaved] = useState<{ mid: string; entries: CompanyQuotaEntry[] }>();
  useEffect(() => {
    if (!mid || typeof fetch !== "function") return;
    const abort = new AbortController();
    fetch(`${fundingBase()}/launcher-funding/${encodeURIComponent(mid)}.json`, { signal: abort.signal, cache: "no-cache" })
      .then(async (response) => {
        if (!response.ok || !response.headers.get("content-type")?.includes("application/json")) return;
        const data = await response.json();
        if (abort.signal.aborted || !data || typeof data !== "object" || !Array.isArray(data.company)) return;
        const notes = data.company_notes && typeof data.company_notes === "object" ? (data.company_notes as Record<string, unknown>) : {};
        const entries = data.company
          .filter((id: unknown): id is string => typeof id === "string" && id.trim() !== "")
          .map((id: string) => ({ id, note: typeof notes[id] === "string" ? notes[id] : undefined }));
        setSaved({ mid, entries });
      })
      .catch(() => {});
    return () => abort.abort();
  }, [mid]);
  return saved?.mid === mid ? saved.entries : [];
}

function problemText(a: UsageAccount): string {
  switch (a.problem) {
    case "rejected":
      return tr("usage.problem_rejected");
    case "unreachable":
      return tr("usage.problem_unreachable");
    case "failed":
      return tr("usage.problem_failed");
    case "error":
      return tr("usage.problem_error");
    default:
      return "";
  }
}

function connectHint(p: UnconnectedProvider): string {
  if (p.agent === "claude") return tr("usage.connect_hint_claude");
  if (p.agent === "agy" || p.agent === "antigravity") return tr("usage.connect_hint_agy");
  return tr("usage.connect_hint_other");
}

function connectPrompt(p: UnconnectedProvider): string {
  if (p.agent === "claude" && p.id === "claude") return tr("usage.connect_prompt_claude", { id: p.id });
  if (p.agent === "agy" || p.agent === "antigravity") return tr("usage.connect_prompt_agy", { id: p.id });
  return tr("usage.connect_prompt_other", { name: p.title, id: p.id });
}

function accountDotClass(a: UsageAccount): string {
  if (!a.windows.length && a.balance) return DOT_BG[balanceTone(a.balance)];
  if (!a.windows.length) return emptyWindowDotClass(a);
  return DOT_BG[remainingTone(Math.min(...a.windows.map((w) => remainingPercent(w.used_percent))))];
}

/** Every live account, window by window, plus company-funded launchers and active providers without usage data yet. */
export function UsagePopover({
  accounts,
  unconnected = [],
  companyLaunchers,
  now: fixed,
  onClose,
}: {
  accounts: UsageAccount[];
  unconnected?: readonly UnconnectedProvider[];
  companyLaunchers?: readonly CompanyQuotaEntry[];
  now?: number;
  onClose?: () => void;
}) {
  const [tick, setTick] = useState(() => Date.now());
  const loadedCompany = useCompanyQuotaEntries();
  const company = companyLaunchers ?? loadedCompany;
  useEffect(() => {
    if (fixed !== undefined) return;
    const t = setInterval(() => setTick(Date.now()), 1000);
    return () => clearInterval(t);
  }, [fixed]);
  const now = fixed ?? tick;
  const live = liveAccounts(accounts, now);
  const firstSources = live.length ? sourceNames(live[0]) : [];
  const sharedHost =
    live.length > 1 && firstSources.length === 1 && live.every((a) => {
      const s = sourceNames(a);
      return s.length === 1 && s[0] === firstSources[0];
    })
      ? firstSources[0]
      : "";
  const askAssistant = (p: UnconnectedProvider) => {
    sendDraft("persona-new", { type: "replace", text: connectPrompt(p) });
    onClose?.();
    const onStarter = typeof location !== "undefined" && (location.pathname === "/persona/new" || (location.pathname === "/persona" && !getState().assistant?.main));
    if (!onStarter) navigate("/persona/new");
  };
  return (
    <div
      role="dialog"
      aria-label={tr("usage.title")}
      className="absolute bottom-full left-2.5 z-20 mb-1.5 max-h-[60vh] overflow-y-auto rounded-card border border-line bg-surface p-3 shadow-overlay"
      style={{ width: "min(360px, calc(100vw - 20px))", animation: `pop-in 160ms ${EASE} both`, transformOrigin: "bottom left" }}
    >
      <div className="mb-2 flex items-center gap-2 border-b border-line pb-2">
        <span className="text-[13px] font-medium text-ink">{tr("usage.title")}</span>
        {sharedHost && (
          <span data-usage-shared-host className="rounded bg-inset px-1.5 py-0.5 font-mono text-[11px] text-ink-3">
            {sharedHost}
          </span>
        )}
      </div>
      <div className="flex flex-col gap-2">
        {live.map((a) => (
          <AccountSection key={a.id} a={a} now={now} sharedHost={sharedHost} />
        ))}
        {company.map((entry) => (
          <section
            key={`company:${entry.id}`}
            aria-label={entry.id}
            data-usage-company={entry.id}
            className="flex items-center gap-2 rounded-control border border-line bg-inset px-3 py-2"
            style={{ borderStyle: "dashed" }}
          >
            <span aria-hidden className="h-2 w-2 shrink-0 rounded-full bg-accent" />
            <span className="min-w-0 truncate text-[12.5px] font-medium text-ink">{entry.id}</span>
            <span
              className="shrink-0 rounded-full px-1.5 py-0.5 text-[10.5px] font-medium text-accent-ink"
              style={TINT_STYLE}
            >
              {tr("chat-modelpanel.quota_company")}
            </span>
            {entry.note && <span className="ml-auto shrink-0 truncate text-[11px] text-ink-3">{entry.note}</span>}
          </section>
        ))}
        {unconnected.map((p, i) => (
          <section key={`provider:${p.id}`} aria-label={p.title} className={cx("flex flex-col gap-1 text-xs", (live.length > 0 || company.length > 0 || i > 0) && "border-t border-line pt-2.5")}>
            <div className="flex items-baseline gap-2">
              <h3 className="min-w-0 flex-1 truncate font-medium text-ink">{p.title}</h3>
              <button
                type="button"
                data-usage-connect={p.id}
                onClick={() => askAssistant(p)}
                className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline"
              >
                {tr("usage.connect_action")}
              </button>
            </div>
            <div className="leading-snug text-ink-3">{connectHint(p)}</div>
          </section>
        ))}
      </div>
    </div>
  );
}

function AccountSection({ a, now, sharedHost }: { a: UsageAccount; now: number; sharedHost: string }) {
  const from = sourceNames(a);
  const showSources = !sharedHost && from.length > 0;
  const plan = planNote(a);
  const problem = problemText(a);
  const status = probeText(a, now);
  const dotClass = accountDotClass(a);
  const balanceOnly = !a.windows.length && Boolean(a.balance);
  return (
    <section
      aria-label={a.name}
      className={cx(
        "flex flex-col gap-2 rounded-control px-3 py-2.5",
        a.stale ? "border border-line bg-surface opacity-70" : "bg-inset",
      )}
    >
      <header className="flex flex-col gap-1">
        <div className="flex items-center gap-2">
          <span aria-hidden className={cx("h-2 w-2 shrink-0 rounded-full", dotClass)} />
          <h3 className="min-w-0 truncate text-[12.5px] font-medium text-ink">{a.name}</h3>
          {plan && (
            <span
              data-usage-source={showSources ? undefined : ""}
              className="shrink-0 whitespace-nowrap rounded-full border border-line bg-surface px-1.5 py-0.5 text-[10.5px] text-ink-3"
            >
              {plan}
            </span>
          )}
          {balanceOnly && a.balance ? (
            <span
              className={cx("ml-auto shrink-0 text-[13px] font-medium tabular-nums", remainingTextClass(balanceTone(a.balance)))}
              data-usage-balance-header
            >
              {a.balance.available
                ? tr("usage.balance_remaining", { amount: formatBalanceAmount(a.balance, a.balance.total) })
                : `${tr("usage.balance_unavailable")} · ${formatBalanceAmount(a.balance, a.balance.total)}`}
            </span>
          ) : (
            !a.probe && Date.parse(a.sampled_at) > 0 && (
              <span className="ml-auto shrink-0 whitespace-nowrap text-[11px] tabular-nums text-ink-3">
                {a.stale ? tr("usage.stale_age", { age: sampleAge(a.sampled_at, now) }) : sampleAge(a.sampled_at, now)}
              </span>
            )
          )}
        </div>
        {showSources && (
          <div data-usage-source className="flex min-w-0 items-baseline gap-1.5 text-[11px] text-ink-3">
            <span className="min-w-0 truncate" title={tr("usage.sources_title", { sources: from.join(" · ") })}>
              {from.join(" · ")}
            </span>
          </div>
        )}
        {status && <small className="block text-[11px] leading-snug text-ink-3">{status}</small>}
        {a.probe?.reason && !a.probe.reason.startsWith("agy_profile_") && !a.probe.reason.startsWith("agy_protection_") && (
          <details className="text-[11px] text-ink-3">
            <summary className="cursor-pointer">{tr("usage.probe_detail")}</summary>
            {stageName(a.probe.stage)} · <code>{a.probe.code || a.probe.reason}</code>
          </details>
        )}
        {problem && <div className="text-[11px] leading-snug text-orange">{problem}</div>}
      </header>
      {a.windows.map((w) => (
        <WindowRow key={windowKey(w)} name={a.name} detail={windowProbeText(a, w, now)} w={w} now={now} />
      ))}
      {a.balance && <BalanceRow balance={a.balance} compact={balanceOnly} />}
    </section>
  );
}

function BalanceRow({ balance, compact }: { balance: UsageBalance; compact: boolean }) {
  const amount = formatBalanceAmount(balance, balance.total);
  const tone = balanceTone(balance);
  const breakdown =
    balance.topped_up !== undefined && balance.granted !== undefined
      ? tr("usage.balance_breakdown", {
          toppedUp: formatBalanceAmount(balance, balance.topped_up),
          granted: formatBalanceAmount(balance, balance.granted),
        })
      : "";
  if (compact) {
    return (
      <div className="flex flex-wrap items-baseline justify-between gap-2 text-[11px] text-ink-3" data-usage-balance-detail>
        {breakdown ? <span className="tabular-nums">{breakdown}</span> : <span>{tr("usage.balance_label")}</span>}
        <span className="ml-auto whitespace-nowrap">{tr("usage.balance_no_window")}</span>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-0.5 text-[11.5px]" data-usage-balance-detail>
      <div className="flex items-baseline gap-2">
        <span className="shrink-0 text-ink-2">{tr("usage.balance_label")}</span>
        <span className={cx("shrink-0 font-medium tabular-nums", remainingTextClass(tone))}>
          {balance.available ? tr("usage.balance_remaining", { amount }) : `${tr("usage.balance_unavailable")} · ${amount}`}
        </span>
        <span className="min-w-0 flex-1 text-right text-ink-3">{tr("usage.balance_no_window")}</span>
      </div>
      {breakdown && <div className="text-[11px] tabular-nums text-ink-3">{breakdown}</div>}
    </div>
  );
}

function WindowRow({ name, detail, w, now }: { name: string; detail: string; w: UsageWindow; now: number }) {
  const p = pace(w, now);
  const rem = remainingPercent(w.used_percent);
  const tone = remainingTone(rem);
  const label = w.model
    ? tr("usage.window_model_remaining_label", { name, window: w.label, model: w.model, percent: shown(rem), used: shown(w.used_percent) })
    : tr("usage.window_remaining_label", { name, window: w.label, percent: shown(rem), used: shown(w.used_percent) });
  return (
    <div className="flex flex-col gap-1">
      {w.model && (
        <span data-usage-model className="truncate text-[11px] text-ink-3" title={w.model}>
          {w.model}
        </span>
      )}
      <div className="flex items-center gap-1.5 text-[11.5px]">
        <span className="w-7 shrink-0 rounded border border-line bg-surface px-1 py-0.5 text-center font-mono text-[10.5px] text-ink-2">
          {w.label}
        </span>
        <span className={cx("shrink-0 font-medium tabular-nums", remainingTextClass(tone))} title={label}>
          {tr("usage.remaining_short", { percent: shown(rem) })}
        </span>
        {p && p.state !== "on" && (
          <span className={cx("shrink-0 whitespace-nowrap rounded px-1.5 py-0.5 text-[10.5px] font-medium", PACE_BADGE[p.state])} style={TINT_STYLE}>
            {paceLabel(p.state)}
          </span>
        )}
        <span className="ml-auto shrink-0 whitespace-nowrap text-right text-[11px] tabular-nums text-ink-3">{resetLabel(w.resets_at, now)}</span>
      </div>
      {detail && <small className="block text-[11px] text-ink-3">{detail}</small>}
      <Meter used={w.used_percent} expected={p?.expected} label={label} tall />
    </div>
  );
}
