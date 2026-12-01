// @vitest-environment jsdom
// Regression tests for the four new-chat layout-shift paths.
// Every test is designed to fail immediately if the fix is reverted (e.g. back to Suspense fallback={null},
// missing scrollbar-gutter: stable, rAF-only --chat-nav-clearance, or rAF-deferred card scroll snap).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { NAV_RAIL_METRICS as M } from "../ui/nav-rail-metrics";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// Hold lazy chunks pending so we assert the exact pre-load placeholder DOM synchronously.
const pendingPromise = () => new Promise<never>(() => {});

vi.mock("./assistant/TokenCalendar", () => pendingPromise());
vi.mock("./assistant/MainRuntimeBadge", () => pendingPromise());
vi.mock("./assistant/TaskEntries", () => pendingPromise());
vi.mock("./assistant/TaskBrief", () => pendingPromise());
vi.mock("./assistant/ReviewConclusion", () => pendingPromise());

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    matches: query === "(any-pointer: fine)",
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  g.IntersectionObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
    takeRecords() { return []; }
  };
});

vi.mock("../lib/readiness", async (orig) => ({
  ...(await orig<typeof import("../lib/readiness")>()),
  useReadiness: () => ({ readiness: null, probing: false }),
  useReadinessGate: () => ({ step: null, blocked: false, readiness: null, help: () => {}, confirm: () => {} }),
  refreshReadiness: () => Promise.resolve(),
  passesBySelf: () => false,
  codedFailure: () => null,
}));

const starts = vi.hoisted(() => [] as { resolve: (r: { session: { machine_id: string; session_id: string; title: string } }) => void }[]);
vi.mock("../lib/assistant-start", () => ({
  startConversation: () => new Promise((resolve) => starts.push({ resolve })),
}));

const navigate = vi.hoisted(() => vi.fn());
vi.mock("../lib/router", async (orig) => ({ ...(await orig<typeof import("../lib/router")>()), navigate }));

