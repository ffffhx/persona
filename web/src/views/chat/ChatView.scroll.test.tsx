// @vitest-environment jsdom
// Verifies ChatView auto-scroll pinning (80 px threshold), never yanking the reader back while reading history across
// all non-streaming and streaming paths (new messages, feed/task cards, height growth, resize, initial mount/chat switch,
// in-flight loadEarlier, disclosure unfold), "New messages" pill visibility & jump-to-bottom behavior, and rAF coalescing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { Item, Session } from "../../lib/types";

type ResizeCallback = (entries: ResizeObserverEntry[]) => void;
const resizeState = vi.hoisted(() => ({
  callbacks: new Set<ResizeCallback>(),
  observed: new Map<Element, Set<ResizeCallback>>(),
}));

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class {
    cb: ResizeCallback;
    constructor(cb: ResizeCallback) {
      this.cb = cb;
      resizeState.callbacks.add(cb);
    }
    observe(el: Element) {
      let set = resizeState.observed.get(el);
      if (!set) resizeState.observed.set(el, (set = new Set()));
      set.add(this.cb);
    }
    unobserve(el: Element) {
      resizeState.observed.get(el)?.delete(this.cb);
    }
    disconnect() {
      resizeState.callbacks.delete(this.cb);
      for (const set of resizeState.observed.values()) set.delete(this.cb);
    }
  };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  g.CSS ??= { escape: (s: string) => s.replace(/["\\]/g, "\\$&") };
});

const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  firstRead: true,
  error: "",
  hasMore: false,
  loadingEarlier: false,
  loadEarlier: vi.fn(async () => {}),
  expandFold: vi.fn(async () => {}),
  streaming: "",
  notLive: false,
  reload: vi.fn(),
  history: undefined,
}));

const feedStore = vi.hoisted(() => ({
  feeds: {} as Record<string, FeedItem[]>,
  plans: {},
  taskCards: {},
  later: new Set<string>(),
  routes: {},
}));

vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/feed", async (importOriginal) => {
  const orig = await importOriginal<typeof import("../../lib/feed")>();
  return {
    ...orig,
    useFeed: <T,>(sel: (s: typeof feedStore) => T) => sel(feedStore),
    getFeedState: () => feedStore,
    loadFeed: vi.fn(async () => {}),
    loadToday: vi.fn(async () => {}),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "persona", mid: "m", sid: "s" }) }));

