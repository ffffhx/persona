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
import { getState, reset } from "../../lib/store";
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

    const ownerDecidesWithoutNeeds = makeNarrowDecision({ needs: undefined });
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
});