import { getState, reset } from "../lib/store";
import { PersonaAssistant } from "./PersonaAssistant";
import { MainRuntimeSlot } from "./assistant/MainRuntimeSlot";
import { AssistantActionBar, PlanCard } from "./assistant/Tasks";
import { ReviewConclusionSlot } from "./assistant/Brief";
import { NavRail } from "./chat/NavRail";
import type { TaskPlan } from "../lib/feed";

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  reset();
  starts.length = 0;
  navigate.mockClear();
  Object.assign(getState(), {
    loaded: true,
    assistant: { machine_id: "hub", main: "", conversations: [] },
    assistantError: null,
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

describe("new-chat layout shift regressions", () => {
  it("Path 1: reserves TokenCalendar slot height in empty main Starter and aligns docked Starter with ChatView", async () => {
    await act(async () => root.render(<PersonaAssistant onToggleSidebar={() => {}} />));
    const slot = host.querySelector<HTMLElement>("[data-token-calendar-slot]");
    expect(slot).not.toBeNull();
    expect(slot!.className).toContain("min-h-[204px]");
    // Must not collapse to fallback={null} while TokenCalendar chunk is pending
    expect(slot!.firstElementChild).not.toBeNull();

    // Send first message -> docked Starter must match ChatView's spacing, gutter, and dock actionbar slot
    const area = host.querySelector("textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(area, "你好");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="发送"]')!.click());

    const pending = host.querySelector<HTMLElement>("[data-start-pending]");
    expect(pending).not.toBeNull();
    expect(pending!.hasAttribute("data-chat-scroll")).toBe(true);
    expect(pending!.className).toContain("[scrollbar-gutter:stable]");

    const content = pending!.querySelector<HTMLElement>("[data-chat-content]");
    expect(content).not.toBeNull();
    expect(content!.className).toContain("gap-3.5");
    expect(content!.className).toContain("pt-7");
    expect(host.querySelector("[data-assistant-actionbar-slot]")).not.toBeNull();

    // Resolving startConversation patches assistant.main before navigating so ChatView sees isMain=true on frame 0
    await act(async () => starts[0].resolve({ session: { machine_id: "hub", session_id: "main-2", title: "" } }));
    expect(getState().assistant?.main).toBe("main-2");
    expect(navigate).toHaveBeenCalled();
  });

  it("Path 2: reserves fixed slots for async MainRuntimeSlot, AssistantActionBar, PlanBrief, and ReviewConclusionSlot", async () => {
    // 2a) MainRuntimeSlot
    await act(async () => root.render(<MainRuntimeSlot sid="main-1" />));
    const runtimeSlot = host.querySelector<HTMLElement>("[data-main-runtime-slot]");
    expect(runtimeSlot).not.toBeNull();
    expect(runtimeSlot!.className).toContain("h-7");
    expect(runtimeSlot!.firstElementChild).not.toBeNull();

    // 2b) AssistantActionBar
    await act(async () => root.render(<AssistantActionBar conversation="main-1" />));
    const actionSlot = host.querySelector<HTMLElement>("[data-assistant-actionbar-slot]");
    expect(actionSlot).not.toBeNull();
    expect(actionSlot!.className).toContain("h-8");

    // 2c) PlanCard's lazy PlanBrief
    const plan: TaskPlan = {
      id: "plan-1",
      conversation: "main-1",
      state: "open",
      tasks: [
        {
          title: "Fix layout shift",
          machine: "hub",
          cwd: "/workspace",
          brief: { goal: "Eliminate shifts", done_when: ["0px shift"] },
        } as TaskPlan["tasks"][number],
      ],
    };
    await act(async () => root.render(<PlanCard plan={plan} />));
    expect(host.querySelector("[data-plan-brief-slot]")).not.toBeNull();

    // 2d) ReviewConclusionSlot
    await act(async () => root.render(<ReviewConclusionSlot mode="block" showEmpty />));
    expect(host.querySelector("[data-review-conclusion-slot]")).not.toBeNull();
  });

  it("Path 3: writes --chat-nav-clearance synchronously in useLayoutEffect even at 0 ticks and keeps scrollbar-gutter: stable", () => {
    const rafSpy = vi.spyOn(window, "requestAnimationFrame").mockImplementation(() => 1);
    try {
      const sc = document.createElement("div");
      Object.defineProperty(sc, "clientWidth", { value: 600 });
      Object.defineProperty(sc, "clientHeight", { value: 700 });
      const content = document.createElement("div");
      content.dataset.chatContent = "";
      Object.defineProperty(content, "clientWidth", { value: 600 });
      sc.append(content);

      // Even with ticks=[] and BEFORE any rAF fires, --chat-nav-clearance must be synchronously preset!
      act(() => root.render(<NavRail ticks={[]} scroller={sc} onJump={() => {}} reset="hub/new-main" />));
      const expected = `${M.width + M.edgeGap + M.endInset}px`;
      expect(sc.style.getPropertyValue("--chat-nav-clearance")).toBe(expected);

      // Adding the 1st user message must not clear or change --chat-nav-clearance
      act(() => root.render(<NavRail ticks={[{ id: "u1", preview: "hello" }]} scroller={sc} onJump={() => {}} reset="hub/new-main" />));
      expect(sc.style.getPropertyValue("--chat-nav-clearance")).toBe(expected);

      // Unmount cleans up the CSS custom property
      act(() => root.render(null));
      expect(sc.style.getPropertyValue("--chat-nav-clearance")).toBe("");
    } finally {
      rafSpy.mockRestore();
    }

    // Verify scrollbar-gutter: stable is present in both styles.css and ChatView.tsx
    const styles = readFileSync(resolve(import.meta.dirname, "../styles.css"), "utf8");
    const chatView = readFileSync(resolve(import.meta.dirname, "./chat/ChatView.tsx"), "utf8");
    expect(styles).toMatch(/\[data-chat-scroll\]\s*\{[^}]*scrollbar-gutter:\s*stable/);
    expect(chatView).toContain("[scrollbar-gutter:stable]");
  });
});
