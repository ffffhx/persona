// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { assistantEntries } from "./assistant-entries";
import { clearDoneTasks, doneClearKey, doneSignature, getDoneCleared, resetDoneCleared } from "./done-cleared";
import { sidebarTaskRows } from "./sidebar-task-groups";
import type { Todo } from "./todos";
import type { Session } from "./types";

const NOW = Date.parse("2026-12-01T10:00:00Z");
const AT = "2026-12-01T09:00:00Z";
const makeTodo = (id: string, patch: Partial<Todo> = {}): Todo => ({
  id,
  title: `Task ${id}`,
  origin: "main",
  created_at: AT,
  updated_at: AT,
  ...patch,
});

beforeEach(() => {
  localStorage.clear();
  resetDoneCleared();
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ result_id: "r1", todo: {} }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  })));
});

afterEach(() => {
  resetDoneCleared();
  localStorage.clear();
  vi.unstubAllGlobals();
});

describe("3-state grouping, parked/paused filtering, and Done clear persistence", () => {
  it("keeps active work, blind review (auto_review), pending_review, and rework inside running", () => {
    const workingAgent: Session = {
      machine_id: "m", session_id: "s-work", title: "Worker", cwd: "/w",
      state: "working", status: "working", updated_at: AT,
    };
    const idleAgent: Session = {
      machine_id: "m", session_id: "s-idle", title: "Idle", cwd: "/w",
      state: "idle", status: "idle", updated_at: AT,
    };
    const todos: Todo[] = [
      makeTodo("running-agent", { agents: [{ machine_id: "m", session_id: "s-work", linked_at: AT }] }),
      makeTodo("pending-review", {
        agents: [{ machine_id: "m", session_id: "s-idle", linked_at: AT }],
        supervision: { supervisor: "main", state: "pending_review", pending_since: AT, updated_at: AT },
      }),
      makeTodo("blind-review", {
        agents: [{ machine_id: "m", session_id: "s-idle", linked_at: AT }],
        supervision: {
          supervisor: "main",
          state: "pending_review",
          updated_at: AT,
          auto_review: { id: "ar1", state: "running", started_at: AT },
        },
      }),
      makeTodo("rework-open", {
        supervision: { supervisor: "main", state: "rework", updated_at: AT },
      }),
    ];
    const entries = assistantEntries({
      conversation: "main", main: "main", todos,
      sessions: [workingAgent, idleAgent], interactions: [], plans: {}, feed: [], now: NOW,
    });
    expect(entries.running.map((item) => item.key).sort()).toEqual([
      "task:blind-review",
      "task:pending-review",
      "task:rework-open",
      "task:running-agent",
    ]);
    expect(entries.needsYou).toEqual([]);
    expect(entries.done).toEqual([]);
  });

  it("filters parked, paused, someday-deferred, and goal-paused tasks out of all 3 capsules", () => {
    const pausedGoalSession: Session = {
      machine_id: "m", session_id: "s-paused", title: "Goal paused", cwd: "/w",
      state: "idle", status: "idle", updated_at: AT,
      goal: { objective: "Finish migration", status: "paused" },
    };
    const todos: Todo[] = [
      makeTodo("parked-full", {
        supervision: {
          supervisor: "main",
          state: "parked",
          parked: { reason: "Waiting for vendor", until: "2026-12-03T10:00:00Z", waiting_on: "someone_else", count: 1 },
        },
      }),
      makeTodo("parked-bare", {
        supervision: { supervisor: "main", state: "parked", updated_at: AT },
      }),
      makeTodo("paused-state", {
        supervision: { supervisor: "main", state: "paused" as unknown as "parked", updated_at: AT },
      }),
      makeTodo("someday-future", {
        someday_until: "2026-12-10T00:00:00Z",
        supervision: { supervisor: "main", state: "pending_review", updated_at: AT },
      }),
      makeTodo("someday-nodate", {
        someday_until: "9999-12-31T00:00:00Z",
        check: { verdict: "not_done", at: AT },
      }),
      makeTodo("goal-paused", {
        agents: [{ machine_id: "m", session_id: "s-paused", linked_at: AT }],
        check: { verdict: "waiting", at: AT },
      }),
      // Past someday_until is no longer deferred -> pending_review stays in running.
      makeTodo("someday-elapsed", {
        someday_until: "2026-12-01T09:30:00Z",
        supervision: { supervisor: "main", state: "pending_review", updated_at: AT },
      }),
    ];
    const entries = assistantEntries({
      conversation: "main", main: "main", todos,
      sessions: [pausedGoalSession], interactions: [], plans: {}, feed: [], now: NOW,
    });
    expect(entries.running.map((item) => item.key)).toEqual(["task:someday-elapsed"]);
    expect(entries.needsYou).toEqual([]);
    expect(entries.done).toEqual([]);
  });

  it("persists cleared Done entries across reloads, isolates managers, and resurfaces on a new completion round", () => {
    const doneA = makeTodo("A", { manager: "M1", done_at: AT, done_by: "review", supervision: { supervisor: "main", state: "accepted", updated_at: AT } });
    const doneB = makeTodo("A", { manager: "M2", done_at: AT, done_by: "auto", task_results: [{ id: "r1", text: "Done B" }] });
    const first = assistantEntries({
      conversation: "main", main: "main", todos: [doneA, doneB],
      sessions: [], interactions: [], plans: {}, feed: [], clearedDone: getDoneCleared(), now: NOW,
    });
    expect(first.done).toHaveLength(2);

    // Clear only M1:A
    const rowA = first.done.find((item) => item.kind === "task" && item.todo.manager === "M1")!;
    expect(rowA.kind).toBe("task");
    if (rowA.kind !== "task") throw new Error("expected task");
    clearDoneTasks([{ todo: rowA.todo, signature: rowA.signature }]);

    // Unrelated metadata bump (updated_at / seen_at) does not resurrect M1:A
    const refreshedA = { ...doneA, updated_at: "2026-12-01T10:05:00Z", seen_at: "2026-12-01T10:05:00Z" };
    // Verify persisted in localStorage
    expect(Object.keys(localStorage).some((k) => k.startsWith("persona.done-cleared:"))).toBe(true);
    expect(getDoneCleared()[doneClearKey(doneA)]).toBe(doneSignature(refreshedA));

    const afterClear = assistantEntries({
      conversation: "main", main: "main", todos: [refreshedA, doneB],
      sessions: [], interactions: [], plans: {}, feed: [], clearedDone: getDoneCleared(), now: NOW,
    });
    expect(afterClear.done.map((i) => i.kind === "task" ? `${i.todo.manager}:${i.todo.id}` : "")).toEqual(["M2:A"]);

    // New completion round on M1:A (reopened + newly done) resurfaces it in Done
    const nextDone = {
      ...doneA,
      reopened_at: "2026-12-01T10:10:00Z",
      done_at: "2026-12-01T10:20:00Z",
      supervision: { supervisor: "main", state: "accepted" as const, updated_at: "2026-12-01T10:20:00Z" },
    };
    const { rows } = sidebarTaskRows({
      conversation: "main", main: "main", todos: [nextDone],
      sessions: [], interactions: [], plans: {}, feed: [], clearedDone: getDoneCleared(), now: NOW,
    });
    expect(rows[0].group).toBe("done");
  });
});
