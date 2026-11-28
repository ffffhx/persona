// @vitest-environment jsdom
// Verifies LarkThread scroll pinning:
// 1) Upward scroll even < 40 px immediately unpins; incoming lark push never yanks scrollTop and shows "New messages" pill.
// 2) Content height growth while unpinned never moves scrollTop.
// 3) Cold-load jumpToLatest (!kept) respects user scrolling away while the fetch is in flight (no unconditional toEnd).
// 4) Clicking the bottom pill re-pins and resumes rAF-coalesced following.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { LarkMessage } from "../../lib/inbox";

type Listener = (msg: Record<string, unknown>) => void;
type ResizeCallback = (entries: ResizeObserverEntry[]) => void;
const { listeners, resizeCallbacks } = vi.hoisted(() => ({
  listeners: new Map<string, Set<Listener>>(),
  resizeCallbacks: new Set<ResizeCallback>(),
}));

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  return {
    ...real,
    onHubEvent: (type: string, l: Listener) => {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type)!.add(l);
      return () => void listeners.get(type)?.delete(l);
    },
  };
});

import { LarkThread } from "./LarkThread";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const msg = (n: number): LarkMessage => ({
  id: `m${n}`,
  position: String(n),
  sender_name: "Colleague",
  created_at: "2026-11-27T09:00:00Z",
  text: `Message ${n}`,
});

let host: HTMLDivElement;
let root: Root;
let rafQueue: Array<{ id: number; cb: FrameRequestCallback }>;
let nextRafId = 1;
let scrollHeightValue = 2500;
let clientHeightValue = 500;
let scrollTopValue = 0;
let scrollTopWrites = 0;
let newestMessages: LarkMessage[] = [];
let pendingLatestResolve: ((page: { messages: LarkMessage[]; has_older: boolean; has_newer: boolean }) => void) | null = null;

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

const flush = async (n = 8) => {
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

const emit = async (type: string, payload: Record<string, unknown>) => {
  await act(async () => listeners.get(type)?.forEach((l) => l({ type, ...payload })));
  await flush();
};

const triggerResize = () => {
  for (const cb of [...resizeCallbacks]) cb([]);
};

const scroller = () => host.querySelector<HTMLDivElement>("[data-lark-scroll]")!;
const jumpPill = () => host.querySelector<HTMLButtonElement>('[data-testid="lark-jump-latest"]');

beforeEach(() => {
  listeners.clear();
  resizeCallbacks.clear();
  pendingLatestResolve = null;
  newestMessages = [msg(1), msg(2), msg(3)];
  rafQueue = [];
  nextRafId = 1;
  scrollHeightValue = 2500;
  clientHeightValue = 500;
  scrollTopValue = 0;
  scrollTopWrites = 0;

  vi.stubGlobal("IntersectionObserver", class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } });
  vi.stubGlobal("ResizeObserver", class {
    cb: ResizeCallback;
    constructor(cb: ResizeCallback) {
      this.cb = cb;
      resizeCallbacks.add(cb);
    }
    observe() {}
    unobserve() {}
    disconnect() {
      resizeCallbacks.delete(this.cb);
    }
  });
  vi.stubGlobal("CSS", { escape: (v: string) => v });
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
  Element.prototype.scrollTo = vi.fn();
  localStorage.clear();

  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    let body: unknown = {};
    if (url.includes("/conversations/f1/messages?")) {
      const q = new URL(url, "http://hub").searchParams;
      if (q.get("around")) {
        body = { messages: [msg(50), msg(51), msg(52)], has_older: true, has_newer: true, older_cursor: "50", newer_cursor: "52" };
      } else if (q.get("before")) {
        body = { messages: [], has_older: false, has_newer: false };
      } else if (pendingLatestResolve) {
        const res = await new Promise<{ messages: LarkMessage[]; has_older: boolean; has_newer: boolean }>((r) => {
          pendingLatestResolve = r;
        });
        body = res;
      } else {
        body = { messages: newestMessages, has_older: false, has_newer: false };
      }
    } else if (url.includes("/read-states")) {
      body = { states: [] };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify(body), headers: new Headers() };
  }));

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("LarkThread scroll pinning", () => {
  it("unpins on upward scroll (< 40 px), never yanks on lark push or height growth, and shows New messages pill", async () => {
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Group" }} />));
    await flush();
    const sc = scroller();
    installScrollProps(sc);

    // Initially settled at bottom (2000).
    await act(async () => {
      scrollTopValue = 2000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });

    // Scroll up 25 px (previously screensFromEnd < 0.05 stayed true and yanked back!).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -25, bubbles: true }));
      scrollTopValue = 1975;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // Push a new message via hub lark event.
    scrollHeightValue = 2900;
    newestMessages = [msg(1), msg(2), msg(3), msg(4)];
    await emit("lark", { feed_ids: ["f1"] });
    await flushRaf();

    expect(scrollTopValue).toBe(1975);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");

    // Height grows while unpinned -> must NOT scroll.
    scrollHeightValue = 3400;
    await act(async () => triggerResize());
    await flushRaf();
    expect(scrollTopValue).toBe(1975);
    expect(scrollTopWrites).toBe(0);

    // Click pill -> jumps to bottom & re-pins.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(scrollTopValue).toBe(2900);
    expect(jumpPill()).toBeNull();

    // Next push while pinned follows cleanly via rAF.
    scrollHeightValue = 3800;
    newestMessages = [msg(1), msg(2), msg(3), msg(4), msg(5)];
    await emit("lark", { feed_ids: ["f1"] });
    await flushRaf();
    expect(scrollTopValue).toBe(3300);
  });

  it("does not force-scroll to bottom on cold jumpToLatest (!kept) when user scrolled while loading", async () => {
    // Open around an unread message so has_newer=true and latest.current is null (!kept).
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Group", unreadFrom: "50" }} />));
    await flush();
    const sc = scroller();
    installScrollProps(sc);

    await act(async () => {
      scrollTopValue = 600;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Arm deferred response for the cold latest fetch, then click jump-latest.
    let resolveFetch!: (p: { messages: LarkMessage[]; has_older: boolean; has_newer: boolean }) => void;
    pendingLatestResolve = (p) => resolveFetch(p);
    const pDeferred = new Promise<{ messages: LarkMessage[]; has_older: boolean; has_newer: boolean }>((r) => {
      resolveFetch = r;
    });
    vi.mocked(fetch).mockImplementationOnce(async () => ({
      ok: true,
      status: 200,
      text: async () => JSON.stringify(await pDeferred),
      headers: new Headers(),
    }) as unknown as Response);

    await act(async () => jumpPill()!.click());

    // User scrolls up while cold latest page is still in flight.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      scrollTopValue = 480;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollTopWrites = 0;

    // Now the cold latest fetch resolves -> must NOT yank scrollTop AND must NOT replace the old messages window!
    scrollHeightValue = 3000;
    resolveFetch({ messages: [msg(198), msg(199), msg(200)], has_older: true, has_newer: false });
    await flush();
    await flushRaf();

    expect(scrollTopValue).toBe(480);
    expect(scrollTopWrites).toBe(0);
    const mids = [...host.querySelectorAll("[data-mid]")].map((el) => el.getAttribute("data-mid"));
    expect(mids).toContain("m50");
    expect(mids).not.toContain("m200");
  });
});
