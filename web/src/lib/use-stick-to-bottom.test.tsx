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
  it("lets the glide own anchoring only until landing or a real wheel interruption", async () => {
    vi.stubGlobal("matchMedia", () => ({ matches: false }));
    const sc = await mount();
    sc.style.overflowAnchor = "auto";
    act(() => api.follow(false));
    api.glideTo(() => sc.scrollTop);
    expect(sc.style.overflowAnchor).toBe("none");
    await flushRaf();
    expect(sc.style.overflowAnchor).toBe("auto");
    api.glideTo(() => 0);
    expect(sc.style.overflowAnchor).toBe("none");
    act(() => { sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -100 })); });
    expect(api.gliding.current).toBeNull();
    expect(sc.style.overflowAnchor).toBe("auto");
    expect(api.atEnd.current).toBe(false);
  });

  it("ignores up to one CSS pixel after clamping, including repeated resize and explicit writes", async () => {
    const sc = await mount();
    for (const gap of [0.125, 0.25, 1]) {
      scrollTopValue = 2000 - gap;
      act(() => { for (const cb of resizeCallbacks) cb([]); api.setScroll(sc, sc.scrollHeight); });
      await flushRaf();
      expect(scrollTopWrites).toBe(0);
    }
    scrollTopValue = 1998.875;
    act(() => api.followLater());
    await flushRaf();
    expect(scrollTopWrites).toBe(1);
  });

  it("gives a prepend exclusive ownership until completion or a newer reader intent", async () => {
    await mount();
    const first = api.beginEarlier();
    const second = api.beginEarlier();
    first();
    scrollHeightValue += 100;
    act(() => api.followLater());
    await flushRaf();
    expect(scrollTopWrites).toBe(0);
    second();
    expect(api.atEnd.current).toBe(true);
    const stale = api.beginEarlier();
    act(() => api.follow(false));
    stale();
    expect(api.atEnd.current).toBe(false);
    act(() => api.toEnd());
    expect(api.atEnd.current).toBe(true);
  });

  it("unpins immediately on upward scroll (< 80 px), cancels pending followLater rAF, and never auto-repins on downward scroll", async () => {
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

    // Downward scroll (> 2 px) within 80 px — and even all the way to gap = 0 — must NOT auto re-pin.
    await act(async () => {
      scrollTopValue = 1970;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);

    await act(async () => {
      scrollTopValue = 2000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);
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

  it("stays unpinned across content shrink, downward scroll within 80 px, and resize until explicit toEnd or resetKey change", async () => {
    const sc = await mount();

    // Unpin via upward scroll within 80 px (gap = 50).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -50, bubbles: true }));
      scrollTopValue = 1950;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);

    // Content shrinks / card collapses so gap closes to 0 and browser clamps scrollTop: must stay unpinned.
    scrollTopWrites = 0;
    await act(async () => {
      scrollHeightValue = 2400;
      scrollTopValue = 1900;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
      for (const cb of resizeCallbacks) cb([]);
    });
    await flushRaf();
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);
    expect(scrollTopWrites).toBe(0);

    // Subsequent growth must NOT pull back to bottom.
    await act(async () => {
      scrollHeightValue = 2800;
      for (const cb of resizeCallbacks) cb([]);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(1900);
    expect(scrollTopWrites).toBe(0);

    // Switching resetKey resets to pinned by default.
    await act(async () => root.render(<Harness resetKey="chat-2" />));
    expect(api.atEnd.current).toBe(true);
    expect(api.away).toBe(false);
  });

  it("stays pinned when a card collapses and streaming grows in the same frame before scroll event arrives (blind review #1)", async () => {
    const sc = await mount();

    // Start pinned flush at bottom: scrollHeight=2700, clientHeight=500, scrollTop=2200 (gap=0).
    scrollHeightValue = 2700;
    act(() => api.setScroll(sc, 2700));
    expect(scrollTopValue).toBe(2200);
    expect(api.atEnd.current).toBe(true);

    // 1) Card collapses -200 px (scrollHeight -> 2500, browser clamps scrollTop -> 2000), and BEFORE scroll event
    // arrives, streaming grows +100 px (scrollHeight -> 2600, gap = 100). Next rAF must NOT unpin!
    scrollHeightValue = 2600;
    scrollTopValue = 2000;
    act(() => api.followLater());
    await flushRaf();
    expect(api.atEnd.current).toBe(true);
    expect(api.away).toBe(false);
    expect(scrollTopValue).toBe(2100);

    // 2) Same scenario when delayed scroll event fires BEFORE followLater rAF.
    scrollHeightValue = 2700;
    act(() => api.setScroll(sc, 2700));
    expect(scrollTopValue).toBe(2200);

    scrollHeightValue = 2600;
    scrollTopValue = 2000;
    await act(async () => {
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(true);
    expect(api.away).toBe(false);
    await flushRaf();
    expect(scrollTopValue).toBe(2100);

    // 3) ResizeObserver observes the intermediate shrink clamp (2700 -> 2500, scrollTop=2000, gap=0),
    // then streaming grows +300 px (net growth to 2800) before rAF/scroll -> must stay pinned and follow to 2300.
    scrollHeightValue = 2700;
    act(() => api.setScroll(sc, 2700));
    scrollHeightValue = 2500;
    scrollTopValue = 2000;
    await act(async () => {
      for (const cb of resizeCallbacks) cb([]);
    });
    scrollHeightValue = 2800;
    await act(async () => {
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    await flushRaf();
    expect(api.atEnd.current).toBe(true);
    expect(api.away).toBe(false);
    expect(scrollTopValue).toBe(2300);

    // 4) Card collapses (-200 -> 2500, browser clamps scrollTop -> 2000), streaming chunk 1 grows +100 (-> 2600)
    // and layout check runs readerAlreadyLeft + schedules followLater, then streaming chunk 2 grows +150 (-> 2750,
    // net taller than the original 2700) BEFORE the followLater rAF fires -> must still stay pinned and follow to 2250.
    scrollHeightValue = 2700;
    act(() => api.setScroll(sc, 2700));
    expect(scrollTopValue).toBe(2200);

    scrollHeightValue = 2600;
    scrollTopValue = 2000;
    let leftOnChunk1 = true;
    act(() => {
      leftOnChunk1 = api.readerAlreadyLeft(sc);
      api.followLater();
    });
    expect(leftOnChunk1).toBe(false);
    expect(api.atEnd.current).toBe(true);

    scrollHeightValue = 2750;
    await flushRaf();
    expect(api.atEnd.current).toBe(true);
    expect(api.away).toBe(false);
    expect(scrollTopValue).toBe(2250);
  });

  it("unpins immediately when a single continuous touch reverses from downward scroll to upward history drag", async () => {
    const sc = await mount();
    const touchEv = (type: string, y: number) => {
      const ev = new Event(type, { bubbles: true }) as TouchEvent;
      Object.defineProperty(ev, "touches", { value: type === "touchend" ? [] : [{ clientY: y }] });
      return ev;
    };
    await act(async () => {
      sc.dispatchEvent(touchEv("touchstart", 400));
      sc.dispatchEvent(touchEv("touchmove", 260)); // dragged finger up (scrolling down)
      sc.dispatchEvent(touchEv("touchmove", 320)); // reversed +60px downward without lifting finger
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);
  });

  it("prevents shrink-clamp visual shift via bottom cushion when composer shrinks near bottom while unpinned, and clears on growth or toEnd", async () => {
    await act(async () => root.render(<Harness resetKey="chat-cushion" />));
    const sc = host.querySelector<HTMLDivElement>('[data-testid="scroller"]')!;
    let baseScrollHeight = 2500;
    Object.defineProperty(sc, "scrollHeight", {
      configurable: true,
      get: () => baseScrollHeight + (parseFloat(sc.style.paddingBottom) || 0),
    });
    Object.defineProperty(sc, "clientHeight", { configurable: true, get: () => clientHeightValue });
    Object.defineProperty(sc, "scrollTop", {
      configurable: true,
      get: () => scrollTopValue,
      set: (v: number) => {
        const max = Math.max(0, sc.scrollHeight - clientHeightValue);
        scrollTopValue = Math.max(0, Math.min(max, v));
      },
    });
    act(() => api.setScroll(sc, 2000));

    // Scroll up 45 px from bottom (gap = 45, unpinned).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -45, bubbles: true }));
      scrollTopValue = 1955;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(api.atEnd.current).toBe(false);
    expect(api.away).toBe(true);

    // Composer shrinks by 105 px -> clientHeight grows 500 -> 605, browser clamps scrollTop 1955 -> 1895.
    clientHeightValue = 605;
    scrollTopValue = 1895;
    await act(async () => {
      for (const cb of resizeCallbacks) cb([]);
    });
    // Cushion of 60 px keeps scrollTop strictly at 1955 (0 px visual shift).
    expect(sc.style.paddingBottom).toBe("60px");
    expect(sc.style.getPropertyValue("--chat-sticky-bottom")).toBe("-60px");
    expect(scrollTopValue).toBe(1955);
    expect(api.away).toBe(true);

    // Content grows by +40 px -> cushion shrinks 60 -> 20 px, scrollTop stays 1955.
    baseScrollHeight = 2540;
    await act(async () => {
      for (const cb of resizeCallbacks) cb([]);
    });
    expect(sc.style.paddingBottom).toBe("20px");
    expect(sc.style.getPropertyValue("--chat-sticky-bottom")).toBe("-20px");
    expect(scrollTopValue).toBe(1955);

    // Clicking Jump to bottom clears cushion immediately and scrolls to true bottom (2540 - 605 = 1935).
    await act(async () => api.toEnd());
    expect(sc.style.paddingBottom).toBe("");
    expect(sc.style.getPropertyValue("--chat-sticky-bottom")).toBe("");
    expect(scrollTopValue).toBe(1935);
    expect(api.atEnd.current).toBe(true);
  });
});
