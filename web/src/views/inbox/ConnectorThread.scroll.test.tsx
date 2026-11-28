// @vitest-environment jsdom
// Verifies ConnectorThread (ChatThread) scroll pinning: upward scroll unpins even within 80 px,
// incoming messages & content height growth never yank scrollTop while unpinned, "New messages" pill appears,
// and clicking the pill jumps back to bottom and resumes rAF-coalesced following.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ThreadMessage, ThreadPage } from "../../lib/connectors";
import type { InboxItem } from "../../lib/inbox";

type ResizeCallback = (entries: ResizeObserverEntry[]) => void;
const resizeState = vi.hoisted(() => ({
  callbacks: new Set<ResizeCallback>(),
}));

const pages = vi.hoisted(() => ({
  newest: null as ThreadPage | null,
  older: null as (() => Promise<ThreadPage>) | null,
}));

vi.mock("../../lib/connectors", async (original) => ({
  ...(await original<typeof import("../../lib/connectors")>()),
  loadThread: (_id: string, _thread: string, before?: string) => (before && pages.older ? pages.older() : Promise.resolve(pages.newest)),
  replyInThread: () => Promise.resolve({ ok: true }),
}));
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

import { ConnectorBody } from "./ConnectorThread";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const msg = (id: string): ThreadMessage => ({
  id,
  at: "2026-11-27T09:00:00Z",
  sender: { id: "u1", name: "Alice" },
  text: `Message ${id}`,
});

const baseItem: InboxItem = {
  id: "chat:1",
  source: "telegram",
  kind: "group",
  account: "telegram",
  account_name: "Telegram",
  title: "Team Chat",
  preview: "",
  count: 1,
  updated_at: "2026-11-27T09:00:00Z",
  connector: { thread: "t1" },
} as InboxItem;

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

const scroller = () => host.querySelector<HTMLDivElement>("[data-connector-scroll]")!;
const jumpPill = () => host.querySelector<HTMLButtonElement>("[data-jump-pill]");

beforeEach(() => {
  resizeState.callbacks.clear();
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
  Element.prototype.scrollIntoView = vi.fn();

  pages.newest = {
    chat: { id: "g1", name: "Team Chat", kind: "group", reply: "send" },
    messages: [msg("m1"), msg("m2"), msg("m3")],
  };

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("ConnectorThread scroll pinning", () => {
  it("never drags back to bottom on new message or height growth after scrolling up (even < 80 px)", async () => {
    act(() => root.render(<ConnectorBody item={baseItem} />));
    await flush();
    const sc = scroller();
    installScrollProps(sc);

    // Settle at bottom initially (max = 2000).
    await act(async () => {
      scrollTopValue = 2000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });

    // User scrolls up by only 40 px (within 80 px threshold) -> must unpin immediately.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      scrollTopValue = 1960;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // New message arrives (item.updated_at triggers reload).
    scrollHeightValue = 2900;
    pages.newest = {
      chat: { id: "g1", name: "Team Chat", kind: "group", reply: "send" },
      messages: [msg("m1"), msg("m2"), msg("m3"), msg("m4")],
    };
    act(() => root.render(<ConnectorBody item={{ ...baseItem, updated_at: "2026-11-27T09:01:00Z" }} />));
    await flush();
    await flushRaf();

    expect(scrollTopValue).toBe(1960);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");

    // Content height grows (e.g. image finishes loading) while unpinned -> must NOT scroll.
    scrollHeightValue = 3400;
    await act(async () => triggerResize());
    await flushRaf();
    expect(scrollTopValue).toBe(1960);
    expect(scrollTopWrites).toBe(0);

    // Clicking "New messages" jumps to bottom, hides pill, and resumes auto-follow.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(scrollTopValue).toBe(2900);
    expect(jumpPill()).toBeNull();

    // Next message while pinned follows via rAF.
    scrollHeightValue = 3700;
    pages.newest = {
      chat: { id: "g1", name: "Team Chat", kind: "group", reply: "send" },
      messages: [msg("m1"), msg("m2"), msg("m3"), msg("m4"), msg("m5")],
    };
    act(() => root.render(<ConnectorBody item={{ ...baseItem, updated_at: "2026-11-27T09:02:00Z" }} />));
    await flush();
    await flushRaf();
    expect(scrollTopValue).toBe(3200);
  });

  it("does not let concurrent bottom messages during loadOlder drag scrollTop downward (Round-2 P1-5)", async () => {
    let resolveOlder!: (p: ThreadPage) => void;
    pages.newest = {
      chat: { id: "g1", name: "Team Chat", kind: "group", reply: "send" },
      messages: [msg("m10"), msg("m11"), msg("m12")],
      before: "m10",
    };
    pages.older = () => new Promise<ThreadPage>((r) => { resolveOlder = r; });

    act(() => root.render(<ConnectorBody item={baseItem} />));
    await flush();
    const sc = scroller();
    installScrollProps(sc);

    // Scroll up near top (scrollTop = 120) and click "Load older".
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 120;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    const olderBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("更早") || b.textContent?.includes("older"));
    expect(olderBtn).toBeTruthy();
    await act(async () => olderBtn!.click());
    scrollTopWrites = 0;

    // A new message arrives at the BOTTOM (+450 px) BEFORE older messages resolve -> must NOT drag scrollTop down!
    scrollHeightValue = 2950;
    pages.newest = {
      chat: { id: "g1", name: "Team Chat", kind: "group", reply: "send" },
      messages: [msg("m10"), msg("m11"), msg("m12"), msg("m13")],
      before: "m10",
    };
    act(() => root.render(<ConnectorBody item={{ ...baseItem, updated_at: "2026-11-27T09:01:00Z" }} />));
    await flush();
    await flushRaf();
    expect(scrollTopValue).toBe(120);
    expect(scrollTopWrites).toBe(0);

    // Now older history actually prepends at top (+600 px) -> compensates by ONLY +600 (120 -> 720), NOT 120 + 450 + 600!
    scrollHeightValue = 3550;
    resolveOlder({
      chat: { id: "g1", name: "Team Chat", kind: "group", reply: "send" },
      messages: [msg("m8"), msg("m9")],
    });
    await flush();
    await flushRaf();
    expect(scrollTopValue).toBe(720);
  });
});
