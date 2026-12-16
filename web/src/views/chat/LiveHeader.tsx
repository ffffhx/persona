import { useSyncExternalStore, type ComponentProps } from "react";
import { QueuedMessages } from "./QueuedMessages";
import "./live-work.css";
import { t } from "../../i18n";
import { stateOf } from "../../lib/format";
import { useSessionLive } from "../../lib/live";
import { runStep } from "../../lib/run-step";
import { appSocketReady, getSession, onAppSocket, useStore } from "../../lib/store";
import { toolDisplayName, type Segment } from "../../lib/turns";
import type { Interaction, Item, SessionLive } from "../../lib/types";
import { toolDurationMs, type ToolStep } from "../../lib/work-groups";
import { useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function retryLabel(live: SessionLive) {
  // Older screen readers can supply arbitrary error text. Only show known categories.
  const label = live.retry_error === "network" ? t("chat-workgroup.network")
    : live.retry_error === "rate_limit" ? t("chat-workgroup.limited")
    : live.retry_error === "overloaded" ? t("chat-workgroup.overloaded") : t("chat-workgroup.retrying");
  const attempt = live.retry_attempt ?? 0;
  return Number.isSafeInteger(attempt) && attempt > 0 ? t("chat-workgroup.attempt", { label, n: attempt }) : label;
}

export function approvalLabel(ix: Interaction) {
  if (ix.approval_target !== "phone" || !ix.approval_can_cancel || !ix.tool_name) {
    return { label: t("chat-workgroup.approval"), phone: false };
  }
  // A summary may contain the entire mail, command, or secret prompt. Use the card's display title only.
  const name = ix.tool_name;
  const tool = ix.tool_title && ix.tool_title !== name ? t("chat-workgroup.named_tool", { name, title: ix.tool_title }) : name;
  const hint = ix.editable_text ? t("chat-workgroup.edit")
    : ix.fields?.length || name === "persona_settings" ? t("chat-workgroup.decline") : t("chat-workgroup.cancel");
  return { label: t("chat-workgroup.phone", { tool }), hint, phone: true };
}

// Keep command lines, prompts, URLs and file paths out of the summary. The full call is still inspectable.
export function stepName(use: Item) {
  return toolDisplayName(use.tool_name || "") || use.tool_name || t("chat-workgroup.processing");
}

export function ElapsedSeconds({ since, duration }: { since?: string; duration?: number | null }) {
  const start = Date.parse(since ?? "");
  const online = useSyncExternalStore(onAppSocket, appSocketReady, () => false);
  const now = useNow(1000, online && Number.isFinite(start) && duration === undefined);
  const ms = duration === undefined ? now - start : duration;
  return ms !== null && Number.isFinite(ms) ? <span className="live-time">{Math.max(0, Math.floor(ms / 1000))}s</span> : null;
}

export function LiveAction({ step }: { step: ToolStep }) {
  const done = Boolean(step.result);
  const error = step.result?.is_error;
  const name = stepName(step.use);
  return <>
    <span className="live-mark" role="img" aria-label={error ? t("chat-actionrow.status_error") : done ? t("chat-actionrow.status_done") : t("chat-actionrow.status_running")}>
      {done ? <Icon name={error ? "x" : "check"} size={16} /> : <span className="live-dot" />}
    </span>
    <span className="min-w-0 flex-1 truncate">{done ? name : t("chat-workgroup.running", { tool: name })}</span>
    <ElapsedSeconds since={step.use.ts} duration={done ? toolDurationMs(step) : undefined} />
  </>;
}

export function LiveHeader({ mid, sid, seg, streaming }: { mid: string; sid: string; seg: Segment; streaming: boolean }) {
  const online = useSyncExternalStore(onAppSocket, appSocketReady, () => false);
  const session = useStore(() => getSession(mid, sid));
  const ix = useStore((s) => s.interactions.find((i) => i.machine_id === mid && i.session_id === sid && i.kind === "permission"));
  const live = useSessionLive(mid, sid);
  const step = runStep(seg, streaming);
  const approval = ix && approvalLabel(ix);
  const since = seg.user?.ts || seg.start || session?.state_since;
  const waiting = session && stateOf(session) === "working" && !session.background_working && !session.starting && since &&
    (step.kind === "start" || step.kind === "thinking");
  const phase = !online ? "offline" : approval ? "approval" : live?.retrying || live?.retry_error || live?.retry_attempt ? "retry"
    : streaming ? "reply" : step.kind === "tool" ? "tool" : waiting ? "thinking" : "processing";
  const label = phase === "offline" ? t("chat-workgroup.offline") : phase === "approval" ? approval!.label
    : phase === "retry" ? retryLabel(live!) : phase === "reply" ? t("chat-workgroup.reply")
    : phase === "thinking" ? t("chat-workgroup.waiting") : phase === "tool" && step.tool
      ? t("chat-workgroup.running", { tool: toolDisplayName(step.tool) || step.tool }) : t("chat-workgroup.processing");
  return <span data-phase={phase}>
    <span className="live-line">
      <span className="live-mark">{phase === "retry" ? <Icon name="retry" size={18} /> : phase === "approval" && approval?.phone ?
        <Icon name="phone" size={18} /> : phase === "offline" ? <Icon name="clock" size={18} /> : <span className="live-dot" />}</span>
      <span className="live-copy" role="status">{label}</span>
      <ElapsedSeconds since={ix ? ix.created_at : since} />
      <Icon name="chevronRight" size={15} />
    </span>
    {online && approval?.hint && <span className="live-hint">{approval.hint}</span>}
  </span>;
}

type LiveProps = ComponentProps<typeof LiveHeader> | ComponentProps<typeof LiveAction> | ComponentProps<typeof QueuedMessages>;

export default function LiveView(props: LiveProps) {
  if ("session" in props) return <QueuedMessages {...props} />;
  if ("step" in props) return <LiveAction {...props} />;
  return <LiveHeader {...props} />;
}
