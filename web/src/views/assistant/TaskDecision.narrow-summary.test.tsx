// @vitest-environment jsdom
// Narrow Core TaskSummary rows from GET /api/v1/tasks omit ask, supervision, agents and view.line.
// A needs_you decision row must route to TaskDecision, show a loading state while detail hydrates,
// and then render hydrated options and actions without falling through to WaitingTaskRow's stopped hint.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { taskID, taskManagerID, type TaskSummary } from "../../lib/task-core-wire";
import { taskSummaryToTodo } from "../../lib/todo-domain-wire";
import { todoReadsChanged } from "../../lib/todo-read-changes";
import { getState, putTodo, reset } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import { isDecision, NeedsYouBody } from "./TaskRows";
import NeedsYouParts from "./TaskDecision";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-25T12:00:00Z";
const manager = "mgr-main";
const decisionAsk: TodoAsk = {
  outcome: "decide",
  verdict: "Choose rollout channel for the release",
  recommend: "Canary 10%",
  asked_at: at,
  question: "Ship to 10% first or roll out to everyone now?",
  options: [
    { label: "Canary 10%", leads_to: "Limits blast radius for one day" },
    { label: "Ship all", leads_to: "Reaches everyone immediately" },
  ],
};

function makeNarrowDecision(overrides: Partial<TaskSummary> = {}): Todo {
  return taskSummaryToTodo({
    id: taskID("todo_narrow_decision"),
    manager: taskManagerID(manager),
    title: "Choose rollout channel",
    phase: "needs_you",
    updated_at: at,
    ask_pending: true,
    needs: { kind: "decision", since: at },
    ...overrides,
  });
}

function deferredResponse() {
  let resolve!: (value: Response) => void;
  const promise = new Promise<Response>((res) => { resolve = res; });
  return { promise, resolve };
}

