// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { getFeedState, loadFeed, type FeedItem, type TaskPlan } from "../../lib/feed";
import { resetDoneCleared } from "../../lib/done-cleared";
import { setAgentOpenMode } from "../../lib/agent-open";
import { closePanel, getPanel } from "../../lib/panel";
import { loadPages } from "../../lib/lazy-page";
import { getState, putTodo, refresh, refreshTodos, reset, upsertSession } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { stateName } from "../../lib/state-labels";
import { usageLimitLabel } from "../../lib/usage-limit";
import type { Interaction, Session } from "../../lib/types";
import { AssistantActionBar, DOCK_CAPSULE, FeedLineView, TaskDock } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);
const at = "2026-11-10T08:00:00Z";
// "Now" for every case: an hour after the fixtures, not the real clock, by which they would be long shelved
// (SHELVE_AFTER_MS, lib/todo-triage.ts) and the trays would leave them out (#5531). Only Date is faked: timers stay real.
const now = new Date("2026-11-10T09:00:00Z");
const conversation = "tray-demo";
const plan: TaskPlan = { id: "tray-plan", conversation, state: "started", created_at: at, tasks: [{ title: "Demo task", prompt: "Demo checks", cwd: "/demo", machine: "demo", todo_id: "tray-task" }] };
let todo: Todo;
let host: HTMLDivElement;
let root: Root;
let writes: string[];
/** More tasks, agents and cards a test adds to what the hub answers; `mainChat`: the main conversation's id. */
let moreTodos: Todo[];
let moreSessions: Session[];
let moreInteractions: Interaction[];
let mainChat: string | undefined;
const feed: FeedItem[] = [
  { id: "tray-plan-event", conversation, at, kind: "plan", ref: plan.id },
  { id: "tray-task-event", conversation, at, kind: "task", ref: "tray-task" },
  { id: "tray-review-event", conversation, at, kind: "review", ref: "tray-task", body: { verdict: "accepted" } },
  { id: "tray-receipt", conversation, at, kind: "receipt", ref: "tray-task", body: { state: "done", summary: "Demo result" } },
];

beforeEach(async () => {
  localStorage.clear();
  resetDoneCleared();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(now);
  writes = [];
  moreTodos = [];
  moreSessions = [];
  moreInteractions = [];
  mainChat = undefined;
  todo = { id: "tray-task", title: "Demo task", origin: conversation, plan_id: plan.id, created_at: at, updated_at: at, pr_url: "https://github.com/example/demo/pull/42", agents: [{ machine_id: "demo", session_id: "worker", linked_at: at }], supervision: { supervisor: conversation, progress: { kind: "progress", step: 2, steps: 5, text: "Run the checks", at } } };
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const path = String(url);
    if (init?.method && init.method !== "GET") writes.push(path);
    const body = path.includes("/push/ln-mode") ? { enabled: false } : path.includes("/feed") ? { items: feed, plans: { [plan.id]: plan }, task_cards: [{ id: `plan:${plan.id}:0`, plan_id: plan.id, index: 0, todo_id: todo.id, at, updated_at: at, state: "accepted" }] } : path.includes("/todos") ? { todos: [todo, ...moreTodos] } : path.includes("/sessions") ? { sessions: [{ machine_id: "demo", session_id: "worker", title: "Demo agent", state: "working", status: "working", updated_at: at }, ...moreSessions] } : path.includes("/interactions") ? { interactions: moreInteractions } : /\/assistant(\?|$)/.test(path) && mainChat ? { machine_id: "demo", main: mainChat, conversations: [] } : {};
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  }));
  await act(async () => {
    await refresh();
    await loadFeed(conversation);
    await refreshTodos();
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<StrictMode><AssistantActionBar conversation={conversation} />{feed.map((item) => <FeedLineView key={item.id} item={item} simplified />)}</StrictMode>));
});
afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  setAgentOpenMode("panel");
  closePanel();
  reset();
  resetDoneCleared();
  localStorage.clear();
  delete getFeedState().plans[plan.id];
  delete getFeedState().feeds[conversation];
  delete getFeedState().taskCards[conversation];
  vi.unstubAllGlobals();
});
const settleHeldPushRead = async () => {
  await act(async () => {
    vi.advanceTimersByTime(0);
    await Promise.resolve();
    await Promise.resolve();
  });
  const fetchMock = vi.mocked(fetch);
  expect(fetchMock.mock.calls.some(([url]) => String(url).includes("/push/ln-mode"))).toBe(true);
};

const entries = () => [...host.querySelectorAll<HTMLButtonElement>("[data-assistant-actionbar] [data-tray-entry]")];
const entry = (key: string) => host.querySelector<HTMLButtonElement>(`[data-assistant-actionbar] [data-tray-entry="${key}"]`)!;

/** Opens the Needs you rows the tray folds to a line (#5569); a row with its key opens that one. */
const openRows = (key?: string) => act(async () => host.querySelectorAll<HTMLButtonElement>(`button[data-needs-row${key ? `="${key}"` : ""}][aria-expanded="false"]`).forEach((b) => b.click()));

const label = { running: t("assistant-tasks.tray_running"), needs: t("assistant-tasks.tray_needs_you"), done: t("sidebar-task-results.done") };
// where a click went as a page (set to Full page, #5096); the side panel, the default, says so itself (getPanel)
const opened = () => location.pathname + location.search;
const trays = () => host.querySelector("[data-assistant-actionbar]")!.textContent;

