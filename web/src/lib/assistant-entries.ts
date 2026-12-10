import { backgroundWork, taskBackgroundWork, type BackgroundWork } from "./background-work";
import type { DoneClearedMap } from "./done-cleared";
import { cardDismissed, cardFiled, cardSent, startFailure, type FeedItem, type TaskPlan } from "./feed";
import { type TaskCardMetadata } from "./task-cards";
import { sidebarTaskRows } from "./sidebar-task-groups";
import { dockAgents, makeSessionLookup, openAsk, todoStatus, type SessionLookup, type Todo, type TodoStatus } from "./todos";
import { byTime, timeMs } from "./times";
import { homeKey } from "./folded-rows";
import type { Interaction, Session } from "./types";

/** Each visible task belongs to one of three status groups (running, needsYou, done); parked/paused/cleared/archived items are hidden. */
export type NeedsYouItem =
  /** A task whose agent asks something (`asks`, oldest first), or that waits for the user's decision.
   *  `countsOpen` says whether the To-dos page's "Not done" counts the to-do (#3331): the row stays visible whatever
   *  it says, the chip badge counts it only when it does. */
  | { kind: "task"; key: string; todo: Todo; status: TodoStatus; asks: Interaction[]; countsOpen: boolean }
  /** An Agent that belongs to no task, asking something. */
  | { kind: "agent"; key: string; session: Session; asks: Interaction[] }
  /** A plan waiting for Start. */
  | { kind: "plan"; key: string; plan: TaskPlan }
  /** A message card waiting for Send. */
  | { kind: "message"; key: string; item: FeedItem };

export type RunningItem =
  /** A task shown in In progress or Done. `signature` and `doneAt` identify the completion round for Done clearing. */
  | { kind: "task"; key: string; card: TaskCardMetadata; todo: Todo; reason?: string; rule?: string; status: TodoStatus; activity?: BackgroundWork; countsOpen: boolean; signature: string; doneAt?: number }
  /** A working Agent that belongs to no task. */
  | { kind: "agent"; key: string; session: Session; activity?: BackgroundWork };

export interface AssistantEntries {
  needsYou: NeedsYouItem[];
  running: RunningItem[];
  done: RunningItem[];
}

export interface AssistantEntriesInput {
  conversation: string;
  manager?: string;
  /** The main conversation's id: it watches every task and the Agents opened by hand. */
  main?: string;
  todos: Todo[];
  /** Every session, as the lists show them (answered cards applied). */
  sessions: Session[];
  /** Pending cards. */
  interactions: Interaction[];
  plans: Record<string, TaskPlan>;
  /** The conversation's feed. */
  feed: FeedItem[];
  /** The hub's task card slots for the conversation (`task_cards`). */
  cards?: TaskCardMetadata[];
  /** Message cards and task-decision rounds the user put off locally (`later`). */
  deferred?: Record<string, unknown>;
  /** Completed tasks the user cleared from the Done capsule, keyed by doneClearKey -> doneSignature. */
  clearedDone?: DoneClearedMap;
  /** Looks up a task's agents; defaults to `sessions`. */
  lookup?: SessionLookup;
  now?: number;
  /** Tasks the user brought back from shelved, by id: when (ms). */
  restored?: ReadonlyMap<string, number>;
}

const sessionKey = (mid: string, sid: string) => mid + "/" + sid;

/** A task's status, failed too when only its plan says the start failed (a hub from before #1077). */
export function entryStatus(todo: Todo, lookup: SessionLookup, plans: Record<string, TaskPlan>): TodoStatus {
  const st = todoStatus(todo, lookup);
  return st === "not_started" && startFailure(todo, plans) ? "failed" : st;
}

/** The task waits for the user's decision: a blocking ask (`decide` while open, or `cannot`), or its supervisor's
 *  `needs_user` on an open task. A "Please verify" ask (no outcome / verify) is a completed verification item, not a blocker. */
export function taskAwaitsDecision(todo: Todo): boolean {
  const ask = openAsk(todo);
  if (ask) return ask.outcome === "cannot" || (ask.outcome === "decide" && !todo.done_at);
  if (todo.done_at) return false;
  return todo.supervision?.state === "needs_user";
}

/** The message card still waits for Send: not sent, filed, dismissed, or put off. */
export function messageWaits(it: FeedItem, deferred: Record<string, unknown> = {}): boolean {
  return it.kind === "message" && !cardSent(it) && !cardFiled(it) && !cardDismissed(it) && !deferred[it.id];
}

