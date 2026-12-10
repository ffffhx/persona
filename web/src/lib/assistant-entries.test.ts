import { describe, expect, it } from "vitest";
import { assistantEntries, decisionLaterKey } from "./assistant-entries";
import type { Todo } from "./todos";
import type { Interaction, Session } from "./types";

describe("review dismissal with an interrupted Agent", () => {
  const at = "2026-11-10T08:00:00.123456789Z";
  const todo: Todo = {
    id: "task", title: "Example rollout", origin: "main", created_at: at, updated_at: at,
    agents: [{ machine_id: "box", session_id: "worker", linked_at: at }],
    supervision: { supervisor: "main", state: "needs_user", reviews: [{ at, verdict: "needs_user", note: "Choose the rollout route." }] },
    decision_review: { review_at: at, dismissal_id: "dismiss-demo" },
  };
  const session: Session = { machine_id: "box", session_id: "worker", title: "Example Agent", cwd: "/example", state: "idle", status: "idle", updated_at: at, turn_error: "Synthetic transient error", turn_error_kind: "transient" };
  const input = { conversation: "main", main: "main", todos: [todo], sessions: [session], interactions: [], plans: {}, feed: [],
    cards: [{ id: "task:task", todo_id: todo.id, at, updated_at: at, state: "working" as const }] };

  it("keeps an independent interrupted agent actionable after dismissal", () => {
    expect(assistantEntries(input).needsYou).toHaveLength(1);
  });

  it("keeps the independent interruption when the decision is deferred", () => {
    const deferredTodo = { ...todo, decision_review: { review_at: at } };
    expect(assistantEntries({ ...input, todos: [deferredTodo], deferred: { [decisionLaterKey(deferredTodo)]: true } }).needsYou).toHaveLength(1);
  });

  it("does not hide a new review one nanosecond later", () => {
    const next = "2026-11-10T08:00:00.123456790Z";
    const newer = { ...todo, supervision: { ...todo.supervision!, reviews: [{ at: next, verdict: "needs_user" as const }] } };
    expect(assistantEntries({ ...input, todos: [newer], deferred: { [decisionLaterKey(todo)]: true } }).needsYou.map((r) => r.key)).toEqual(["task:task"]);
  });

  it("keeps a pending Agent question visible with its own home", () => {
    const interaction = { id: "question", machine_id: "box", session_id: "worker", kind: "question", created_at: at } as Interaction;
    const got = assistantEntries({ ...input, interactions: [interaction], deferred: { [decisionLaterKey(todo)]: true } });
    expect(got.needsYou.map((r) => r.key)).toEqual(["task:task"]);
    expect(got.needsYou[0]).toMatchObject({ asks: [interaction] });
  });

  it("keeps Agent input visible even while its interaction has not loaded", () => {
    const got = assistantEntries({ ...input, sessions: [{ ...session, state: "needs_you" }], deferred: { [decisionLaterKey(todo)]: true } });
    expect(got.needsYou.map((r) => r.key)).toEqual(["task:task"]);
  });

  it("keeps an interruption without a review decision visible", () => {
    const interrupted = { ...todo, supervision: undefined, decision_review: undefined };
    expect(assistantEntries({ ...input, todos: [interrupted] }).needsYou.map((r) => r.key)).toEqual(["task:task"]);
  });
});

describe("an Agent several to-dos list", () => {
  const at = "2026-11-10T08:00:00Z";
  const agent = { machine_id: "box", session_id: "tests", linked_at: at };
  const todo = (id: string, patch: Partial<Todo> = {}): Todo => ({ id, title: id, origin: "main", created_at: at, updated_at: at, agents: [agent], ...patch }) as Todo;
  const asking: Session = { machine_id: "box", session_id: "tests", title: "Network tests", cwd: "/w", state: "needs_you", status: "blocked", updated_at: at } as Session;
  const approval = { id: "perm", machine_id: "box", session_id: "tests", kind: "permission", tool_name: "Bash", created_at: at } as Interaction;
  const run = (todos: Todo[], session = asking) => assistantEntries({ conversation: "main", main: "main", todos, sessions: [session], interactions: [approval], plans: {}, feed: [], now: Date.parse(at) });
  const withAsks = (got: ReturnType<typeof assistantEntries>) => got.needsYou.filter((i) => (i.kind === "task" || i.kind === "agent") && i.asks.length).map((i) => i.key);

  it("asks under the to-do the hub ties its session to; the others stay out of the status bars", () => {
    const got = run([todo("cache"), todo("release"), todo("tests")], { ...asking, todo: { id: "release", title: "release" } });
    expect(withAsks(got)).toEqual(["task:release"]);
    expect(got.needsYou.map((i) => i.key)).toEqual(["task:release"]);
    expect(got.running).toEqual([]);
    expect(got.done).toEqual([]);
  });

  it("asks under the first to-do that lists it when the hub ties it to none of them", () => {
    const got = run([todo("cache"), todo("tests")]);
    expect(withAsks(got)).toEqual(["task:cache"]);
    expect(got.running).toEqual([]);
    expect(got.done).toEqual([]);
  });

  it("keeps another to-do's own decision in Needs you, without the Agent's card", () => {
    const decide = todo("tests", { ask: { asked_at: at, outcome: "decide", verdict: "needs_user", question: "Which framework?" } });
    const got = run([todo("release"), decide], { ...asking, todo: { id: "release", title: "release" } });
    expect(got.needsYou.map((i) => i.key).sort()).toEqual(["task:release", "task:tests"]);
    expect(got.needsYou.find((i) => i.key === "task:tests")).toMatchObject({ asks: [] });
  });
});


