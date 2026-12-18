import { backgroundWork } from "./background-work";
import { foldedState } from "./child-sessions";
import { doneSignature, doneTimestamp, isDoneCleared, type DoneClearedMap } from "./done-cleared";
import { homeKey } from "./folded-rows";
import { stateOf } from "./format";
import { type FeedItem, type TaskPlan } from "./feed";
import { latestReview } from "./supervision";
import { taskCardSlots, type TaskCardMetadata } from "./task-cards";
import { openMergePRs, SHELVE_AFTER_MS } from "./todo-triage";
import { interruptedAgent, makeSessionLookup, openAsk, type SessionLookup, type Todo } from "./todos";
import { usageLimitAgent } from "./usage-limit";
import type { Interaction, Session } from "./types";

export type TaskGroup = "needs" | "running" | "done" | "hidden";
export interface TaskFacts {
  l: "open" | "archive" | "final";
  q: boolean;
  w: boolean;
  p?: boolean;
  h: boolean;
  n: boolean;
  u: "none" | "unread" | "unresolved" | "seen";
}

export function classifyTask(f: TaskFacts): { group: TaskGroup; rule: string } {
  if (f.l === "open" && f.p) return { group: "hidden", rule: "R05p" };
  if (f.q) return { group: "needs", rule: "R01" };
  if (f.l === "archive") return { group: "hidden", rule: "R02" };
  if (f.l === "open") {
    if (f.w && f.u === "unread") return { group: "running", rule: "R03" };
    if (f.w) return { group: "running", rule: "R04" };
    if (f.h) return { group: "running", rule: "R05" };
    if (f.n) return { group: "running", rule: "R06" };
  }
  if (f.u === "unread") return { group: "done", rule: "R07" };
  if (f.u === "unresolved") return { group: "done", rule: "R08" };
  if (f.u === "seen") return { group: "hidden", rule: "R09" };
  return { group: "hidden", rule: "R10" };
}

function running(s: Session) {
  if (s.starting || s.children?.working || s.running_subagents || s.running_workflows || s.subagents?.some(a => a.running) || s.workflows?.some(w => w.running)) return true;
  if (s.background_waiting) return false;
  if (backgroundWork(s)) return true;
  return s.work?.phase !== "blocked" && (s.work?.phase === "working" || foldedState(s) === "working");
}

function needsOwner(s: Session) {
  const state = stateOf(s);
  if (foldedState(s) === "needs_you") return true;
  if (!s.work?.deferred && (s.work?.phase === "blocked" && s.work.on === "user" ||
    (state === "unread" || state === "idle") && s.awaits_reply)) return true;
  return interruptedAgent(s) && s.turn_error_kind !== "stopped" && s.work?.on !== "transient";
}

type Input = {
  conversation: string; main?: string; todos: Todo[]; sessions: Session[]; interactions: Interaction[];
  plans: Record<string, TaskPlan>; feed: FeedItem[]; cards?: TaskCardMetadata[]; lookup?: SessionLookup;
  deferred?: Record<string, unknown>; clearedDone?: DoneClearedMap; now?: number; manager?: string;
};

type Dispatch = { queued: boolean; remedying: boolean; failure?: boolean; at?: string };
const knownStates = new Set(["needs_you", "working", "unread", "idle", "offline"]);
const knownStatuses = new Set(["idle", "working", "blocked", "done", "offline", "interrupted"]);
function unverified(s: Session) {
  return s.state ? !knownStates.has(s.state) : !knownStatuses.has(s.status);
}

