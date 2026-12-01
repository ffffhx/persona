import { describe, expect, it } from "vitest";
import { assistantEntries } from "./assistant-entries";
import persisted from "./sidebar-result-snapshots.json";
import matrix from "./sidebar-task-cases.json";
import { classifyTask, sidebarTaskRows, type TaskFacts } from "./sidebar-task-groups";
import { mergeTodoSnapshot } from "./store";
import type { Session } from "./types";
import type { Todo, TaskResult } from "./todos";
import type { TaskPlan } from "./feed";
import type { TaskCardMetadata } from "./task-cards";

const T = Date.parse("2026-11-28T08:00:00Z");
function date(alias: string) {
  const m = /^T(?:([+-])(\d+)(ms|m|h|d))?$/.exec(alias);
  if (!m) return alias;
  const unit = { ms: 1, m: 60000, h: 3600000, d: 86400000 }[m[3]];
  return new Date(T + (unit ? (m[1] === "-" ? -1 : 1) * Number(m[2]) * unit : 0)).toISOString();
}

interface Scenario {
  t?: Omit<Partial<Todo>, "agents"> & { agents?: { id: string; released_at?: string }[] };
  s?: (Partial<Session> & { id: string })[];
  r?: string[]; ack?: string[]; ops?: string[][]; historical?: string[]; legacy?: string; now?: string;
  from?: string; p?: TaskPlan; cards?: TaskCardMetadata[]; eachStage?: string[]; planOnly?: boolean; superseded?: boolean;
}

function run(caseId: string, input: Scenario, stage?: string) {
  const c = JSON.parse(JSON.stringify(input), (_, v) => typeof v === "string" ? date(v) : v) as Scenario;
  const sessions = (c.s || []).map(s => ({ machine_id: "M", session_id: s.id, ...s }) as Session);
  const bindings = c.t?.agents || c.s || [];
  const todo: Todo = { id: "X", manager: "M", title: "Fixture task", created_at: date("T-7d"), updated_at: date("T"),
    ...c.t, ...(stage !== undefined ? { stage } : {}),
    agents: bindings.map(a => ({ machine_id: "M", session_id: a.id, linked_at: date("T-7d"), ...a })),
  };
  const owned = c.planOnly ? [] : [todo];
  if (c.superseded) {
    todo.lineage = [{ todo_id: "X", started: todo.created_at, superseded_by: "Y" }];
    owned.push({ ...todo, id: "Y", start_error: "", done_by: "auto" });
  }
  const plans: Record<string, TaskPlan> = {};
  if (c.p) {
    const plan = { ...c.p, id: c.p.id || "P1", conversation: "main" };
    plans[plan.id] = plan;
  }
  const traces: Record<string, TaskResult[]> = persisted;
  const partial = !!c.ops?.some(([op]) => op === "partial_refresh");
  if ((c.ops?.length && !partial) || c.historical?.length) {
    // TestSidebarResultMatrix executes these exact operations on the manager's HTTP routes and PostgreSQL.
    expect(traces).toHaveProperty(caseId);
    todo.task_results = traces[caseId];
  } else {
    todo.task_results = (c.r ?? []).map(id => ({ id, text: id, seen: c.ack?.includes(id), legacy: c.legacy === "ambiguous" }));
  }
  const todos = partial ? mergeTodoSnapshot(mergeTodoSnapshot(owned, {}, "M"), { todos: [] }, "M") : owned;
  const facts = { conversation: "main", main: "main", manager: "M", todos, sessions,
    interactions: [], feed: [], plans, cards: c.cards, now: c.now ? Date.parse(c.now) : T };
  const { rows } = sidebarTaskRows(facts);
  const entries = assistantEntries(facts);
  const groups = { needs: entries.needsYou, running: entries.running, done: entries.done };
  const placement = rows.find(r => r.todo.id === "X");
  const visible = Object.entries(groups).flatMap(([group, list]) => list.flatMap(item => {
    if (c.planOnly) return item.kind === "plan" ? [{ group, rule: "R01", reason: undefined }] : [];
    return item.kind === "task" && item.todo.id === "X" ? [{ group, rule: placement?.rule, reason: placement?.reason }] : [];
  }));
  if (!c.planOnly && placement?.group === "hidden") {
    expect(visible).toEqual([]);
    return [{ group: "hidden", rule: placement.rule, reason: placement.reason }];
  }
  return visible;
}

describe("sidebar-task-states-rules.html", () => {
  for (const c of matrix) it(c.id + " " + c.name, () => {
    if (c.id.startsWith("R")) {
      const f: TaskFacts = { l: (c.input.l || "open") as TaskFacts["l"], u: (c.input.u || "none") as TaskFacts["u"],
        q: !!c.input.q, w: !!c.input.w, h: !!c.input.h, n: !!c.input.n };
      expect(classifyTask(f)).toEqual({ rule: c.rule, group: c.group });
      return;
    }
    const input = c.input as unknown as Scenario;
    const parent = input.from ? matrix.find(test => test.id === input.from)!.input as Scenario : undefined;
    for (const stage of input.eachStage ?? [undefined]) {
      const rows = run(c.id, { ...parent, ...input }, stage);
      expect(rows.map(r => [r.group, r.rule])).toEqual([[c.group, c.rule]]);
      if (c.rule === "R08") expect(rows[0].reason).toBe("legacy");
    }
  });
});
