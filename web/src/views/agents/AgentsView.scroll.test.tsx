// @vitest-environment jsdom
// Verifies AgentsView (AgentSessionView) scroll pinning: scrolling up even < 80 px immediately unpins,
// incoming messages & content growth never yank scrollTop while unpinned, "New messages" pill is shown,
// and clicking the pill jumps back to bottom and resumes rAF-coalesced following.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentMessage, AgentSession } from "../../lib/agents";

type ResizeCallback = (entries: ResizeObserverEntry[]) => void;
const resizeState = vi.hoisted(() => ({
  callbacks: new Set<ResizeCallback>(),
}));

const state = vi.hoisted(() => ({
  messages: [] as AgentMessage[],
  listeners: new Set<(ids: string[]) => void>(),
}));

const session: AgentSession = {
  id: "agent-1",
  title: "Personal Agent",
  provider: "lark",
  canSend: true,
  unreadCount: 0,
  rankTimeMs: 1,
} as AgentSession;

vi.mock("../../lib/agents", async (original) => ({
  ...(await original<typeof import("../../lib/agents")>()),
  useAgentList: () => ({ sessions: [session], loaded: true, error: "", hints: [], sources: null }),
  fetchHiddenSessions: async () => [],
  fetchMessages: async () => ({ messages: state.messages, hasMore: false, session }),
  markRead: async () => {},
  setLocalRead: () => {},
  onAgentsChanged: (fn: (ids: string[]) => void) => {
    state.listeners.add(fn);
    return () => state.listeners.delete(fn);
  },
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  useStore: <T,>(select: (s: { features: string[] }) => T): T => select({ features: [] }),
}));
vi.mock("./PagedSessionList", () => ({ PagedSessionList: () => null }));

import { AgentsView } from "./AgentsView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const msg = (id: string, text: string): AgentMessage => ({
  externalId: id,
  role: "assistant",
  createTimeMs: Date.now(),
  blocks: [{ type: "text", text }],
} as unknown as AgentMessage);

let host: HTMLDivElement;
let root: Root;
let rafQueue: Array<{ id: number; cb: FrameRequestCallback }>;
let nextRafId = 1;
let scrollHeightValue = 2500;
let clientHeightValue = 500;
let scrollTopValue = 0;
let scrollTopWrites = 0;

function installScrollProps(el: HTMLDivElement) {
  Object.defineProperty(el, "scrollHeight", { configurable: true, get: () => scrollHeightValue });
  Object.defineProperty(el, "clientHeight", { configurable: true, get: () => clientHeightValue });
  Object.defineProperty(el, "scrollTop", {
    configurable: true,
    get: () => scrollTopValue,
    set: (v: number) => {
      scrollTopWrites += 1;
      scrollTopValue = Math.max(0, Math.min(scrollHeightValue - clientHeightValue, Number(v)));
    },
  });
}

const flush = async (n = 6) => {
  for (let i = 0; i < n; i++) await act(async () => { await Promise.resolve(); });
};

const flushRaf = async () => {
  for (let i = 0; i < 6 && rafQueue.length > 0; i++) {
    const batch = rafQueue.splice(0);
    await act(async () => {
      for (const item of batch) item.cb(performance.now());
    });
  }
};

const triggerResize = () => {
  for (const cb of [...resizeState.callbacks]) cb([]);
};

const scroller = () => host.querySelector<HTMLDivElement>("[data-agent-scroll]")!;
const jumpPill = () => host.querySelector<HTMLButtonElement>("[data-jump-pill]");

beforeEach(() => {
  resizeState.callbacks.clear();
  state.listeners.clear();
  state.messages = [msg("m1", "Hello"), msg("m2", "World")];
  rafQueue = [];
  nextRafId = 1;
  scrollHeightValue = 2500;
  clientHeightValue = 500;
  scrollTopValue = 0;
  scrollTopWrites = 0;
  vi.stubGlobal("ResizeObserver", class {
    cb: ResizeCallback;
    constructor(cb: ResizeCallback) {
      this.cb = cb;
      resizeState.callbacks.add(cb);
    }
    observe() {}
    unobserve() {}
    disconnect() {
      resizeState.callbacks.delete(this.cb);
    }
  });
  vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
    const id = nextRafId++;
    rafQueue.push({ id, cb });
    return id;
  });
  vi.stubGlobal("cancelAnimationFrame", (id: number) => {
    rafQueue = rafQueue.filter((x) => x.id !== id);
  });

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("AgentsView scroll pinning", () => {
  it("unpins on upward scroll even < 80 px, never yanks on new messages or height growth, and shows New messages pill", async () => {
    act(() => root.render(<AgentsView id="agent-1" onToggleSidebar={() => {}} />));
    await flush();
    const sc = scroller();
    installScrollProps(sc);

    // Position at bottom (2000).
    await act(async () => {
      scrollTopValue = 2000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });

    // Scroll up 35 px (inside 80 px threshold) -> previously stick stayed true! Must unpin immediately.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -35, bubbles: true }));
      scrollTopValue = 1965;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // New agent message arrives via hub broadcast.
    scrollHeightValue = 2900;
    state.messages = [...state.messages, msg("m3", "Background reply arrived")];
    await act(async () => {
      for (const fn of state.listeners) fn(["agent-1"]);
    });
    await flush();
    await flushRaf();

    expect(scrollTopValue).toBe(1965);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");

    // Content height grows while unpinned -> must NOT scroll.
    scrollHeightValue = 3400;
    await act(async () => triggerResize());
    await flushRaf();
    expect(scrollTopValue).toBe(1965);
    expect(scrollTopWrites).toBe(0);

    // Sending a message while unpinned -> must NOT jump to bottom or hide JumpPill.
    const box = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Follow-up while reading");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const sendBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => !b.disabled && b.closest("form"));
    if (sendBtn) {
      await act(async () => sendBtn.click());
      await flush();
      await flushRaf();
      expect(scrollTopValue).toBe(1965);
      expect(scrollTopWrites).toBe(0);
      expect(jumpPill()).not.toBeNull();
    }

    // Click pill -> jumps to bottom & re-pins.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(scrollTopValue).toBe(2900);
    expect(jumpPill()).toBeNull();

    // Next message while pinned follows cleanly.
    scrollHeightValue = 3800;
    state.messages = [...state.messages, msg("m4", "Pinned follow reply")];
    await act(async () => {
      for (const fn of state.listeners) fn(["agent-1"]);
    });
    await flush();
    await flushRaf();
    expect(scrollTopValue).toBe(3300);
  });
});
