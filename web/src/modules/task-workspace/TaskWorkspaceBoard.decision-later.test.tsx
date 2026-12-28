// @vitest-environment jsdom
// A decision the owner put aside with Later, on its row in the Tasks page's workspace tree.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, taskID, taskManagerID, type TaskSummary } from "../../features/tasks";
import { t } from "../../i18n";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster, type ManagerList } from "../../lib/managers";
import { refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { resetTasksRailCollapsedForTest } from "../../views/tasks/tasks-split-layout";
import { clearWorkspaceCache } from "./api";
import { TaskWorkspaceBoard } from "./TaskWorkspaceBoard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

const asked = "2026-12-08T15:46:46Z";
const later = { round_at: asked, later_until: "2026-12-08T17:46:46Z", receipt: "later-example" };
const home = { id: "assistant", name: "Home", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true, tasks_decision_later_v1: true };
const team = { ...home, id: "team-mgr", name: "Team" };
const roster: ManagerList = { default: home.id, managers: [home, team] };

const TASKS: TaskSummary[] = [
  { id: taskID("todo_later"), manager: taskManagerID(team.id), title: "Pick the hotel" as never, phase: "waiting", updated_at: asked },
  { id: taskID("todo_plain"), manager: taskManagerID(team.id), title: "Book the flights" as never, phase: "working", updated_at: asked },
];
const counts = { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 1, done: 0, total: 2 };
const BOARD = {
  status_groups: [
    { key: "waiting", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_later" }] },
    { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_plain" }] },
  ],
  direction_groups: [{ direction_id: "dir_trip", label: "Trip", counts, todo_ids: ["todo_later", "todo_plain"] }],
  project_groups: [],
  pending_decisions: [],
  sidebar_tree: [],
  counts: { needs_you: 0, can_wait: 0, in_progress: 1, pending_review: 0, waiting: 1, todo: 0, someday: 0, done: 0, cancelled: 0, open_total: 2 },
};

function decisionTodo(patch: Record<string, unknown> = {}): Todo {
  return {
    id: "todo_later", manager: team.id, title: "Pick the hotel", created_at: asked, updated_at: asked,
    ask: { outcome: "decide", verdict: "Which hotel should I book?", question: "Which hotel should I book?", asked_at: asked },
    decision_later: later,
    ...patch,
  } as unknown as Todo;
}

let host: HTMLDivElement;
let root: Root;
let laterWrites: { path: string; method: string; manager: string | null; body: unknown }[];
const onSelectTask = vi.fn();
const onRefresh = vi.fn();

beforeEach(() => {
  localStorage.clear();
  clearTaskCache();
  clearWorkspaceCache();
  resetManagerChoice();
  resetRoster();
  reset();
  resetTasksRailCollapsedForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  laterWrites = [];
  onSelectTask.mockClear();
  onRefresh.mockClear();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearTaskCache();
  clearWorkspaceCache();
  resetManagerChoice();
  resetRoster();
  resetTasksRailCollapsedForTest();
  vi.unstubAllGlobals();
});

async function renderBoard(list: Todo[], managers: ManagerList = roster) {
  let todos = list;
  setRoster(managers);
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/v1/managers") return Response.json(managers);
    if (url.pathname.endsWith("/decision-later") && init?.method === "DELETE") {
      laterWrites.push({ path: url.pathname, method: init.method, manager: new Headers(init.headers).get("X-Persona-Manager"), body: JSON.parse(String(init.body)) });
      todos = todos.map((todo) => ({ ...todo, decision_later: undefined }));
      return new Response(null, { status: 204 });
    }
    if (url.pathname === "/api/v1/todos") return Response.json({ todos });
    if (url.pathname.endsWith("/board")) return Response.json(BOARD);
    return Response.json({});
  }));
  await act(async () => { await refreshTodos(); });
  act(() => root.render(
    <TaskWorkspaceBoard manager={team.id} detailManager={team.id} tasks={TASKS} canWrite narrow={false} refreshTick={0}
      onSelectTask={onSelectTask} onSwitchToBasic={vi.fn()} onRefresh={onRefresh} detailPane={null} />,
  ));
  await flush();
}

const row = (id: string) => host.querySelector<HTMLElement>(`.tw-task-row[data-tw-task="${id}"]`)!;
const notice = (id: string) => row(id).querySelector<HTMLElement>('[data-testid="decision-later-notice"]');
const showNow = (id: string) => notice(id)?.querySelector<HTMLButtonElement>("button") ?? null;

describe("a postponed decision in the Tasks workspace tree", () => {
  it("shows when it comes back and Show now on the task's row only", async () => {
    await renderBoard([decisionTodo()]);
    expect(notice("todo_later")!.querySelector("p")!.textContent).toMatch(
      new RegExp("^" + t("assistant-task-actions.later_until", { time: "(.+)" }) + "$"));
    expect(showNow("todo_later")!.textContent).toBe(t("assistant-task-actions.later_resume"));
    expect(showNow("todo_later")!.disabled).toBe(false);
    // the row's content lets clicks through to its hit button; the line takes its own, named with its task
    const group = showNow("todo_later")!.closest('[role="group"]')!;
    expect(group.getAttribute("aria-label")).toBe("Pick the hotel");
    expect(group.className).toContain("pointer-events-auto");
    expect(notice("todo_plain")).toBeNull();
    expect(host.querySelectorAll('[data-testid="decision-later-notice"]')).toHaveLength(1);
  });

  it("shows nothing once the decision moved on to a new round", async () => {
    const next = "2026-12-08T16:30:00Z";
    await renderBoard([decisionTodo({ ask: { outcome: "decide", verdict: "Which hotel?", question: "Which hotel?", asked_at: next } })]);
    expect(row("todo_later")).not.toBeNull();
    expect(host.querySelector('[data-testid="decision-later-notice"]')).toBeNull();
  });

  it("brings the decision back through the row's manager without opening the task", async () => {
    await renderBoard([decisionTodo()]);
    await act(async () => showNow("todo_later")!.click());
    await flush();
    expect(laterWrites).toEqual([{
      path: "/api/v1/tasks/todo_later/decision-later", method: "DELETE", manager: team.id,
      body: { round_at: asked, receipt: later.receipt },
    }]);
    expect(onSelectTask).not.toHaveBeenCalled();
    expect(onRefresh).toHaveBeenCalled();
    expect(notice("todo_later")).toBeNull();
    // a click on the line's words opens nothing either; the row itself still opens its task
    await renderBoard([decisionTodo()]);
    act(() => notice("todo_later")!.querySelector("p")!.click());
    expect(onSelectTask).not.toHaveBeenCalled();
    act(() => row("todo_later").querySelector<HTMLButtonElement>(".tw-task-row-hit")!.click());
    expect(onSelectTask).toHaveBeenCalledWith("todo_later", team.id);
  });

  it("keeps the line and offers no Show now when the row's manager cannot bring it back", async () => {
    await renderBoard([decisionTodo()], { default: home.id, managers: [home, { ...team, tasks_decision_later_v1: false }] });
    expect(notice("todo_later")).not.toBeNull();
    expect(showNow("todo_later")).toBeNull();
  });
});
