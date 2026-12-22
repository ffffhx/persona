import { describe, expect, it } from "vitest";
import type { TaskDetailRow, TaskSummary } from "../features/tasks/types";
import {
  directionOriginFallback,
  enrichDomainTaskRows,
  isPersonalDomainRow,
  mergeDomainTodoRows,
  moduleFeatureEnabled,
  narrowWaitingFallback,
  personalItemToTodo,
  splitTodoPatchByDomain,
  strictClosedManagerIds,
  taskDetailEnrichmentNeeded,
  taskDetailToTodoRow,
  taskDomainBackboneEnabled,
  taskSummaryToTodo,
} from "./todo-domain-wire";

const summary = (over: Partial<TaskSummary> = {}): TaskSummary =>
  ({
    id: "todo_a",
    manager: "m1",
    title: "Ship it",
    phase: "working",
    updated_at: "2026-12-01T00:00:00Z",
    ...over,
  }) as TaskSummary;

describe("taskDomainBackboneEnabled", () => {
  it("is on only with the contract feature or kernel flag", () => {
    expect(taskDomainBackboneEnabled([], false)).toBe(false);
    expect(taskDomainBackboneEnabled(undefined, undefined)).toBe(false);
    expect(taskDomainBackboneEnabled(["other"], false)).toBe(false);
    expect(taskDomainBackboneEnabled(["tasks_contracts_v1"], false)).toBe(true);
    expect(taskDomainBackboneEnabled([], true)).toBe(true);
  });
});

describe("moduleFeatureEnabled", () => {
  it("matches the exact feature", () => {
    expect(moduleFeatureEnabled(["module.personal-todos"], "module.personal-todos")).toBe(true);
    expect(moduleFeatureEnabled(["module.task-workspace"], "module.personal-todos")).toBe(false);
    expect(moduleFeatureEnabled(undefined, "x")).toBe(false);
  });
});