it("keeps the same task and session IDs in two manager domains separate", () => {
  const at = "2026-11-28T08:00:00Z";
  const base = { id: "X", title: "X", origin: "main", created_at: at, updated_at: at,
    agents: [{ machine_id: "box", session_id: "worker", linked_at: at }] };
  const sessions = ["one", "two"].map(manager => ({manager, machine_id: "box", session_id: "worker",
    state: manager === "one" ? "working" : "idle", title: "", cwd: "", status: "idle" }) as Session);
  const entries = assistantEntries({ manager: "one", conversation: "main", main: "main",
    todos: [{...base, manager: "one"}, {...base, manager: "two"}], sessions, interactions: [], feed: [], plans: {} });
  expect(entries.running.map(r => r.key)).toEqual([JSON.stringify(["one","X"])]);
  expect(entries.needsYou).toEqual([]);
  expect(entries.done).toEqual([]);
});

describe("done ordering", () => {
  const mk = (id: string, patch: Partial<Todo> = {}): Todo => ({
    id,
    title: `Task ${id}`,
    origin: "main",
    created_at: "2026-12-08T08:00:00Z",
    updated_at: "2026-12-08T08:00:00Z",
    done_by: "auto",
    ...patch,
  });

  it("orders completed tasks newest completion first, preferring doneAt over created_at and falling back to updated_at", () => {
    const todos: Todo[] = [
      // Oldest completed (12-08), even if later touched via updated_at
      mk("oldest-done", {
        created_at: "2026-12-08T09:00:00Z",
        done_at: "2026-12-08T10:00:00Z",
        updated_at: "2026-12-10T01:00:00Z",
      }),
      // Created early (12-08) but finished most recently (12-10 11:45+08:00 = 03:45Z)
      mk("early-created-latest-done", {
        created_at: "2026-12-08T07:00:00Z",
        done_at: "2026-12-10T11:45:00+08:00",
        updated_at: "2026-12-10T11:45:00+08:00",
      }),
      // Created today (12-10) and finished earlier today (02:00Z)
      mk("created-today-earlier-done", {
        created_at: "2026-12-10T01:00:00Z",
        done_at: "2026-12-10T02:00:00Z",
        updated_at: "2026-12-10T02:00:00Z",
      }),
      // Unread task_results without done_at -> falls back to updated_at (03:00Z)
      mk("unread-result-fallback", {
        done_by: undefined,
        created_at: "2026-12-09T01:00:00Z",
        updated_at: "2026-12-10T03:00:00Z",
        task_results: [{ id: "r1", text: "Finished output" }],
      }),
      // Middle done via supervision review at 12-09 12:00Z
      mk("middle-review-done", {
        created_at: "2026-12-09T08:00:00Z",
        done_at: "2026-12-09T11:00:00Z",
        updated_at: "2026-12-09T12:00:00Z",
        supervision: { supervisor: "main", state: "accepted", updated_at: "2026-12-09T12:00:00Z", reviews: [{ at: "2026-12-09T12:00:00Z", verdict: "accepted" }] },
      }),
    ];
    const entries = assistantEntries({
      conversation: "main",
      main: "main",
      todos,
      sessions: [],
      interactions: [],
      plans: {},
      feed: [],
      now: Date.parse("2026-12-10T04:00:00Z"),
    });
    expect(entries.done.map((r) => r.key)).toEqual([
      "task:early-created-latest-done",
      "task:unread-result-fallback",
      "task:created-today-earlier-done",
      "task:middle-review-done",
      "task:oldest-done",
    ]);
  });
});
