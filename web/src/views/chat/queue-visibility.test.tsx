// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { latestPlan } from "./latest-plan";
import { shouldShowQueueImmediately, TRANSIENT_QUEUE_DELAY_MS, useStableQueue, type StableQueueInput } from "./queue-visibility";
import { segments } from "../../lib/turns";

const media = vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia ??= (q: string) => ({
    matches: false,
    media: q,
    addEventListener: () => {},
    removeEventListener: () => {},
  });
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  g.CSS ??= { escape: (s: string) => s.replace(/["\\]/g, "\\$&") };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return {};
});
void media;

const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", firstRead: true, reload: vi.fn() }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "m", sid: "s" }) }));
vi.mock("../assistant/Tasks", async (importOriginal) => ({ ...await importOriginal<typeof import("../assistant/Tasks")>(), AssistantActionBar: () => null }));

const { ChatView } = await import("./ChatView");
const { reset, upsertSession } = await import("../../lib/store");
const { loadPages } = await import("../../lib/lazy-page");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await loadPages();
  localStorage.clear();
  transcript.items = [];
  transcript.streaming = "";
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

describe("queue visibility debounce & immediate busy queueing", () => {
  it("pure decision: delays idle single-item queue, shows immediately on busy turn / multi-item / relayed / alreadyVisible", () => {
    expect(shouldShowQueueImmediately({ queued: [], relayed: 0, turnAlreadyRunning: true, idleSendTexts: [] })).toBe(false);
    expect(shouldShowQueueImmediately({ queued: ["hello"], relayed: 0, turnAlreadyRunning: false, idleSendTexts: ["hello"] })).toBe(false);
    expect(shouldShowQueueImmediately({ queued: ["hello"], relayed: 0, turnAlreadyRunning: true, idleSendTexts: ["hello"] })).toBe(false);
    expect(shouldShowQueueImmediately({ queued: ["hello"], relayed: 0, turnAlreadyRunning: false, idleSendTexts: ["hello"], alreadyVisible: true })).toBe(true);
    expect(shouldShowQueueImmediately({ queued: ["follow up"], relayed: 0, turnAlreadyRunning: true, idleSendTexts: [] })).toBe(true);
    expect(shouldShowQueueImmediately({ queued: ["one", "two"], relayed: 0, turnAlreadyRunning: false, idleSendTexts: ["one"] })).toBe(true);
    expect(shouldShowQueueImmediately({ queued: ["from other chat"], relayed: 1, turnAlreadyRunning: false, idleSendTexts: [] })).toBe(true);
  });

  it("keeps a confirmed queue continuously visible when shrinking from 2 items back to 1 (no 350ms disappearance)", () => {
    vi.useFakeTimers();
    const history: boolean[] = [];
    function Probe(props: StableQueueInput) {
      const visible = useStableQueue(props);
      history.push(visible);
      return <div data-visible={visible ? "true" : "false"} />;
    }
    const base: StableQueueInput = { chatKey: "m/s", queued: [], relayed: 0, working: false, idleSendTexts: [] };

    // Idle -> 1st message debouncing -> 2nd message arrives (confirmed real & visible)
    act(() => root.render(<Probe {...base} />));
    act(() => root.render(<Probe {...base} working queued={["msg1"]} idleSendTexts={["msg1"]} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("false");
    act(() => root.render(<Probe {...base} working queued={["msg1", "msg2"]} idleSendTexts={["msg1"]} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("true");

    // User withdraws msg2 -> queue shrinks back to ["msg1"]: MUST remain visible without hiding!
    history.length = 0;
    act(() => root.render(<Probe {...base} working queued={["msg1"]} idleSendTexts={["msg1"]} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("true");
    expect(history).toEqual([true]);
  });

  it("useStableQueue suppresses transient <350ms queued flash on idle sends even across unrelated re-renders, and reveals persistent or busy queues", () => {
    vi.useFakeTimers();
    const seen: boolean[] = [];
    function Probe(props: StableQueueInput & { tick?: number }) {
      const visible = useStableQueue(props);
      seen.push(visible);
      return <div data-visible={visible ? "true" : "false"} />;
    }
    const base: StableQueueInput = { chatKey: "m/s", queued: [], relayed: 0, working: false, idleSendTexts: [] };

    // 1. Idle start
    act(() => root.render(<Probe {...base} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("false");

    // 2. Idle send triggers transient queued (e.g. 5ms -> cleared at 30ms), plus an unrelated re-render at 10ms
    act(() => root.render(<Probe {...base} working queued={["hello"]} idleSendTexts={["hello"]} tick={1} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("false");
    act(() => { vi.advanceTimersByTime(10); });
    act(() => root.render(<Probe {...base} working queued={["hello"]} idleSendTexts={[]} tick={2} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("false");
    act(() => { vi.advanceTimersByTime(20); });
    act(() => root.render(<Probe {...base} working queued={[]} idleSendTexts={[]} tick={3} />));
    expect(seen.every((v) => v === false)).toBe(true);

    // 3. Now session is genuinely busy (working with empty queue) -> new queued message appears IMMEDIATELY (0ms)
    act(() => root.render(<Probe {...base} working queued={["follow up"]} idleSendTexts={[]} tick={4} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("true");

    // 4. Queue clears, session returns to idle, then a single message genuinely stays queued >= TRANSIENT_QUEUE_DELAY_MS
    act(() => root.render(<Probe {...base} working={false} queued={[]} idleSendTexts={[]} tick={5} />));
    act(() => root.render(<Probe {...base} working queued={["stuck behind bg"]} idleSendTexts={["stuck behind bg"]} tick={6} />));
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("false");
    act(() => { vi.advanceTimersByTime(TRANSIENT_QUEUE_DELAY_MS - 1); });
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("false");
    act(() => { vi.advanceTimersByTime(1); });
    expect(host.querySelector("[data-visible]")!.getAttribute("data-visible")).toBe("true");
  });
});

describe("ChatView send flash regression (QueueStrip & PlanPill)", () => {
  const sendFromComposer = async (text: string) => {
    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(textarea).not.toBeNull();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, text);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const sendBtn = host.querySelector<HTMLButtonElement>('button[type="submit"], button[aria-label*="发送"], button[aria-label*="Send"]');
    await act(async () => {
      if (sendBtn && !sendBtn.disabled) sendBtn.click();
      else textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
  };

  it("never mounts QueueStrip on an idle send when queued clears within 350ms, yet shows it immediately when already busy", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ delivered: true }), {
      status: 200, headers: { "Content-Type": "application/json" },
    })));
    upsertSession({
      machine_id: "m", session_id: "s", title: "Assistant", cwd: "/w",
      status: "idle", state: "idle", agent: "claude", assistant: true,
    } as Session);

    let queueMounts = 0;
    const observer = new MutationObserver(() => {
      if (host.querySelector("[data-queue-panel], [data-queue-strip]")) queueMounts++;
    });
    observer.observe(host, { childList: true, subtree: true });

    try {
      act(() => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
      await act(async () => { await Promise.resolve(); });

      // Send while idle
      await sendFromComposer("你好");
      expect(host.textContent).toContain("你好");

      // Simulate backend 1ms command_lifecycle "queued" push, then 25ms "started" clear
      act(() => {
        upsertSession({
          machine_id: "m", session_id: "s", title: "Assistant", cwd: "/w",
          status: "working", state: "working", agent: "claude", assistant: true,
          queued: ["你好"],
        } as Session);
      });
      await act(async () => { vi.advanceTimersByTime(25); });
      expect(host.querySelector("[data-queue-panel], [data-queue-strip]")).toBeNull();
      // Optimistic user bubble stays intact (no vanish-reappear flicker)
      expect(host.textContent).toContain("你好");

      // Backend clears queued on "started" and echoes the message
      transcript.items = [{ id: "u1", seq: 1, role: "user", kind: "text", text: "你好", ts: new Date().toISOString() }];
      act(() => {
        upsertSession({
          machine_id: "m", session_id: "s", title: "Assistant", cwd: "/w",
          status: "working", state: "working", agent: "claude", assistant: true,
          queued: [],
        } as Session);
      });
      await act(async () => { vi.advanceTimersByTime(500); });
      expect(queueMounts).toBe(0);

      // Now while session IS genuinely working, send a second message -> QueueStrip MUST appear immediately!
      await sendFromComposer("顺便跑测试");
      act(() => {
        upsertSession({
          machine_id: "m", session_id: "s", title: "Assistant", cwd: "/w",
          status: "working", state: "working", agent: "claude", assistant: true,
          queued: ["顺便跑测试"],
        } as Session);
      });
      await act(async () => { await vi.dynamicImportSettled(); await Promise.resolve(); });
      expect(host.querySelector("[data-queue-panel]")).not.toBeNull();
      expect(host.querySelector("[data-queue-panel]")!.textContent).toContain("顺便跑测试");
    } finally {
      observer.disconnect();
    }
  });

  it("marks latestPlan superseded immediately when a new non-queued user turn is pending and prevents PlanPill flash on send", async () => {
    const ts = new Date().toISOString();
    const unfinishedTodos = [
      { content: "第一步", status: "completed", activeForm: "第一步" },
      { content: "第二步", status: "in_progress", activeForm: "第二步" },
      { content: "第三步", status: "pending", activeForm: "第三步" },
    ];
    const items: Item[] = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "旧任务", ts },
      { id: "tw#0", seq: 2, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_use_id: "c-tw", tool_input: { todos: unfinishedTodos }, ts },
      { id: "tw-r#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "c-tw", text: "ok", ts },
      { id: "a1#0", seq: 4, role: "assistant", kind: "text", text: "暂时告一段落", ts },
    ];
    const segs = segments(items);
    expect(latestPlan(segs, false)?.superseded).toBe(false);
    expect(latestPlan(segs, true)?.superseded).toBe(true);

    // Mount ChatView with this unfinished plan (IntersectionObserver stub leaves card out of view, so PlanPill shows initially)
    transcript.items = items;
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ delivered: true }), {
      status: 200, headers: { "Content-Type": "application/json" },
    })));
    upsertSession({
      machine_id: "m", session_id: "s", title: "Plan chat", cwd: "/w",
      status: "idle", state: "idle", agent: "claude",
    } as Session);

    act(() => root.render(<ChatView mid="m" sid="s" onToggleSidebar={() => {}} />));
    for (let i = 0; i < 4; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelector("[data-plan-pill]")).not.toBeNull();

    // User sends a new message: even BEFORE tr.items contains the new message, PlanPill disappears immediately (no flash!)
    await sendFromComposer("开始新任务");
    expect(host.querySelector("[data-plan-pill]")).toBeNull();
  });

  it("shows QueuePanel immediately (0ms) when previous turn already echoed and is awaiting reply even before state flips to working", async () => {
    vi.useFakeTimers();
    const nowIso = new Date().toISOString();
    // Previous turn's user message echoed with no assistant answer yet, while session.state is still "idle" (awaiting === true).
    transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "上一轮问题", ts: nowIso }];
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ delivered: true }), {
      status: 200, headers: { "Content-Type": "application/json" },
    })));
    upsertSession({
      machine_id: "m", session_id: "s", title: "Assistant", cwd: "/w",
      status: "idle", state: "idle", agent: "claude", assistant: true,
    } as Session);

    act(() => root.render(<ChatView mid="m" sid="s" assistant onToggleSidebar={() => {}} />));
    await act(async () => { await Promise.resolve(); });

    // User sends a follow-up while awaiting Turn 1's reply -> QueuePanel MUST mount immediately without waiting 350ms!
    await sendFromComposer("追加要求");
    act(() => {
      upsertSession({
        machine_id: "m", session_id: "s", title: "Assistant", cwd: "/w",
        status: "idle", state: "idle", agent: "claude", assistant: true,
        queued: ["追加要求"],
      } as Session);
    });
    await act(async () => { await vi.dynamicImportSettled(); await Promise.resolve(); });
    expect(host.querySelector("[data-queue-panel]")).not.toBeNull();
    expect(host.querySelector("[data-queue-panel]")!.textContent).toContain("追加要求");
  });
});