export function taskPlacement(t: Todo, sessions: Session[], asks: Interaction[], now: number, dispatch: Dispatch,
  superseded: boolean, deferred: boolean, retired: Session[] = [], clearedDone?: DoneClearedMap) {
  const current = (at?: string | null) => !t.reopened_at || !!at && Date.parse(at) >= Date.parse(t.reopened_at);
  const queued = dispatch.queued && current(dispatch.at);
  const remedying = dispatch.remedying && current(dispatch.at);
  const done = t.done_at && current(t.done_at);
  const failure = (t.start_error && current(t.done_at || t.updated_at)) ||
    (dispatch.failure && current(dispatch.at) && !sessions.length);
  const supervision = t.supervision;
  const review = latestReview(supervision);
  const stateAt = supervision?.state === "pending_review" ? supervision.pending_since || supervision.updated_at :
    review?.verdict === supervision?.state ? review?.at : supervision?.updated_at;
  const state: string | undefined = current(stateAt) ? supervision?.state : undefined;
  const archive = !!(done && (t.cancelled_at && current(t.cancelled_at) || t.done_by === "cancelled" || state === "cancelled" || !t.done_by && !failure) || failure && superseded);
  const final = !!done && !archive && !failure;
  const agents = archive || final ? [] : sessions;
  const w = agents.some(running) || (supervision?.auto_review?.state === "running" && current(supervision.auto_review.started_at));
  const ask = current(t.ask?.asked_at) ? openAsk(t) : undefined;
  const check = current(t.check?.at) ? t.check?.verdict : undefined;
  const delivery = current(t.delivery?.at) ? t.delivery : undefined;
  const held = !!delivery && ["pr", "merged", "off"].includes(delivery.state);
  const dismissed = !!(deferred || review?.at && t.decision_review?.review_at === review.at && t.decision_review.dismissal_id);
  const failedAt = Date.parse(dispatch.at || t.done_at || t.updated_at || t.created_at);
  const retry = failure && !superseded && !archive && !queued && !remedying && !w && now - failedAt < SHELVE_AFTER_MS;
  // Completed verification asks ("Please verify" / user_check, whose only action is Pass) belong in Done, not Needs you.
  const verifyAsk = Boolean(ask && (!ask.outcome || ask.outcome === "verify" || ask.outcome === "user_check"));
  const accepted = state === "accepted" && (final || review?.verdict === "accepted");
  const delivered = final || accepted || delivery?.state === "live" || check === "done" || ask?.outcome === "done" || verifyAsk;
  const somedayAt = t.someday_until ? Date.parse(t.someday_until) : NaN;
  const somedayActive = !Number.isNaN(somedayAt) && somedayAt > now;
  // Only task-level parked/paused/someday hides the task; an execution session's goal.status="paused"
  // belongs to the executor session rather than the task (e.g. a task awaiting supervisor review stays in running).
  const paused = !delivered && (state === "parked" || state === "paused" || somedayActive);
  const prs = openMergePRs(t, now);
  const external = prs.some(p => p.review === "required" || p.review === "changes_requested" || p.checks !== "pending");
  const prPending = !delivered && prs.some(p => p.checks === "pending");
  const dispatchAt = Date.parse(dispatch.at || t.updated_at || t.created_at);
  const freshDispatch = !done && !failure && !t.agents?.length && !!t.plan_id && (Number.isNaN(dispatchAt) || now - dispatchAt < SHELVE_AFTER_MS);
  const liveWaiting = agents.some(s => foldedState(s) !== "offline" && (s.background_waiting || usageLimitAgent(s, now)
    || s.work?.phase === "blocked" && s.work.on !== "user"));
  const stoppedIncomplete = ["not_done", "waiting", "undelivered"].includes(check || "") || held || t.kind === "concern" && !final;
  // Open tasks with no running/waiting agent whose agents are orphaned (or stopped while incomplete) need the owner instead of In progress.
  const stoppedNeedsOwner = !archive && !final && !paused && !delivered && !(w || remedying || queued || freshDispatch || external || prPending || liveWaiting)
    && (!!t.orphaned || stoppedIncomplete && (t.agents ?? []).some(a => !a.released_at && !a.start_error) && agents.every(s => foldedState(s) === "offline"));
  const q = !!(ask && (ask.outcome === "cannot" || ask.outcome === "decide" && !done && !dismissed)
    || !archive && !final && (asks.length || agents.some(needsOwner) || state === "needs_user" && !dismissed
      || supervision?.waits && current(supervision.waits.at) || check === "needs_user" || held && delivery?.unblock === "user")
    || retry || stoppedNeedsOwner);
  const wait = delivered || paused ? undefined : state === "pending_review" ? "review" : external ? "external" : undefined;
  const incomplete = remedying || queued || freshDispatch || prPending || state === "rework" || stoppedIncomplete || liveWaiting;
  const allResults = t.task_results ?? [];
  const results = t.conclusion_hidden_round
    ? allResults.filter(result => result.ask_round !== t.conclusion_hidden_round)
    : allResults;
  const legacy = !allResults.length && (delivered && !t.conclusion_hidden_round || [...agents, ...retired].some(s => current(s.work?.turn_at) && !needsOwner(s) && !s.turn_error &&
    (s.work?.phase === "done" || s.work?.just_finished || stateOf(s) === "unread") && !!(s.last_text || s.work?.line)));
  const u = results.some(r => !r.seen && !r.legacy) ? "unread" : legacy || results.some(r => !r.seen && r.legacy) ? "unresolved" : results.length ? "seen" : "none";
  const signature = doneSignature(t, agents, retired);
  const doneAt = doneTimestamp(t, agents, retired);
  let placement = classifyTask({ l: archive ? "archive" : final ? "final" : "open", q, w, p: paused, h: !!wait, n: !!incomplete, u });
  let reason = placement.rule === "R08" ? "legacy" : placement.rule === "R05" ? wait :
    placement.rule === "R05p" ? "parked" :
    placement.rule === "R10" && (!sessions.length && !!t.agents?.some(a => !a.released_at) || sessions.some(unverified)) ? "unknown" :
    placement.rule === "R06" && freshDispatch && !remedying && !queued ? "dispatch" :
    placement.rule === "R06" && remedying ? "remedying" : placement.rule === "R06" && queued ? "queued" : undefined;
  if (placement.group === "done" && isDoneCleared(clearedDone, t, signature, doneAt)) {
    placement = { group: "hidden", rule: "R09c" };
    reason = "cleared";
  }
  return { ...placement, reason, signature, doneAt };
}

