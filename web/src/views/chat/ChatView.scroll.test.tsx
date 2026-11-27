// @vitest-environment jsdom
// Verifies ChatView auto-scroll pinning (80 px threshold), never yanking the reader back while scrolling up during
// streaming, "New messages" pill visibility & jump-to-bottom behavior, rAF coalescing, and reading-position anchoring
// when content above the viewport grows (images, code blocks, etc.).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { anchorCompensation, captureReadingAnchor } from "./offscreen";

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

vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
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

async function mountChat() {
  await act(async () => {
    root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
  });
  const sc = scroller();
  attachScrollMetrics(sc);
  // Settle initial bottom state
  transcript.items = [...baseItems];
  await act(async () => {
    root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />);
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

describe("reading anchor compensation when content above grows", () => {
  it("compensates scrollTop drift when an image/code block above grows, and ignores when reader scrolled", () => {
    const sc = document.createElement("div");
    const content = document.createElement("div");
    content.setAttribute("data-chat-content", "");
    const above = document.createElement("div");
    const visible = document.createElement("div");
    content.append(above, visible);
    sc.append(content);
    host.append(sc);

    let scScrollTop = 800;
    Object.defineProperty(sc, "scrollTop", { configurable: true, get: () => scScrollTop, set: (v: number) => { scScrollTop = v; } });
    sc.getBoundingClientRect = () => ({ top: 100, bottom: 600, height: 500, left: 0, right: 400, width: 400, x: 0, y: 100, toJSON() {} });
    above.getBoundingClientRect = () => ({ top: -200, bottom: 50, height: 250, left: 0, right: 400, width: 400, x: 0, y: -200, toJSON() {} });

    let visibleTop = 120;
    visible.getBoundingClientRect = () => ({ top: visibleTop, bottom: visibleTop + 140, height: 140, left: 0, right: 400, width: 400, x: 0, y: visibleTop, toJSON() {} });

    const anchor = captureReadingAnchor(sc);
    expect(anchor?.el).toBe(visible);
    expect(anchor?.offset).toBe(20); // 120 - 100

    // Image above loads (+180 px): visible block shifts down to top = 300.
    visibleTop = 300;
    expect(anchorCompensation(anchor, sc)).toBe(180);

    // If the user scrolled the container themselves, compensation yields 0 instead of fighting them.
    scScrollTop = 750;
    expect(anchorCompensation(anchor, sc)).toBe(0);
  });

  it("ChatView preserves reading position via ResizeObserver when content above viewport expands while unpinned", async () => {
    await mountChat();
    const sc = scroller();
    const lines = Array.from(sc.querySelectorAll<HTMLElement>("[data-line]"));
    expect(lines.length).toBeGreaterThanOrEqual(2);
    const firstEl = lines[0].firstElementChild as HTMLElement;
    const secondEl = lines[1].firstElementChild as HTMLElement;

    sc.getBoundingClientRect = () => ({ top: 0, bottom: 500, height: 500, left: 0, right: 400, width: 400, x: 0, y: 0, toJSON() {} });
    firstEl.getBoundingClientRect = () => ({ top: -300, bottom: -50, height: 250, left: 0, right: 400, width: 400, x: 0, y: -300, toJSON() {} });
    let secondTop = 40;
    secondEl.getBoundingClientRect = () => ({ top: secondTop, bottom: secondTop + 160, height: 160, left: 0, right: 400, width: 400, x: 0, y: secondTop, toJSON() {} });

    // User scrolls up to read history; secondEl is captured as reading anchor at offset 40.
    await act(async () => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      scrollTopValue = 1000;
      sc.dispatchEvent(new Event("scroll", { bubbles: true }));
    });
    expect(jumpPill()).not.toBeNull();

    // An image or code block inside firstEl above viewport expands by +220 px.
    scrollHeightValue = 2720;
    secondTop = 260;
    await act(async () => triggerContentResize());

    // ChatView shifts scrollTop by +220 px to keep secondEl locked in place, and remains unpinned.
    expect(scrollTopValue).toBe(1220);
    // The resulting programmatic scroll event must NOT re-pin even if near the bottom.
    await act(async () => sc.dispatchEvent(new Event("scroll", { bubbles: true })));
    expect(jumpPill()).not.toBeNull();
  });
});