/** The review round, not the task id alone: a later decision must remain visible. */
export function decisionRound(todo: Todo): string {
  return todo.supervision?.reviews?.at(-1)?.at || todo.decision_review?.review_at || todo.ask?.asked_at || "";
}

export function decisionLaterKey(todo: Todo): string {
  return `decision:${todo.manager || ""}:${todo.id}:${decisionRound(todo)}`;
}

export function assistantEntries(input: AssistantEntriesInput): AssistantEntries {
  const { conversation, main, todos, sessions, interactions, plans, feed } = input;
  const lookup = input.lookup ?? makeSessionLookup(sessions);
  const { rows, plans: waitingPlans } = sidebarTaskRows(input);
  const needsYou: NeedsYouItem[] = [];
  const running: RunningItem[] = [], done: RunningItem[] = [];
  const groups = { running, done };
  const folded = new Set<string>();
  for (const row of rows) {
    const { todo, card, key } = row;
    for (const agent of todo.agents ?? []) if (!agent.released_at) folded.add(sessionKey(agent.machine_id, agent.session_id));
    if (row.group === "hidden") continue;
    const status = entryStatus(todo, lookup, plans);
    if (row.group === "needs") needsYou.push({ kind: "task", key, todo, status, asks: row.asks, countsOpen: true });
    else groups[row.group].push({ kind: "task", key, todo, card, status, rule: row.rule, reason: row.reason, signature: row.signature, doneAt: row.doneAt,
      activity: row.group === "running" ? taskBackgroundWork(todo, lookup) : undefined, countsOpen: !todo.done_at });
  }
  const asksOf = new Map<string, Interaction[]>();
  for (const ix of interactions) {
    const k = homeKey(ix);
    asksOf.set(k, [...asksOf.get(k) ?? [], ix]);
  }
  // Agents that belong to no task, the main conversation's only (dockAgents): asking ones wait on the user, working ones run.
  const agentsAsking: NeedsYouItem[] = [];
  const agentsRunning: RunningItem[] = [];
  for (const { session, state } of dockAgents(sessions.map((s) => lookup(s.machine_id, s.session_id) ?? s), todos, conversation, main)) {
    if (folded.has(sessionKey(session.machine_id, session.session_id))) continue;
    const key = `agent:${sessionKey(session.machine_id, session.session_id)}`;
    if (state === "needs_you") agentsAsking.push({ kind: "agent", key, session, asks: asksOf.get(sessionKey(session.machine_id, session.session_id)) ?? [] });
    else agentsRunning.push({ kind: "agent", key, session, activity: backgroundWork(session) });
  }

  const plansWaiting: NeedsYouItem[] = waitingPlans
    .sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id))
    .map((plan) => ({ kind: "plan", key: `plan:${plan.id}`, plan }));
  const messages: NeedsYouItem[] = feed.filter((it) => messageWaits(it, input.deferred)).map((item) => ({ kind: "message", key: `message:${item.id}`, item }));

  done.sort((a, b) => {
    const at = (item: RunningItem) => item.kind !== "task" ? 0
      : item.doneAt || timeMs(item.todo.updated_at) || timeMs(item.card.updated_at) || timeMs(item.todo.created_at);
    const byDone = at(b) - at(a);
    if (byDone) return byDone;
    return a.kind === "task" && b.kind === "task"
      ? byTime(b.todo.updated_at, a.todo.updated_at) || byTime(b.todo.created_at, a.todo.created_at)
      : 0;
  });

  return { needsYou: [...needsYou, ...plansWaiting, ...agentsAsking, ...messages], running: [...running, ...agentsRunning], done };

}

/** Needs you's rows by the conversation supervising them (#4314, docs/assistant/assistant.md "Background rounds"): a
 *  task's `origin`, else `conversation` (agents, plans, message cards, hand-made to-dos). This conversation's group comes
 *  first, then the others in the order their first row appears; the rows and their order within a group are as given,
 *  so the entry's count is unchanged. One group when every row is this conversation's. */
export function needsYouBySupervisor(items: readonly NeedsYouItem[], conversation: string): { supervisor: string; items: NeedsYouItem[] }[] {
  const groups = new Map<string, NeedsYouItem[]>([[conversation, []]]);
  for (const item of items) {
    const supervisor = item.kind === "task" && item.todo.origin ? item.todo.origin : conversation;
    const group = groups.get(supervisor);
    if (group) group.push(item);
    else groups.set(supervisor, [item]);
  }
  return [...groups].map(([supervisor, rows]) => ({ supervisor, items: rows }));
}
