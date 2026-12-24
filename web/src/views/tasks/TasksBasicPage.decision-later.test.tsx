// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache } from "../../features/tasks";
import { t } from "../../i18n";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster, type ManagerList } from "../../lib/managers";
import { getState, refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, type UIPlacementBucket } from "../../lib/ui-placements-wire";
import { TASKS_BOARD_FIND, TASKS_BOARD_TOOLBAR_REGION, TASKS_OPEN_DETAIL, TASKS_ROW_DECISION_RESUME } from "./tasks-board-toolbar-placements";
import { resetTasksRailCollapsedForTest } from "./tasks-split-layout";
import { TasksBasicPage } from "./TasksBasicPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
    takeRecords() { return []; }
  } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const placementsState = vi.hoisted(() => ({ value: undefined as PublicPlacements | undefined }));
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placementsState.value,
}));

/** The hub's layout for the board toolbar: Show now on a row is optional, so the catalog ships it hidden and the
 *  owner's own choice (an override) is what pins it. */
function layout(pinShowNow: boolean): PublicPlacements {
  const entry = (id: string, visibility: "pinned" | "hidden") => ({ id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } });
  const baseline: UIPlacementBucket[] = [{
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID(TASKS_BOARD_TOOLBAR_REGION),
    entries: [entry(TASKS_BOARD_FIND, "pinned"), entry(TASKS_OPEN_DETAIL, "pinned"), entry(TASKS_ROW_DECISION_RESUME, "hidden")],
  }];
  const overrides: UIPlacementBucket[] = pinShowNow ? [{
    scope: uIPlacementScope("web:regular"),
    region_id: uIPlacementRegionID(TASKS_BOARD_TOOLBAR_REGION),
    entries: [{ id: uIPlacementID(TASKS_ROW_DECISION_RESUME), visibility: "pinned" }],
  }] : [];
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "hub-1", manager_id: uIPlacementManagerID("default") }, revision: uIPlacementRevision("rev-1"), baseline, overrides },
    recommendation: { digest: "digest-1", baseline },
  };
}

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

const asked = "2026-12-08T15:46:46Z";
const later = { round_at: asked, later_until: "2026-12-08T17:46:46Z", receipt: "later-example" };
const home = { id: "assistant", name: "Home", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true, tasks_decision_later_v1: true };
const team = { ...home, id: "team-mgr", name: "Team" };
const single: ManagerList = { default: home.id, managers: [home] };

/** A to-do whose decision the owner put aside: the hub's receipt names the round it belongs to. */
function decisionTodo(patch: Record<string, unknown> = {}): Todo {
  return {
    id: "todo_later", title: "Pick the hotel", created_at: asked, updated_at: asked,
    ask: { outcome: "decide", verdict: "Which hotel should I book?", question: "Which hotel should I book?", asked_at: asked },
    decision_later: later,
    ...patch,
  } as unknown as Todo;
}
const plainTodo = { id: "todo_plain", title: "Book the flights", created_at: asked, updated_at: asked } as unknown as Todo;

let host: HTMLDivElement;
let root: Root;
let todos: Todo[];
let laterWrites: { path: string; method: string; manager: string | null; body: unknown }[];

beforeEach(() => {
  localStorage.clear();
  clearTaskCache();
  resetManagerChoice();
  resetRoster();
  reset();
  resetTasksRailCollapsedForTest();
  history.replaceState(null, "", "/tasks");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  laterWrites = [];
  // the owner pinned Show now on rows; the cases about the default layout say so themselves
  placementsState.value = layout(true);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearTaskCache();
  resetManagerChoice();
  resetRoster();
  reset();
  resetTasksRailCollapsedForTest();
  vi.unstubAllGlobals();
});

async function renderList(list: Todo[], roster: ManagerList = single, manager = home.id) {
  todos = list;
  setRoster(roster);
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, location.origin);
    if (url.pathname === "/api/v1/managers") return Response.json(roster);
    if (url.pathname.endsWith("/decision-later") && init?.method === "DELETE") {
      laterWrites.push({ path: url.pathname, method: init.method, manager: new Headers(init.headers).get("X-Persona-Manager"), body: JSON.parse(String(init.body)) });
      todos = todos.map((todo) => url.pathname.includes(`/${todo.id}/`) ? { ...todo, decision_later: undefined } : todo);
      return new Response(null, { status: 204 });
    }
    if (url.pathname === "/api/v1/todos") return Response.json({ todos: todos.map((todo) => ({ ...todo, manager })) });
    if (url.pathname === "/api/v1/tasks") {
      return Response.json({
        tasks: [
          { id: "todo_later", manager, title: "Pick the hotel", phase: "waiting", updated_at: asked },
          { id: "todo_plain", manager, title: "Book the flights", phase: "working", updated_at: asked },
        ],
        counts: { open: 2, needs_you: 0, closed: 0 },
      });
    }
    return Response.json({});
  }));
  await act(async () => { await refreshTodos(); });
  act(() => root.render(<TasksBasicPage />));
  await flush();
}