describe("narrow Core TaskSummary decision rows", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    reset();
    setToken("tok-narrow-decision");
    getState().features = ["tasks_contracts_v1", "todo_decision_later"];
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    reset();
    vi.unstubAllGlobals();
  });

  it("recognizes narrow TaskSummary decision rows in isDecision without misclassifying other rows", () => {
    const narrowDecision = makeNarrowDecision();
    expect(isDecision(narrowDecision)).toBe(true);

    const ownerDecidesWithoutNeeds: Todo = {
      ...makeNarrowDecision({ needs: undefined }),
      view: { section: "needs_you", reason: "owner_decides", phase: "needs_you", rank: 0, line: { key: "owner_decides" } },
    };
    expect(ownerDecidesWithoutNeeds.view?.reason).toBe("owner_decides");
    expect(isDecision(ownerDecidesWithoutNeeds)).toBe(true);

    const narrowVerify = makeNarrowDecision({ needs: { kind: "verify", since: at } });
    const narrowRetry = makeNarrowDecision({ needs: { kind: "retry", since: at } });
    const narrowQuestion = makeNarrowDecision({ needs: { kind: "question", since: at } });
    const narrowWorking = makeNarrowDecision({ phase: "working", needs: undefined, ask_pending: false });
    expect(isDecision(narrowVerify)).toBe(false);
    expect(isDecision(narrowRetry)).toBe(false);
    expect(isDecision(narrowQuestion)).toBe(false);
    expect(isDecision(narrowWorking)).toBe(false);

    const wideDoneAsk: Todo = {
      ...ownerDecidesWithoutNeeds,
      ask: { outcome: "done", verdict: "Ready to accept", asked_at: at },
    };
    const wideDeliveryHold: Todo = {
      ...ownerDecidesWithoutNeeds,
      delivery: { state: "pr", gate: "Approve release", unblock: "user", at },
    };
    expect(isDecision(wideDoneAsk)).toBe(false);
    expect(isDecision(wideDeliveryHold)).toBe(false);
  });

  it("shows loading while hydrating a narrow decision row and then renders decision options via NeedsYouBody", async () => {
    const narrow = makeNarrowDecision();
    const fullDetail: Todo = {
      ...narrow,
      notes: "Rollout notes",
      ask: decisionAsk,
      supervision: {
        supervisor: "main",
        state: "needs_user",
        reviews: [{ at, verdict: "needs_user", reason: "Owner rollout preference needed." }],
      },
      decision_review: { review_at: at },
    };
    const pending = deferredResponse();
    const calls: { url: string; method: string; body?: unknown }[] = [];

    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      if (url === `/api/v1/tasks/${narrow.id}` && method === "GET") return pending.promise;
      if (url.endsWith("/accept") && method === "POST") return Response.json({ ok: true });
      return Response.json({});
    }));

    await act(async () => {
      await import("./TaskDecision");
      root.render(
        <NeedsYouBody
          item={{ kind: "task", key: `task:${narrow.id}`, todo: narrow, status: "not_started", asks: [], countsOpen: true }}
          tray
        />,
      );
    });

    await vi.waitFor(() => {
      expect(calls.some((c) => c.url === `/api/v1/tasks/${narrow.id}` && c.method === "GET")).toBe(true);
    });

    // While detail hydration is in flight: clean loading state, never WaitingTaskRow or missing_options.
    expect(host.querySelector(`[data-waiting-task="${narrow.id}"]`)).toBeNull();
    expect(host.querySelector("[data-decision-loading]")).not.toBeNull();
    expect(host.textContent).not.toContain(t("assistant-tasks.stopped_unfinished_hint"));
    expect(host.textContent).not.toContain(t("assistant-decisionrow.missing_options"));

    await act(async () => {
      pending.resolve(Response.json({ task: fullDetail }));
    });

    await vi.waitFor(() => {
      expect(host.querySelector("[data-decision-row]")).not.toBeNull();
    });

    const options = [...host.querySelectorAll<HTMLElement>("[data-decision-option]")].map((el) => el.textContent?.trim());
    expect(options).toEqual(["Canary 10%", "Ship all"]);
    expect(host.textContent).not.toContain(t("assistant-tasks.stopped_unfinished_hint"));
    expect(host.textContent).not.toContain(t("assistant-decisionrow.missing_options"));

    const firstOptionBtn = host.querySelector<HTMLElement>("[data-decision-option]")!.closest("button")!;
    await act(async () => { firstOptionBtn.click(); });
    expect(calls.some((c) => c.url.endsWith("/accept") && c.method === "POST")).toBe(true);
  });

  it("routes a narrow decision task passed to NeedsYouParts into hydrated TaskDecision instead of WaitingTaskRow", async () => {
    const narrow = makeNarrowDecision({ id: taskID("todo_narrow_parts") });
    const fullDetail: Todo = {
      ...narrow,
      notes: "Detail notes",
      ask: decisionAsk,
      supervision: {
        supervisor: "main",
        state: "needs_user",
        reviews: [{ at, verdict: "needs_user", reason: "Need decision." }],
      },
      decision_review: { review_at: at },
    };

    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      if (String(input) === `/api/v1/tasks/${narrow.id}`) return Response.json({ task: fullDetail });
      return Response.json({});
    }));

    await act(async () => {
      root.render(
        <NeedsYouParts
          task={narrow}
          status="not_started"
          rowKey={`task:${narrow.id}`}
          countsOpenAttr={{}}
          aside
        />,
      );
    });

    await vi.waitFor(() => {
      expect(host.querySelector("[data-decision-row]")).not.toBeNull();
    });
    expect(host.querySelector(`[data-waiting-task="${narrow.id}"]`)).toBeNull();
    expect(host.textContent).toContain("Canary 10%");
    expect(host.textContent).toContain("Ship all");
    expect(host.textContent).not.toContain(t("assistant-tasks.stopped_unfinished_hint"));
  });

  it("preserves hydrated decision options and an in-progress custom reply while background detail refresh is in flight", async () => {
    const narrow = makeNarrowDecision({ id: taskID("todo_narrow_revalidate") });
    const fullDetail: Todo = {
      ...narrow,
      origin: "main",
      notes: "Detail notes",
      ask: decisionAsk,
      supervision: {
        supervisor: "main",
        state: "needs_user",
        reviews: [{ at, verdict: "needs_user", reason: "Need decision." }],
      },
      decision_review: { review_at: at },
    };
    let detailCalls = 0;
    const secondRead = deferredResponse();

    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      if (String(input) === `/api/v1/tasks/${narrow.id}`) {
        detailCalls += 1;
        return detailCalls === 1 ? Response.json({ task: fullDetail }) : secondRead.promise;
      }
      return Response.json({});
    }));

    await act(async () => {
      root.render(
        <NeedsYouParts
          decision={narrow}
          rowKey={`task:${narrow.id}`}
          aside
        />,
      );
    });

    await vi.waitFor(() => {
      expect(host.querySelector("[data-decision-row]")).not.toBeNull();
    });

    // Open custom reply and type a draft answer.
    const writeBtn = host.querySelector<HTMLButtonElement>("[data-decision-write]");
    if (writeBtn) await act(async () => { writeBtn.click(); });
    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(textarea).not.toBeNull();
    const nativeSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    await act(async () => {
      nativeSetter.call(textarea, "Hold until tomorrow morning");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(textarea.value).toBe("Hold until tomorrow morning");

    // Simulate an unrelated task refresh triggering background detail revalidation (loading: true with cached data).
    await act(async () => {
      todoReadsChanged();
      await Promise.resolve();
    });
    await vi.waitFor(() => expect(detailCalls).toBe(2));

    // DecisionRow stays mounted with options and the user's draft intact instead of flashing Loading.
    expect(host.querySelector("[data-decision-row]")).not.toBeNull();
    expect(host.querySelector("[data-decision-loading]")).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Hold until tomorrow morning");

    // When a brand-new decision round arrives on the narrow row, stale cached options are not shown while hydrating.
    const nextRoundAt = "2026-12-25T13:00:00Z";
    const nextNarrow = makeNarrowDecision({
      id: taskID("todo_narrow_revalidate"),
      updated_at: nextRoundAt,
      needs: { kind: "decision", since: nextRoundAt },
    });
    await act(async () => {
      root.render(
        <NeedsYouParts
          decision={nextNarrow}
          rowKey={`task:${nextNarrow.id}`}
          aside
        />,
      );
    });
    expect(host.querySelector("[data-decision-loading]")).not.toBeNull();
    expect(host.querySelector("[data-decision-row]")).toBeNull();

    await act(async () => {
      secondRead.resolve(Response.json({
        task: {
          ...fullDetail,
          updated_at: nextRoundAt,
          needs: { kind: "decision", since: nextRoundAt },
          ask: { ...decisionAsk, asked_at: nextRoundAt },
        },
      }));
    });
    await vi.waitFor(() => {
      expect(host.querySelector("[data-decision-row]")).not.toBeNull();
    });
  });

  it("does not apply a stale dismissal receipt onto a narrow row that already advanced to a newer decision round", async () => {
    const narrowA = makeNarrowDecision({ id: taskID("todo_narrow_dismiss_race") });
    const fullA: Todo = {
      ...narrowA,
      origin: "main",
      notes: "Round A notes",
      ask: decisionAsk,
      supervision: {
        supervisor: "main",
        state: "needs_user",
        reviews: [{ at, verdict: "needs_user", reason: "Round A decision." }],
      },
      decision_review: { review_at: at },
    };
    const roundBAt = "2026-12-25T13:30:00Z";
    const narrowB = makeNarrowDecision({
      id: taskID("todo_narrow_dismiss_race"),
      updated_at: roundBAt,
      needs: { kind: "decision", since: roundBAt },
    });
    const dismissGate = deferredResponse();
    putTodo(narrowA);

    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = String(input);
      if (url === `/api/v1/tasks/${narrowA.id}` && (!init?.method || init.method === "GET")) {
        return Response.json({ task: fullA });
      }
      if (url.endsWith("/decision-dismiss") && init?.method === "POST") {
        return dismissGate.promise;
      }
      if (url.includes("/tasks") || url.includes("/todos")) {
        return Response.json({ tasks: [narrowB], todos: [narrowB] });
      }
      return Response.json({});
    }));

    await act(async () => {
      root.render(
        <NeedsYouParts
          decision={narrowA}
          rowKey={`task:${narrowA.id}`}
          aside
        />,
      );
    });
    await vi.waitFor(() => {
      expect(host.querySelector("[data-decision-row]")).not.toBeNull();
    });

    // Open the more menu and trigger Don't handle for round A.
    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-decisionrow.more")}"]`)!;
    await act(async () => { moreBtn.click(); });
    const dismissItem = [...document.querySelectorAll<HTMLButtonElement>("[role=menuitem]")]
      .find((el) => el.textContent?.startsWith(t("assistant-task-actions.dismiss_draft")))!;
    expect(dismissItem).toBeDefined();
    act(() => { dismissItem.click(); });

    // Before round A's dismiss settles, a list refresh delivers round B as a narrow TaskSummary.
    act(() => { putTodo(narrowB); });

    await act(async () => {
      dismissGate.resolve(Response.json({ review_at: at, dismissal_id: "dismiss_round_a" }));
      await Promise.resolve();
    });

    // Round A's dismissal must NOT be stamped onto round B's narrow row.
    const stored = getState().todos.find((entry) => entry.id === narrowA.id);
    expect(stored?.needs?.since).toBe(roundBAt);
    expect(stored?.decision_review).toBeUndefined();
  });

  it("resets answer admission and busy state when a narrow decision row advances directly from round A to round B", async () => {
    const id = taskID("todo_narrow_next_round");
    const narrowA = makeNarrowDecision({ id });
    const fullA: Todo = {
      ...narrowA,
      origin: "main",
      notes: "Round A",
      ask: decisionAsk,
      supervision: {
        supervisor: "main",
        state: "needs_user",
        reviews: [{ at, verdict: "needs_user", reason: "Round A decision." }],
      },
      decision_review: { review_at: at },
    };
    const roundBAt = "2026-12-25T14:00:00Z";
    const narrowB = makeNarrowDecision({
      id,
      updated_at: roundBAt,
      needs: { kind: "decision", since: roundBAt },
    });
    const fullB: Todo = {
      ...narrowB,
      origin: "main",
      notes: "Round B",
      ask: {
        ...decisionAsk,
        asked_at: roundBAt,
        verdict: "Round B rollout question",
        options: [
          { label: "Approve B", leads_to: "Proceeds with B" },
          { label: "Defer B", leads_to: "Waits for later" },
        ],
      },
      supervision: {
        supervisor: "main",
        state: "needs_user",
        reviews: [{ at: roundBAt, verdict: "needs_user", reason: "Round B decision." }],
      },
      decision_review: { review_at: roundBAt },
    };
    let currentDetail = fullA;
    const acceptPosts: unknown[] = [];

    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = String(input);
      if (url === `/api/v1/tasks/${id}` && (!init?.method || init.method === "GET")) {
        return Response.json({ task: currentDetail });
      }
      if (url.endsWith("/accept") && init?.method === "POST") {
        acceptPosts.push(JSON.parse(String(init.body)));
        return Response.json({ ok: true });
      }
      return Response.json({});
    }));

    // Mount via NeedsYouParts directly (same TaskDecision instance stays mounted across rounds).
    await act(async () => {
      root.render(<NeedsYouParts decision={narrowA} rowKey={`task:${id}`} aside />);
    });
    await vi.waitFor(() => {
      expect(host.querySelector("[data-decision-row]")).not.toBeNull();
    });

    // Answer round A.
    const optionA = host.querySelector<HTMLElement>("[data-decision-option]")!.closest("button")!;
    await act(async () => { optionA.click(); });
    expect(acceptPosts).toEqual([{ asked_at: at, option: "Canary 10%" }]);

    // Next refresh delivers round B directly without an intermediate working state.
    currentDetail = fullB;
    await act(async () => {
      todoReadsChanged();
      root.render(<NeedsYouParts decision={narrowB} rowKey={`task:${id}`} aside />);
      await Promise.resolve();
    });

    await vi.waitFor(() => {
      expect(host.textContent).toContain("Approve B");
    });

    // Round B must be answerable (busy and admission.current were reset).
    const optionB = host.querySelector<HTMLElement>("[data-decision-option]")!.closest("button")!;
    expect(optionB.disabled).toBe(false);
    await act(async () => { optionB.click(); });
    expect(acceptPosts).toEqual([
      { asked_at: at, option: "Canary 10%" },
      { asked_at: roundBAt, option: "Approve B" },
    ]);
  });
});
