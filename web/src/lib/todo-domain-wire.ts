// Strict domain adapters for the Web's task backbone (#34745 / #34278, PR-W1).
//
// The legacy `GET /api/v1/todos` merged one wide row projection with the board and metadata in a single envelope. The
// strict domain split reads the same product truth from three bounded sources:
//   - `GET /api/v1/tasks`                         Core Task rows (narrow TaskSummary wire),
//   - `GET /api/v1/modules/personal-todos/items` personal to-do items (the personal domain),
//   - `GET /api/v1/modules/task-workspace/board`  the workspace board projection.
//
// This file holds only pure, side-effect-free adapters and the capability predicate so the mapping is unit-testable
// without a DOM or a network. Transport orchestration lives in store.ts (which owns the credential/numbering fences).
import type { TaskSummary } from "../features/tasks/types";
import type { TodoListSection, TodoPhase, TodoReason, TodoSummary } from "./todo-view-wire";
import type { Todo } from "./todos";

/** The hub hello feature that advertises the Core Task contract for the merged read. */
export const TASK_CONTRACTS_FEATURE = "tasks_contracts_v1";
/** The hub hello feature that advertises the Personal To-dos module. */
export const PERSONAL_TODOS_MODULE_FEATURE = "module.personal-todos";
/** The hub hello feature that advertises the Task Workspace module. */
export const TASK_WORKSPACE_MODULE_FEATURE = "module.task-workspace";
/**
 * Closed value of the `include` query parameter that adds standalone concern and expired-ask owner rows. It must match
 * the server's `assistantwire.TaskIncludeOwnerRows`; a cursor minted with it only replays with the same value.
 */
export const TASK_INCLUDE_OWNER_ROWS = "owner_rows";
/**
 * Response header the server sets to `1` when a `/tasks` answer honored `include=owner_rows`. The hub's merged read
 * sets it only while every aggregated manager honored it; an N-1 peer answers without it and the backbone falls back
 * to the full legacy `/todos` ledger. Matches `assistantwire.TaskOwnerRowsHeader`.
 */
export const TASK_OWNER_ROWS_HEADER = "X-Persona-Tasks-Owner-Rows";

/** Structural roster shape the closed-window fan-out needs (kept structural to avoid a type cycle). */
export interface StrictClosedRoster {
  default?: string;
  managers: readonly { id: string; installing?: string }[];
}

/**
 * Manager ids the strict backbone seeds per-manager closed cursors for, in stable order: the roster's default first,
 * then every installed roster manager, then managers stamped on the merged active rows (covers a roster read that has
 * not landed yet), and finally the local default. Duplicates are removed.
 */
export function strictClosedManagerIds(
  roster: StrictClosedRoster | null | undefined,
  rowManagers: readonly (string | undefined)[],
  fallbackDefault: string,
): string[] {
  const ids: string[] = [];
  const add = (id?: string | null) => {
    if (id && !ids.includes(id)) ids.push(id);
  };
  add(roster?.default);
  for (const manager of roster?.managers ?? []) {
    if (!manager.installing) add(manager.id);
  }
  for (const manager of rowManagers) add(manager);
  add(fallbackDefault);
  return ids;
}

/**
 * Whether the merged backbone may use the strict `/tasks` domain. The hub publishes `tasks_contracts_v1` only when
 * every manager in the merged roster offers the contract; the assistant profile's `tasks_kernel` is the same signal on
 * the default-manager path. Unit tests and N-1 hubs that advertise neither stay on the legacy `/todos` transport.
 */
export function taskDomainBackboneEnabled(features: readonly string[] | undefined, tasksKernel: boolean | undefined): boolean {
  return Boolean(features?.includes(TASK_CONTRACTS_FEATURE) || tasksKernel === true);
}

/** Whether a module is advertised in the merged hello feature list. */
export function moduleFeatureEnabled(features: readonly string[] | undefined, feature: string): boolean {
  return Boolean(features?.includes(feature));
}

