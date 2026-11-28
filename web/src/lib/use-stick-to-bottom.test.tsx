// @vitest-environment jsdom
// Unit tests for the shared useStickToBottom hook used by ChatView, ConnectorThread, AgentsView, and LarkThread.
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useStickToBottom, type StickToBottomOptions } from "./use-stick-to-bottom";

type ResizeCallback = (entries: ResizeObserverEntry[]) => void;
const resizeCallbacks = new Set<ResizeCallback>();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let rafQueue: Array<{ id: number; cb: FrameRequestCallback }>;
let nextRafId = 1;
let scrollHeightValue = 2500;
let clientHeightValue = 500;
let scrollTopValue = 2000;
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

const flushRaf = async () => {
  for (let i = 0; i < 6 && rafQueue.length > 0; i++) {
    const batch = rafQueue.splice(0);
    await act(async () => {
      for (const item of batch) item.cb(performance.now());
    });
  }
};

type HookApi = ReturnType<typeof useStickToBottom>;
let api!: HookApi;

function Harness(props: StickToBottomOptions) {
  const stick = useStickToBottom(props);
  useEffect(() => {
    api = stick;
  });
  return (
    <div ref={stick.scrollRef} onScroll={stick.onScroll} data-testid="scroller">
      <div data-testid="inner">content</div>
    </div>
  );
}

