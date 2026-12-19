import { memo, Suspense, useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { assistantEntries, needsYouBySupervisor, type NeedsYouItem } from "../../lib/assistant-entries";
import { backgroundWorkLine, type BackgroundWork } from "../../lib/background-work";
import { clearAllDoneTasks, clearDoneTasks, useDoneCleared } from "../../lib/done-cleared";
import { field, isOutgoingDraft, useFeed, type FeedItem } from "../../lib/feed";
import { mainConversationMachine } from "../../lib/feed-cache";
import { sessionTitle } from "../../lib/format";
import { openAgent, openTask } from "../../lib/handoff";
import { lazyPage } from "../../lib/lazy-page";
import { useShownManager, useLinkManager } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { EDITABLE } from "../../lib/shortcuts";
import { useStore } from "../../lib/store";
import { stateName } from "../../lib/state-labels";
import type { TaskCardMetadata } from "../../lib/task-cards";
import { conciseConclusionAsk } from "../../lib/supervision";
import { openAsk } from "../../lib/todos";
import type { Interaction, Session } from "../../lib/types";
import { Button, cx, IconButton } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { interactionKicker } from "../../lib/row-line";
import { retryResultReads } from "../../lib/task-result-read";
import { AcceptanceHistory } from "./AcceptanceHistory";
import { ReviewConclusionSlot } from "./Brief";
import { ParkedTaskRow } from "./ParkedTaskRow";
import { StatusMark } from "../../ui/StatusMark";
import { cardLine } from "../chat/dock";
import { answeredSessions } from "./answered-lookup";
import { conversationTitle } from "./conversations";
import { BackgroundWorkDetail, DOCK_CAPSULE, isDecision, NeedsYouBody, ProgressTaskRow, useStoreRows, useTaskLookup } from "./Tasks";

const TaskBoard = lazyPage(() => import("./TaskBoard").then(m => m.TaskBoard));
const HeldPushesEntry = lazyPage(() => import("./HeldPushes").then(m => m.HeldPushesEntry));
type AssistantTray = "running" | "needs" | "done";
/** Each entry's mark: In progress is active/in-workflow work, Needs you waits on the user, Done holds completed items. */
const TRAY_DOT: Record<AssistantTray, string> = { running: "bg-accent", needs: "bg-attention", done: "bg-green" };
const EMPTY_FEED: FeedItem[] = [];
const EMPTY_CARDS: TaskCardMetadata[] = [];

/** What a Needs you row says folded (#5569): its mark, the title and, under it, what it waits for, with the kind at the
 *  end. None for the rows that are one line already (an Agent with no question, a task that only waits, a failed start). */
function foldedRow(item: NeedsYouItem, feed?: readonly FeedItem[]): { title: string; line?: React.ReactNode; kicker: string } | undefined {
  if (item.kind === "plan") {
    const first = item.plan.tasks[0]?.title ?? t("assistant-tasks.plan_single");
    return { title: item.plan.tasks.length > 1 ? t("assistant-tasks.needs_more", { title: first, count: item.plan.tasks.length - 1 }) : first, kicker: t("assistant-tasks.plan_waiting") };
  }
  if (item.kind === "message") {
    const it = item.item;
    const outgoing = isOutgoingDraft(it);
    const title = [field(it, "sender"), field(it, "chat") || (outgoing ? field(it, "chat_id") : undefined)].filter(Boolean).join(" · ") || t("assistant-tasks.task_fallback");
    const mentions = outgoing && Array.isArray(it.body?.mentions)
      ? it.body.mentions.map((m) => `@${(typeof m === "string" ? m : (m as { name?: string; id?: string })?.name || (m as { id?: string })?.id || "").replace(/^@+/, "")}`).filter((s) => s.length > 1).join(" ")
      : "";
    const imageCount = outgoing
      ? (Array.isArray(it.body?.images) && it.body.images.length > 0 ? it.body.images.length : field(it, "image")?.trim() ? 1 : 0)
      : 0;
    const imageBadge = imageCount === 1
      ? t("assistant-task-actions.draft_image_badge")
      : imageCount > 1
        ? t("assistant-task-actions.draft_images_badge", { count: imageCount })
        : "";
    return { title, line: outgoing ? [mentions, imageBadge, field(it, "draft") || field(it, "text")].filter(Boolean).join(" · ") : field(it, "text"), kicker: stateName("needs_you") };
  }
  if (item.kind === "agent") return item.asks.length ? { title: sessionTitle(item.session), line: cardLine(item.asks[0]), kicker: interactionKicker(item.asks[0]) } : undefined;
  if (item.asks.length) return { title: item.todo.title, line: cardLine(item.asks[0]), kicker: interactionKicker(item.asks[0]) };
  const ask = openAsk(item.todo);
  if (isDecision(item.todo) || ask) {
    const fallback = ask ? conciseConclusionAsk(item.todo, ask).verdict : undefined;
    const line = ask && !isDecision(item.todo) && fallback
      ? <ReviewConclusionSlot mode="folded" todo={item.todo} ask={ask} feed={feed} fallback={fallback} />
      : fallback;
    return { title: item.todo.title, line, kicker: ask?.for_briefing === true ? t("todos.ask_held") : stateName("needs_you") };
  }
  return undefined;
}

/** What a Needs you row's open state is kept under: its key and the round it asks, so the same task or Agent asking
 *  again comes back folded while a row that only blinks out (hidden for a moment, then restored) keeps its state. */
function openKey(item: NeedsYouItem): string {
  if (item.kind === "task") return `${item.key}@${item.todo.supervision?.reviews?.at(-1)?.at || item.todo.decision_review?.review_at || openAsk(item.todo)?.asked_at || item.asks.map((ix) => ix.id).join(",")}`;
  if (item.kind === "agent") return `${item.key}@${item.asks.map((ix) => ix.id).join(",")}`;
  return item.key;
}

/** A Needs you row. Open the folded line to answer in place; its expanded title opens the asking Agent (or the task
 *  for a task-level decision), while the chevron folds it again. */
function NeedsYouRow({ item, open, onToggle }: { item: NeedsYouItem; open: boolean; onToggle: () => void }) {
  const ref = useRef<HTMLDivElement>(null);
  const opened = useRef(open);
  useEffect(() => {
    const row = ref.current;
    const first = open && !opened.current;
    opened.current = open;
    if (!first || !row) return;
    const list = row.closest("[data-tray-list]");
    const sidebar = row.closest<HTMLElement>("[data-sidebar-rows]");
    let sidebarTop = sidebar?.scrollTop;
    let trayTop = list?.scrollTop;
    const reveal = () => {
      if (sidebar && (sidebar.scrollTop !== sidebarTop || list?.scrollTop !== trayTop)) return;
      row.scrollIntoView?.({ block: list && row.offsetHeight > list.clientHeight ? "start" : "nearest" });
      sidebarTop = sidebar?.scrollTop;
      trayTop = list?.scrollTop;
    };
    reveal();
    if (typeof ResizeObserver === "undefined") return;
    const growing = new ResizeObserver(reveal);
    growing.observe(row);
    const stop = window.setTimeout(() => growing.disconnect(), 1000);
    return () => { window.clearTimeout(stop); growing.disconnect(); };
  }, [open]);
  const rowOrigin = item.kind === "task" ? item.todo.origin : undefined;
  const rowFeed = useFeed((s) => (rowOrigin ? s.feeds[rowOrigin] ?? EMPTY_FEED : EMPTY_FEED));
  const folded = foldedRow(item, rowFeed);
  const countsOpenAttr = item.kind === "task" ? { "data-counts-open": item.countsOpen ? "true" : "false" } : {};
  if (!folded) return <NeedsYouBody item={item} />;
  const openTitle = item.kind === "agent" ? () => openAgent(item.session.machine_id, item.session.session_id)
    : item.kind === "task" ? () => {
      const ask = item.asks[0];
      if (ask) openAgent(ask.machine_id, ask.session_id);
      else openTask(item.todo.id, item.todo.manager);
    } : undefined;
  const label = <>
    <StatusMark state="needs_you" />
    <span className="min-w-0 flex-1">
      <span className="block truncate font-semibold">{folded.title}</span>
      {!open && folded.line && folded.line !== folded.kicker && <span className="block truncate text-xs text-ink-2">{folded.line}</span>}
    </span>
  </>;
  const chevron = <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3 transition-transform duration-150 motion-reduce:transition-none" style={{ transform: open ? "rotate(90deg)" : "none" }} />;
  const head = open && openTitle ? (
    <div className="flex min-w-0 items-center rounded-control px-3 py-2 text-sm">
      <button type="button" data-needs-title onClick={openTitle} className="flex min-w-0 flex-1 items-center gap-2 text-left hover:underline">
        {label}
      </button>
      <button type="button" aria-expanded={open} aria-label={t("assistant-tasks.summary_collapse")} onClick={onToggle} className="touch-hit ml-2 flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover">
        {chevron}
      </button>
    </div>
  ) : (
    <button
      type="button"
      data-needs-row={open ? undefined : item.key}
      {...countsOpenAttr}
      aria-expanded={open}
      onClick={onToggle}
      className={cx("flex w-full min-w-0 items-center gap-2 rounded-control px-3 py-2 text-left text-sm hover:bg-hover", open ? "" : "bg-field")}
    >
      {label}
      {!open && <span className="max-w-[40%] shrink-0 truncate text-right text-xs text-attention">{folded.kicker}</span>}
      {chevron}
    </button>
  );
  if (!open) return head;
  return (
    <div ref={ref} data-needs-row={item.key} data-needs-open {...countsOpenAttr} className="flex scroll-m-2 flex-col gap-1">
      {head}
      <NeedsYouBody item={item} nested />
    </div>
  );
}

/** An Agent that belongs to no task, working: one row of In progress that opens its page. */
function RunningAgentRow({ session, activity }: { session: Session; activity?: BackgroundWork }) {
  const detail = backgroundWorkLine(activity) ?? session.activity?.trim();
  return (
    <button type="button" data-running-agent={`${session.machine_id}/${session.session_id}`} onClick={() => openAgent(session.machine_id, session.session_id)} className="flex w-full min-w-0 items-center gap-3 px-3 py-2.5 text-left hover:bg-hover">
      <span className="flex w-4 shrink-0 justify-center"><StatusMark state="working" /></span>
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm font-semibold">{sessionTitle(session)}</div>
        {detail && <BackgroundWorkDetail activity={activity} detail={detail} />}
      </div>
      <span className="max-w-[40%] shrink-0 truncate text-right text-xs text-ink-2">{stateName("working")}</span>
      <span className="flex w-4 shrink-0 justify-center"><Icon name="chevronRight" className="text-ink-3" /></span>
    </button>
  );
}

/** The conversation may have its own pending cards alongside task rows. */
const NO_ASKS: Interaction[] = [];

/** One of the conversation's own cards in Needs you (#4883): the card itself is in the chat above the composer, as on
 *  iOS (ActionTrayContent's asks); its row says what it waits for and closes the tray onto it. */
function OwnAskRow({ ix, onOpen }: { ix: Interaction; onOpen: () => void }) {
  return (
    <button type="button" data-own-ask={ix.id} onClick={onOpen} className="flex items-center gap-2 rounded-control bg-field px-3 py-2 text-left text-sm">
      <StatusMark state="needs_you" />
      <span className="min-w-0 flex-1 truncate">{cardLine(ix)}</span>
      <span className="shrink-0 whitespace-nowrap text-xs text-ink-2">{interactionKicker(ix)}</span>
    </button>
  );
}

export const AssistantActionBar = memo(function AssistantActionBar({ conversation, manager: owner, ownAsks: passedOwnAsks, sidebar = false }: { conversation: string; manager?: string; ownAsks?: Interaction[]; sidebar?: boolean }) {
  useEffect(() => {
    retryResultReads();
    window.addEventListener("online", retryResultReads);
    const timer = window.setInterval(retryResultReads, 15000);
    return () => { window.removeEventListener("online", retryResultReads); clearInterval(timer); };
  }, []);
  const [tray, setTrayNow] = useState<AssistantTray | null>(null);
  // the open tray filling the chat column (#4656), for going through many cards; closing or switching trays undoes it
  const [expanded, setExpanded] = useState(false);
  // the Needs you rows opened in place (#5569), by key; every row is folded again when the tray changes
  const [openRows, setOpenRows] = useState<ReadonlySet<string>>(new Set());
  const bar = useRef<HTMLDivElement>(null);
  const lastOwn = useRef<string | null>(null);
  const setTray = (next: AssistantTray | null) => {
    setTrayNow(next);
    setExpanded(false);
    setOpenRows(new Set());
    if (next) entryButtons.current[next]?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  };
  const toggleRow = (key: string) => setOpenRows((rows) => {
    const next = new Set(rows);
    if (!next.delete(key)) next.add(key);
    return next;
  });
  const [board, setBoard] = useState(false);

  const trayId = useId();
  const plans = useFeed((s) => s.plans);
  const feed = useFeed((s) => s.feeds[conversation] ?? EMPTY_FEED);
  const metadata = useFeed((s) => s.taskCards[conversation] ?? EMPTY_CARDS);
  const deferred = useFeed((s) => s.later);
  const todos = useStore((s) => s.todos);
  const sessionRows = useStoreRows<Session>((s) => s.features.includes("sessions_list") ? s.sessionSummaries : Object.values(s.sessions).flat());
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  const assistant = useStore((s) => s.assistant);
  const main = assistant?.main;
  const lookup = useTaskLookup();
  const clearedDone = useDoneCleared();
  const linked = useLinkManager();
  const shown = useShownManager();
  const manager = owner ?? linked ?? shown;
  const conversationMachine = conversation === main
    ? mainConversationMachine(assistant)
    : assistant?.conversations.find((c) => c.session_id === conversation)?.machine_id ?? assistant?.machine_id;
  const resolvedOwnAsks = useMemo(() => {
    if (passedOwnAsks !== undefined) return passedOwnAsks;
    if (!conversationMachine) return NO_ASKS;
    return interactions.filter((ix) => ix.machine_id === conversationMachine && (ix.session_id === conversation || ix.folded_under === conversation || ix.folded_side === conversation));
  }, [passedOwnAsks, conversationMachine, interactions, conversation]);
  // a minute's tick moves tasks across the 48 h shelving line while nothing else changes, as on the To-dos page
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const id = window.setInterval(() => setTick((n) => n + 1), 60_000);
    return () => window.clearInterval(id);
  }, []);
  const entries = useMemo(
    () => assistantEntries({ conversation, main, todos, sessions: answeredSessions(sessionRows, interactions, answered), interactions, plans, feed, cards: metadata, deferred, clearedDone, lookup, manager, now: Date.now() }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- tick: re-read the clock once a minute
    [conversation, main, todos, sessionRows, interactions, answered, plans, feed, metadata, deferred, clearedDone, lookup, manager, tick],
  );
  const isAsking = (item: NeedsYouItem) => (item.kind === "task" || item.kind === "agent") && item.asks.length > 0;
  // While background rounds fold, rows other conversations supervise are grouped under them (#4314); with the
  // switch off, or every row this conversation's, the tray is as it was.
  const foldBackground = useStore((s) => s.assistant?.main_background_folded) !== false;
  const conversations = useStore((s) => s.assistant?.conversations);
  const groups = foldBackground ? needsYouBySupervisor(entries.needsYou, conversation) : [{ supervisor: conversation, items: entries.needsYou }];
  const own = groups[0].items;
  const asking = own.filter(isAsking);
  const rest = own.filter((item) => !asking.includes(item));
  const supervisorTitle = (id: string) => {
    const row = conversations?.find((c) => c.session_id === id);
    return row ? conversationTitle(row) : t("assistant-tasks.needs_group_another");
  };
  const taskAskIds = useMemo(
    () => new Set(entries.needsYou.flatMap((i) => (i.kind === "task" || i.kind === "agent" ? i.asks.map((a) => a.id) : []))),
    [entries.needsYou],
  );
  const ownAsks = useMemo(
    () => resolvedOwnAsks.filter((ix) => !taskAskIds.has(ix.id)),
    [resolvedOwnAsks, taskAskIds],
  );
  const counts: Record<AssistantTray, number> = {
    running: entries.running.length,
    needs: entries.needsYou.length + ownAsks.length,
    done: entries.done.length,
  };
  const clearAllDone = () => {
    clearAllDoneTasks(entries.done.flatMap((item) => item.kind === "task" ? [{ todo: item.todo, signature: item.signature, doneAt: item.doneAt }] : []));
  };
  // the card is in the chat already: close the tray onto it and bring it into view. A folded stack shows only its first
  // card, so use its existing expander before looking for another one (#10347).
  const scrollOwn = (id: string, keepBar = false) => {
    const scope = bar.current?.closest("[data-chat-dock]") ?? document;
    const card = [...scope.querySelectorAll<HTMLElement>("[data-card]")].find((el) => el.dataset.card === id);
    if (!card) return false;
    card.firstElementChild?.scrollIntoView?.({ block: "nearest" });
    // Revealing another card can scroll the capsule row out of the dock's own scroll box; keep Next clickable for the
    // following card and the wrap to the first (#10347). A Needs you row keeps its existing landing.
    if (keepBar) bar.current?.scrollIntoView?.({ block: "nearest" });
    return true;
  };
  const openOwn = (id: string, keepBar = false) => {
    setTray(null);
    requestAnimationFrame(() => {
      if (scrollOwn(id, keepBar)) return;
      const dock = bar.current?.closest("[data-chat-dock]");
      if (!dock && sidebar) {
        navigate({ name: "persona" });
        return;
      }
      // On a narrow screen a keyboard or short height first folds the whole stack to one row; that row is the first
      // expander, then the position chip opens the other cards. Desktop starts at the position-chip step.
      dock?.querySelector<HTMLButtonElement>("[data-chat-cards-position][aria-expanded='false'], [data-chat-cards-fold]")?.click();
      requestAnimationFrame(() => {
        if (scrollOwn(id, keepBar)) return;
        const queue = dock?.querySelector<HTMLButtonElement>("[data-chat-cards-position][aria-expanded='false']");
        if (!queue) return;
        queue.click();
        requestAnimationFrame(() => scrollOwn(id, keepBar));
      });
    });
  };
  const openNextOwn = () => {
    if (!ownAsks.length) return;
    const previous = ownAsks.findIndex((ix) => ix.id === lastOwn.current);
    const next = ownAsks[(previous + 1) % ownAsks.length];
    lastOwn.current = next.id;
    openOwn(next.id, true);
  };
  useEffect(() => {
    const needs = (event: Event) => { if ((event as CustomEvent).detail === conversation) setTray("needs"); };
    window.addEventListener("persona:task-pending", needs);
    window.addEventListener("persona:task-start", needs);
    return () => {
      window.removeEventListener("persona:task-pending", needs);
      window.removeEventListener("persona:task-start", needs);
    };
  }, [conversation]);
  const labels: Record<AssistantTray, string> = {
    running: t("assistant-tasks.tray_running"),
    needs: t("assistant-tasks.tray_needs_you"),
    done: t("sidebar-task-results.done"),
  };
  const entryKeys: AssistantTray[] = ["running", "needs", "done"];
  const entryButtons = useRef<Partial<Record<AssistantTray, HTMLButtonElement | null>>>({});
  // Esc closes the open tray from its entry, its header and its rows, and hands the focus back to the entry; it stops
  // there, never on to the window, where the chat's Esc would stop a working turn. Not while a menu or dialog is open
  // over it (theirs), and not from a field being typed in or a waiting card in the tray: a card's Esc goes back to the
  // composer (lib/card-keys.ts) and closing the tray under it would throw away an answer being written.
  const onTrayKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== "Escape" || !tray || e.nativeEvent.isComposing || !e.currentTarget.contains(e.target as Node)) return;
    if (document.querySelector("[role=dialog],[role=menu]")) return;
    const target = e.target instanceof HTMLElement ? e.target : null;
    if (target && (target.isContentEditable || target.closest(`${EDITABLE}, [data-card-keys]`))) return;
    e.preventDefault();
    e.stopPropagation();
    const entry = entryButtons.current[tray];
    setTray(null);
    entry?.focus();
  };
  return (
    // shrinks with the dock (ChatView's DOCK_MAX): an open tray gives up its height and scrolls inside, instead of
    // standing taller than the dock and leaving its bottom (a card's answer row) and the entries under the composer
    <div ref={bar} className={cx("flex min-h-0 flex-col gap-2", ownAsks.length > 0 && !tray ? "shrink-0" : "shrink")} data-assistant-actionbar onKeyDownCapture={onTrayKey}>
      {tray && (
        // its height follows what is visible (styles.css: an open tray lets the dock take most of it); the header stays
        // and the list scrolls under it, so a plan card's Start (sticky to the list's bottom) is never under the header
        <section id={trayId} aria-label={labels[tray]} data-expanded={expanded || undefined} className="assistant-action-tray flex min-h-0 flex-col overflow-hidden rounded-card bg-surface shadow-card">
          <div className="flex shrink-0 items-center gap-2 bg-surface px-3 py-2 text-sm">
            <h2 className="min-w-0 flex-1 truncate font-semibold">{labels[tray]}</h2>
            {tray === "done" && entries.done.length > 0 && (
              <Button testId="clear-all-done" onClick={clearAllDone}>{t("sidebar-task-results.clear_all")}</Button>
            )}
            <Button onClick={() => setBoard(true)}>{t("assistant-tasks.all")}</Button>
            <IconButton icon={expanded ? "collapse" : "expand"} label={t(expanded ? "assistant-tasks.tray_restore" : "assistant-tasks.tray_expand")} onClick={() => setExpanded((v) => !v)} />
            <IconButton icon="x" label={t("ui-atoms.close")} onClick={() => setTray(null)} />
          </div>
          <div data-tray-list className="min-h-0 grow overflow-y-auto overscroll-contain">
          {main === conversation && (tray === "needs" || tray === "done") && <div className="px-3 py-1">
            <AcceptanceHistory manager={manager} />
          </div>}
          {tray === "running" && <div className="divide-y divide-line">
            {entries.running.map(item => item.kind === "task"
              ? item.reason === "external" ? <ParkedTaskRow key={item.key} todo={item.todo} countsOpen={item.countsOpen} />
              : <ProgressTaskRow key={item.key} card={item.card} rowTodo={item.todo} reason={item.reason} reasonLabel={item.reason && t(`sidebar-task-results.${item.reason}`)} conversation={conversation} activity={item.activity} countsOpen={item.countsOpen} />
              : <RunningAgentRow key={item.key} session={item.session} activity={item.activity} />)}
            {!entries.running.length && <p className="px-3 py-3 text-sm text-ink-2">{t("assistant-tasks.tray_empty_progress")}</p>}
          </div>}
          {tray === "done" && <div className="divide-y divide-line">
            {entries.done.map(item => item.kind === "task"
              ? <div key={item.key} data-done-row={item.todo.id} className="flex min-w-0 items-center">
                  <div className="min-w-0 flex-1">
                    <ProgressTaskRow card={item.card} rowTodo={item.todo} reason={item.reason} reasonLabel={item.reason && t(`sidebar-task-results.${item.reason}`)} conversation={conversation} activity={item.activity} countsOpen={item.countsOpen} />
                  </div>
                  <button
                    type="button"
                    data-clear-done={item.todo.id}
                    aria-label={t("sidebar-task-results.clear_item", { title: item.todo.title })}
                    title={t("sidebar-task-results.clear")}
                    onClick={() => clearDoneTasks([{ todo: item.todo, signature: item.signature, doneAt: item.doneAt }])}
                    className="touch-hit mr-1.5 flex size-7 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink"
                  >
                    <Icon name="x" size={14} />
                  </button>
                </div>
              : <RunningAgentRow key={item.key} session={item.session} activity={item.activity} />)}
            {!entries.done.length && <p className="px-3 py-3 text-sm text-ink-2">{t("sidebar-task-results.empty_done")}</p>}
          </div>}
          {tray === "needs" && <div className="flex flex-col gap-2 p-2">
            {asking.map((item) => <NeedsYouRow key={item.key} item={item} open={openRows.has(openKey(item))} onToggle={() => toggleRow(openKey(item))} />)}
            {ownAsks.map((ix) => <OwnAskRow key={ix.id} ix={ix} onOpen={() => openOwn(ix.id)} />)}
            {rest.map((item) => <NeedsYouRow key={item.key} item={item} open={openRows.has(openKey(item))} onToggle={() => toggleRow(openKey(item))} />)}
            {groups.slice(1).map((group) => (
              <section key={group.supervisor} data-needs-supervisor={group.supervisor} aria-label={supervisorTitle(group.supervisor)} className="flex flex-col gap-2">
                <h3 className="truncate px-1 pt-1 text-xs text-ink-2">{supervisorTitle(group.supervisor)}</h3>
                {[...group.items.filter(isAsking), ...group.items.filter((item) => !isAsking(item))].map((item) => <NeedsYouRow key={item.key} item={item} open={openRows.has(openKey(item))} onToggle={() => toggleRow(openKey(item))} />)}
              </section>
            ))}
            {!entries.needsYou.length && !ownAsks.length && <p className="px-1 py-2 text-sm text-ink-2">{t("assistant-tasks.tray_empty_pending")}</p>}
          </div>}
          </div>
        </section>
      )}
      {/* The entries are the dock's old "All" / task capsules (DOCK_CAPSULE), content-wide at the leading edge; the
          open tray is the selected capsule. The scroller pads by the focus ring's width and takes it back, as the
          dock's did, so a large font scrolls sideways instead of clipping the ring. */}
      <div className={sidebar ? "flex flex-wrap gap-1 p-1" : "scrollbar-none -my-1 flex min-w-0 shrink-0 items-center gap-2 overflow-x-auto py-1"}>
        {!sidebar && ownAsks.length > 0 && (
          <button type="button" data-next-own-ask onClick={openNextOwn} className={cx(DOCK_CAPSULE, "gap-2 bg-field font-medium text-ink hover:bg-hover")}>
            <span className="whitespace-nowrap max-sm:sr-only">{t("assistant-tasks.next_unanswered")}</span>
            <Icon name="arrowDown" size={14} className="sm:hidden" /><span className="tabular-nums text-ink-2">{ownAsks.length}</span>
          </button>
        )}
        {entryKeys.map((key) => {
          const open = tray === key;
          // An empty entry is drawn quiet (grey), Needs you and In progress alike, and still opens its "nothing here" line.
          const quiet = !counts[key];
          return (
            <button
              key={key}
              ref={(el) => void (entryButtons.current[key] = el)}
              type="button"
              data-tray-entry={key}
              aria-expanded={open}
              aria-controls={open ? trayId : undefined}
              onClick={() => setTray(open ? null : key)}
              className={cx(DOCK_CAPSULE, "gap-2 font-medium", !sidebar && ownAsks.length > 0 && "max-sm:gap-1 max-sm:px-2", open ? "bg-ink text-surface" : quiet ? "bg-field text-ink-3 hover:bg-hover" : "bg-field text-ink hover:bg-hover")}
            >
              <span aria-hidden className={cx("size-2 shrink-0 rounded-full", quiet ? "bg-ink-3" : TRAY_DOT[key])} />
              <span>{labels[key]}</span>
              {counts[key] > 0 && <span className={cx("tabular-nums", !open && "text-ink-2")}>{counts[key]}</span>}
            </button>
          );
        })}
        {!sidebar && main === conversation && <Suspense fallback={null}><HeldPushesEntry className={cx(DOCK_CAPSULE, "gap-2 bg-field font-medium text-ink-2 hover:bg-hover")} /></Suspense>}
      </div>
      {board && <Suspense fallback={null}><TaskBoard open conversation={conversation} onClose={() => setBoard(false)} /></Suspense>}
    </div>
  );
});