describe("taskSummaryToTodo", () => {
  it("spreads the overlap and defaults created_at from updated_at", () => {
    const todo = taskSummaryToTodo(summary());
    expect(todo.id).toBe("todo_a");
    expect(todo.title).toBe("Ship it");
    expect(todo.manager).toBe("m1");
    expect(todo.created_at).toBe("2026-12-01T00:00:00Z");
    expect(todo.updated_at).toBe("2026-12-01T00:00:00Z");
    expect(todo.done_at).toBeUndefined();
  });

  it("uses an explicit created_at and folds normal priority to empty", () => {
    const todo = taskSummaryToTodo(summary({ created_at: "2026-11-01T00:00:00Z", priority: "normal" }));
    expect(todo.created_at).toBe("2026-11-01T00:00:00Z");
    expect(todo.priority).toBe("");
  });

  it("derives closed clocks from phase only when the wire omits them", () => {
    const done = taskSummaryToTodo(summary({ phase: "done" }));
    expect(done.done_at).toBe("2026-12-01T00:00:00Z");
    const cancelled = taskSummaryToTodo(summary({ phase: "cancelled" }));
    expect(cancelled.cancelled_at).toBe("2026-12-01T00:00:00Z");
    // Explicit clocks win over the phase-derived fallback.
    const explicit = taskSummaryToTodo(summary({ phase: "done", done_at: "2026-12-02T00:00:00Z" }));
    expect(explicit.done_at).toBe("2026-12-02T00:00:00Z");
  });

  it("throws on a row without an id", () => {
    expect(() => taskSummaryToTodo({} as TaskSummary)).toThrow(/id/);
  });

  it("projects Core phase and sub-reasons into normalized view without losing raw fields", () => {
    const starting = taskSummaryToTodo(summary({ phase: "working", working: { reason: "starting", since: "2026-12-01T00:01:00Z" } }));
    expect(starting.view).toEqual({ phase: "working", section: "working", reason: "starting", since: "2026-12-01T00:01:00Z", rank: 0 });
    expect((starting as unknown as TaskSummary).working?.reason).toBe("starting");

    const running = taskSummaryToTodo(summary({ phase: "working", working: { reason: "running" } }));
    expect(running.view).toEqual({ phase: "working", section: "working", reason: "agent_running", rank: 0 });

    const background = taskSummaryToTodo(summary({ phase: "working", working: { reason: "background", since: "2026-12-01T00:02:00Z" } }));
    expect(background.view).toEqual({ phase: "working", section: "working", reason: "background", since: "2026-12-01T00:02:00Z", rank: 0 });

    const reviewing = taskSummaryToTodo(summary({ phase: "working", working: { reason: "reviewing", since: "2026-12-01T00:03:00Z" } }));
    expect(reviewing.view).toEqual({ phase: "working", section: "working", reason: "persona_working", since: "2026-12-01T00:03:00Z", rank: 0 });
    expect((reviewing as unknown as TaskSummary).working?.reason).toBe("reviewing");

    const waiting = taskSummaryToTodo(summary({ phase: "waiting", wait: { kind: "external", reason: "CI checks" } }));
    expect(waiting.view).toEqual({ phase: "waiting", section: "waiting", reason: "parked", rank: 0 });

    const limit = taskSummaryToTodo(summary({ phase: "waiting", wait: { kind: "usage_limit" } }));
    expect(limit.view).toEqual({ phase: "waiting", section: "waiting", reason: "usage_limit", rank: 0 });

    const retry = taskSummaryToTodo(summary({ phase: "needs_you", needs: { kind: "retry", since: "2026-12-01T00:04:00Z" } }));
    expect(retry.view).toEqual({ phase: "needs_you", section: "needs_you", reason: "failed_start", since: "2026-12-01T00:04:00Z", rank: 0 });

    const question = taskSummaryToTodo(summary({ phase: "needs_you", needs: { kind: "question" } }));
    expect(question.view).toEqual({ phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 });

    const decision = taskSummaryToTodo(summary({ phase: "needs_you", needs: { kind: "decision" } }));
    expect(decision.view).toEqual({ phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 });

    const pendingReview = taskSummaryToTodo(summary({ phase: "pending_review" }));
    expect(pendingReview.view).toEqual({ phase: "needs_you", section: "needs_you", reason: "verify", rank: 0 });

    const queued = taskSummaryToTodo(summary({ phase: "idle", idle: { reason: "queued", since: "2026-12-01T00:05:00Z" } }));
    expect(queued.view).toEqual({ phase: "todo", section: "todo", reason: "queued", since: "2026-12-01T00:05:00Z", rank: 0 });

    const startFailed = taskSummaryToTodo(summary({ phase: "idle", idle: { reason: "start_failed" } }));
    expect(startFailed.view).toEqual({ phase: "todo", section: "todo", reason: "failed_start", rank: 0 });

    const finished = taskSummaryToTodo(summary({ phase: "idle", idle: { reason: "finished" } }));
    expect(finished.view).toEqual({ phase: "ready", section: "just_finished", reason: "finished_seen", rank: 0 });

    const offline = taskSummaryToTodo(summary({ phase: "idle", idle: { reason: "computer_offline" } }));
    expect(offline.view).toEqual({ phase: "todo", section: "todo", reason: "computer_offline", rank: 0 });

    const notStarted = taskSummaryToTodo(summary({ phase: "idle", idle: { reason: "not_started" } }));
    expect(notStarted.view).toEqual({ phase: "todo", section: "todo", reason: "rest", rank: 0 });
  });
});

describe("taskDetailEnrichmentNeeded", () => {
  it("selects needs_you, pending_review and ask_pending rows only", () => {
    expect(taskDetailEnrichmentNeeded({ phase: "needs_you" })).toBe(true);
    expect(taskDetailEnrichmentNeeded({ phase: "pending_review" })).toBe(true);
    expect(taskDetailEnrichmentNeeded({ phase: "working", ask_pending: true })).toBe(true);
    expect(taskDetailEnrichmentNeeded({ phase: "idle" })).toBe(false);
    expect(taskDetailEnrichmentNeeded({ phase: "working" })).toBe(false);
    expect(taskDetailEnrichmentNeeded({ phase: "done" })).toBe(false);
  });
});

