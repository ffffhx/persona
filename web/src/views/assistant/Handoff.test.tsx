// @vitest-environment jsdom
// What a dispatch draws in the conversation (#3700, #5096: cindy's hand-off card): a card for each Agent it handed work
// to, which opens that Agent's own page, never a side panel and never the whole In progress tray.
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

import { t } from "../../i18n";
import { getFeedState, type FeedItem, type TaskPlan } from "../../lib/feed";
import { handoffFrom } from "../../lib/handoff";
import { setAgentOpenMode } from "../../lib/agent-open";
import { closePanel, getPanel } from "../../lib/panel";
import { loadPages } from "../../lib/lazy-page";
import { applyCompleteSessions, putBoundTodos, refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { lastActive, shortSessionId } from "./Handoff";
import { AssistantActionBar, FeedLineView } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);
const at = "2026-11-10T08:00:00Z";
const conversation = "dispatch-demo";
const agent: Session = { machine_id: "example-computer", session_id: "0f3c2a91-5d7e-4b8a-9c11-2e4f6a8b7ed0", title: "Example Agent", cwd: "/example", state: "working", status: "working", updated_at: at } as Session;
const linked = (id: string, title: string, sessions: Session[], extra: Partial<Todo> = {}): Todo => ({
  id, title, origin: conversation, created_at: at, updated_at: at,
  agents: sessions.map((s) => ({ machine_id: s.machine_id, session_id: s.session_id, title: s.title, linked_at: at })), ...extra,
});
let served: Todo[];
let host: HTMLDivElement;
let root: Root;
const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const opened = () => location.pathname + location.search;
const tray = () => host.querySelector<HTMLButtonElement>('[data-tray-entry="running"]')!;
const cards = () => [...host.querySelectorAll<HTMLElement>("[data-handoff-card]")];

beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn(async (url: string) => new Response(JSON.stringify(String(url).includes("/todos") ? { todos: served } : String(url).includes("/items") ? { items: [], to_seq: 0 } : {}), { headers: { "Content-Type": "application/json" } })));
  history.replaceState(null, "", "/persona");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setAgentOpenMode("panel");
  closePanel();
  reset();
  history.replaceState(null, "", "/");
  for (const id of Object.keys(getFeedState().plans)) delete getFeedState().plans[id];
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function show(item: FeedItem, todos: Todo[], sessions: Session[]) {
  served = todos;
  await act(async () => {
    applyCompleteSessions(sessions);
    await refreshTodos();
  });
  act(() => root.render(<StrictMode><AssistantActionBar conversation={conversation} /><div data-chat-scroll><FeedLineView item={item} simplified /></div></StrictMode>));
  await settle();
}

