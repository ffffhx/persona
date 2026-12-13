import { useEffect, useRef, useState } from "react";
import { formatDate, t as tr } from "../i18n";
import { api, ApiError } from "../lib/api";
import { applyReporterAccounts, type UsageAccount } from "../lib/usage-windows";
import { Spinner } from "../ui/atoms";

type Issue = { source: string; stage: string; code: string };
type Round = { status: "idle" | "running" | "success" | "failed" | "unavailable"; finished_at?: string; errors?: Issue[] };
type Reply = { round: Round; accounts?: UsageAccount[]; version?: string };

const ACTIVE_POLL_MS = 750;
const IDLE_POLL_MS = 60_000;

export function stageName(stage?: string) {
  const stages: Record<string, string> = { key: "usage.stage_key", hub: "usage.stage_hub", upstream: "usage.stage_request", parse: "usage.stage_parse",
    report: "usage.stage_report", start: "usage.stage_start", sample: "usage.stage_sample" };
  return tr(stages[stage ?? ""] ?? "usage.stage_unknown");
}

export function UsageRefresh() {
  const [round, setRound] = useState<Round>();
  const start = useRef<() => void>(() => {});
  useEffect(() => {
    let version = "";
    let sequence = 0;
    let active = false;
    let posting = false;
    let hasReporter = false;
    let timer: ReturnType<typeof setTimeout>;
    const read = async (post = false) => {
      clearTimeout(timer);
      const mine = ++sequence;
      if (post) {
        posting = active = true;
        setRound({ status: "running" });
      }
      let supported = true;
      try {
        const query = version ? `?seen=${encodeURIComponent(version)}` : "";
        const r = await api<Reply>(`/usage/refresh${query}`, { method: post ? "POST" : "GET" });
        if (mine !== sequence) return;
        if (r.accounts) applyReporterAccounts(r.accounts);
        if (r.version) version = r.version;
        if (r.round.status !== "unavailable") hasReporter = true;
        active = r.round.status === "running";
        setRound(r.round);
      } catch (err) {
        if (mine !== sequence) return;
        active = false;
        if (err instanceof ApiError && (err.status === 404 || err.status === 403)) {
          supported = false;
          setRound(undefined);
        } else if (!post && !hasReporter) {
          setRound(undefined);
        } else {
          setRound({ status: "failed", errors: [{ source: "Hub", stage: "hub", code: err instanceof ApiError ? `HTTP_${err.status}` : "NETWORK" }] });
        }
      } finally {
        if (mine === sequence) {
          posting = false;
          if (!document.hidden && supported) timer = setTimeout(() => void read(), active ? ACTIVE_POLL_MS : IDLE_POLL_MS);
        }
      }
    };
    start.current = () => { if (!active && !posting) void read(true); };
    const visible = () => {
      clearTimeout(timer);
      if (!document.hidden && !posting) void read();
    };
    visible();
    document.addEventListener("visibilitychange", visible);
    return () => {
      sequence++;
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", visible);
    };
  }, []);
  if (!round || round.status === "unavailable") return null;
  const busy = round.status === "running";
  const when = round.finished_at && formatDate(round.finished_at, { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
  return (
    <div className="px-3 pb-2 text-xs text-ink-3" aria-live="polite">
      <button
        type="button"
        className="touch-hit inline-flex min-h-8 items-center justify-center rounded-control px-2 py-2 align-middle font-medium text-accent-ink disabled:text-ink-3"
        disabled={busy}
        aria-busy={busy || undefined}
        aria-label={busy ? tr("usage.refresh_busy") : undefined}
        title={busy ? tr("usage.refresh_busy") : undefined}
        onClick={() => start.current()}
      >
        {busy ? <Spinner size={12} /> : tr("usage.refresh")}
      </button>
      {round.status === "success" && <span>{tr("usage.refresh_ok", { time: when || "" })}</span>}
      {round.status === "failed" && <details><summary className="cursor-pointer">{tr("usage.refresh_failed")} {when}</summary>
        {round.errors?.map(e => <div key={e.source}>{e.source} · {stageName(e.stage)} · <code>{e.code}</code></div>)}
      </details>}
    </div>
  );
}
