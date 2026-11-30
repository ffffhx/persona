// The account windows and error details behind a click on the sidebar's usage bars (#10082): these are not needed
// for the cold first screen, so the overlay and its long strings load on intent.
import { useEffect, useState } from "react";
import { t as tr } from "../i18n";
import { sendDraft } from "../lib/drafts";
import { navigate } from "../lib/router";
import { getState } from "../lib/store";
import { balanceTone, liveAccounts, formatBalanceAmount, pace, planNote, remainingPercent, remainingTone, resetLabel, sampleAge, sourceNames, windowKey, type PaceState, type UnconnectedProvider, type UsageAccount, type UsageBalance, type UsageWindow } from "../lib/usage-windows";
import { cx, EASE } from "../ui/atoms";
import { stageName } from "./UsageRefresh";
import { Meter, probeText, windowProbeText, remainingTextClass } from "./UsageBars";

const PACE_TEXT: Record<PaceState, string> = { over: "text-orange", under: "text-green", on: "text-ink-3" };
const paceLabel = (s: PaceState) => (s === "over" ? tr("usage.pace_over") : s === "under" ? tr("usage.pace_under") : tr("usage.pace_on"));
const shown = (p: number) => `${Math.round(p)}%`;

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

/** Every live account, window by window, plus active providers without usage data yet. */
export function UsagePopover({
  accounts,
  unconnected = [],
  now: fixed,
  onClose,
}: {
  accounts: UsageAccount[];
  unconnected?: readonly UnconnectedProvider[];
  now?: number;
  onClose?: () => void;
}) {
  const [tick, setTick] = useState(() => Date.now());
  useEffect(() => {
    if (fixed !== undefined) return;
    const t = setInterval(() => setTick(Date.now()), 1000);
    return () => clearInterval(t);
  }, [fixed]);
  const now = fixed ?? tick;
  const askAssistant = (p: UnconnectedProvider) => {
    sendDraft("persona-new", { type: "replace", text: connectPrompt(p) });
    onClose?.();
    const onStarter = typeof location !== "undefined" && (location.pathname === "/persona/new" || (location.pathname === "/persona" && !getState().assistant?.main));
    if (!onStarter) navigate("/persona/new");
  };
  return (
    <div role="dialog" aria-label={tr("usage.title")} className="absolute bottom-full left-2.5 right-2.5 z-20 mb-1.5 max-h-[60vh] overflow-y-auto rounded-card bg-surface p-3 shadow-overlay" style={{ animation: `pop-in 160ms ${EASE} both`, transformOrigin: "bottom left" }}>
      <div className="flex flex-col gap-3">
        {liveAccounts(accounts, now).map((a) => (
          <AccountSection key={a.id} a={a} now={now} />
        ))}
        {unconnected.map((p, i) => (
          <section key={`provider:${p.id}`} aria-label={p.title} className={cx("flex flex-col gap-1 text-xs", (accounts.length > 0 || i > 0) && "border-t border-line pt-2.5")}>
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

function AccountSection({ a, now }: { a: UsageAccount; now: number }) {
  const from = sourceNames(a);
  const plan = planNote(a);
  const problem = problemText(a);
  const status = probeText(a, now);
  return (
    <section aria-label={a.name} className={cx("flex flex-col gap-2", a.stale && "opacity-70")}>
      <header className="flex flex-col gap-0.5">
        <div className="flex items-baseline gap-2">
          <h3 className="min-w-0 flex-1 truncate text-[12.5px] font-medium text-ink">{a.name}</h3>
          {!a.probe && (Date.parse(a.sampled_at) > 0) && <span className="shrink-0 whitespace-nowrap text-[11px] text-ink-3">{a.stale ? tr("usage.stale_age", { age: sampleAge(a.sampled_at, now) }) : sampleAge(a.sampled_at, now)}</span>}
        </div>
        {(from.length > 0 || plan) && (
          <div data-usage-source className="flex min-w-0 items-baseline gap-1.5 text-[11px] text-ink-3">
            {plan && <span className="shrink-0 whitespace-nowrap">{plan}</span>}
            {plan && from.length > 0 && <span aria-hidden>·</span>}
            <span className="min-w-0 truncate" title={tr("usage.sources_title", { sources: from.join(" · ") })}>{from.join(" · ")}</span>
          </div>
        )}
        {status && <small>{status}</small>}
        {a.probe?.reason && !a.probe.reason.startsWith("agy_profile_") && !a.probe.reason.startsWith("agy_protection_") &&
          <details><summary className="cursor-pointer">{tr("usage.probe_detail")}</summary>
            {stageName(a.probe.stage)} · <code>{a.probe.code || a.probe.reason}</code>
          </details>}
        {problem && <div className="text-[11px] leading-snug text-orange">{problem}</div>}
      </header>
      {a.windows.map((w) => (
        <WindowRow key={windowKey(w)} name={a.name} detail={windowProbeText(a, w, now)} w={w} now={now} />
      ))}
      {a.balance && <BalanceRow balance={a.balance} />}
    </section>
  );
}

function BalanceRow({ balance }: { balance: UsageBalance }) {
  const amount = formatBalanceAmount(balance, balance.total);
  const tone = balanceTone(balance);
  const breakdown =
    balance.topped_up !== undefined && balance.granted !== undefined
      ? tr("usage.balance_breakdown", {
          toppedUp: formatBalanceAmount(balance, balance.topped_up),
          granted: formatBalanceAmount(balance, balance.granted),
        })
      : "";
  return (
    <div className="flex flex-col gap-0.5 text-[11.5px]" data-usage-balance-detail>
      <div className="flex items-baseline gap-2">
        <span className="shrink-0 text-ink-2">{tr("usage.balance_label")}</span>
        <span className={cx("shrink-0 tabular-nums font-medium", remainingTextClass(tone))}>
          {balance.available ? tr("usage.balance_remaining", { amount }) : `${tr("usage.balance_unavailable")} · ${amount}`}
        </span>
        <span className="min-w-0 flex-1 truncate text-right text-ink-3">{tr("usage.balance_no_window")}</span>
      </div>
      {breakdown && <div className="text-[11px] text-ink-3">{breakdown}</div>}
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
      <div className="flex items-baseline gap-2 text-[11.5px]">
        <span className="w-7 shrink-0 text-ink-2">{w.label}</span>
        <span className={cx("shrink-0 tabular-nums", remainingTextClass(tone))} title={label}>
          {tr("usage.remaining_short", { percent: shown(rem) })}
        </span>
        {p && p.state !== "on" && <span className={cx("shrink-0 whitespace-nowrap", PACE_TEXT[p.state])}>{paceLabel(p.state)}</span>}
        <span className="min-w-0 flex-1 truncate text-right text-ink-3">{resetLabel(w.resets_at, now)}</span>
      </div>
      {detail && <small>{detail}</small>}
      <Meter used={w.used_percent} expected={p?.expected} label={label} tall />
    </div>
  );
}