/** Fold the Core Task phase into the legacy lifecycle clocks when the wire did not carry them explicitly. */
function phaseLifecycle(summary: TaskSummary): Pick<Todo, "done_at" | "cancelled_at"> {
  const closed = summary.phase === "done" || summary.phase === "cancelled";
  return {
    // The generated summary already carries authoritative clocks; only fill a missing closed clock from the phase so
    // the row is classified closed by `isClosedForHistory`. An explicit null/undefined is respected.
    done_at: summary.done_at ?? (closed && summary.phase === "done" ? summary.updated_at : undefined),
    cancelled_at: summary.cancelled_at ?? (summary.phase === "cancelled" ? summary.updated_at : undefined),
  };
}

/** Whether a to-do already carries an authoritative server view or Core Task phase projection. */
export function hasProjectedTaskState(todo: Pick<Todo, "view" | "phase"> | undefined): boolean {
  return Boolean(todo?.view || todo?.phase);
}

/** Whether a to-do's projected server state explicitly says its Agent is starting right now. */
export function isCoreStarting(todo: Pick<Todo, "done_at" | "view" | "phase" | "working"> | undefined): boolean {
  return !todo?.done_at && (todo?.view?.reason === "starting" || (todo?.phase === "working" && todo?.working?.reason === "starting"));
}

/** Whether a Core Task summary/detail row is waiting on its supervisor's review (`working.reason === "reviewing"`). */
export function isCoreReviewing(todo: Pick<Todo, "done_at" | "phase" | "working"> | undefined): boolean {
  return !todo?.done_at && todo?.phase === "working" && todo?.working?.reason === "reviewing";
}

const mkView = (phase: TodoPhase, section: TodoListSection, reason: TodoReason, since?: string): TodoSummary =>
  since ? { phase, section, reason, since, rank: 0 } : { phase, section, reason, rank: 0 };

/** Synthesize the normalized `TodoSummary` view from Core Task `phase` and its sub-reasons (`working`, `idle`, `needs`, `wait`). */
function summaryView(s: TaskSummary): TodoSummary | undefined {
  switch (s.phase) {
    case "working": {
      const r = s.working?.reason;
      return mkView("working", "working", r === "starting" ? "starting" : r === "background" ? "background" : r === "reviewing" ? "persona_working" : "agent_running", s.working?.since);
    }
    case "waiting":
      return mkView("waiting", "waiting", s.wait?.kind === "usage_limit" ? "usage_limit" : "parked");
    case "needs_you": {
      const k = s.needs?.kind;
      const reason: TodoReason = k === "retry" ? "failed_start" : k === "verify" || k === "signin" || k === "steps_proposed" ? k : k === "question" || k === "plan" || k === "tool" || k === "secret" || k === "form" ? "agent_asks" : "owner_decides";
      return mkView("needs_you", "needs_you", reason, s.needs?.since);
    }
    case "pending_review":
      return mkView("ready", "just_finished", "finished_unseen");
    case "idle": {
      const since = s.idle?.since;
      switch (s.idle?.reason) {
        case "queued": return mkView("todo", "todo", "queued", since);
        case "start_failed": return mkView("todo", "todo", "failed_start", since);
        case "computer_offline": return mkView("todo", "todo", "computer_offline", since);
        case "finished": return mkView("ready", "just_finished", "finished_seen", since);
        default: return mkView("todo", "todo", "rest", since);
      }
    }
    case "done":
      return mkView("done", "done", "completed", s.done_at);
    case "cancelled":
      return mkView("done", "done", "canceled", s.cancelled_at);
  }
}

/**
 * Adapt one narrow Core Task summary to the wide legacy `Todo` row the store/UI cache consumes. TaskSummary overlaps
 * Todo's scalar fields by wire construction (id/manager/title/clocks/due/project/priority/direction/…), so the
 * overlap is spread rather than re-listed; required clocks, phase-derived closed clocks, and a normalized `view`
 * derived from `phase` / `working` / `idle` / `needs` / `wait` are attached so status/tray projections do not collapse
 * narrow rows to `not_started`. Rich projections (notes, supervision, agents, blockers) are filled on demand.
 */