export interface SidebarTaskRow {
  key: string; todo: Todo; card: TaskCardMetadata; asks: Interaction[]; group: TaskGroup; rule: string; reason?: string; signature: string; doneAt: number;
}

export function sidebarTaskRows(input: Input) {
  const rows: SidebarTaskRow[] = [];
  const byManager = new Map<string, Todo[]>();
  for (const todo of input.todos) {
    const manager = todo.manager || input.manager || "";
    if (!byManager.has(manager)) byManager.set(manager, []);
    byManager.get(manager)!.push(todo);
  }
  for (const [manager, todos] of byManager) {
    const byId = new Map(todos.map(t => [t.id, t]));
    const planScope = !input.manager || input.manager === manager;
    if (!planScope && input.conversation !== input.main) continue;
    const local = makeSessionLookup(input.sessions.filter(s => (s.manager || input.manager || manager) === manager));
    const look: SessionLookup = (mid, sid) => {
      const cached = input.lookup?.(mid, sid);
      return cached && (cached.manager || input.manager || manager) === manager ? cached : local(mid, sid);
    };
    const plans = planScope ? input.plans : {};
    const slots = taskCardSlots(input.conversation, planScope ? input.cards ?? [] : [], planScope ? input.feed : [], plans, todos, input.main === input.conversation);
    const superseded = new Set<string>();
    for (const t of todos) for (const step of t.lineage ?? []) {
      if (step.superseded_by && step.superseded_by !== step.todo_id) superseded.add(step.todo_id);
      if (step.continues && step.continues !== step.todo_id) superseded.add(step.continues);
    }
    const owners = new Map<string, string>();
    for (const card of slots) {
      const todo = byId.get(card.todo_id ?? "");
      if (!todo) continue;
      const bindings = (todo.agents ?? []).filter(a => {
        if (a.released_at || a.start_error) return false;
        const key = JSON.stringify([a.machine_id, a.session_id]);
        const tied = look(a.machine_id, a.session_id)?.todo?.id;
        if (!owners.has(key)) owners.set(key, tied || todo.id);
        return owners.get(key) === todo.id;
      });
      const agents = bindings.flatMap(a => look(a.machine_id, a.session_id) ?? []);
      const retired = (todo.agents ?? []).flatMap(a => {
        if (!a.released_at || a.start_error) return [];
        const s = look(a.machine_id, a.session_id);
        if (!s || s.todo?.id && s.todo.id !== todo.id) return [];
        const turn = s.work?.turn_at;
        return turn && (Date.parse(turn) > Date.parse(a.released_at) || Date.parse(turn) < Date.parse(a.linked_at)) ? [] : [s];
      });
      const keys = new Set(bindings.map(a => a.machine_id + "/" + a.session_id));
      const asks = input.interactions.filter(ix => (ix.manager || input.manager || manager) === manager && keys.has(homeKey(ix)));
      const plan = plans[todo.plan_id || card.plan_id || ""] ?? Object.values(plans).find(p => p.tasks.some(s => s.todo_id === todo.id));
      const slot = plan?.tasks.find(s => s.todo_id === todo.id);
      const dispatch = { queued: !!slot?.queue, remedying: slot?.start?.state === "remedying",
        failure: slot?.start?.state === "failed" || (!!slot?.error && slot.start?.state !== "started"),
        at: slot?.start?.at };
      const round = latestReview(todo.supervision)?.at || todo.decision_review?.review_at || todo.ask?.asked_at || "";
      const deferred = !!input.deferred?.[`decision:${todo.manager || ""}:${todo.id}:${round}`];
      const placement = taskPlacement(todo, agents, asks, input.now ?? Date.now(), dispatch, superseded.has(todo.id), deferred, retired, input.clearedDone);
      rows.push({ key: todo.manager ? JSON.stringify([manager, todo.id]) : "task:" + todo.id, todo, card, asks, ...placement });
    }
  }
  const plans = Object.values(input.plans).filter(p => p.conversation === input.conversation && p.state === "open" && !p.tasks.some(t => t.todo_id) &&
    !rows.some(r => r.todo.plan_id === p.id && (!input.manager || (r.todo.manager || input.manager) === input.manager)));
  return { rows, plans };
}