describe("taskDetailToTodoRow", () => {
  it("spreads the rich detail and normalizes clocks/priority", () => {
    const detail = {
      id: "todo_d", manager: "m1", title: "Decision", phase: "needs_you",
      created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-02T00:00:00Z",
      notes: "n", origin: "dir-a", agents: [], priority: "normal",
      ask: { verdict: "decide", asked_at: "2026-12-02T00:00:00Z", outcome: "decide" },
      supervision: { supervisor: "dir-a", state: "needs_user" },
    } as unknown as TaskDetailRow;
    const todo = taskDetailToTodoRow(detail);
    expect(todo?.id).toBe("todo_d");
    expect(todo?.priority).toBe("");
    expect(todo?.ask?.outcome).toBe("decide");
    expect(todo?.supervision?.state).toBe("needs_user");
    expect(todo?.origin).toBe("dir-a");
  });

  it("returns undefined for a malformed detail", () => {
    expect(taskDetailToTodoRow(undefined)).toBeUndefined();
    expect(taskDetailToTodoRow({ id: "" } as TaskDetailRow)).toBeUndefined();
  });
});

describe("narrowWaitingFallback", () => {
  it("maps pending_review to the calm user_check state and needs_you to needs_user", () => {
    expect(narrowWaitingFallback({ phase: "pending_review", effective_direction_id: "dir-a" as never }))
      .toEqual({ supervision: { supervisor: "dir-a", state: "user_check" } });
    expect(narrowWaitingFallback({ phase: "needs_you", effective_direction_id: "dir-a" as never }))
      .toEqual({ supervision: { supervisor: "dir-a", state: "needs_user" } });
    expect(narrowWaitingFallback({ phase: "needs_you" }).supervision?.supervisor).toBe("");
  });
});

describe("directionOriginFallback", () => {
  it("stamps the resolved direction onto origin when detail has neither origin nor supervisor", () => {
    expect(directionOriginFallback({ effective_direction_id: "dir-a" as never }, { id: "t" } as never))
      .toEqual({ origin: "dir-a" });
  });

  it("prefers the detail's own effective direction over the summary's", () => {
    expect(directionOriginFallback(
      { effective_direction_id: "summary-dir" as never },
      { id: "t", effective_direction_id: "detail-dir" } as never,
    )).toEqual({ origin: "detail-dir" });
  });

  it("does not override a real origin or supervision supervisor", () => {
    expect(directionOriginFallback(
      { effective_direction_id: "dir-a" as never },
      { id: "t", origin: "main" } as never,
    )).toBeUndefined();
    expect(directionOriginFallback(
      { effective_direction_id: "dir-a" as never },
      { id: "t", supervision: { supervisor: "sup" } } as never,
    )).toBeUndefined();
  });

  it("stays undefined when no direction is known", () => {
    expect(directionOriginFallback({}, { id: "t" } as never)).toBeUndefined();
  });
});

describe("enrichDomainTaskRows", () => {
  const waiting = summary({ id: "w1" as TaskSummary["id"], phase: "needs_you", effective_direction_id: "dir-a" as never });
  const verify = summary({ id: "v1" as TaskSummary["id"], phase: "pending_review" });
  const working = summary({ id: "r1" as TaskSummary["id"], phase: "working" });

  it("folds detail rows over summaries and floors waiting rows without details", () => {
    const details = new Map([["w1", { id: "w1", ask: { outcome: "decide" } } as never]]);
    const rows = enrichDomainTaskRows([waiting, verify, working], details);
    const byId = new Map(rows.map((r) => [r.id, r]));
    expect(byId.get("w1")?.ask).toEqual({ outcome: "decide" });
    // No detail for the verify row: conservative user_check floor keeps it classifiable.
    expect(byId.get("v1")?.supervision).toMatchObject({ state: "user_check" });
    // Ordinary working rows stay narrow with no synthesized supervision.
    expect(byId.get("r1")?.supervision).toBeUndefined();
  });

  it("homes a detail row lacking origin/supervisor via the summary effective direction", () => {
    const details = new Map([["w1", { id: "w1", ask: { outcome: "decide" } } as never]]);
    const rows = enrichDomainTaskRows([waiting], details);
    expect(rows[0].origin).toBe("dir-a");
  });
});