describe("Assistant 3-state status capsules (In progress / Needs you / Done)", () => {
  it("filters parked tasks out of the 3 status capsules while keeping active PRs in In progress and both on All", async () => {
    const pr = "https://github.com/example/demo/pull/52";
    const checked_at = new Date(now.getTime() - 60_000).toISOString();
    const facts = { url: pr, state: "open" as const, draft: false, review: "required" as const, checks: "success" as const, conflicts: false, checked_at };
    const held: Todo = {
      id: "supplier-wait", title: "Example supplier reply", origin: conversation, created_at: at, updated_at: at,
      supervision: { supervisor: conversation, state: "parked", parked: { reason: "The supplier has been asked", until: "2026-11-09T09:00:00Z", waiting_on: "someone_else", count: 1 } },
    };
    const merging: Todo = { id: "merge-wait", title: "Example schedule review", origin: conversation, created_at: at, updated_at: at, pr_url: pr, pr_status: facts, other_prs: [{ ...facts, url: "https://github.com/example/demo/pull/51" }] };
    moreTodos = [held, merging];
    await act(async () => refreshTodos());
    expect(entries().map((button) => button.getAttribute("data-tray-entry"))).toEqual(["running", "needs", "done"]);
    expect(entry("unread")).toBeNull();
    expect(entry("followUp")).toBeNull();
    expect(entry("running").textContent).toBe(`${label.running}2`);
    const reveal = vi.fn();
    entry("running").scrollIntoView = reveal;
    act(() => entry("running").click());
    expect(reveal).toHaveBeenCalledWith({ block: "nearest", inline: "nearest" });
    // Explicitly parked supplier-wait is filtered out of the status capsules; active PR merge-wait remains in running.
    expect(host.querySelector('[data-parked-task-row="supplier-wait"]')).toBeNull();
    expect(host.querySelectorAll("[data-task-slot]")).toHaveLength(1);
    expect(host.querySelectorAll("[data-pr-waiting-row]")).toHaveLength(1);
    expect([...host.querySelectorAll<HTMLAnchorElement>("[data-pr-waiting-row] a")].map((a) => a.href)).toEqual([pr, "https://github.com/example/demo/pull/51"]);
    const all = [...host.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === t("assistant-tasks.all"))!;
    await act(async () => {
      all.click();
      await loadPages(); // TaskEntries registers its nested board when its own chunk loads.
    });
    const board = document.querySelector('[data-testid="task-board"]');
    expect(board).not.toBeNull();
    const section = [...board!.querySelectorAll("section")].find((row) => row.getAttribute("aria-label") === t("todos.section_parked"));
    expect(section).toBeDefined();
    expect(section!.textContent).toContain(held.title);
    expect(section!.textContent).toContain(merging.title);
    expect(section!.querySelectorAll("button")).toHaveLength(4); // Each task's open and existing remove actions.
    expect(section!.querySelector(".text-green")).toBeNull();
  });

  it("keeps an explicitly parked task hidden even if its agent is working, and restores it once unparked", () => {
    const held: Todo = {
      ...todo, agents: [{ machine_id: "demo", session_id: "idle-worker", linked_at: at }],
      supervision: { supervisor: conversation, state: "parked", parked: { reason: "Awaiting the supplier", until: at, waiting_on: "someone_else", count: 1 } },
    };
    act(() => {
      putTodo(held);
      upsertSession({ machine_id: "demo", session_id: "idle-worker", title: "Example worker", cwd: "/demo", status: "working", state: "working", updated_at: at });
    });
    expect(entry("running").textContent).toBe(label.running);
    expect(entry("needs").textContent).toBe(label.needs);
    expect(entry("done").textContent).toBe(label.done);
    // Unparking the task brings live work back into In progress.
    act(() => putTodo({ ...held, supervision: { supervisor: conversation, state: "rework" } }));
    expect(entry("running").textContent).toBe(`${label.running}1`);
  });

  it("keeps an active waiting PR in In progress with its link and blockers", () => {
    const pr = "https://github.com/example/demo/pull/42";
    act(() => putTodo({ ...todo, agents: [], pr_url: pr, delivery: { state: "pr" }, pr_status: { url: pr, state: "open", draft: false, review: "changes_requested", checks: "pending", conflicts: true, checked_at: new Date(now.getTime() - 60_000).toISOString() } }));
    expect(entry("running").textContent).toBe(`${label.running}1`);
    act(() => entry("running").click());
    const row = host.querySelector<HTMLElement>("[data-pr-waiting-row='tray-task']")!;
    expect(row.textContent).toContain("Demo task");
    expect(row.querySelector("a")?.getAttribute("href")).toBe(pr);
    expect(row.textContent).toContain(t("assistant-tasks.pr_blocker_changes_requested"));
    expect(row.textContent).toContain(t("assistant-tasks.pr_blocker_checks_pending"));
    expect(row.textContent).toContain(t("assistant-tasks.pr_blocker_conflicts"));
    expect(row.querySelector("a")?.classList).toContain("break-all");
    act(() => row.querySelector<HTMLButtonElement>("[data-pr-task-link]")!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "tray-task" });
  });

  it("keeps a task whose last PR merged in In progress while an earlier PR of it is open, each PR with its own blockers", () => {
    const merged = "https://github.com/example/demo/pull/43", open = "https://github.com/example/demo/pull/42";
    const checked = new Date(now.getTime() - 60_000).toISOString();
    act(() => putTodo({ ...todo, agents: [], pr_url: merged,
      pr_status: { url: merged, state: "merged", draft: false, review: "approved", checks: "success", conflicts: false, checked_at: checked },
      other_prs: [{ url: open, state: "open", draft: false, review: "required", checks: "success", conflicts: false, checked_at: checked }] }));
    expect(entry("running").textContent).toBe(`${label.running}1`);
    act(() => entry("running").click());
    const row = host.querySelector<HTMLElement>("[data-pr-waiting-row='tray-task']")!;
    expect([...row.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([open]);
    expect(row.textContent).toContain(t("assistant-tasks.pr_blocker_review_required"));
  });

  it("uses the Working mark and live subtitle for background work, with a clock only after all work ends", () => {
    act(() => entry("running").click());
    const row = host.querySelector("[data-task-slot]")!;
    const session: Session = { machine_id: "demo", session_id: "worker", title: "Demo agent", cwd: "/demo", status: "working", state: "working", updated_at: at,
      waiting: true, background_working: true, background_count: 2, background_tasks_count: 2 };
    act(() => upsertSession(session));
    expect(host.querySelector("[data-task-slot]")).toBe(row);
    expect(row.querySelector('[data-task-mark="working"]')).not.toBeNull();
    expect(row.querySelector('[data-task-mark="waiting"]')).toBeNull();
    expect(row.textContent).toContain(t("assistant-tasks.background_tasks_running", { count: 2 }));
    const workflow = { task_id: "wf", status: "running", running: true, phase: "Adversarial review", agents_done: 5, agents_started: 6 };
    act(() => upsertSession({ ...session, background_tasks_count: 0, background_count: 1, running_workflows: 1, workflow_progress: workflow }));
    expect(row.textContent).toContain("Adversarial review · 5/6+");
    expect(row.querySelector('[data-task-mark="working"]')).not.toBeNull();
    act(() => upsertSession({ ...session, background_tasks_count: 0, background_count: 0, running_subagents: 3 }));
    expect(row.textContent).toContain(t("assistant-tasks.subagents_count_running", { count: 3 }));
    expect(row.textContent).not.toContain("Adversarial review");
    act(() => upsertSession({ ...session, state: "idle", status: "idle", background_working: false, background_count: 0,
      background_tasks_count: 0, work: { phase: "blocked", on: "external", wait: "Wait for deployment", line: "Wait for deployment" } }));
    const waiting = host.querySelector("[data-task-slot]")!;
    expect(waiting.querySelector('[data-task-mark="waiting"]')).not.toBeNull();
    expect(waiting.querySelector('[data-task-mark="working"]')).toBeNull();
    expect(waiting.textContent).toContain("Wait for deployment");
    expect(waiting.textContent).not.toContain(t("assistant-tasks.background_tasks_running", { count: 2 }));
    expect(writes).toEqual([]);
  });

  it("puts a row's status in its own column, with › where it opens and the reset time under a usage limit (#5569)", () => {
    act(() => entry("running").click());
    const row = () => host.querySelector("[data-task-slot]")!;
    const status = () => row().querySelector<HTMLElement>("[data-task-status]")!;
    expect(status().textContent).toBe(t("lib-state-labels.working"));
    expect(row().querySelector(".font-semibold")!.textContent).toBe("Demo task"); // the title no longer carries the word
    const limited: Session = { machine_id: "demo", session_id: "worker", title: "Demo agent", cwd: "/demo", status: "idle", state: "idle", updated_at: at,
      turn_error: "You've hit your usage limit.", turn_error_kind: "usage_limit", turn_error_resets_at: new Date(now.getTime() + 3 * 3_600_000).toISOString() };
    act(() => upsertSession(limited));
    expect(status().dataset.taskStatus).toBe("usage_limit");
    expect(status().className).toContain("text-orange");
    expect(row().textContent).toContain(usageLimitLabel(limited, now.getTime())!);
    act(() => upsertSession({ ...limited, turn_error: undefined, turn_error_kind: undefined, turn_error_resets_at: undefined, state: "working", status: "working" }));
    expect(status().className).toContain("text-ink-2");
  });

  it("keeps a freshly dispatched task in In progress until execution is confirmed", async () => {
    todo.agents = [];
    await act(async () => {
      await refreshTodos();
    });
    act(() => entry("running").click());
    expect(host.querySelector("[data-task-status]")!.textContent).toBe(stateName("not_started"));
    expect(host.querySelector("[data-task-slot] .status-mark")!.getAttribute("data-state")).toBe("offline");
  });

  /** The In progress row titled title, and the dock's pill titles. */
  const trayRow = (title: string) => [...host.querySelectorAll<HTMLElement>("[data-task-slot]")].find((row) => row.querySelector(".font-semibold")?.textContent === title);
  const dockTitles = () => {
    const dockHost = document.createElement("div");
    document.body.append(dockHost);
    const dockRoot = createRoot(dockHost);
    act(() => dockRoot.render(<TaskDock conversation={conversation} />));
    const titles = [...dockHost.querySelectorAll("button .truncate")].map((el) => el.textContent);
    act(() => dockRoot.unmount());
    dockHost.remove();
    return titles;
  };

  it("keeps a plain undispatched to-do out of the 3 status capsules (#7552)", async () => {
    moreTodos = [{ id: "own-todo", title: "Decide the release", origin: conversation, created_at: at, updated_at: at, agents: [] }];
    await act(async () => {
      await refreshTodos();
    });
    act(() => entry("running").click());
    expect(trayRow("Decide the release")).toBeUndefined();
    expect(dockTitles()).not.toContain("Decide the release");
  });

  it("moves a reused to-do whose plan start failed into Needs you (#7552)", async () => {
    const reuse: TaskPlan = { id: "reuse-plan", conversation, state: "started", created_at: at, tasks: [{ title: "Reused", prompt: "Go on", cwd: "/demo", machine: "demo", todo_id: "reused-todo" }] };
    getFeedState().plans[reuse.id] = reuse;
    moreTodos = [{ id: "reused-todo", title: "Carry on the work", origin: conversation, created_at: at, updated_at: at, agents: [] }];
    await act(async () => {
      await refreshTodos();
    });
    expect(dockTitles()).toContain("Carry on the work");
    // the hub ends a failed start with done_at and start_error (#1077): the owner's to retry, in Needs you
    moreTodos = [{ ...moreTodos[0], done_at: at, start_error: "the computer is offline" }];
    await act(async () => {
      await refreshTodos();
    });
    act(() => entry("needs").click());
    expect(host.querySelector('[data-needs-row="task:reused-todo"]')?.textContent).toContain("Carry on the work");
    delete getFeedState().plans[reuse.id];
  });

  it("offers a failed start's other launcher first in Needs you, with its code's short line, where the hub takes it (#10365)", async () => {
    const reuse: TaskPlan = { id: "launcher-plan", conversation, state: "started", created_at: at, tasks: [{ title: "Reused", prompt: "Go on", cwd: "/demo", machine: "demo",
      todo_id: "launcher-todo", error: "terminal", error_code: "launcher_missing", error_args: { where: "terminal", launcher: "work" }, retry_with: ["claude"] }] };
    getFeedState().plans[reuse.id] = reuse;
    const features = getState().features;
    getState().features = [...features, "task_retry_launcher"];
    moreTodos = [{ id: "launcher-todo", title: "Carry on the work", origin: conversation, created_at: at, updated_at: at, agents: [], done_at: at,
      start_error: "Demo's terminal can't run the launcher's program; start agents where it can, or pick another launcher." }];
    try {
      await act(async () => {
        await refreshTodos();
      });
      // the failed start's row comes with the tray's first one (TaskDecision's chunk), not with the first screen
      await act(async () => { entry("needs").click(); await import("./TaskDecision"); });
      const row = host.querySelector<HTMLElement>("[data-failed-task=launcher-todo]")!;
      expect(row.textContent).toContain(t("lib-start-retry.start_code_launcher_terminal", { launcher: "work" }));
      const buttons = [...row.querySelectorAll("button")].map((b) => b.textContent);
      expect(buttons.slice(1)).toEqual([t("assistant-task-actions.use_launcher_instead", { launcher: "claude" }), t("assistant-tasks.retry"), t("assistant-tasks.remove")]);
      await act(async () => row.querySelector<HTMLButtonElement>("[data-retry-launcher=claude]")!.click());
      expect(writes).toContain("/api/v1/todos/launcher-todo/retry");
    } finally {
      getState().features = features;
      delete getFeedState().plans[reuse.id];
    }
  });

  it("keeps a plain manual to-do out of the 3 status capsules (#7552)", async () => {
    mainChat = conversation;
    moreTodos = [{ id: "owner-todo", title: "Book the dentist", created_at: at, updated_at: at, agents: [] }];
    await act(async () => {
      await refresh();
      await refreshTodos();
    });
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, label.needs, label.done]);
    act(() => entry("running").click());
    expect(trayRow("Book the dentist")).toBeUndefined();
  });

  it("keeps the three capsules in order, collapses by default and replaces conversation cards with the dispatch's hand-off card", () => {
    expect(entries().map((button) => button.getAttribute("data-tray-entry"))).toEqual(["running", "needs", "done"]);
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, label.needs, label.done]);
    expect(host.querySelector("section")).toBeNull();
    // the plan's one Agent; the task line of a planned task adds none; its receipt and review are no cards (#8237)
    expect(host.querySelectorAll("[data-handoff-cards]")).toHaveLength(1);
    expect(host.querySelectorAll("[data-handoff-card]")).toHaveLength(1);
    expect(host.querySelectorAll("[data-receipt]")).toHaveLength(0);
    expect(host.textContent).not.toContain("Demo result");
    act(() => entry("running").click());
    expect(entry("running").getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelectorAll("[data-task-slot]")).toHaveLength(1);
    expect(host.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow")).toBe("2");
    expect(host.textContent).toContain("PR #42");
    // the task's agent is in its row, not a row of its own
    expect(host.querySelector("[data-running-agent]")).toBeNull();
    expect(trays()).not.toContain("Demo agent");
  });

  it("draws the dispatched Agent as a hand-off card that opens it in the side panel, or its page set to Full page, not the In progress tray (#3700, #5096, #5424)", () => {
    const card = host.querySelector<HTMLButtonElement>('[data-handoff-card="demo/worker"]')!;
    expect(card.tagName).toBe("BUTTON");
    // the Agent's own title, New (the plan started it), and its state
    expect(card.textContent).toContain("Demo agent");
    expect(card.querySelector('[data-handoff-wake="created"]')?.textContent).toBe(t("assistant-tasks.handoff_wake_created"));
    expect(card.querySelector('[data-handoff-state="working"]')).not.toBeNull();
    act(() => card.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "demo", sid: "worker" });
    expect(opened()).toBe("/");
    act(() => closePanel());
    setAgentOpenMode("page");
    act(() => card.click());
    expect(opened()).toBe("/s/demo/worker");
    expect(getPanel()).toBeNull();
    expect(host.querySelector("section")).toBeNull();
    expect(entry("running").getAttribute("aria-expanded")).toBe("false");
  });

  it("draws a card for each Agent of several dispatched tasks, and the one that did not start says why", async () => {
    moreTodos = [{ id: "second-task", title: "Second task", origin: conversation, created_at: at, updated_at: at, agents: [{ machine_id: "demo", session_id: "second", linked_at: at }, { machine_id: "demo", session_id: "third", linked_at: at }] }];
    moreSessions = [
      { machine_id: "demo", session_id: "second", title: "Second agent", cwd: "/demo", state: "needs_you", status: "blocked", updated_at: at } as Session,
      { machine_id: "demo", session_id: "third", title: "", cwd: "/demo", state: "idle", status: "idle", updated_at: at } as Session,
    ];
    await act(async () => {
      await refresh();
      await refreshTodos();
      for (const x of moreSessions) upsertSession(x);
    });
    const many: TaskPlan = { id: "tray-plan-many", conversation, state: "started", created_at: at, tasks: [
      { title: "First task", prompt: "a", cwd: "/demo", machine: "demo", todo_id: "tray-task" },
      { title: "Second task", prompt: "b", cwd: "/demo", machine: "demo", todo_id: "second-task" },
      { title: "Failed task", prompt: "c", cwd: "/demo", machine: "demo", error: "machine offline" },
    ] };
    getFeedState().plans[many.id] = many;
    try {
      act(() => root.render(<StrictMode><AssistantActionBar conversation={conversation} /><FeedLineView item={{ id: "many-event", conversation, at, kind: "plan", ref: many.id }} simplified /></StrictMode>));
      // one card per Agent in plan order, no heading over them (cindy stacks cards)
      const group = host.querySelector("[data-handoff-cards]")!;
      expect(group.getAttribute("data-handoff-cards")).toBe("4");
      const cards = [...group.querySelectorAll<HTMLElement>("[data-handoff-card]")];
      expect(cards.map((el) => [el.tagName, el.getAttribute("data-handoff-card")])).toEqual([["BUTTON", "demo/worker"], ["BUTTON", "demo/second"], ["BUTTON", "demo/third"], ["DIV", "tray-plan-many/2"]]);
      // an Agent that needs you says so on its card; one without a title of its own takes its task's
      expect(cards[1]!.querySelector('[data-handoff-state="needs_you"]')).not.toBeNull();
      expect(cards[1]!.textContent).toContain("Second agent");
      expect(cards[2]!.textContent).toContain("Second task");
      expect(cards[3]!.textContent).toContain("Failed task");
      // in plain words (#8237): the raw "machine offline" is the task's details'
      expect(cards[3]!.textContent).toContain(t("assistant-tasks.start_failed", { error: t("assistant-tasks.start_cause_offline") }));
      expect(cards[3]!.textContent).not.toContain("machine offline");
      act(() => cards[1]!.click());
      expect(getPanel()).toEqual({ kind: "agent", mid: "demo", sid: "second" });
      act(() => cards[0]!.click());
      expect(getPanel()).toEqual({ kind: "agent", mid: "demo", sid: "worker" });
      expect(host.querySelector("section")).toBeNull();
    } finally {
      delete getFeedState().plans[many.id];
    }
  });

  it("excludes parked, paused, and someday-deferred tasks from all 3 status capsules", async () => {
    const stale = "2026-11-05T08:00:00Z";
    moreSessions = [{ machine_id: "demo", session_id: "parked-worker", title: "Parked agent", cwd: "/demo", state: "idle", status: "idle", updated_at: stale } as Session];
    moreTodos = [
      {
        ...todo, id: "tray-parked", title: "Parked task", pr_url: undefined, plan_id: undefined, created_at: stale, updated_at: stale,
        agents: [{ machine_id: "demo", session_id: "parked-worker", linked_at: stale }],
        supervision: { supervisor: conversation, state: "parked", updated_at: stale, reviews: [], parked: { reason: "Waiting on another team", until: "2026-11-14T09:00:00Z", waiting_on: "someone_else", count: 1 } },
      },
      {
        ...todo, id: "tray-someday", title: "Deferred until tomorrow", pr_url: undefined, plan_id: undefined, agents: [],
        someday_until: "2026-11-12T09:00:00Z",
        supervision: { supervisor: conversation, state: "pending_review", updated_at: at, reviews: [] },
      },
    ];
    await act(async () => { await refresh(); await refreshTodos(); });
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, label.needs, label.done]);
    act(() => entry("running").click());
    expect(host.querySelectorAll("[data-task-slot]")).toHaveLength(1);
    expect(host.textContent).not.toContain("Parked task");
    expect(host.textContent).not.toContain("Deferred until tomorrow");
    expect(host.textContent).not.toContain("Waiting on another team");
  });

  it("says only the Agent's own state in the status column, with the to-do's state as its own chip (#6492)", async () => {
    moreTodos = [{
      ...todo, id: "tray-rework-stopped", title: "Needs rework, Agent gone", pr_url: undefined, plan_id: undefined,
      agents: [{ machine_id: "demo", session_id: "gone-worker", linked_at: at }],
      supervision: { supervisor: conversation, state: "rework", updated_at: at, reviews: [] },
    }, {
      ...todo, id: "tray-merge", title: "PR waiting to merge", plan_id: undefined, stage: "merge", delivery: { state: "pr", at },
      agents: [{ machine_id: "demo", session_id: "quiet-worker", linked_at: at }], supervision: undefined,
    }];
    await act(async () => {
      await refreshTodos();
      upsertSession({ machine_id: "demo", session_id: "gone-worker", title: "Gone agent", cwd: "/demo", state: "offline", status: "offline", updated_at: at });
      upsertSession({ machine_id: "demo", session_id: "quiet-worker", title: "Quiet agent", cwd: "/demo", state: "idle", status: "idle", updated_at: at });
    });
    act(() => entry("running").click());
    const row = (title: string) => [...host.querySelectorAll("[data-task-slot]")].find((r) => r.querySelector(".font-semibold")?.textContent === title)!;
    const rework = row("Needs rework, Agent gone");
    expect(rework.querySelector("[data-task-status]")!.textContent).toBe(t("assistant-tasks.agent_stopped"));
    expect(rework.querySelector("[data-task-status]")!.getAttribute("data-task-status")).toBe("stopped");
    expect(rework.querySelector("[data-task-todo-state]")!.textContent).toBe(t("assistant-tasks.todo_chip", { state: t("assistant-tasks.review_rework", { round: 1 }) }));
    // one mark set for Agent states: the stopped Agent's hollow ring, as the sidebar draws it
    expect(rework.querySelector('[data-task-mark="stopped"] [data-state="offline"]')).not.toBeNull();
    const merge = row("PR waiting to merge");
    expect(merge.querySelector("[data-task-status]")!.textContent).toBe(t("assistant-tasks.agent_idle"));
    expect(merge.querySelector("[data-task-todo-state]")!.textContent).toBe(t("assistant-tasks.todo_chip", { state: t("assistant-tasks.todo_waiting_merge") }));
    // a to-do with nothing to add beyond its Agent has no chip
    expect(row("Demo task").querySelector("[data-task-todo-state]")).toBeNull();
    expect(row("Demo task").querySelector("[data-task-status]")!.textContent).toBe(t("lib-state-labels.working"));
  });

  it.each(["pending_review", "rework"] as const)("keeps a stale %s chip off a working Agent's rendered row (#6492)", (state) => {
    act(() => putTodo({ ...todo, supervision: { supervisor: conversation, state, reviews: [], round: 2 } }));
    expect(entry("review")).toBeNull();
    act(() => entry("running").click());
    const row = host.querySelector("[data-task-slot]")!;
    expect(row.querySelector("[data-task-status]")!.textContent).toBe(t("lib-state-labels.working"));
    expect(row.querySelector('[data-task-mark="working"] [data-state="working"]')).not.toBeNull();
    expect(row.querySelector("[data-task-todo-state]")).toBeNull();
  });

  it("updates the same row while it runs, opens the task, and moves it under Just finished once it is accepted", () => {
    act(() => entry("running").click());
    const row = host.querySelector("[data-task-slot]");
    act(() => putTodo({ ...todo, supervision: { ...todo.supervision!, progress: { kind: "blocked", step: 3, steps: 5, text: "Waiting for a decision" } } }));
    expect(host.querySelector("[data-task-slot]")).toBe(row);
    expect(row?.textContent).toContain("Waiting for a decision");
    // the hub's paraphrase in the user's language replaces the agent's words in the row (#3181)
    act(() => putTodo({ ...todo, supervision: { ...todo.supervision!, progress: { kind: "blocked", step: 3, steps: 5, text: "Waiting for a decision", line: "Needs a call on the rollout" } } }));
    expect(row?.textContent).toContain("Needs a call on the rollout");
    expect(row?.textContent).not.toContain("Waiting for a decision");
    expect(host.querySelector('[role="progressbar"] .bg-orange')).not.toBeNull();
    act(() => (host.querySelector("[data-task-slot]") as HTMLButtonElement).click());
    // the task's side panel (#5424); set to Full page, its Agent's page (#5096)
    expect(getPanel()).toEqual({ kind: "task", todo: todo.id });
    act(() => closePanel());
    setAgentOpenMode("page");
    act(() => (host.querySelector("[data-task-slot]") as HTMLButtonElement).click());
    expect(opened()).toBe("/s/demo/worker");
    act(() => putTodo({ ...todo, done_at: at, done_by: "review", supervision: { ...todo.supervision!, state: "accepted" } }));
    // finished: moves from In progress into Done, where it can be cleared
    expect(entry("running").textContent).toBe(label.running);
    expect(entry("needs").textContent).toBe(label.needs);
    expect(host.textContent).toContain(t("assistant-tasks.tray_empty_progress"));
    expect(entry("done").textContent).toBe(`${label.done}1`);
    act(() => entry("done").click());
    expect(trays()).toContain(t("sidebar-task-results.legacy"));
    const finished = host.querySelector("[data-task-slot]")!;
    expect(finished.getAttribute("data-counts-open")).toBe("false");
    expect(finished.querySelector("[data-task-mark]")?.getAttribute("data-task-mark")).toBe("done");
  });

  it("reuses round-bound owner acceptance and deduplicates its supervision decision", async () => {
    const firstRound = { outcome: "decide" as const, verdict: "Choose the rollout", recommend: "Use the demo rollout", asked_at: at };
    todo = { ...todo, ask: firstRound, supervision: { ...todo.supervision!, state: "needs_user" } };
    await act(async () => putTodo(todo));
    await act(async () => { entry("needs").click(); await import("./TaskDecision"); });
    await openRows();
    // A lazy card can commit after its module import resolves.
    await expect.poll(() => host.querySelectorAll('[data-brief-row="accept"]')).toHaveLength(1);
    expect(host.textContent).not.toContain(t("assistant-tasks.review_needs_user"));
    const first = [...host.querySelectorAll("button")].find((button) => button.textContent?.trim() === t("assistant-brief.take"))!;
    const nextRound = "2026-11-10T08:20:00Z";
    await act(async () => {
      first.click();
      todo = { ...todo, ask: { ...firstRound, asked_at: nextRound } };
      putTodo(todo);
    });
    await openRows(); // the next round asks folded again
    await expect.poll(() => {
      const button = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("assistant-brief.take"));
      return button !== undefined && button !== first;
    }).toBe(true);
    const second = [...host.querySelectorAll("button")].find((button) => button.textContent?.trim() === t("assistant-brief.take"))!;
    expect(second).not.toBe(first);
    await act(async () => second.click());
    const rounds = vi.mocked(fetch).mock.calls.filter(([url]) => String(url).endsWith("/accept")).map(([, init]) => JSON.parse(String(init?.body)).asked_at);
    expect(rounds).toEqual([at, nextRound]);
    expect(writes.filter((path) => path.includes("message"))).toEqual([]);
  });

  it("removes a directly finished decision from Needs you without sending or accepting anything", async () => {
    const ask = { outcome: "decide" as const, verdict: "Choose the demo rollout", recommend: "Use the demo rollout", asked_at: at };
    todo = { ...todo, ask, supervision: { ...todo.supervision!, state: "needs_user" } };
    await act(async () => putTodo(todo));
    await act(async () => { entry("needs").click(); await import("./TaskDecision"); });
    await openRows();
    expect(host.textContent!.split(todo.title).length - 1, "an opened row names its task once").toBe(1);
    const row = host.querySelector('[data-brief-row="accept"]')!;
    expect([...row.querySelectorAll("button")].map((b) => b.textContent?.trim())).toEqual([t("assistant-brief.open"), t("assistant-brief.finish"), t("assistant-task-actions.later"), t("assistant-task-actions.dismiss_draft"), t("assistant-brief.take")]);
    const read = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      if (init?.method === "PATCH") {
        writes.push(String(url));
        todo = { ...todo, ask: undefined, done_at: at };
        return new Response(JSON.stringify({ todo }), { headers: { "Content-Type": "application/json" } });
      }
      return read(url, init);
    });
    await act(async () => [...row.querySelectorAll("button")][1].click());
    expect(host.querySelector('[data-brief-row="accept"]')).toBeNull();
    expect(host.textContent).toContain(t("assistant-tasks.tray_empty_pending"));
    expect(writes).toHaveLength(1);
    expect(writes[0]).toMatch(/\/todos\/tray-task$/);
    const request = vi.mocked(fetch).mock.calls.find(([, init]) => init?.method === "PATCH")!;
    expect(JSON.parse(String(request[1]?.body))).toEqual({ done: true });
    expect(writes.filter((path) => /accept|message|resume/.test(path))).toEqual([]);
  });

  it("keeps a task waiting for supervisor / blind review in In progress, never dropping it out or moving it to Needs you (#8678)", async () => {
    moreSessions = [{ machine_id: "demo", session_id: "review-worker", title: "Review agent", cwd: "/demo", state: "idle", status: "idle", updated_at: at } as Session];
    const reviewed = (pending_since?: string, patch: Partial<Todo> = {}): Todo => ({
      ...todo, id: "tray-review", title: "Reviewed task", pr_url: undefined, plan_id: undefined,
      agents: [{ machine_id: "demo", session_id: "review-worker", linked_at: at }],
      supervision: { supervisor: conversation, state: "pending_review", updated_at: at, reviews: [], ...(pending_since ? { pending_since } : {}) },
      ...patch,
    });
    expect(entry("review")).toBeNull();
    moreTodos = [reviewed("2026-11-10T08:50:00Z")]; // ten minutes before `now`
    await act(async () => { await refresh(); await refreshTodos(); });
    // pending_review stays inside In progress (count 2: Demo task + Reviewed task), never Needs you
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}2`, label.needs, label.done]);
    act(() => entry("running").click());
    expect(host.querySelector("section h2")!.textContent).toBe(label.running);
    const row = trayRow("Reviewed task")!;
    expect(row.dataset.countsOpen).toBe("true");
    expect(row.querySelector("[data-task-status]")!.textContent).toBe(t("assistant-tasks.review_supervisor"));
    expect(row.querySelector("[data-task-status]")!.getAttribute("data-task-status")).toBe("review");
    expect(row.querySelector('[data-task-mark="follow_up"]')).not.toBeNull();
    // A released Agent does not change whose turn it is: still waiting for Persona review in In progress.
    act(() => upsertSession({ ...moreSessions[0], state: "offline", status: "offline" }));
    expect(trayRow("Reviewed task")!.querySelector("[data-task-status]")!.textContent).toBe(t("assistant-tasks.review_supervisor"));
    expect(trayRow("Reviewed task")!.querySelector('[data-task-mark="stopped"]')).toBeNull();
    act(() => row.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "tray-review" });
    // an hour on, nobody reviewed it yet: still in In progress
    act(() => putTodo(reviewed("2026-11-10T07:00:00Z")));
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}2`, label.needs, label.done]);
    // a hub that does not say since when: the same
    act(() => putTodo(reviewed()));
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}2`, label.needs, label.done]);
    // the review ends on a decision only the owner can make: moves to Needs you
    act(() => putTodo(reviewed(undefined, { supervision: { supervisor: conversation, state: "needs_user", updated_at: at, reviews: [] } })));
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, `${label.needs}1`, label.done]);
    // an open "Please verify" ask (only action is Pass) belongs in Done, not Needs you
    act(() => putTodo(reviewed("2026-11-10T08:50:00Z", { ask: { verdict: "Please check that the login page loads.", asked_at: at } })));
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, label.needs, `${label.done}1`]);
    // accepted: moves to Done
    act(() => putTodo(reviewed(undefined, { done_at: at, done_by: "review", ask: undefined, supervision: { supervisor: conversation, state: "accepted", updated_at: at, reviews: [] } })));
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, label.needs, `${label.done}1`]);
  });

  it("puts a task waiting on the user and a draft in Needs you only, without sending anything", async () => {
    const draft: FeedItem = { id: "tray-draft", conversation, at, kind: "message", ref: "draft-ref", body: { draft: "Demo reply", text: "Demo message" } };
    getFeedState().feeds[conversation] = [...feed, draft];
    act(() => putTodo({ ...todo, supervision: { ...todo.supervision!, state: "needs_user" } }));
    expect(entries().map((button) => button.textContent)).toEqual([label.running, `${label.needs}2`, label.done]);
    await act(async () => {
      entry("needs").click();
      await import("./MessageDraft");
      await import("./TaskDecision");
    });
    expect(host.querySelector('[data-testid="message-card"]')).toBeNull(); // folded until opened
    await openRows();
    await expect.poll(() => host.querySelector('[data-testid="message-card"]')).not.toBeNull();
    expect(host.textContent).toContain(t("assistant-tasks.review_needs_user"));
    const draftCard = host.querySelector('[data-testid="message-card"]')!;
    const actions = [...draftCard.querySelectorAll("button")];
    expect(actions.map((button) => button.textContent)).toEqual([t("assistant-task-actions.send"), t("assistant-task-actions.later"), t("assistant-task-actions.dismiss_draft")]);
    act(() => actions[1].click());
    expect(host.querySelector('[data-testid="message-card"]')).toBeNull();
    expect(entries().map((button) => button.textContent)).toEqual([label.running, `${label.needs}1`, label.done]);
    act(() => entry("running").click());
    expect(host.querySelector("[data-task-slot]")).toBeNull();
    expect(writes).toEqual([]);
  });

  it("moves a task whose agent asks to Needs you, with the card under its name, and back once answered", async () => {
    moreSessions = [{ machine_id: "demo", session_id: "worker", title: "Demo agent", cwd: "/demo", state: "needs_you", status: "blocked", updated_at: at, pending_interactions: 1 } as Session];
    moreInteractions = [{ id: "ix-1", machine_id: "demo", session_id: "worker", kind: "question", created_at: at, questions: [{ question: "Which port?", options: [{ label: "8080" }, { label: "9090" }] }] } as Interaction];
    await act(async () => {
      await refresh();
      upsertSession(moreSessions[0]);
    });
    expect(entries().map((button) => button.textContent)).toEqual([label.running, `${label.needs}1`, label.done]);
    act(() => entry("needs").click());
    const row = host.querySelector('[data-needs-row="task:tray-task"]')!;
    expect(row.textContent).toContain("Demo task");
    expect(row.textContent).toContain("Which port?");
    // a line until opened (#5569): the question under the title, no card, no answer buttons
    const head = row as HTMLButtonElement;
    expect(head.tagName).toBe("BUTTON");
    expect(head.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-card]")).toBeNull();
    // it opens where it is (a real button: Enter and Space do the same as the click); its separate chevron folds it again
    act(() => head.click());
    const opened = host.querySelector('[data-needs-row="task:tray-task"]')!;
    expect(opened.hasAttribute("data-needs-open")).toBe(true);
    expect(opened.querySelector("button[aria-expanded=true]")).not.toBeNull();
    expect(opened.textContent).toContain("8080");
    // the additional Open entry still leads to the task (#6255); the title opens the asking Agent
    expect(opened.querySelectorAll("[data-needs-open-entry]")).toHaveLength(1);
    expect(opened.querySelector("[data-needs-open-entry]")!.getAttribute("title")).toContain("Demo task");
    act(() => opened.querySelector<HTMLButtonElement>("button[aria-expanded=true]")!.click());
    expect(host.querySelector('[data-needs-row="task:tray-task"]')!.tagName).toBe("BUTTON");
    // every row is folded again when the tray is closed and opened
    act(() => host.querySelector<HTMLButtonElement>('button[data-needs-row="task:tray-task"]')!.click());
    act(() => entry("needs").click());
    act(() => entry("needs").click());
    expect(host.querySelector('[data-needs-row="task:tray-task"]')!.tagName).toBe("BUTTON");
    // the agent is not a row of its own in either tray (the chat's hand-off card names it)
    expect(trays()).not.toContain("Demo agent");
    moreInteractions = [];
    await act(async () => {
      await refresh();
      upsertSession({ machine_id: "demo", session_id: "worker", title: "Demo agent", cwd: "/demo", state: "working", status: "working", updated_at: "2026-11-10T08:05:00Z" });
    });
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, label.needs, label.done]);
  });

  it("counts and lists an Agent's question once when two to-dos list that Agent, under the one the hub ties it to", async () => {
    moreTodos = [{ id: "also-lists", title: "Also lists the agent", origin: conversation, created_at: at, updated_at: at, agents: [{ machine_id: "demo", session_id: "worker", linked_at: at }] }];
    moreSessions = [{ machine_id: "demo", session_id: "worker", title: "Demo agent", cwd: "/demo", state: "needs_you", status: "blocked", updated_at: at, pending_interactions: 1, todo: { id: "tray-task", title: "Demo task" } } as Session];
    moreInteractions = [{ id: "ix-1", machine_id: "demo", session_id: "worker", kind: "question", created_at: at, questions: [{ question: "Which port?", options: [{ label: "8080" }, { label: "9090" }] }] } as Interaction];
    await act(async () => {
      await refresh();
      await refreshTodos();
      upsertSession(moreSessions[0]);
    });
    expect(entries().map((button) => button.textContent)).toEqual([label.running, `${label.needs}1`, label.done]);
    act(() => entry("needs").click());
    const rows = [...host.querySelectorAll("[data-needs-row]")];
    expect(rows.map((row) => row.getAttribute("data-needs-row"))).toEqual(["task:tray-task"]);
    expect(trays().split("Which port?")).toHaveLength(2);
  });

  it("lists and counts Agents that belong to no task in the main conversation only, by what they need", async () => {
    mainChat = conversation;
    moreSessions = [
      { machine_id: "demo", session_id: "by-hand-asks", title: "Hand asks", cwd: "/demo", state: "needs_you", status: "blocked", updated_at: at, pending_interactions: 1 } as Session,
      { machine_id: "demo", session_id: "by-hand-works", title: "Hand works", cwd: "/demo", state: "working", status: "working", updated_at: at } as Session,
    ];
    moreInteractions = [{ id: "ix-hand", machine_id: "demo", session_id: "by-hand-asks", kind: "question", created_at: at, questions: [{ question: "Keep the old file?", options: [{ label: "Yes" }, { label: "No" }] }] } as Interaction];
    await act(async () => {
      await refresh();
      for (const s of moreSessions) upsertSession(s);
    });
    await settleHeldPushRead();
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}2`, `${label.needs}1`, label.done]);
    act(() => entry("needs").click());
    expect(host.querySelector('[data-needs-row="agent:demo/by-hand-asks"]')?.textContent).toContain("Keep the old file?");
    expect(host.textContent).not.toContain("Hand works");
    act(() => entry("running").click());
    expect(host.querySelector('[data-running-agent="demo/by-hand-works"]')?.textContent).toContain("Hand works");
    expect(host.querySelector('[data-running-agent="demo/by-hand-asks"]')).toBeNull();
    // the task's own agent is still not listed by itself
    expect(host.querySelector('[data-running-agent="demo/worker"]')).toBeNull();
    act(() => (host.querySelector('[data-running-agent="demo/by-hand-works"]') as HTMLButtonElement).click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "demo", sid: "by-hand-works" });
  });

  it.each(["task", "agent"] as const)("opens the asking Agent from an expanded %s title without sending an answer", async (kind) => {
    const sid = kind === "task" ? "worker" : "by-hand-asks";
    const title = kind === "task" ? todo.title : "Hand asks";
    mainChat = conversation;
    moreSessions = [{ machine_id: "demo", session_id: sid, title, cwd: "/demo", state: "needs_you", status: "blocked", updated_at: at } as Session];
    moreInteractions = [{ id: "ix-title", machine_id: "demo", session_id: sid, kind: "question", questions: [{ question: "Which port?", options: null }] } as Interaction];
    await act(async () => {
      await refresh();
      upsertSession(moreSessions[0]);
    });
    await settleHeldPushRead();
    act(() => entry("needs").click());
    await openRows();
    const row = host.querySelector<HTMLElement>(`[data-needs-row="${kind === "task" ? "task:tray-task" : "agent:demo/by-hand-asks"}"]`)!;
    const titleButton = [...row.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === title)!;
    act(() => titleButton.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "demo", sid });
    expect(row.hasAttribute("data-needs-open")).toBe(true);
    closePanel();
    setAgentOpenMode("page");
    act(() => titleButton.click());
    expect(opened()).toBe(`/s/demo/${sid}`);
    expect(writes).toEqual([]);
  });

  it("keeps an expanded task question's free-text draft editable without sending it", async () => {
    moreSessions = [{ machine_id: "demo", session_id: "worker", title: "Demo agent", cwd: "/demo", state: "needs_you", status: "blocked", updated_at: at } as Session];
    moreInteractions = [{ id: "ix-draft", machine_id: "demo", session_id: "worker", kind: "question", questions: [{ question: "Which port?", options: null }] } as Interaction];
    await act(async () => {
      await refresh();
      upsertSession(moreSessions[0]);
    });
    act(() => entry("needs").click());
    await openRows();
    const input = host.querySelector<HTMLInputElement>('[data-card="ix-draft"] input')!;
    expect(input.matches(":disabled")).toBe(false);
    act(() => {
      input.focus();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Draft only; do not send");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(input.value).toBe("Draft only; do not send");
    expect(document.activeElement).toBe(input);
    expect(writes).toEqual([]);
  });

  it("draws the entries as the dock's old All / task capsules, with the open tray selected", () => {
    const dockHost = document.createElement("div");
    document.body.append(dockHost);
    const dockRoot = createRoot(dockHost);
    act(() => dockRoot.render(<TaskDock conversation={conversation} />));
    const all = dockHost.querySelector<HTMLButtonElement>('[data-testid="task-dock-board"]')!;
    const capsule = DOCK_CAPSULE.split(" ");
    for (const button of [all, ...entries()]) for (const name of capsule) expect(button.classList).toContain(name);
    act(() => dockRoot.unmount());
    dockHost.remove();
    // no fixed-width grid or tall rounded rectangle left over from #2920
    expect(host.querySelector("[data-assistant-actionbar] .grid")).toBeNull();
    for (const button of entries()) expect(button.className).not.toMatch(/rounded-control|py-2\b|flex-1/);
    // the open tray is the selected capsule; aria-expanded / aria-controls still say which one
    expect(entries().map((button) => button.getAttribute("aria-expanded"))).toEqual(["false", "false", "false"]);
    act(() => entry("running").click());
    expect(entry("running").getAttribute("aria-expanded")).toBe("true");
    expect(entry("running").classList).toContain("bg-ink");
    expect(document.getElementById(entry("running").getAttribute("aria-controls")!)?.tagName).toBe("SECTION");
    expect(entry("needs").classList).not.toContain("bg-ink");
    act(() => entry("running").click());
    expect(entry("running").getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("section")).toBeNull();
  });

  it("keeps an empty Needs you quiet (grey) but still opens it", () => {
    const needs = entry("needs");
    expect(needs.disabled).toBe(false);
    expect(needs.classList).toContain("text-ink-3");
    expect(needs.querySelector("[aria-hidden]")?.classList).toContain("bg-ink-3");
    expect(entry("running").querySelector("[aria-hidden]")?.classList).toContain("bg-accent");
    act(() => needs.click());
    expect(host.textContent).toContain(t("assistant-tasks.tray_empty_pending"));
  });

  it("draws an empty In progress quiet (grey) as well, like an empty Needs you, and still opens it", () => {
    const emptyHost = document.createElement("div");
    document.body.append(emptyHost);
    const emptyRoot = createRoot(emptyHost);
    act(() => emptyRoot.render(<AssistantActionBar conversation="nothing-here" />));
    for (const key of ["running", "needs", "done"]) {
      const button = emptyHost.querySelector<HTMLButtonElement>(`[data-tray-entry="${key}"]`)!;
      expect(button.classList).toContain("text-ink-3");
      expect(button.classList).not.toContain("text-ink");
      expect(button.querySelector("[aria-hidden]")?.classList).toContain("bg-ink-3");
    }
    act(() => emptyHost.querySelector<HTMLButtonElement>('[data-tray-entry="running"]')!.click());
    expect(emptyHost.textContent).toContain(t("assistant-tasks.tray_empty_progress"));
    act(() => emptyRoot.unmount());
    emptyHost.remove();
    // one with work going on is drawn as before
    expect(entry("running").classList).toContain("text-ink");
    expect(entry("running").querySelector("[aria-hidden]")?.classList).toContain("bg-accent");
  });

  it("closes an open tray on Esc, from its entry or from inside it, with the focus back on the entry and the chat's Esc untouched", () => {
    const windowEsc = vi.fn();
    window.addEventListener("keydown", windowEsc);
    const esc = (el: Element) => act(() => void el.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    try {
      entry("needs").focus();
      act(() => entry("needs").click());
      expect(host.querySelector("section")).not.toBeNull();
      esc(entry("needs"));
      expect(host.querySelector("section")).toBeNull();
      expect(document.activeElement).toBe(entry("needs"));

      act(() => entry("running").click());
      const inside = host.querySelector<HTMLButtonElement>(`section button[aria-label="${t("ui-atoms.close")}"]`)!;
      inside.focus();
      esc(inside);
      expect(host.querySelector("section")).toBeNull();
      expect(document.activeElement).toBe(entry("running"));
      expect(windowEsc).not.toHaveBeenCalled();

      // with no tray open, Esc is not the bar's
      esc(entry("running"));
      expect(windowEsc).toHaveBeenCalledTimes(1);
    } finally {
      window.removeEventListener("keydown", windowEsc);
    }
  });

  it("leaves Esc in a tray card to the card: the tray stays open and an answer being typed is kept", async () => {
    moreSessions = [{ machine_id: "demo", session_id: "worker", title: "Demo agent", cwd: "/demo", state: "needs_you", status: "blocked", updated_at: at, pending_interactions: 1 } as Session];
    moreInteractions = [{ id: "ix-1", machine_id: "demo", session_id: "worker", kind: "question", created_at: at, questions: [{ question: "Which port?", options: [{ label: "8080" }, { label: "9090" }] }] } as Interaction];
    await act(async () => {
      await refresh();
      await refreshTodos();
      upsertSession(moreSessions[0]);
    });
    const windowEsc = vi.fn();
    window.addEventListener("keydown", windowEsc);
    const esc = (el: Element) => act(() => void el.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    const field = () => host.querySelector<HTMLInputElement>(`section input[aria-label="${t("chat-interactions.custom_answer")}"]`);
    try {
      act(() => entry("needs").click());
      await openRows();
      const typed = field()!;
      act(() => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(typed, "8081");
        typed.dispatchEvent(new Event("input", { bubbles: true }));
      });
      act(() => typed.focus());
      esc(typed);
      expect(host.querySelector("section")).not.toBeNull();
      expect(field()?.value).toBe("8081");
      // the card's own Esc took it: on to neither the tray nor the window (the chat's interrupt)
      expect(windowEsc).not.toHaveBeenCalled();

      // from a waiting card's own buttons as well: the card's Esc, not the tray's
      const pick = host.querySelector<HTMLElement>("section [data-card-keys] button")!;
      act(() => pick.focus());
      esc(pick);
      expect(host.querySelector("section")).not.toBeNull();
      expect(field()?.value).toBe("8081");

      // the tray's own controls still close it
      const close = host.querySelector<HTMLButtonElement>(`section button[aria-label="${t("ui-atoms.close")}"]`)!;
      close.focus();
      esc(close);
      expect(host.querySelector("section")).toBeNull();
      expect(document.activeElement).toBe(entry("needs"));
      expect(windowEsc).not.toHaveBeenCalled();
    } finally {
      window.removeEventListener("keydown", windowEsc);
    }
  });

  it("lists every open task that does not wait on the user in In progress, and the one that does in Needs you", async () => {
    const mk = (id: string, title: string, sid: string | undefined, extra: Partial<Todo> = {}): Todo => ({ id, title, origin: conversation, created_at: at, updated_at: at, agents: sid ? [{ machine_id: "demo", session_id: sid, linked_at: at }] : [], ...extra });
    moreTodos = [
      mk("open-stopped", "Stopped between rounds", "idle-worker"),
      mk("open-unread", "Finished, not seen", "unread-worker", {task_results:[{id:"r",text:"Result"}]}),
      mk("open-asks", "Needs a decision", "asking-worker"),
      mk("closed-old", "Closed long ago", "idle-worker", { done_at: "2026-11-08T08:00:00Z" }),
      mk("closed-elsewhere", "Another chat's task", "idle-worker", { origin: "another-chat" }),
    ];
    await act(async () => {
      await refreshTodos();
      upsertSession({ machine_id: "demo", session_id: "idle-worker", title: "Idle", cwd: "/demo", state: "idle", status: "idle", updated_at: at });
      upsertSession({ machine_id: "demo", session_id: "unread-worker", title: "Unread", cwd: "/demo", state: "unread", status: "unread", updated_at: at });
      upsertSession({ machine_id: "demo", session_id: "asking-worker", title: "Asking", cwd: "/demo", state: "needs_you", status: "needs_you", updated_at: at });
    });
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, `${label.needs}1`, `${label.done}1`]);
    act(() => entry("running").click());
    const rows = [...host.querySelectorAll("[data-task-slot]")];
    expect(rows.map((row) => row.querySelector(".font-semibold")?.textContent)).toEqual(["Demo task"]);
    expect(rows.map((row) => row.querySelector("[data-task-mark]")?.getAttribute("data-task-mark"))).toEqual(["working"]);
    expect(host.textContent).not.toContain("Another chat's task");
    expect(host.textContent).not.toContain("Closed long ago");
    expect(host.textContent).not.toContain("Needs a decision");
    act(() => entry("needs").click());
    expect(host.querySelector('[data-needs-row="task:open-asks"]')?.textContent).toContain("Needs a decision");
  });

  it("says why a stopped task is not done, from the hub's completion check (#3180)", async () => {
    const stoppedTodo: Todo = { id: "open-checked", title: "Waiting on CI", origin: conversation, created_at: at, updated_at: at,
      agents: [{ machine_id: "demo", session_id: "idle-worker", linked_at: at }], check: { verdict: "waiting", reason: "Waiting for CI to finish", at, work_since: at } };
    moreTodos = [stoppedTodo];
    await act(async () => {
      await refreshTodos();
      upsertSession({ machine_id: "demo", session_id: "idle-worker", title: "Idle", cwd: "/demo", state: "idle", status: "idle", updated_at: at, last_text: "The checks are queued" });
    });
    act(() => entry("running").click());
    const row = () => [...host.querySelectorAll("[data-task-slot]")].find((r) => r.querySelector(".font-semibold")?.textContent === "Waiting on CI");
    expect(row()?.textContent).toContain(t("assistant-tasks.progress_stopped_reason", { reason: "Waiting for CI to finish" }));
    expect(row()?.textContent).not.toContain("The checks are queued");
    // no reason: the line alone; unsure drops dormant idle task out of In progress
    act(() => putTodo({ ...stoppedTodo, check: { verdict: "not_done", at } }));
    expect(row()?.textContent).toContain(t("assistant-tasks.progress_stopped"));
    expect(row()?.textContent).not.toContain(" · ");
    act(() => putTodo({ ...stoppedTodo, check: { verdict: "unsure", reason: "Can't tell", at } }));
    expect(row()).toBeUndefined();
    // working again: back in In progress with the agent's words, not the old check
    act(() => putTodo(stoppedTodo));
    await act(async () => upsertSession({ machine_id: "demo", session_id: "idle-worker", title: "Idle", cwd: "/demo", state: "working", status: "working", updated_at: at, last_text: "Rerunning the checks" }));
    expect(row()?.textContent).not.toContain(t("assistant-tasks.progress_stopped"));
  });

  it("moves an open orphaned/closed task out of In progress into Needs you with its orphaned detail", async () => {
    const orphanedTodo: Todo = {
      id: "open-orphaned", title: "Routine read-only check", origin: conversation, created_at: at, updated_at: at,
      agents: [{ machine_id: "demo", session_id: "closed-worker", linked_at: at }],
      check: { verdict: "waiting", reason: "Model not configured", at },
      orphaned: { reason: "closed", since: at },
    };
    moreTodos = [orphanedTodo];
    await act(async () => {
      await refreshTodos();
      upsertSession({ machine_id: "demo", session_id: "closed-worker", title: "Closed agent", cwd: "/demo", state: "offline", status: "offline", updated_at: at });
    });
    // Only the live working Demo task stays in In progress; the orphaned/closed task moves to Needs you.
    expect(entries().map((button) => button.textContent)).toEqual([`${label.running}1`, `${label.needs}1`, label.done]);
    act(() => entry("running").click());
    expect(host.textContent).not.toContain("Routine read-only check");
    act(() => entry("needs").click());
    const needsRow = host.querySelector<HTMLElement>('[data-waiting-task="open-orphaned"]')!;
    expect(needsRow).not.toBeNull();
    expect(needsRow.textContent).toContain("Routine read-only check");
    expect(needsRow.textContent).toContain(`${t("lib-todos.orphaned")} · ${t("lib-todos.orphaned_closed")}`);
    act(() => needsRow.querySelector<HTMLButtonElement>("button")!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "open-orphaned" });
  });

  it("supports clearing single and all completed tasks in Done with persistence across remount and without deleting history", async () => {
    moreTodos = [
      { id: "done-a", title: "Finished A", origin: conversation, created_at: at, updated_at: at, done_at: at, done_by: "review", supervision: { supervisor: conversation, state: "accepted", updated_at: at, reviews: [{ at, verdict: "accepted" }] } },
      { id: "done-b", title: "Finished B", origin: conversation, created_at: at, updated_at: at, done_at: at, done_by: "auto", task_results: [{ id: "res-b", text: "Completed B" }] },
      { id: "done-c", title: "Finished C", origin: conversation, created_at: at, updated_at: at, done_at: at, done_by: "auto" },
    ];
    await act(async () => { await refreshTodos(); });
    expect(entry("done").textContent).toBe(`${label.done}3`);
    act(() => entry("done").click());
    expect([...host.querySelectorAll<HTMLElement>("[data-done-row]")].map((r) => r.dataset.doneRow)).toEqual(["done-a", "done-b", "done-c"]);

    // Single clear removes only done-a without deleting the todo from store
    act(() => host.querySelector<HTMLButtonElement>('[data-clear-done="done-a"]')!.click());
    expect(entry("done").textContent).toBe(`${label.done}2`);
    expect(host.querySelector('[data-done-row="done-a"]')).toBeNull();
    expect(getState().todos.some((td) => td.id === "done-a")).toBe(true);

    // Clear all removes remaining done items and persists in localStorage
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="clear-all-done"]')!.click());
    expect(entry("done").textContent).toBe(label.done);
    expect(host.querySelectorAll("[data-done-row]")).toHaveLength(0);
    expect(host.textContent).toContain(t("sidebar-task-results.empty_done"));
    expect(getState().todos.filter((td) => td.id.startsWith("done-"))).toHaveLength(3);

    // Remounting (simulating page refresh) does NOT resurrect cleared completed items
    act(() => root.unmount());
    root = createRoot(host);
    act(() => root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>));
    expect(entry("done").textContent).toBe(label.done);

    // Reopening and finishing a new round on done-a brings it back into Done
    const nextAt = "2026-11-10T08:30:00Z";
    act(() => putTodo({ ...moreTodos[0], reopened_at: "2026-11-10T08:20:00Z", done_at: nextAt, updated_at: nextAt, supervision: { supervisor: conversation, state: "accepted", updated_at: nextAt, reviews: [{ at: nextAt, verdict: "accepted" }] } }));
    expect(entry("done").textContent).toBe(`${label.done}1`);
  });

  it("renders Done rows newest completion first in both main dock and sidebar trays", async () => {
    moreTodos = [
      { id: "done-old", title: "Old Dec 8 task", origin: conversation, created_at: "2026-11-08T08:00:00Z", updated_at: "2026-11-08T09:00:00Z", done_at: "2026-11-08T09:00:00Z", done_by: "auto" },
      { id: "done-mid", title: "Mid Dec 9 task", origin: conversation, created_at: "2026-11-09T08:00:00Z", updated_at: "2026-11-09T12:00:00Z", done_at: "2026-11-09T12:00:00Z", done_by: "auto" },
      { id: "done-new", title: "Newest today task", origin: conversation, created_at: "2026-11-07T08:00:00Z", updated_at: "2026-11-10T08:25:00Z", done_at: "2026-11-10T08:25:00Z", done_by: "review", supervision: { supervisor: conversation, state: "accepted", updated_at: "2026-11-10T08:25:00Z", reviews: [{ at: "2026-11-10T08:25:00Z", verdict: "accepted" }] } },
    ];
    await act(async () => { await refreshTodos(); });
    act(() => entry("done").click());
    expect([...host.querySelectorAll<HTMLElement>("[data-done-row]")].map((r) => r.dataset.doneRow)).toEqual(["done-new", "done-mid", "done-old"]);

    // Expanding the tray keeps newest-first ordering intact
    const expandBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-tasks.tray_expand")}"]`)!;
    act(() => expandBtn.click());
    expect(host.querySelector("section")?.hasAttribute("data-expanded")).toBe(true);
    expect([...host.querySelectorAll<HTMLElement>("[data-done-row]")].map((r) => r.dataset.doneRow)).toEqual(["done-new", "done-mid", "done-old"]);

    // Sidebar instance shares the exact same newest-first ordering
    const { AssistantActionBar: SidebarActionBar } = await import("./TaskEntries");
    act(() => root.render(<StrictMode><SidebarActionBar conversation={conversation} sidebar /></StrictMode>));
    act(() => entry("done").click());
    expect([...host.querySelectorAll<HTMLElement>("[data-done-row]")].map((r) => r.dataset.doneRow)).toEqual(["done-new", "done-mid", "done-old"]);
  });

  it("counts a plan waiting for Start as one Needs you row, where Start is one click away", () => {
    const waiting: TaskPlan = { id: "tray-open-plan", conversation, state: "open", created_at: at, tasks: [{ title: "Diet card", prompt: "Build it", cwd: "/demo", machine: "demo" }, { title: "Fix the supervisor", prompt: "Fix it", cwd: "/demo", machine: "demo" }] };
    act(() => {
      getFeedState().plans[waiting.id] = waiting;
      putTodo({ ...todo });
    });
    try {
      expect(entries().map((button) => button.getAttribute("data-tray-entry"))).toEqual(["running", "needs", "done"]);
      expect(entry("needs").textContent).toBe(`${label.needs}1`);
      expect(entry("needs").querySelector("[aria-hidden]")?.classList).toContain("bg-attention");
      // In progress counts what the To-dos page counts (#3331): the plan's tasks are no to-dos yet
      expect(entry("running").textContent).toBe(`${label.running}1`);
      act(() => entry("running").click());
      expect(host.querySelector('[data-task-slot="plan:tray-open-plan:0"]')).toBeNull();
      act(() => entry("needs").click());
      expect(entry("needs").getAttribute("aria-expanded")).toBe("true");
      expect(host.querySelector("section")?.textContent).toContain("Diet card");
      // folded: the plan's first task and how many more; Start is not on the screen until the row is opened
      expect(host.querySelector("section")?.textContent).toContain(t("assistant-tasks.needs_more", { title: "Diet card", count: 1 }));
      const plan = host.querySelector<HTMLButtonElement>("button[data-needs-row]")!;
      expect(plan.getAttribute("aria-expanded")).toBe("false");
      expect(host.querySelector("[data-plan-actions]")).toBeNull();
      act(() => plan.click());
      expect(host.querySelector("[data-needs-open]")).not.toBeNull();
      expect(host.querySelector("section")?.textContent).toContain("Fix the supervisor");
      expect([...host.querySelectorAll("section button")].some((button) => button.textContent?.includes(t("assistant-tasks.plan_start_n", { count: 2 })))).toBe(true);
      // once it is started or dismissed it leaves Needs you
      act(() => {
        getFeedState().plans[waiting.id] = { ...waiting, state: "dismissed" };
        putTodo({ ...todo, updated_at: "2026-11-10T08:01:00Z" });
      });
      expect(entry("needs").textContent).toBe(label.needs);
      expect(host.textContent).toContain(t("assistant-tasks.tray_empty_pending"));
    } finally {
      delete getFeedState().plans[waiting.id];
    }
  });
});

it("R2-1 clicking Remove on A/X deletes only A/X after the merged list returned B/X last", async () => {
  const list = ["A","B"].map(manager => ({...todo,id:"X",manager,title:manager+" failure",agents:[],start_error:"launch failed",done_at:at}));
  const deleted: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url:string, init?:RequestInit) => {
    if (String(url).endsWith("/todos/X") && init?.method === "DELETE") {
      const owner = new Headers(init.headers).get("X-Persona-Manager")!;
      deleted.push(owner);
    }
    const body = String(url).endsWith("/assistant") ? {main:conversation,conversations:[]} :
      {todos:list.filter(t=>!deleted.includes(t.manager)),complete_managers:["A","B"]};
    return new Response(JSON.stringify(body), {headers:{"Content-Type":"application/json"}});
  }));
  await act(async () => { await refresh(); await refreshTodos(); entry("needs").click(); await import("./TaskDecision"); });
  const rows = () => [...host.querySelectorAll<HTMLElement>('[data-failed-task="X"]')];
  expect(rows().map(r=>r.textContent?.includes("A failure"))).toEqual([true,false]);
  const remove = [...rows()[0].querySelectorAll("button")].find(b=>b.textContent===t("assistant-tasks.remove"))!;
  await act(async () => remove.click());
  expect(deleted).toEqual(["A"]);
  expect(getState().todos.filter(t=>t.id==="X").map(t=>[t.manager,t.id])).toEqual([["B","X"]]);
  expect(rows().map(r=>r.textContent)).toEqual([expect.stringContaining("B failure")]);
});

it("R3-1 retries A/X only on A and applies its unstamped reply to A when B also owns X", async () => {
  const rows = ["A", "B"].map(manager => ({
    ...todo, id: "X", manager, title: manager + " failure", agents: [], start_error: "launch failed", done_at: at,
  }));
  const starts: string[] = [];
  let requestManager: string | null = null;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    let body: unknown = {};
    if (url.endsWith("/todos/X/retry") && init?.method === "POST") {
      requestManager = new Headers(init.headers).get("X-Persona-Manager");
      // The hub has last indexed B/X. Without a named manager the same POST goes to B.
      starts.push(requestManager ?? "B");
      body = { todo: { id: "X", start_error: "", done_at: null, reopened_at: now.toISOString() } };
    } else if (url.endsWith("/assistant")) {
      body = { main: conversation, conversations: [] };
    } else if (url.endsWith("/todos") && starts.length === 0) {
      body = { todos: rows, complete_managers: ["A", "B"] };
    }
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  }));
  await act(async () => { await refresh(); await refreshTodos(); entry("needs").click(); await import("./TaskDecision"); });
  const failed = [...host.querySelectorAll('[data-failed-task="X"]')];
  expect(failed).toHaveLength(2);
  const row = failed.find(el => el.textContent?.includes("A failure"))!;
  const retry = [...row.querySelectorAll("button")].find(b => b.textContent === t("assistant-tasks.retry"))!;
  await act(async () => retry.click());
  expect(starts).toEqual(["A"]);
  expect(requestManager).toBe("A");
  expect(getState().todos.filter(row => row.id === "X").map(row => [row.manager, row.start_error])).toEqual([
    ["A", ""], ["B", "launch failed"],
  ]);
});