describe("hand-off cards", () => {
  it("one dispatched task: its Agent's card, New, opening the Agent in the side panel, or its page with the way back set to Full page, not the In progress tray", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task" }, [linked("example-task", "Example task", [agent])], [agent]);
    const [card] = cards();
    expect(cards()).toHaveLength(1);
    expect(card!.tagName).toBe("BUTTON");
    expect(card!.textContent).toContain("Example Agent");
    expect(card!.querySelector('[data-handoff-wake="created"]')?.textContent).toBe(t("assistant-tasks.handoff_wake_created"));
    expect(card!.querySelector('[data-handoff-state="working"]')?.textContent).toContain(t("lib-state-labels.working"));
    // the id is only in the tooltip, cindy's short form
    expect(card!.textContent).not.toContain("0f3c2a91");
    expect(card!.getAttribute("title")).toBe("Example Agent · 0f3c2a91…7ed0");
    // the default (#5424): beside the chat, which stays where it is
    act(() => card!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: agent.session_id });
    expect(opened()).toBe("/persona");
    act(() => closePanel());
    // set to Full page (#5096): the Agent's page, which says where it came from
    setAgentOpenMode("page");
    act(() => card!.click());
    expect(opened()).toBe(`/s/example-computer/${agent.session_id}`);
    expect(handoffFrom()).toEqual({ path: "/persona" });
    expect(getPanel()).toBeNull();
    expect(tray().getAttribute("aria-expanded")).toBe("false");
  });

  it("keeps the card mounted from working through offline to done and back to an open task", async () => {
    const item = { id: "event", conversation, at, kind: "task", ref: "task" } as const;
    const task = linked("task", "Task", [agent]);
    const offline = { ...agent, state: "offline", status: "offline" } as Session;
    await show(item, [task], [agent]);
    const [card] = cards();
    expect(card.querySelector('[data-handoff-state="working"]')).not.toBeNull();
    await show(item, [task], [offline]);
    expect(card.querySelector('[data-handoff-state="offline"]')?.textContent).toContain(t("lib-state-labels.offline"));
    expect(card.querySelector("[data-handoff-wake]")).not.toBeNull();
    await show(item, [{ ...task, done_at: at }], [offline]);
    expect(cards()[0]).toBe(card);
    expect(card.querySelector('[data-handoff-state="done"]')?.textContent).toBe(t("lib-state-labels.done"));
    expect(card.querySelector('[data-handoff-wake], [data-handoff-state="offline"]')).toBeNull();
    await show(item, [task], [agent]);
    expect(card.querySelector('[data-handoff-state="working"]')).not.toBeNull();
  });

  it.each<Partial<Todo>>([
    { done_at: at, done_by: "review", supervision: { supervisor: conversation, state: "cancelled" } },
    { done_at: at, done_by: "cancelled" },
    { cancelled_at: at },
  ])("shows cancellation over a stale working Agent or a released Agent (%j)", async (extra) => {
    const item = { id: "event", conversation, at, kind: "task", ref: "task" } as const;
    for (const sessions of [[agent], []]) {
      await show(item, [linked("task", "Task", sessions, extra)], sessions);
      const [card] = cards();
      expect(card.querySelector('[data-handoff-state="done"]')?.textContent).toBe(t("lib-todos.review_cancelled"));
      expect(card.querySelector('[data-handoff-wake], [data-handoff-state="working"]')).toBeNull();
    }
  });

  it("a task made of an Agent that was running already says Already active", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task", body: { wake: "active" } }, [linked("example-task", "Example task", [agent])], [agent]);
    expect(cards()[0]!.querySelector('[data-handoff-wake="active"]')?.textContent).toBe(t("assistant-tasks.handoff_wake_active"));
  });

  it("a closed Agent the hand-off resumed says Resumed", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task", body: { wake: "resumed" } }, [linked("example-task", "Example task", [agent])], [agent]);
    expect(cards()[0]!.querySelector('[data-handoff-wake="resumed"]')?.textContent).toBe(t("assistant-tasks.handoff_wake_resumed"));
  });

  it("draws the Agents the hand-off went to, not one a later message started (that one has its own card)", async () => {
    const next: Session = { ...agent, session_id: "next-agent", title: "Next Agent" };
    const todo = linked("example-task", "Example task", [agent, next]);
    todo.agents![1]!.linked_at = "2026-11-10T09:00:00Z";
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task", body: { wake: "active" } }, [todo], [agent, next]);
    expect(cards().map((c) => c.getAttribute("data-handoff-card"))).toEqual([`example-computer/${agent.session_id}`]);
  });

  it("ignores released agents so continues rework shows the new active Agent instead of sticking to the old one", async () => {
    const rework: Session = { ...agent, session_id: "rework-agent", title: "Rework Agent" };
    const todo = linked("example-task", "Example task", [agent, rework]);
    todo.agents![0]!.released_at = "2026-11-10T08:30:00Z";
    todo.agents![1]!.linked_at = "2026-11-10T09:00:00Z";
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task" }, [todo], [agent, rework]);
    expect(cards().map((c) => c.getAttribute("data-handoff-card"))).toEqual(["example-computer/rework-agent"]);
    expect(cards()[0]!.textContent).toContain("Rework Agent");
  });

  it("before its Agent is up the card is the task's: starting, and it opens the to-do", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task" }, [linked("example-task", "Example task", [])], []);
    const [card] = cards();
    expect(card!.textContent).toContain("Example task");
    expect(card!.textContent).toContain(t("assistant-tasks.starting_agent"));
    act(() => card!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "example-task" });
    act(() => closePanel());
    setAgentOpenMode("page");
    act(() => card!.click());
    expect(opened()).toBe("/todos?id=example-task");
  });

  it("a task that did not start says why; one removed since says so and opens nothing", async () => {
    const plan: TaskPlan = { id: "plan-two", conversation, state: "started", created_at: at, tasks: [
      { title: "Broken task", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "broken-task" },
      { title: "Removed task", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "removed-task" },
    ] };
    getFeedState().plans[plan.id] = plan;
    await show({ id: "plan-event", conversation, at, kind: "plan", ref: plan.id }, [linked("broken-task", "Broken task", [], { start_error: "launcher missing", done_at: at })], []);
    const [broken, removed] = cards();
    // a raw error that names no known cause says to open the task, where it is (#8237)
    expect(broken!.textContent).toContain(t("assistant-tasks.start_failed_details"));
    expect(broken!.textContent).not.toContain("launcher missing");
    expect(removed!.tagName).toBe("DIV");
    expect(removed!.textContent).toContain("Removed task");
    expect(removed!.textContent).toContain(t("assistant-tasks.handoff_gone"));
  });

  it("a message that started a new Agent for its task has that Agent's card under it", async () => {
    const next: Session = { ...agent, session_id: "next-agent", title: "Next Agent" };
    await show({ id: "routed-event", conversation, at, kind: "routed", ref: "example-task", body: { text: "Go on", new_agent: "next-agent", new_agent_machine: "example-computer" } },
      [linked("example-task", "Example task", [agent, next])], [agent, next]);
    const [card] = cards();
    expect(cards()).toHaveLength(1);
    expect(card!.textContent).toContain("Next Agent");
    act(() => card!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: "next-agent" });
    act(() => closePanel());
    setAgentOpenMode("page");
    act(() => card!.click());
    expect(opened()).toBe("/s/example-computer/next-agent");
  });

  it("does not misclassify a newly pushed task as gone while GET /todos is in flight, and uses item.body.title fallback", async () => {
    // First load todos so todosLoaded === true (realistic active chat state)
    served = [];
    await act(async () => { await refreshTodos(); });

    // Hold the next GET /todos in flight while rendering a freshly pushed feedTask
    let releaseTodos!: (res: Response) => void;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (String(url).includes("/todos")) {
        return new Promise<Response>((resolve) => { releaseTodos = resolve; });
      }
      return new Response(JSON.stringify({}), { headers: { "Content-Type": "application/json" } });
    }));
    const inflight = refreshTodos();
    const item: FeedItem = { id: "fresh-task-event", conversation, at, kind: "task", ref: "fresh-todo", body: { title: "实时派发新任务" } };
    act(() => root.render(<StrictMode><div data-chat-scroll><FeedLineView item={item} simplified /></div></StrictMode>));
    const [duringFetch] = cards();
    expect(duringFetch!.tagName).toBe("BUTTON");
    expect(duringFetch!.textContent).toContain("实时派发新任务");
    expect(duringFetch!.textContent).toContain(t("assistant-tasks.starting_agent"));
    expect(duringFetch!.textContent).not.toContain(t("assistant-tasks.handoff_gone"));

    // Resolve GET /todos with the todo + linked agent: the exact same <button> DOM node updates in place (0 remounts)
    const worker = { ...agent, session_id: "fresh-worker", title: "实时派发新任务" };
    await act(async () => {
      applyCompleteSessions([worker]);
      releaseTodos(new Response(JSON.stringify({ todos: [linked("fresh-todo", "实时派发新任务", [worker])] }), { headers: { "Content-Type": "application/json" } }));
      await inflight;
    });
    const [afterFetch] = cards();
    expect(afterFetch).toBe(duringFetch);
    expect(afterFetch!.getAttribute("data-handoff-card")).toBe("example-computer/fresh-worker");
    expect(afterFetch!.querySelector('[data-handoff-state="working"]')).not.toBeNull();
  });

  it("keeps the exact same HandoffCard DOM element across starting -> bound todo -> single linked agent (0 remounts)", async () => {
    const plan: TaskPlan = {
      id: "plan-stable-dom",
      conversation,
      state: "started",
      created_at: at,
      tasks: [{ title: "稳定挂载任务", prompt: "p", cwd: "/example", machine: "example-computer", todo_id: "stable-todo" }],
    };
    getFeedState().plans[plan.id] = plan;
    const planItem: FeedItem = { id: "plan-stable-feed", conversation, at, kind: "plan", ref: plan.id, body: { plan } };

    // Step 1: bound placeholder todo immediately present (starting_agent)
    await act(async () => {
      served = [];
      await refreshTodos();
      putBoundTodos([{ id: "stable-todo", title: "稳定挂载任务", plan_id: plan.id, origin: conversation, created_at: at, updated_at: at, agents: [] }]);
    });
    act(() => root.render(<StrictMode><div data-chat-scroll><FeedLineView item={planItem} simplified /></div></StrictMode>));
    const [el1] = cards();
    expect(el1!.tagName).toBe("BUTTON");
    expect(el1!.textContent).toContain(t("assistant-tasks.starting_agent"));

    // Step 2: full todo arrives from GET /todos (still 0 agents)
    await act(async () => {
      served = [linked("stable-todo", "稳定挂载任务", [])];
      await refreshTodos();
    });
    const [el2] = cards();
    expect(el2).toBe(el1);

    // Step 3: single agent links and works
    await act(async () => {
      applyCompleteSessions([agent]);
      served = [linked("stable-todo", "稳定挂载任务", [agent])];
      await refreshTodos();
    });
    const [el3] = cards();
    expect(el3).toBe(el1);
    expect(el3!.getAttribute("data-handoff-card")).toBe(`example-computer/${agent.session_id}`);
    act(() => el3!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: agent.session_id });
  });

  it("preserves multi-agent task cards and click routing for each linked agent", async () => {
    const second: Session = { ...agent, session_id: "second-agent", title: "Second Agent" };
    await show(
      { id: "multi-task-event", conversation, at, kind: "task", ref: "multi-task" },
      [linked("multi-task", "Multi task", [agent, second])],
      [agent, second],
    );
    const list = cards();
    expect(list).toHaveLength(2);
    expect(list.map((c) => c.getAttribute("data-handoff-card"))).toEqual([
      `example-computer/${agent.session_id}`,
      "example-computer/second-agent",
    ]);
    act(() => list[0]!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: agent.session_id });
    act(() => list[1]!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: "second-agent" });
  });
});

describe("the card's words", () => {
  it("shortens an id as cindy does", () => {
    expect(shortSessionId("0f3c2a91-5d7e-4b8a-9c11-2e4f6a8b7ed0")).toBe("0f3c2a91…7ed0");
    expect(shortSessionId("short-id")).toBe("short-id");
  });

  it("says when the Agent was last active", () => {
    const now = Date.parse(at);
    expect(lastActive({ activity_at: new Date(now - 10_000).toISOString() }, now)).toBe(t("assistant-tasks.handoff_active_now"));
    expect(lastActive({ updated_at: new Date(now - 5 * 60_000).toISOString() }, now)).toMatch(/5/);
    expect(lastActive({}, now)).toBeUndefined();
  });
});