const item = (id: string) => host.querySelector<HTMLElement>(`[data-task-row="${id}"]`)!.closest("li")!;
const notice = (id: string) => item(id).querySelector<HTMLElement>('[data-testid="decision-later-notice"]');
const showNow = (id: string) => notice(id)?.querySelector<HTMLButtonElement>("button") ?? null;

describe("a postponed decision in the Tasks list", () => {
  it.each([
    ["the hub's default layout", () => layout(false)],
    ["a hub that sends no layout", () => undefined],
  ])("shows when it comes back and no Show now under %s", async (_name, placements) => {
    placementsState.value = placements();
    await renderList([decisionTodo(), plainTodo]);
    expect(notice("todo_later")!.querySelector("p")!.textContent).toMatch(
      new RegExp("^" + t("assistant-task-actions.later_until", { time: "(.+)" }) + "$"));
    expect(notice("todo_later")!.closest('[role="group"]')!.getAttribute("aria-label")).toBe("Pick the hotel");
    expect(showNow("todo_later")).toBeNull();
    expect(item("todo_later").querySelector(`[data-ui-placement="${TASKS_ROW_DECISION_RESUME}"]`)).toBeNull();
  });

  it("shows when it comes back and Show now on the task's row once the owner pins it", async () => {
    await renderList([decisionTodo(), plainTodo]);
    expect(notice("todo_later")!.querySelector("p")!.textContent).toMatch(
      new RegExp("^" + t("assistant-task-actions.later_until", { time: "(.+)" }) + "$"));
    const button = showNow("todo_later")!;
    expect(button.textContent).toBe(t("assistant-task-actions.later_resume"));
    expect(button.disabled).toBe(false);
    expect(button.getAttribute("data-ui-placement")).toBe(TASKS_ROW_DECISION_RESUME);
    // the button sits beside the row's own button, never inside it, and is named with its task for screen readers
    expect(button.closest(".tasks-core-row")).toBeNull();
    expect(button.closest('[role="group"]')!.getAttribute("aria-label")).toBe("Pick the hotel");
  });

  it("shows nothing once the decision moved on to a new round", async () => {
    const next = "2026-12-08T16:30:00Z";
    await renderList([decisionTodo({ ask: { outcome: "decide", verdict: "Which hotel?", question: "Which hotel?", asked_at: next } })]);
    expect(notice("todo_later")).toBeNull();
    expect(item("todo_later").children).toHaveLength(1);
  });

  it("brings the decision back from the row without opening the task", async () => {
    await renderList([decisionTodo(), plainTodo]);
    await act(async () => showNow("todo_later")!.click());
    await flush();
    expect(laterWrites).toEqual([{
      path: "/api/v1/tasks/todo_later/decision-later", method: "DELETE", manager: home.id,
      body: { round_at: asked, receipt: later.receipt },
    }]);
    expect(location.pathname).toBe("/tasks");
    expect(host.querySelector('.tasks-core-row[data-selected="true"]')).toBeNull();
    expect(getState().todos.find((todo) => todo.id === "todo_later")?.decision_later).toBeUndefined();
    expect(notice("todo_later")).toBeNull();
  });

  it("sends Show now to the row's own manager", async () => {
    await renderList([decisionTodo()], { default: home.id, managers: [home, team] }, team.id);
    await act(async () => showNow("todo_later")!.click());
    await flush();
    expect(laterWrites).toEqual([{
      path: "/api/v1/tasks/todo_later/decision-later", method: "DELETE", manager: team.id,
      body: { round_at: asked, receipt: later.receipt },
    }]);
  });

  it("keeps the line and offers no Show now when the row's manager cannot bring it back", async () => {
    Object.assign(getState(), { features: ["todo_decision_later"] });
    await renderList([decisionTodo()], { default: home.id, managers: [home, { ...team, tasks_decision_later_v1: false }] }, team.id);
    expect(notice("todo_later")).not.toBeNull();
    expect(showNow("todo_later")).toBeNull();
  });

  it("leaves a row without a postponed decision as it was", async () => {
    await renderList([decisionTodo(), plainTodo]);
    const withTodo = item("todo_plain").outerHTML;
    expect(item("todo_plain").children).toHaveLength(1);
    expect(item("todo_plain").querySelector('[data-testid="decision-later-notice"]')).toBeNull();

    // the same row with no to-do in the store at all draws the same markup
    act(() => root.unmount());
    root = createRoot(host);
    clearTaskCache();
    reset();
    await renderList([]);
    expect(item("todo_plain").outerHTML).toBe(withTodo);
    expect(item("todo_later").children).toHaveLength(1);
  });
});