beforeEach(() => {
  resizeCallbacks.clear();
  rafQueue = [];
  nextRafId = 1;
  scrollHeightValue = 2500;
  clientHeightValue = 500;
  scrollTopValue = 2000;
  scrollTopWrites = 0;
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

const mount = async (opts: Partial<StickToBottomOptions> = {}) => {
  await act(async () => root.render(<Harness resetKey="chat-1" {...opts} />));
  const sc = host.querySelector<HTMLDivElement>('[data-testid="scroller"]')!;
  installScrollProps(sc);
  act(() => api.setScroll(sc, sc.scrollHeight));
  scrollTopWrites = 0;
  return sc;
};

describe("useStickToBottom shared state machine", () => {
  it("unpins immediately on upward scroll (< 80 px), cancels pending followLater rAF, and ignores 1-2 px bounces", async () => {
    const sc = await mount();

    // Schedule rAF follow while pinned, then user wheels up 40 px before rAF fires.
    scrollHeightValue = 2800;
    act(() => api.followLater());
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      scrollTopValue = 1960;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);

    // Pending rAF must have been cancelled: flushing rAF writes nothing.
    scrollTopWrites = 0;
    await flushRaf();
    expect(scrollTopWrites).toBe(0);
    expect(scrollTopValue).toBe(1960);

    // Tiny +1 px / +2 px bounce within 80 px of bottom must NOT re-pin.
    scrollHeightValue = 2500;
    await act(async () => {
      scrollTopValue = 1961;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    await act(async () => {
      scrollTopValue = 1963;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);

    // Deliberate downward scroll (> 2 px) within 80 px re-pins.
    await act(async () => {
      scrollTopValue = 1970;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(true);
    expect(api.away).toBe(false);
  });

  it("never scrolls on ResizeObserver growth while unpinned, and follows via coalesced rAF while pinned", async () => {
    const sc = await mount();

    // Unpin via Shift+Space keyboard shortcut.
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: " ", shiftKey: true, bubbles: true }));
      scrollTopValue = 1200;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    act(() => api.markNew());
    expect(api.newSince).toBe(true);

    // ResizeObserver fires while unpinned -> zero scrollTop writes.
    scrollHeightValue = 3200;
    scrollTopWrites = 0;
    await act(async () => {
      for (const cb of resizeCallbacks) cb([]);
    });
    await flushRaf();
    expect(scrollTopWrites).toBe(0);
    expect(scrollTopValue).toBe(1200);

    // Click toEnd -> jumps to bottom, clears newSince, re-pins.
    await act(async () => api.toEnd());
    expect(scrollTopValue).toBe(2700);
    expect(api.atEnd.current).toBe(true);
    expect(api.newSince).toBe(false);

    // Multiple ResizeObserver ticks while pinned coalesce into a single rAF scrollTop write.
    scrollHeightValue = 3600;
    scrollTopWrites = 0;
    await act(async () => {
      for (const cb of resizeCallbacks) cb([]);
      for (const cb of resizeCallbacks) cb([]);
    });
    await flushRaf();
    expect(scrollTopWrites).toBe(1);
    expect(scrollTopValue).toBe(3100);
  });

  it("does not falsely re-pin when browser native overflow-anchor shifts scrollTop by +heightDelta while unpinned", async () => {
    const sc = await mount();

    // Scroll up 50 px (within 80 px of bottom, unpinned).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -50, bubbles: true }));
      scrollTopValue = 1950;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);

    // Above-viewport content grows by +200 px and native overflow-anchor shifts scrollTop by +200 px:
    // gap stays 50 px (user did NOT scroll toward bottom) -> must stay unpinned!
    await act(async () => {
      scrollHeightValue = 2700;
      scrollTopValue = 2150;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);
  });

  it("does not read scrollHeight or clientHeight on wheel events once already unpinned", async () => {
    const sc = await mount();
    // Unpin first.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      scrollTopValue = 1960;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);

    let layoutReads = 0;
    Object.defineProperty(sc, "scrollHeight", {
      configurable: true,
      get: () => {
        layoutReads += 1;
        return scrollHeightValue;
      },
    });
    Object.defineProperty(sc, "clientHeight", {
      configurable: true,
      get: () => {
        layoutReads += 1;
        return clientHeightValue;
      },
    });

    // Continuous upward wheel ticks while already unpinned must NOT trigger synchronous layout reads.
    await act(async () => {
      for (let i = 0; i < 10; i++) sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    expect(layoutReads).toBe(0);
  });

  it("stays unpinned within 80 px when above-viewport growth coincides with bottom growth or slight upward scroll (P1-1)", async () => {
    const sc = await mount();

    // Unpin at gap = 40 px (scrollTop = 1960, scrollHeight = 2500, clientHeight = 500).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      scrollTopValue = 1960;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);

    // Case (a): Above-viewport grows +100 px AND bottom streaming grows +20 px in the same frame:
    // native overflow-anchor shifts scrollTop by +100 (1960 -> 2060), scrollHeight becomes 2620, gap becomes 60 <= 80.
    // Must stay unpinned!
    await act(async () => {
      scrollHeightValue = 2620;
      scrollTopValue = 2060;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);

    // Case (b): Above-viewport grows +100 px AND user simultaneously scrolls up -25 px:
    // scrollHeight 2620 -> 2720, scrollTop 2060 -> 2135 (+75), gap = 85? Start from gap = 40 (scrollTop = 2180) first.
    await act(async () => {
      scrollHeightValue = 2720;
      scrollTopValue = 2180; // gap = 40 (simulate positioned at gap=40 without re-pinning by syncing)
      api.syncPosition(sc);
    });
    await act(async () => {
      // Above +100 px, user scrolls up -25 px -> delta = +75, heightDelta = +100, gap = 65 <= 80.
      scrollHeightValue = 2820;
      scrollTopValue = 2255;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);
  });

  it("does not fire onUserScroll or increment userScrollSeq on native overflow-anchor shifts or <= 2 px jitter (P1-2)", async () => {
    const onUserScroll = vi.fn();
    const sc = await mount({ onUserScroll });

    // Unpin at scrollTop = 1960 (gap = 40).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      scrollTopValue = 1960;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    onUserScroll.mockClear();
    const seqAfterUnpin = api.userScrollSeq.current;

    // 1) Sub-dead-zone jitter (+1 px) must NOT trigger onUserScroll or increment userScrollSeq.
    await act(async () => {
      scrollTopValue = 1961;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(onUserScroll).not.toHaveBeenCalled();
    expect(api.userScrollSeq.current).toBe(seqAfterUnpin);

    // 2) Native overflow-anchor shift (+100 px scrollTop, +100 px scrollHeight) must NOT trigger onUserScroll or increment userScrollSeq.
    await act(async () => {
      scrollHeightValue = 2600;
      scrollTopValue = 2061;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(onUserScroll).not.toHaveBeenCalled();
    expect(api.userScrollSeq.current).toBe(seqAfterUnpin);

    // 3) Genuine user scroll (-30 px, no height change) DOES trigger onUserScroll and increment userScrollSeq.
    await act(async () => {
      scrollTopValue = 2031;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(onUserScroll).toHaveBeenCalledTimes(1);
    expect(api.userScrollSeq.current).toBe(seqAfterUnpin + 1);
  });
});