describe("personalItemToTodo", () => {
  it("maps the personal item into the Todo cache shape with human classification", () => {
    const todo = personalItemToTodo(
      {
        id: "todo_p",
        title: "Buy milk",
        notes: "oat",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T01:00:00Z",
        due_date: "2026-12-03",
        priority: "high",
      },
      "m1",
    );
    expect(todo).toMatchObject({
      id: "todo_p",
      title: "Buy milk",
      notes: "oat",
      manager: "m1",
      due_date: "2026-12-03",
      priority: "high",
      item_type: "personal",
      audience: "human",
      done_at: null,
    });
  });

  it("throws without an id", () => {
    expect(() => personalItemToTodo({ id: "", title: "x", created_at: "", updated_at: "" })).toThrow(/id/);
  });
});

describe("mergeDomainTodoRows", () => {
  it("deduplicates by id with Core tasks winning and keeps order", () => {
    const core = [taskSummaryToTodo(summary({ id: "shared" as TaskSummary["id"], title: "core" }))];
    const personal = [
      personalItemToTodo({ id: "shared", title: "personal", created_at: "a", updated_at: "b" }),
      personalItemToTodo({ id: "p2", title: "p2", created_at: "a", updated_at: "b" }),
    ];
    const merged = mergeDomainTodoRows(core, personal);
    expect(merged.map((t) => t.id)).toEqual(["shared", "p2"]);
    expect(merged[0].title).toBe("core");
  });

  it("drops malformed rows", () => {
    expect(mergeDomainTodoRows([{ id: "a" } as never], [{ id: "" } as never])).toEqual([{ id: "a" }]);
  });
});

describe("splitTodoPatchByDomain", () => {
  it("partitions personal schedule scalars out of the Core patch", () => {
    const { core, personal } = splitTodoPatchByDomain({
      title: "x", done: true, due_at: "2026-12-03T10:00:00Z", due_date: "2026-12-03", remind_at: null, priority: "high",
    });
    expect(core).toEqual({ title: "x", done: true, due_at: "2026-12-03T10:00:00Z", priority: "high" });
    expect(personal).toEqual({ due_date: "2026-12-03", remind_at: null });
  });

  it("leaves non-schedule patches entirely on Core", () => {
    const { core, personal } = splitTodoPatchByDomain({ project: "p", part_of: "g" });
    expect(core).toEqual({ project: "p", part_of: "g" });
    expect(personal).toEqual({});
  });
});

describe("isPersonalDomainRow", () => {
  it("recognizes explicit personal classification and human audience", () => {
    expect(isPersonalDomainRow({ item_type: "personal" })).toBe(true);
    expect(isPersonalDomainRow({ audience: "human" })).toBe(true);
    expect(isPersonalDomainRow({ item_type: "task" })).toBe(false);
    expect(isPersonalDomainRow(undefined)).toBe(false);
  });
});

describe("strictClosedManagerIds", () => {
  it("orders the default first, then installed roster managers, row stamps and the local fallback without duplicates", () => {
    const roster = {
      default: "assistant",
      managers: [
        { id: "assistant" },
        { id: "worker-a" },
        { id: "installing", installing: "code" },
      ],
    };
    expect(strictClosedManagerIds(roster, ["worker-a", "row-only", "assistant"], "assistant")).toEqual([
      "assistant", "worker-a", "row-only",
    ]);
  });

  it("falls back to row stamps and the local default before the roster lands", () => {
    expect(strictClosedManagerIds(null, ["m-row"], "assistant")).toEqual(["m-row", "assistant"]);
    expect(strictClosedManagerIds(undefined, [], "assistant")).toEqual(["assistant"]);
  });
});