const { ChatView } = await import("./ChatView");
const { reset, upsertSession } = await import("../../lib/store");
const { t } = await import("../../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const baseItems: Item[] = [
  { id: "u1#0", seq: 1, role: "user", kind: "text", text: "First question", ts: "2026-11-27T00:00:00Z" },
  { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "First answer", ts: "2026-11-27T00:01:00Z" },
  { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Second question", ts: "2026-11-27T00:02:00Z" },
  { id: "a2#0", seq: 4, role: "assistant", kind: "text", text: "Second answer", ts: "2026-11-27T00:03:00Z" },
];

let host: HTMLDivElement;
let root: Root;
let rafQueue: Array<{ id: number; cb: FrameRequestCallback }>;
let nextRafId = 1;
let nowMs = 1000;
let scrollHeightValue = 2500;
let clientHeightValue = 500;
let scrollTopValue = 0;
let scrollTopWrites = 0;

function installRafQueue() {
  rafQueue = [];
  nextRafId = 1;
  nowMs = 1000;
  vi.spyOn(performance, "now").mockImplementation(() => nowMs);
  vi.stubGlobal("requestAnimationFrame", vi.fn((cb: FrameRequestCallback) => {
    const id = nextRafId++;
    rafQueue.push({ id, cb });
    return id;
  }));
  vi.stubGlobal("cancelAnimationFrame", vi.fn((id: number) => {
    rafQueue = rafQueue.filter((item) => item.id !== id);
  }));
}

async function flushRaf(maxFrames = 10, stepMs = 400) {
  for (let i = 0; i < maxFrames && rafQueue.length > 0; i++) {
    nowMs += stepMs;
    const batch = rafQueue.splice(0, rafQueue.length);
    await act(async () => {
      for (const { cb } of batch) cb(nowMs);
    });
  }
}

const scroller = () => host.querySelector<HTMLDivElement>("[data-chat-scroll]")!;
const jumpPill = () => host.querySelector<HTMLButtonElement>("[data-jump-pill]");

function attachScrollMetrics(sc: HTMLDivElement) {
  scrollHeightValue = 2500;
  clientHeightValue = 500;
  scrollTopValue = 2000;
  scrollTopWrites = 0;
  Object.defineProperty(sc, "scrollHeight", { configurable: true, get: () => scrollHeightValue });
  Object.defineProperty(sc, "clientHeight", { configurable: true, get: () => clientHeightValue });
  Object.defineProperty(sc, "scrollTop", {
    configurable: true,
    get: () => scrollTopValue,
    set: (v: number) => {
      const max = Math.max(0, scrollHeightValue - clientHeightValue);
      scrollTopValue = Math.max(0, Math.min(max, v));
      scrollTopWrites++;
    },
  });
}

function triggerContentResize() {
  const sc = scroller();
  const content = sc.querySelector("[data-chat-content]") ?? sc.firstElementChild;
  if (!content) return;
  const cbs = resizeState.observed.get(content);
  if (!cbs) return;
  const entry = { target: content, contentRect: { height: scrollHeightValue } } as unknown as ResizeObserverEntry;
  for (const cb of cbs) cb([entry]);
}

function triggerViewportResize() {
  const sc = scroller();
  const cbs = resizeState.observed.get(sc);
  if (!cbs) return;
  const entry = { target: sc, contentRect: { height: clientHeightValue } } as unknown as ResizeObserverEntry;
  for (const cb of cbs) cb([entry]);
}

async function mountChat(sid = "s") {
  await act(async () => {
    root.render(<ChatView mid="m" sid={sid} assistant onToggleSidebar={() => {}} />);
  });
  const sc = scroller();
  attachScrollMetrics(sc);
  // Settle initial bottom state
  transcript.items = [...baseItems];
  await act(async () => {
    root.render(<ChatView mid="m" sid={sid} assistant onToggleSidebar={() => {}} />);
  });
  await flushRaf();
  scrollTopWrites = 0;
}

beforeEach(() => {
  localStorage.clear();
  resizeState.callbacks.clear();
  resizeState.observed.clear();
  installRafQueue();
  transcript.items = [...baseItems];
  transcript.streaming = "";
  transcript.hasMore = false;
  transcript.loadingEarlier = false;
  transcript.loadEarlier = vi.fn(async () => {});
  feedStore.feeds = {};
  upsertSession({
    machine_id: "m",
    session_id: "s",
    title: "Persona 主对话",
    status: "working",
    state: "working",
    agent: "assistant",
    cwd: "/work",
  } as Session);
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("ChatView scroll pinning and new-messages pill", () => {
  it("auto-follows streaming chunks when pinned at bottom and coalesces multiple chunks into one rAF", async () => {
    await mountChat();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2000);

    // Three rapid streaming chunks arrive before the next animation frame.
    scrollHeightValue = 2620;
    transcript.streaming = "chunk 1";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    scrollHeightValue = 2740;
    transcript.streaming = "chunk 1 chunk 2";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    scrollHeightValue = 2900;
    transcript.streaming = "chunk 1 chunk 2 chunk 3";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));

    // No synchronous scrollTop thrashing happened per chunk before the frame runs.
    expect(scrollTopWrites).toBe(0);

    await flushRaf();
    expect(scrollTopWrites).toBe(1);
    expect(scrollTopValue).toBe(2400); // 2900 - 500
    expect(jumpPill()).toBeNull();
  });

  it("never pulls the view back down when the user scrolls up by wheel even within 8 px of bottom", async () => {
    await mountChat();
    const sc = scroller();

    // User starts scrolling up by 4 px (still within the old 8 px REPIN_AT_BOTTOM zone!).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -4, bubbles: true }));
      scrollTopValue = 1996;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });

    // Streaming chunks keep pouring in.
    scrollHeightValue = 3200;
    transcript.streaming = "streaming reply line 1\nline 2\nline 3";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();

    // Reading position did not move a single pixel.
    expect(scrollTopValue).toBe(1996);
    expect(jumpPill()?.textContent).toContain(t("lib-disclosure.new_messages"));
    expect(jumpPill()?.dataset.newMessages).toBe("true");
  });

  it("unpins when scrolled more than 80 px above bottom via scrollbar without pointerdown and stays still on new messages", async () => {
    await mountChat();
    const sc = scroller();

    // Native overlay scrollbar drag upward (> 80 px gap) without wheel or pointerdown.
    await act(async () => {
      scrollTopValue = 1919; // gap = 2500 - 1919 - 500 = 81 > 80
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // New assistant message arrives.
    scrollHeightValue = 3100;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "Brand new message", ts: "2026-11-27T00:04:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();

    // Must not jump back down.
    expect(scrollTopValue).toBe(1919);
    expect(jumpPill()?.textContent).toContain(t("lib-disclosure.new_messages"));
  });

  it("shows the new-messages button while unpinned, jumps to bottom & re-pins on click, and hides the button", async () => {
    await mountChat();
    const sc = scroller();

    // Scroll up into history.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      scrollTopValue = 1100;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    expect(jumpPill()?.dataset.newMessages).toBeUndefined();

    // Streaming output arrives while reading history -> pill switches to "有新消息".
    scrollHeightValue = 3000;
    transcript.streaming = "New streaming content";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(1100);
    expect(jumpPill()?.textContent).toContain(t("lib-disclosure.new_messages"));
    expect(jumpPill()?.dataset.newMessages).toBe("true");

    // Clicking the pill jumps back to bottom, hides the button, and re-enables auto-follow.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2500); // 3000 - 500

    // Subsequent streaming chunks auto-follow again.
    scrollHeightValue = 3300;
    transcript.streaming = "New streaming content + more";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(2800); // 3300 - 500
    expect(jumpPill()).toBeNull();
  });

  it("re-pins only after scrolling back down within 80 px of the bottom", async () => {
    await mountChat();
    const sc = scroller();

    // Unpin at gap = 600.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      scrollTopValue = 1400;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Scroll down to gap = 90 (> 80): still unpinned.
    await act(async () => {
      scrollTopValue = 1910; // gap = 2500 - 1910 - 500 = 90
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Scroll down into gap = 75 (<= 80): re-pins and hides button.
    await act(async () => {
      scrollTopValue = 1925; // gap = 75
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).toBeNull();

    // Next streaming chunk follows automatically.
    scrollHeightValue = 2800;
    transcript.streaming = "Follows again";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(2300);
  });

  it("does not falsely unpin when a delayed programmatic scroll event fires after content grew (#1340)", async () => {
    await mountChat();
    const sc = scroller();

    // Streaming grows scrollHeight and rAF pins to 2200.
    scrollHeightValue = 2700;
    transcript.streaming = "first";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(2200);

    // Another big chunk grows scrollHeight by 300 px BEFORE the delayed scroll event from scrollTop=2200 lands.
    scrollHeightValue = 3000; // gap at scrollTop=2200 is now 300 > 80
    await act(async () => {
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).toBeNull();

    // Next chunk still follows to bottom.
    transcript.streaming = "first second";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(2500);
  });
});

describe("never scrolling while unpinned across non-streaming paths", () => {
  it("keeps scrollTop strictly unchanged when scrolled up and a new message arrives while idle (no streaming)", async () => {
    // Session is completely idle (no streaming output).
    upsertSession({
      machine_id: "m",
      session_id: "s",
      title: "Persona 主对话",
      status: "idle",
      state: "idle",
      agent: "assistant",
      cwd: "/work",
    } as Session);
    await mountChat();
    const sc = scroller();

    // User scrolls up into the middle of history.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      scrollTopValue = 900;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollTopWrites = 0;
    expect(jumpPill()).not.toBeNull();

    // A relayed / background / new message arrives while idle (no streaming delta).
    scrollHeightValue = 3050;
    transcript.items = [
      ...baseItems,
      { id: "u3#0", seq: 5, role: "user", kind: "text", text: "Relayed update from another session", ts: "2026-11-27T00:05:00Z" },
      { id: "a3#0", seq: 6, role: "assistant", kind: "text", text: "Task completed summary", ts: "2026-11-27T00:05:10Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();

    expect(scrollTopValue).toBe(900);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.textContent).toContain(t("lib-disclosure.new_messages"));
    expect(jumpPill()?.dataset.newMessages).toBe("true");
  });

  it("keeps scrollTop strictly unchanged when a new task/feed card is inserted while unpinned", async () => {
    await mountChat();
    const sc = scroller();

    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -150, bubbles: true }));
      scrollTopValue = 1100;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollTopWrites = 0;

    // A task/conclusion feed item arrives without any streaming text.
    scrollHeightValue = 2850;
    feedStore.feeds = {
      s: [{ id: "feed-1", kind: "receipt", at: "2026-11-27T00:06:00Z", ref: "todo_1", data: { title: "Done", state: "done" } } as unknown as FeedItem],
    };
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();

    expect(scrollTopValue).toBe(1100);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");
  });

  it("keeps scrollTop strictly unchanged when content grows taller (image, code block, table, font, resize) while unpinned", async () => {
    await mountChat();
    const sc = scroller();

    // User scrolls up to read history.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      scrollTopValue = 1000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollTopWrites = 0;
    expect(jumpPill()).not.toBeNull();

    // Case 1: Image / code block / table / GIF / font loads and increases scrollHeight by +420 px.
    scrollHeightValue = 2920;
    await act(async () => triggerContentResize());
    await flushRaf();
    expect(scrollTopValue).toBe(1000);
    expect(scrollTopWrites).toBe(0);

    // Case 2: Viewport / dock resize changes clientHeight while unpinned.
    clientHeightValue = 420;
    await act(async () => triggerViewportResize());
    await flushRaf();
    expect(scrollTopValue).toBe(1000);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()).not.toBeNull();
  });

  it("does not re-pin on first upward scroll immediately after switching chats (useLayoutEffect reset ordering)", async () => {
    await mountChat("s");
    const sc = scroller();

    // Switch to another session whose scroller already has scrollable height on the very first layout pass.
    await act(async () => {
      upsertSession({
        machine_id: "m",
        session_id: "s2",
        title: "Second Chat",
        status: "idle",
        state: "idle",
        agent: "assistant",
        cwd: "/work",
      } as Session);
      scrollHeightValue = 2500;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(2000);

    // User immediately scrolls up by 40 px (within 80 px of bottom). Previously useEffect wiped lastTop=0
    // after useLayoutEffect had scrolled to 2000, causing delta=+1960 to re-pin on this very scroll!
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      scrollTopValue = 1960;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollTopWrites = 0;
    expect(jumpPill()).not.toBeNull();

    // A new message or layout growth arrives immediately after -> must NOT pull back down.
    scrollHeightValue = 2900;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "Idle arrival", ts: "2026-11-27T00:05:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();

    expect(scrollTopValue).toBe(1960);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");
  });

  it("does not yank scrollTop downward when a new message arrives at the bottom while loadEarlier is in flight", async () => {
    await mountChat();
    let resolveEarlier!: () => void;
    transcript.hasMore = true;
    transcript.loadEarlier = vi.fn(() => {
      transcript.loadingEarlier = true;
      return new Promise<void>((r) => {
        resolveEarlier = () => {
          transcript.loadingEarlier = false;
          r();
        };
      });
    });
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    const sc = scroller();

    // User scrolls near top (< 300 px), triggering loadEarlier.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scrollTopValue = 220;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(transcript.loadEarlier).toHaveBeenCalledTimes(1);

    // User keeps scrolling up to 40 px while loadEarlier is still in flight.
    await act(async () => {
      scrollTopValue = 40;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollTopWrites = 0;

    // A new message arrives at the BOTTOM before loadEarlier resolves.
    scrollHeightValue = 2950; // +450 px at bottom
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "Arrived during loadEarlier", ts: "2026-11-27T00:05:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();

    // Must stay at 40 px — NOT yanked down to 220 + 450 = 670!
    expect(scrollTopValue).toBe(40);
    expect(scrollTopWrites).toBe(0);

    // Now older history actually prepends at top (+800 px): compensates from current 40 -> 840.
    scrollHeightValue = 3750;
    transcript.items = [
      { id: "u0#0", seq: 0, role: "user", kind: "text", text: "Older question", ts: "2026-11-26T23:59:00Z" },
      ...transcript.items,
    ];
    await act(async () => {
      resolveEarlier();
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(840);
  });

  it("aborts scheduled followLater rAF when compositor already moved scrollTop upward before onScroll fired", async () => {
    await mountChat();

    // Content grows while pinned -> schedules followLater rAF.
    scrollHeightValue = 2900;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "Incoming", ts: "2026-11-27T00:05:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));

    // Before rAF fires, compositor thread moves scrollTop upward (without onScroll firing yet).
    scrollTopValue = 1850;
    scrollTopWrites = 0;

    await flushRaf();
    // followLater detects upward movement, unpins, and does NOT yank back to 2400.
    expect(scrollTopValue).toBe(1850);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()).not.toBeNull();
  });

  it("unpins when user scrolls up while content also shrinks (clampedByShrink requires gap <= dead zone)", async () => {
    await mountChat();
    const sc = scroller();

    // Content shrinks by 100 px (2500 -> 2400), AND user scrolls up by 60 px (2000 -> 1940),
    // leaving gap = 2400 - 1940 - 500 = -40? No: shrink 2500 -> 2400 (max=1900), user scrolls up further to 1840 (gap=60 > 2).
    await act(async () => {
      scrollHeightValue = 2400;
      scrollTopValue = 1840; // delta = -160? Wait: shrink by 200 (2500->2300, max=1800) would clamp to 1800; user scrolls up to 1760 (gap=40 > 2, delta=-240? No: delta >= heightDelta - 2 if heightDelta=-200 and delta=-160 -> gap=40!).
      // Set shrink = -200 (2500 -> 2300, max = 1800) and scrollTop = 1760? Wait: 1760 - 2000 = -240 < -202.
      // Genuine overlap case: shrink = -200 (2500 -> 2300, max = 1800), suppose user was at 1950 (gap=50, pinned) and scrolled up to 1760 (delta=-190 >= -202, gap = 2300-1760-500 = 40 > 2).
      scrollHeightValue = 2500;
      scrollTopValue = 1950;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    // Re-pin cleanly at 1960 (within 80 px, scrolling down +10)
    await act(async () => {
      scrollTopValue = 1960;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).toBeNull();

    // Now content shrinks by 100 px (2500 -> 2400) while user simultaneously scrolls up by 90 px (1960 -> 1870):
    // heightDelta = -100, delta = -90 (satisfies delta >= heightDelta - 2!), gap = 2400 - 1870 - 500 = 30 > 2!
    // Must NOT be mistaken for a bottom clamp; must unpin cleanly.
    await act(async () => {
      scrollHeightValue = 2400;
      scrollTopValue = 1870;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // Subsequent new message must NOT pull back to bottom.
    scrollHeightValue = 2800;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "After shrink+scroll", ts: "2026-11-27T00:05:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(1870);
    expect(scrollTopWrites).toBe(0);
  });

  it("never rewrites scrollTop when clicking aria-expanded buttons while already unpinned", async () => {
    await mountChat();
    const sc = scroller();

    // Scroll up into history (unpinned).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 1000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Insert a disclosure button inside the scroller and click it while unpinned.
    const btn = document.createElement("button");
    btn.setAttribute("aria-expanded", "false");
    let topRect = 300;
    btn.getBoundingClientRect = () => ({ top: topRect, bottom: topRect + 24, left: 0, right: 100, width: 100, height: 24, x: 0, y: topRect, toJSON() {} });
    sc.firstElementChild!.appendChild(btn);

    scrollTopWrites = 0;
    await act(async () => {
      btn.click();
    });

    // Simulate layout shift + ResizeObserver firing after click: must NOT rewrite scrollTop while unpinned!
    topRect = 420;
    scrollHeightValue = 2900;
    await act(async () => triggerContentResize());
    await flushRaf();

    expect(scrollTopValue).toBe(1000);
    expect(scrollTopWrites).toBe(0);
  });

  it("does not re-pin on a 1 px downward bounce within 80 px of the bottom", async () => {
    await mountChat();
    const sc = scroller();

    // User scrolls up 50 px (within 80 px threshold) -> unpinned.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -50, bubbles: true }));
      scrollTopValue = 1950;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Tiny +1 px trackpad/subpixel bounce -> must stay unpinned!
    await act(async () => {
      scrollTopValue = 1951;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // Incoming idle message must NOT drag back to bottom.
    scrollHeightValue = 2900;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "After bounce", ts: "2026-11-27T00:05:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(1951);
    expect(scrollTopWrites).toBe(0);
  });

  it("compensates loadEarlier prepend using real element rects (firstEl shift branch)", async () => {
    await mountChat();
    let resolveEarlier!: () => void;
    transcript.hasMore = true;
    transcript.loadEarlier = vi.fn(() => {
      transcript.loadingEarlier = true;
      return new Promise<void>((r) => {
        resolveEarlier = () => {
          transcript.loadingEarlier = false;
          r();
        };
      });
    });
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    const sc = scroller();
    sc.getBoundingClientRect = () => ({ top: 0, bottom: 500, left: 0, right: 800, width: 800, height: 500, x: 0, y: 0, toJSON() {} });

    const firstRow = sc.querySelector<HTMLElement>("[data-line]")!.firstElementChild as HTMLElement;
    let rowTop = 120;
    firstRow.getBoundingClientRect = () => ({ top: rowTop, bottom: rowTop + 80, left: 0, right: 800, width: 800, height: 80, x: 0, y: rowTop, toJSON() {} });

    // Scroll near top (< 300 px) to capture before.current with non-zero rect.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scrollTopValue = 180;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(transcript.loadEarlier).toHaveBeenCalledTimes(1);

    // Prepend older item; firstRow moves down by +640 px.
    rowTop = 120 + 640;
    scrollHeightValue = 3140;
    transcript.items = [
      { id: "u0#0", seq: 0, role: "user", kind: "text", text: "Older rect item", ts: "2026-11-26T23:59:00Z" },
      ...transcript.items,
    ];
    await act(async () => {
      resolveEarlier();
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(180 + 640);
  });
});
