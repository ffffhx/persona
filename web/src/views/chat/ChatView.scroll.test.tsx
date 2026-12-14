// @vitest-environment jsdom
// Verifies ChatView auto-scroll pinning (80 px threshold), never yanking the reader back while reading history across
// all non-streaming and streaming paths (new messages, feed/task cards, height growth, resize, initial mount/chat switch,
// in-flight loadEarlier, disclosure unfold), "New messages" pill visibility & jump-to-bottom behavior, and rAF coalescing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem, TaskPlan } from "../../lib/feed";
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
  plans: {} as Record<string, TaskPlan>,
  taskCards: {},
  later: {} as Record<string, boolean>,
  busy: {} as Record<string, boolean>,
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
const { getState, reset, upsertSession } = await import("../../lib/store");
const { addQuote, setQuotes } = await import("../../lib/drafts");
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
  transcript.loading = false;
  transcript.firstRead = true;
  transcript.streaming = "";
  transcript.hasMore = false;
  transcript.loadingEarlier = false;
  transcript.loadEarlier = vi.fn(async () => {});
  feedStore.feeds = {};
  feedStore.plans = {};
  feedStore.busy = {};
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

  it("never auto-repins by scrolling back down into the 80 px zone or to bottom; only clicking the jump pill re-pins", async () => {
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

    // Scroll down into gap = 75 (<= 80): must stay unpinned!
    await act(async () => {
      scrollTopValue = 1925; // gap = 75
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Even scrolling all the way to gap = 0 must NOT auto re-pin.
    await act(async () => {
      scrollTopValue = 2000; // gap = 0
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // Next streaming chunk must NOT auto-scroll.
    scrollHeightValue = 2800;
    transcript.streaming = "Still unpinned";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();
    expect(scrollTopValue).toBe(2000);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");

    // Clicking the jump pill re-pins and resumes auto-follow.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2300);

    scrollHeightValue = 3100;
    transcript.streaming = "Still unpinned + follows again";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(2600);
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

  it("keeps scrollTop strictly unchanged when a new task/feed card is inserted or grows while unpinned", async () => {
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

    // The task/feed card grows taller later (e.g. expanded details / progress lines).
    scrollHeightValue = 3200;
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

    // Establish a pinned baseline with a small 40 px gap before rAF settles (delta = 0, gap = 40 <= 80 stays pinned).
    await act(async () => {
      scrollHeightValue = 2540;
      scrollTopValue = 2000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).toBeNull();

    // Now content shrinks by 100 px (2540 -> 2440) while user simultaneously scrolls up by 90 px (2000 -> 1910):
    // heightDelta = -100, delta = -90 (satisfies delta >= heightDelta - 2!), gap = 2440 - 1910 - 500 = 30 > 2!
    // Must NOT be mistaken for a bottom clamp; must unpin cleanly.
    await act(async () => {
      scrollHeightValue = 2440;
      scrollTopValue = 1910;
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
    expect(scrollTopValue).toBe(1910);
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

  it("keeps scrollTop unchanged after scrolling up half a screen within 80 px of bottom across new message, task card growth, and agent status changes", async () => {
    await mountChat();
    const sc = scroller();

    // Short conversation: clientHeight = 500, scrollHeight = 580 (max scrollTop = 80).
    // Even after scrolling up half a screen's scrollable distance, gap remains <= 80 px.
    scrollHeightValue = 580;
    scrollTopValue = 80;
    await act(async () => {
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).toBeNull();

    // User manually scrolls up (gap = 60 <= 80), and even nudges slightly downward (gap = 52 <= 80).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -60, bubbles: true }));
      scrollTopValue = 20;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    await act(async () => {
      scrollTopValue = 28; // delta = +8 (> 2), gap = 52 (<= 80) — must NOT re-pin
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // 1) New message arrives.
    scrollHeightValue = 820;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "New incoming message", ts: "2026-11-27T00:05:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();
    expect(scrollTopValue).toBe(28);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");

    // 2) Task card arrives and grows taller.
    scrollHeightValue = 1080;
    feedStore.feeds = {
      s: [{ id: "feed-grow", kind: "receipt", at: "2026-11-27T00:06:00Z", ref: "todo_grow", data: { title: "Task card", state: "running" } } as unknown as FeedItem],
    };
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();
    scrollHeightValue = 1320;
    await act(async () => triggerContentResize());
    await flushRaf();
    expect(scrollTopValue).toBe(28);
    expect(scrollTopWrites).toBe(0);

    // 3) Agent status changes (working -> idle -> working).
    await act(async () => {
      upsertSession({
        machine_id: "m",
        session_id: "s",
        title: "Persona 主对话",
        status: "idle",
        state: "idle",
        agent: "assistant",
        cwd: "/work",
      } as Session);
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await act(async () => triggerContentResize());
    await flushRaf();
    await act(async () => {
      upsertSession({
        machine_id: "m",
        session_id: "s",
        title: "Persona 主对话",
        status: "working",
        state: "working",
        agent: "assistant",
        cwd: "/work",
      } as Session);
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await act(async () => triggerContentResize());
    await flushRaf();

    expect(scrollTopValue).toBe(28);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()).not.toBeNull();
  });

  it("preserves pinned following for new messages/task cards, default pinning on session switch, and zero scroll on unpinned send/retry", async () => {
    await mountChat("s");
    const sc = scroller();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2000);

    // 1) Never left bottom: new message and task card insertion/growth keep following to bottom.
    scrollHeightValue = 2850;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "Pinned arrival", ts: "2026-11-27T00:04:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();
    expect(scrollTopValue).toBe(2350);

    scrollHeightValue = 3150;
    feedStore.feeds = {
      s: [{ id: "feed-pinned", kind: "receipt", at: "2026-11-27T00:05:00Z", ref: "todo_pinned", data: { title: "Running", state: "running" } } as unknown as FeedItem],
    };
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();
    expect(scrollTopValue).toBe(2650);

    // 2) Scroll up (unpinned), then switch to another session -> new session starts pinned at bottom.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scrollTopValue = 1200;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    await act(async () => {
      upsertSession({
        machine_id: "m",
        session_id: "s2",
        title: "Retry Session",
        status: "idle",
        state: "idle",
        agent: "claude",
        cwd: "/work",
      } as Session);
      transcript.items = [
        ...baseItems,
        { id: "e1#0", seq: 5, role: "assistant", kind: "text", text: "API Error: 529 overloaded", ts: "2026-11-27T00:05:00Z" },
      ];
      scrollHeightValue = 2600;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s2" onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2100);

    // 3) Scroll up (unpinned) with an API error banner, then click Retry -> keeps reading position & JumpPill.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scrollTopValue = 1000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    scrollHeightValue = 2900;
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("app.retry"));
    expect(retryBtn).toBeDefined();
    await act(async () => retryBtn!.click());
    await flushRaf();
    expect(jumpPill()).not.toBeNull();
    expect(scrollTopValue).toBe(1000);
    expect(scrollTopWrites).toBe(0);

    // 4) Switch to a fresh idle session, scroll up (unpinned), then send own message -> zero scroll & JumpPill stays visible.
    await act(async () => {
      upsertSession({
        machine_id: "m",
        session_id: "s3",
        title: "Send Session",
        status: "idle",
        state: "idle",
        agent: "claude",
        cwd: "/work",
      } as Session);
      transcript.items = [...baseItems];
      scrollHeightValue = 2600;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s3" onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(2100);

    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scrollTopValue = 900;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    scrollHeightValue = 3000;
    act(() => {
      const box = host.querySelector("textarea")!;
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Hello from reader");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const sendBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!;
    await act(async () => sendBtn.click());
    await flushRaf();
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(jumpPill()).not.toBeNull();
    expect(scrollTopValue).toBe(900);
    expect(scrollTopWrites).toBe(0);

    // Clicking JumpPill still jumps to bottom cleanly.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2500);
  });

  it("never re-pins or moves scrollTop when assistant_feed + task_plan inserts a PlanCard/PlanHandoffs while unpinned even if gap collapses 40 -> 0", async () => {
    await mountChat();
    const sc = scroller();

    // User scrolled up 40 px above bottom (within 80 px zone) -> unpinned.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      scrollTopValue = 1960; // gap = 40
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Simulate Chrome scroll event where gap momentarily collapses 40 -> 0 (e.g. dock/layout shift while unpinned).
    await act(async () => {
      scrollHeightValue = 2520;
      scrollTopValue = 2020; // delta = +60 > heightDelta (+20) + 2, gap = 0
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // assistant_feed + task_plan arrives and inserts a real open PlanCard into the chat.
    const plan: TaskPlan = {
      id: "plan-1",
      conversation: "s",
      state: "open",
      created_at: "2026-11-27T00:05:00Z",
      tasks: [{ title: "Dispatch worker", prompt: "Fix scroll", machine: "m", cwd: "/work" }],
    };
    scrollHeightValue = 2900;
    feedStore.plans = { [plan.id]: plan };
    feedStore.feeds = {
      s: [{ id: "feed-plan-1", conversation: "s", kind: "plan", at: "2026-11-27T00:05:00Z", ref: plan.id }],
    };
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();

    expect(host.textContent).toContain("Dispatch worker");
    expect(scrollTopValue).toBe(2020);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");

    // Plan transitions to started (PlanHandoffs) and grows further -> still strictly unpinned.
    scrollHeightValue = 3120;
    feedStore.plans = { [plan.id]: { ...plan, state: "started" } };
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();

    expect(scrollTopValue).toBe(2020);
    expect(scrollTopWrites).toBe(0);
    expect(jumpPill()?.dataset.newMessages).toBe("true");
  });

  it("coalesces 20 scrolls over 100 turns and restores the first visible line after history grows", async () => {
    const { readReadingPlace } = await import("../../lib/chat-reading-place");
    localStorage.setItem("persona.token", "reader");
    await mountChat();
    transcript.items = Array.from({ length: 200 }, (_, i) => ({ ...baseItems[i % 2], id: `msg-${i}#0`, seq: i + 1 }));
    const render = (sid: string) => act(async () => root.render(<ChatView mid="m" sid={sid} assistant onToggleSidebar={() => {}} />));
    scrollHeightValue = 10000;
    await render("s");
    await flushRaf();
    const sc = scroller();
    const rows = [...sc.querySelectorAll<HTMLElement>("[data-line]")];
    expect(rows).toHaveLength(100);
    let reads = 0;
    const indices = new Map(rows.map((row, i) => [row.dataset.line, i]));
    const original = Element.prototype.getBoundingClientRect;
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      const i = indices.get(this.parentElement?.dataset.line);
      if (i === undefined || this !== this.parentElement?.firstElementChild) return original.call(this);
      reads++;
      return new DOMRect(0, i * 100 - scrollTopValue, 500, 100);
    });
    const storage = vi.spyOn(Storage.prototype, "setItem");
    const writes = () => storage.mock.calls.filter(([key]) => key === "persona.chatReadingPlaces.v1").length;
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      for (let i = 1; i <= 20; i++) {
        scrollTopValue = 9500 - i * 11;
        act(() => { sc.dispatchEvent(new Event("scroll")); });
        act(() => { vi.advanceTimersByTime(16); });
      }
      const during = [reads, writes()];
      act(() => { vi.advanceTimersByTime(250); });
      expect(during).toEqual([0, 0]);
      expect(reads).toBeLessThanOrEqual(7);
      expect(writes()).toBe(1);
      expect(readReadingPlace("m/s")).toEqual({ line: rows[92].dataset.line, offset: -80, gap: 220 });
      await render("other");
      scrollHeightValue += 300;
      await render("s");
      await flushRaf();
      expect(scrollTopValue).toBe(9280);
      expect(jumpPill()).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("flushes pending scrolls on hide and unmount, and cancels them on re-pin", async () => {
    const { readReadingPlace } = await import("../../lib/chat-reading-place");
    await mountChat();
    const sc = scroller();
    const scroll = (top: number) => act(() => {
      scrollTopValue = top;
      sc.dispatchEvent(new Event("scroll"));
    });
    const place = () => readReadingPlace("m/s")?.gap;
    scroll(1600);
    expect(place()).toBeUndefined();
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(place()).toBe(400);
    scroll(1500);
    act(() => jumpPill()!.click());
    await flushRaf();
    act(() => { dispatchEvent(new Event("pagehide")); });
    expect(place()).toBeUndefined();
    scroll(1300);
    act(() => root.render(null));
    expect(place()).toBe(700);
  });

  it("preserves unpinned reading position when switching to another conversation and switching back, while new conversations still start pinned", async () => {
    await mountChat("s");
    const sc = scroller();

    // Scroll up 400 px on chat "s" (gap = 400).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 1600; // gap = 2500 - 1600 - 500 = 400
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Switch to a never-visited conversation "s2" -> starts pinned at bottom.
    await act(async () => {
      upsertSession({
        machine_id: "m",
        session_id: "s2",
        title: "Other Chat",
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
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2000);

    // Switch back to "s" -> restores gap = 400 (scrollTop = 1600) and stays unpinned!
    await act(async () => {
      scrollHeightValue = 2500;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(1600);
    expect(jumpPill()).not.toBeNull();

    // New message arrives after switching back -> must NOT pull to bottom.
    scrollTopWrites = 0;
    scrollHeightValue = 2900;
    transcript.items = [
      ...baseItems,
      { id: "a3#0", seq: 5, role: "assistant", kind: "text", text: "Arrived after return", ts: "2026-11-27T00:06:00Z" },
    ];
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => triggerContentResize());
    await flushRaf();
    expect(scrollTopValue).toBe(1600);
    expect(scrollTopWrites).toBe(0);

    // Clicking "Jump to bottom" clears the saved reading place, so a later switch-away & return starts pinned.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2400);

    await act(async () => {
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    await act(async () => {
      scrollHeightValue = 2900;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2400);
  });

  it("does not double-compensate loadEarlier prepend when browser native overflow-anchor already shifted scrollTop", async () => {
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
    let rowTop = -111;
    firstRow.getBoundingClientRect = () => ({ top: rowTop, bottom: rowTop + 220, left: 0, right: 800, width: 800, height: 220, x: 0, y: rowTop, toJSON() {} });

    // User scrolls near top (< 300 px), triggering loadEarlier.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scrollTopValue = 289;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(transcript.loadEarlier).toHaveBeenCalledTimes(1);

    // User scrolls up one more tick while loadEarlier is in flight (289 -> 189; firstRow moves down +100 px on screen).
    await act(async () => {
      rowTop = -11;
      scrollTopValue = 189;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });

    // Older items (+2665 px) prepend AND Chrome native overflow-anchor ALREADY adjusts scrollTop (189 -> 2854),
    // keeping firstRow at its exact viewport top (-11 px). ChatView must NOT add +2665 a second time!
    scrollHeightValue = 2500 + 2665;
    scrollTopValue = 189 + 2665;
    scrollTopWrites = 0;
    transcript.items = [
      { id: "u0#0", seq: 0, role: "user", kind: "text", text: "Prepended older page", ts: "2026-11-26T23:59:00Z" },
      ...transcript.items,
    ];
    await act(async () => {
      resolveEarlier();
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();

    expect(scrollTopValue).toBe(189 + 2665);
    expect(scrollTopWrites).toBe(0);
  });

  it("keeps following when a card collapses and streaming grows in the same frame while pinned (blind review #1)", async () => {
    await mountChat("s");
    const sc = scroller();
    scrollHeightValue = 2700;
    transcript.streaming = "start";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(2200);
    expect(jumpPill()).toBeNull();

    // Card collapses (-200 -> 2500, browser clamps scrollTop to 2000), streaming grows (+100 -> 2600, gap=100) before scroll event.
    scrollHeightValue = 2600;
    scrollTopValue = 2000;
    transcript.streaming = "start + next chunk";
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();

    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2100);
    // Delayed scroll event from the clamp must also not unpin.
    await act(async () => sc.dispatchEvent(new Event("scroll", { bubbles: true })));
    expect(jumpPill()).toBeNull();
  });

  it("updates saved reading position when manually scrolled back to 0 px or collapsed to 0 px while unpinned (blind review #2)", async () => {
    await mountChat("s");
    const sc = scroller();

    // 1) Scroll up to gap = 400 (saves gap = 400), then manually scroll down to gap = 0 (still unpinned).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 1600; // gap = 400
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    await act(async () => {
      scrollTopValue = 2000; // gap = 0 (still unpinned)
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Switch to fresh chat s2 (pinned) and switch back to s -> must restore gap = 0 (scrollTop = 2000), NOT old 400 (1600).
    await act(async () => {
      upsertSession({ machine_id: "m", session_id: "s2", title: "B", status: "idle", state: "idle", agent: "assistant", cwd: "/work" } as Session);
      scrollHeightValue = 2500;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(jumpPill()).toBeNull();

    await act(async () => {
      scrollHeightValue = 2500;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(2000);
    expect(jumpPill()).not.toBeNull();

    // 2) Scroll up to gap = 400 again, then a card below collapses squeezing gap to 0 without a scroll event.
    await act(async () => {
      scrollTopValue = 1600; // gap = 400
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollHeightValue = 2100; // gap = 2100 - 1600 - 500 = 0 (scrollTop unchanged, ResizeObserver fires)
    await act(async () => triggerContentResize());

    await act(async () => {
      scrollHeightValue = 2500;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    await act(async () => {
      scrollHeightValue = 2100;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();
    expect(scrollTopValue).toBe(1600); // gap = 0 (2100 - 500), NOT 1200 (gap = 400)
  });

  it("cancels pending reading-place restore when user explicitly jumps to bottom, and keeps reading place when sending during history load", async () => {
    upsertSession({ machine_id: "m", session_id: "s", title: "Send session", status: "idle", state: "idle", agent: "assistant", cwd: "/work" } as Session);
    await mountChat("s");
    const sc = scroller();

    // Save gap = 400 on chat s.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 1600;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // Switch to s2.
    await act(async () => {
      upsertSession({ machine_id: "m", session_id: "s2", title: "B", status: "idle", state: "idle", agent: "assistant", cwd: "/work" } as Session);
      scrollHeightValue = 2500;
      scrollTopValue = 0;
      root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />);
    });
    await flushRaf();

    // Return to s while history is STILL LOADING (empty items, not scrollable yet).
    transcript.loading = true;
    transcript.firstRead = false;
    transcript.items = [];
    scrollHeightValue = 400;
    scrollTopValue = 0;
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    expect(jumpPill()).not.toBeNull();

    // User clicks JumpPill BEFORE history arrives -> cancels pending restore.
    await act(async () => jumpPill()!.click());
    expect(jumpPill()).toBeNull();

    // History arrives later -> must snap to bottom (2000) and stay pinned, NOT jump back to 1600!
    transcript.loading = false;
    transcript.firstRead = true;
    transcript.items = [...baseItems];
    scrollHeightValue = 2500;
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(2000);
    expect(jumpPill()).toBeNull();

    // Sending while unpinned during history load must NOT cancel the saved reading place or force-jump to bottom.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 1600;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    await act(async () => root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />));
    transcript.loading = true;
    transcript.firstRead = false;
    transcript.items = [];
    scrollHeightValue = 400;
    scrollTopValue = 0;
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    expect(jumpPill()).not.toBeNull();

    act(() => {
      const box = host.querySelector("textarea")!;
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Send while loading");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const sendBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!;
    await act(async () => sendBtn.click());
    await act(async () => { await vi.dynamicImportSettled(); });

    transcript.loading = false;
    transcript.firstRead = true;
    transcript.items = [...baseItems];
    scrollHeightValue = 2500;
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await flushRaf();
    expect(scrollTopValue).toBe(1600);
    expect(jumpPill()).not.toBeNull();
  });

  it("keeps reading place when clicking retry while unpinned during a pending restore", async () => {
    const { saveReadingPlace, readReadingPlace } = await import("../../lib/chat-reading-place");
    const sid = "retry";
    upsertSession({ machine_id: "m", session_id: sid, title: "Retry", status: "idle", state: "idle", agent: "claude" } as Session);
    await mountChat();
    saveReadingPlace("m/retry", { line: "older-line", offset: -10, gap: 400 });
    transcript.loading = true;
    transcript.firstRead = false;
    transcript.items = [{ id: "e1#0", seq: 5, role: "assistant", kind: "text", text: "API Error: 529 overloaded" }];
    scrollHeightValue = 400;
    scrollTopValue = 0;
    await act(async () => root.render(<ChatView mid="m" sid={sid} />));
    expect(jumpPill()).not.toBeNull();

    const retry = [...host.querySelectorAll("button")].find(button => button.textContent?.trim() === t("app.retry"));
    expect(retry).toBeDefined();
    await act(async () => retry!.click());
    expect(readReadingPlace("m/retry")).toBeDefined();
    transcript.loading = false;
    transcript.firstRead = true;
    transcript.items = [...baseItems, ...transcript.items];
    scrollHeightValue = 2500;
    await act(async () => root.render(<ChatView mid="m" sid={sid} />));
    await flushRaf();
    expect(scrollTopValue).toBe(1600);
    expect(jumpPill()).not.toBeNull();
  });

  it("does not save the old chat under new credentials if it resizes before reload", async () => {
    const { readReadingPlace } = await import("../../lib/chat-reading-place");
    localStorage.setItem("persona.token", "account-a");
    await mountChat();
    const sc = scroller();
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 1600;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    act(() => { dispatchEvent(new Event("pagehide")); });
    expect(readReadingPlace("m/s")?.gap).toBe(400);

    // Another tab signs in while this tab still displays A's rows.
    localStorage.setItem("persona.token", "account-b");
    await act(async () => triggerContentResize());
    act(() => { dispatchEvent(new Event("pagehide")); });
    vi.resetModules();
    const reloaded = await import("../../lib/chat-reading-place");
    expect(reloaded.readReadingPlace("m/s")).toBeUndefined();
  });

  it("preserves pending reading-place restore across >4s slow load when content is still under one viewport (blind review #4)", async () => {
    vi.useFakeTimers();
    try {
      await mountChat("s");
      const sc = scroller();

      // Save gap = 400 (scrollTop = 1600 on 2500/500).
      await act(async () => {
        sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
        scrollTopValue = 1600;
        sc.dispatchEvent(new Event("scroll", { bubbles: true }));
      });

      // Switch to s2.
      await act(async () => {
        upsertSession({ machine_id: "m", session_id: "s2", title: "B", status: "idle", state: "idle", agent: "assistant", cwd: "/work" } as Session);
        scrollHeightValue = 2500;
        scrollTopValue = 0;
        root.render(<ChatView mid="m" sid="s2" assistant onToggleSidebar={() => {}} />);
      });
      await flushRaf();

      // Switch back to s; content stays shorter than one viewport for > 4 seconds (slow load).
      transcript.loading = false;
      transcript.firstRead = true;
      transcript.items = [];
      scrollHeightValue = 400; // <= clientHeight (500)
      scrollTopValue = 0;
      await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));

      // Advance past GIVE_UP_MS * 2 (4000 ms).
      await act(async () => {
        vi.advanceTimersByTime(5000);
      });

      // History finally arrives at 5s -> must still restore to scrollTop = 1600 (gap = 400), NOT 0!
      transcript.items = [...baseItems];
      scrollHeightValue = 2500;
      await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
      await flushRaf();
      expect(scrollTopValue).toBe(1600);
      expect(jumpPill()).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps scrollTop and JumpPill untouched when sending idle, queued, or quote-reply messages while scrolled up", async () => {
    setQuotes("m/s", []);
    upsertSession({ machine_id: "m", session_id: "s", title: "Send session", status: "idle", state: "idle", agent: "assistant", cwd: "/work" } as Session);
    await mountChat("s");
    const sc = scroller();

    // Scroll up 400 px (unpinned).
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scrollTopValue = 1600;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();
    scrollTopWrites = 0;

    // 1) Idle quote reply while scrolled up -> zero scroll, JumpPill remains visible.
    scrollHeightValue = 2900;
    act(() => {
      const box = host.querySelector("textarea")!;
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Replying to quote");
      box.dispatchEvent(new Event("input", { bubbles: true }));
      addQuote("m/s", { text: "First answer" });
    });
    const sendBtn = host.querySelector<HTMLButtonElement>(`[data-testid="composer-send"]`)!;
    await act(async () => sendBtn.click());
    await flushRaf();
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(jumpPill()).not.toBeNull();
    expect(scrollTopValue).toBe(1600);
    expect(scrollTopWrites).toBe(0);
    setQuotes("m/s", []);

    // 2) Running / queued send while streaming & scrolled up -> zero scroll, JumpPill remains visible.
    upsertSession({ machine_id: "m", session_id: "s", title: "Send session", status: "working", state: "working", agent: "assistant", cwd: "/work" } as Session);
    transcript.streaming = "Streaming reply...";
    scrollHeightValue = 3200;
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    act(() => {
      const box = host.querySelector("textarea")!;
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Queued follow-up");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => host.querySelector<HTMLButtonElement>(`[data-testid="composer-send"]`)!.click());
    await flushRaf();
    expect(jumpPill()).not.toBeNull();
    expect(scrollTopValue).toBe(1600);
    expect(scrollTopWrites).toBe(0);

    // 3) Clicking JumpPill still jumps to bottom, and sending while pinned follows bottom.
    await act(async () => jumpPill()!.click());
    await flushRaf();
    expect(jumpPill()).toBeNull();
    expect(scrollTopValue).toBe(2700);
    scrollHeightValue = 3500;
    act(() => {
      const box = host.querySelector("textarea")!;
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Pinned send");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => host.querySelector<HTMLButtonElement>(`[data-testid="composer-send"]`)!.click());
    await flushRaf();
    expect(scrollTopValue).toBe(3000);
    expect(jumpPill()).toBeNull();
  });

  it("Path 4: snaps scrollTop synchronously before rAF when ask_user or feed cards insert while pinned, without moving while unpinned", async () => {
    await mountChat("s");
    const sc = scroller();
    expect(scrollTopValue).toBe(2000); // scrollHeight=2500, clientHeight=500

    // 1) ask_user card mounts in dock -> clientHeight shrinks 500 -> 200 while pinned.
    // Must snap scrollTop to 2300 synchronously inside useLayoutEffect BEFORE any rAF fires!
    clientHeightValue = 200;
    Object.assign(getState(), {
      interactions: [
        {
          id: "ix-sync-1",
          machine_id: "m",
          session_id: "s",
          kind: "question",
          tool_name: "ask_user",
          questions: [{ question: "Proceed?", options: [{ label: "Yes" }] }],
          created_at: "2026-12-01T07:00:00Z",
        },
      ],
    });
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    expect(scrollTopValue).toBe(2300);

    // 2) Feed card (plan) mounts -> scrollHeight grows 2500 -> 2850 while pinned.
    // Must snap scrollTop to 2650 synchronously inside useLayoutEffect BEFORE any rAF fires!
    scrollHeightValue = 2850;
    feedStore.feeds = {
      s: [{ id: "feed-sync-1", conversation: "s", kind: "plan", ref: "p-sync", at: "2026-12-01T07:01:00Z" } as FeedItem],
    };
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    expect(scrollTopValue).toBe(2650);

    // 3) Unpinned -> another ask_user card shrinking clientHeight must NOT move scrollTop.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -300, bubbles: true }));
      scrollTopValue = 1500;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    scrollTopWrites = 0;
    clientHeightValue = 160;
    Object.assign(getState(), {
      interactions: [
        ...getState().interactions,
        {
          id: "ix-sync-2",
          machine_id: "m",
          session_id: "s",
          kind: "question",
          tool_name: "ask_user",
          questions: [{ question: "Second?", options: [{ label: "OK" }] }],
          created_at: "2026-12-01T07:02:00Z",
        },
      ],
    });
    await act(async () => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    expect(scrollTopWrites).toBe(0);
    expect(scrollTopValue).toBe(1500);
  });

  it("Path 4b: keeps the same DOM node and DayLine across live placeholder -> persisted segment handoff", async () => {
    const MARK = "正在查看今天的安排";
    const todayTs = new Date().toISOString();
    transcript.items = [];
    transcript.streaming = MARK;
    upsertSession({
      machine_id: "m",
      session_id: "s-live-key",
      title: "",
      status: "working",
      state: "working",
      assistant: true,
    } as Session);
    await act(async () => root.render(<ChatView mid="m" sid="s-live-key" assistant onToggleSidebar={() => {}} />));

    const content = host.querySelector<HTMLElement>("[data-chat-content]")!;
    const liveLine = content.querySelector<HTMLElement>('[data-line="live"]');
    expect(liveLine).not.toBeNull();
    const liveSection = liveLine!.querySelector<HTMLElement>("[data-segment]");
    expect(liveSection).not.toBeNull();
    // DayLine must already be rendered before the first item lands so it never shifts the segment down by 40px.
    const childrenBefore = content.children.length;

    // First user item lands while streaming continues: line id changes "live" -> "seg:p-u0#0",
    // but the React key must stay identical so the DOM node is updated in place (no remount).
    const userItem: Item = { id: "p-u0#0", seq: 1, role: "user", kind: "text", text: "帮我看看今天的安排", ts: todayTs };
    transcript.items = [userItem];
    await act(async () => root.render(<ChatView mid="m" sid="s-live-key" assistant onToggleSidebar={() => {}} />));

    const landedLine = content.querySelector<HTMLElement>('[data-line="seg:p-u0#0"]');
    expect(landedLine).toBe(liveLine);
    expect(landedLine!.querySelector<HTMLElement>("[data-segment]")).toBe(liveSection);
    expect(content.children.length).toBe(childrenBefore);

    // Persisted assistant reply lands and streaming ends: still the exact same DOM node.
    const replyItem: Item = { id: "p-a1", seq: 2, role: "assistant", kind: "text", text: MARK, ts: todayTs };
    transcript.items = [userItem, replyItem];
    transcript.streaming = "";
    await act(async () => root.render(<ChatView mid="m" sid="s-live-key" assistant onToggleSidebar={() => {}} />));

    expect(content.querySelector<HTMLElement>('[data-line="seg:p-u0#0"]')).toBe(liveLine);
    expect(content.textContent).toContain(MARK);
  });
});