export function taskSummaryToTodo(summary: TaskSummary): Todo {
  if (!summary || typeof summary.id !== "string" || !summary.id) {
    throw new Error("taskSummaryToTodo requires a TaskSummary with an id");
  }
  const priority = summary.priority === "normal" ? "" : (summary.priority ?? undefined);
  const view = (summary as unknown as Partial<Todo>).view ?? summaryView(summary);
  return {
    ...(summary as unknown as Todo),
    id: summary.id,
    title: summary.title,
    manager: summary.manager,
    created_at: summary.created_at ?? summary.updated_at,
    updated_at: summary.updated_at,
    ...(view ? { view } : {}),
    ...phaseLifecycle(summary),
    ...(priority !== undefined ? { priority } : {}),
  };
}

/** Structural subset of the Personal To-dos module item the backbone needs. Kept structural so this core file does
 *  not import a feature module's client (the no-module-reference guard). */
export interface PersonalItemLike {
  id: string;
  title: string;
  notes?: string;
  created_at: string;
  updated_at: string;
  done_at?: string | null;
  due_at?: string | null;
  due_date?: string | null;
  remind_at?: string | null;
  priority?: string;
  someday_until?: string | null;
  restored_at?: string | null;
  section?: string;
  schedule_only?: boolean;
}

/**
 * Adapt one Personal To-dos item to a legacy `Todo` row. Personal items are owned through the manager selector (the
 * module client sends the owner header), so no manager id is stamped here; the store's request context supplies it.
 * `item_type: "personal"` and `audience: "human"` make the domain explicit to classification code. The module-only
 * `section`/`checklist`/`schedule_only` projections are not part of the wide Todo cache; `schedule_only` items are
 * represented by their Core task row and are filtered before this adapter runs.
 */
export function personalItemToTodo(item: PersonalItemLike, manager?: string): Todo {
  if (!item || typeof item.id !== "string" || !item.id) {
    throw new Error("personalItemToTodo requires an item with an id");
  }
  return {
    id: item.id,
    title: item.title,
    notes: item.notes,
    created_at: item.created_at,
    updated_at: item.updated_at,
    done_at: item.done_at ?? null,
    due_at: item.due_at ?? null,
    due_date: item.due_date ?? null,
    remind_at: item.remind_at ?? null,
    priority: item.priority ?? "",
    someday_until: item.someday_until ?? null,
    restored_at: item.restored_at ?? null,
    ...(manager ? { manager } : {}),
    item_type: "personal",
    audience: "human",
  };
}

/** Merge domain rows into one de-duplicated Todo list. Core tasks win on an id collision; personal rows append. */
export function mergeDomainTodoRows(taskRows: readonly Todo[], personalRows: readonly Todo[]): Todo[] {
  const seen = new Set<string>();
  const merged: Todo[] = [];
  for (const row of [...taskRows, ...personalRows]) {
    if (!row?.id || seen.has(row.id)) continue;
    seen.add(row.id);
    merged.push(row);
  }
  return merged;
}

/**
 * Personal scheduling fields that belong to the Personal To-dos module and must never be forwarded as-is to the Core
 * `PATCH /tasks/{id}` wire. Core owns the instant `due_at` scalar; day-level `due_date` and `remind_at` are the
 * personal domain's schedule projection. The legacy merged `/todos/{id}` handler accepts both, which is why the
 * partition is applied only on the strict domain path.
 */
export const PERSONAL_SCHEDULE_PATCH_KEYS = ["due_date", "remind_at"] as const;

/** A patch shaped like the wide `TodoPatch` (structural to avoid importing the circular todos module). */
export type DomainTodoPatch = Record<string, unknown>;

/** Split a wide Todo patch into the Core-safe subset and the personal-schedule subset. */
export function splitTodoPatchByDomain(patch: DomainTodoPatch): { core: DomainTodoPatch; personal: DomainTodoPatch } {
  const core: DomainTodoPatch = {};
  const personal: DomainTodoPatch = {};
  for (const [key, value] of Object.entries(patch)) {
    if ((PERSONAL_SCHEDULE_PATCH_KEYS as readonly string[]).includes(key)) personal[key] = value;
    else core[key] = value;
  }
  return { core, personal };
}

/** Whether a loaded cache row belongs to the Personal domain (explicit classification or human audience). */
export function isPersonalDomainRow(row: Pick<Todo, "item_type" | "audience"> | undefined): boolean {
  return row?.item_type === "personal" || row?.audience === "human";
}
