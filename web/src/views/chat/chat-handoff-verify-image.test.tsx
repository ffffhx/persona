// @vitest-environment jsdom
// Regression tests ("red-on-revert") for the 3 web chat fixes:
// 1. No flash of historical [新建] HandoffCards or blanking previous turn on AGY :live:/:settled: history change.
// 2. Completed "Pass" (verify / user_check) cards move from Needs you to Done while keeping Pass accessible in TaskPanel.
// 3. Sent image previews survive optimistic -> echoed (with or without <attached_images>) -> reload.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { assistantEntries } from "../../lib/assistant-entries";
import { clearDoneTasks, getDoneCleared } from "../../lib/done-cleared";
import { displayLines, transcriptFeedFrom, type FeedItem, type TaskPlan } from "../../lib/feed";
import { clearFeedCache, feedCacheScope, readFeedCache, writeFeedCache, type FeedCache } from "../../lib/feed-cache";
import { bindEchoedImages, clearSentImagesForTests, hydrateSentImageLines, hydrateSentImages, rememberSentImages, resetSentImagesMemoryForTests } from "../../lib/sent-images";
import { getState, type ItemsEvent, type listenSession } from "../../lib/store";
import { chatLines, segments } from "../../lib/turns";
import type { Todo } from "../../lib/todos";
import type { Interaction, Item, ItemsPage, Session } from "../../lib/types";
import { TaskPanel } from "../assistant/TaskPanel";
import { UserBubble } from "./SegmentView";
import { historyBase, sameHistoryFamily, useTranscript, type Transcript } from "./useTranscript";

interface PendingCall {
  path: string;
  resolve: (page: ItemsPage) => void;
  reject: (reason: Error) => void;
}
const apiCalls: PendingCall[] = [];
type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;
const wsSent: unknown[] = [];

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (path: string) => new Promise((resolve, reject) => apiCalls.push({ path, resolve, reject })),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  listenSession: (_mid: string, _sid: string, next: Listener) => {
    listener = next;
    return () => { listener = undefined; };
  },
  send: (msg: unknown) => { wsSent.push(msg); },
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  apiCalls.length = 0;
  wsSent.length = 0;
  listener = undefined;
  localStorage.clear();
  clearFeedCache();
  clearSentImagesForTests();
  localStorage.setItem("persona.token", "test-token");
  Object.assign(getState(), { assistant: null, todos: [], sessions: {}, sessionSummaries: [], taskRows: {}, interactions: [], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  clearFeedCache();
  clearSentImagesForTests();
});

describe("Issue 1: no historical HandoffCard flash on AGY transient history change", () => {
  const item = (id: string, seq: number, text: string, role: Item["role"] = "assistant", ts = "2026-12-01T12:00:00Z"): Item =>
    ({ id, seq, role, kind: "text", text, ts });

  it("recognizes AGY :live:, :settled:, :revision: and :cut: overlays as the same history family while keeping :branch: distinct", () => {
    expect(historyBase("abc123:live:4:2")).toBe("abc123");
    expect(historyBase("abc123:settled:4")).toBe("abc123");
    expect(historyBase("abc123:revision:0123456789abcdef0123:live:1:0")).toBe("abc123");
    expect(historyBase("abc123:cut:6:live:72:0")).toBe("abc123");
    expect(historyBase("abc123:cut:6:settled:72")).toBe("abc123");
    expect(historyBase("abc123:branch:aaaa:revision:bbbb:cut:4:settled:2")).toBe("abc123:branch:aaaa");
    expect(sameHistoryFamily("abc123", "abc123:live:1:0")).toBe(true);
    expect(sameHistoryFamily("abc123:live:1:0", "abc123:settled:1")).toBe(true);
    expect(sameHistoryFamily("abc123:settled:1", "abc123:revision:0123456789abcdef0123")).toBe(true);
    expect(sameHistoryFamily("abc123:revision:aaaa", "abc123:revision:bbbb")).toBe(true);
    expect(sameHistoryFamily("abc123", "abc123:cut:6:live:72:0")).toBe(true);
    expect(sameHistoryFamily("abc123:cut:6:settled:72", "abc123")).toBe(true);
    expect(sameHistoryFamily("abc123:branch:aaaa", "abc123:branch:bbbb")).toBe(false);
    expect(sameHistoryFamily("abc123", "xyz789")).toBe(false);
  });

  it("preserves rendered items, hasMore and cache across AGY :live: -> :settled: -> base transitions", async () => {
    const scope = feedCacheScope()!;
    const initial: FeedCache = {
      machineID: "m",
      sessionID: "main",
      items: [
        item("10@a#0", 10, "上一轮提问", "user", "2026-12-01T11:58:00Z"),
        item("11@b#0", 11, "上一轮回答", "assistant", "2026-12-01T11:59:00Z"),
      ],
      hasMore: true,
      history: "agy-base-1",
    };
    writeFeedCache(scope, initial);

    let shown!: Transcript;
    const snapshots: { len: number; hasMore: boolean; loading: boolean }[] = [];
    function Probe() {
      shown = useTranscript("m", "main", { cache: { scope, manager: "" } });
      snapshots.push({ len: shown.items.length, hasMore: shown.hasMore, loading: shown.loading });
      return null;
    }

    act(() => root.render(<Probe />));
    await act(async () => apiCalls.shift()!.resolve({ items: initial.items, has_more: true, history: "agy-base-1", to_seq: 11 }));
    wsSent.length = 0;

    // Simulate AGY live turn history switch right after sending a message.
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "main",
        items: [...initial.items, item("12@live#0", 12, "新消息", "user", "2026-12-01T12:00:00Z")],
        from_seq: 0,
        to_seq: 12,
        history: "agy-base-1:live:1:0",
      } as ItemsEvent);
    });

    // While refresh GET is in flight: previous items and hasMore MUST NOT blank out, cache MUST NOT be wiped,
    // and WS MUST NOT unsubscribe/resubscribe.
    expect(shown.items.map((i) => i.id)).toEqual(["10@a#0", "11@b#0"]);
    expect(shown.hasMore).toBe(true);
    expect(shown.loading).toBe(false);
    expect(readFeedCache(scope)).not.toBeNull();
    expect(wsSent).toEqual([]);
    expect(apiCalls).toHaveLength(1);

    // Live GET returns the live turn item.
    await act(async () => apiCalls.shift()!.resolve({
      items: [...initial.items, item("12@live#0", 12, "新消息", "user", "2026-12-01T12:00:00Z")],
      has_more: true,
      history: "agy-base-1:live:1:0",
      to_seq: 12,
    }));
    expect(shown.items.map((i) => i.id)).toEqual(["10@a#0", "11@b#0", "12@live#0"]);

    // Transition back to base history once native export writes real item id.
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "main",
        items: [],
        from_seq: 0,
        to_seq: 13,
        history: "agy-base-1",
      } as ItemsEvent);
    });
    expect(shown.items.map((i) => i.id)).toEqual(["10@a#0", "11@b#0", "12@live#0"]);
    expect(shown.hasMore).toBe(true);

    await act(async () => apiCalls.shift()!.resolve({
      items: [
        ...initial.items,
        item("12@exported#0", 12, "新消息", "user", "2026-12-01T12:00:00Z"),
        item("13@exported#0", 13, "最终回复", "assistant", "2026-12-01T12:00:05Z"),
      ],
      has_more: true,
      history: "agy-base-1",
      to_seq: 13,
    }));
    // Live item cleanly replaced by exported item with zero duplicates and zero empty frames.
    expect(shown.items.map((i) => i.id)).toEqual(["10@a#0", "11@b#0", "12@exported#0", "13@exported#0"]);
    expect(snapshots.every((s) => s.len > 0 && s.hasMore)).toBe(true);
  });

  it("keeps older already-loaded turns and hasMore=false when AGY refreshTransient returns only the newest 2-turn tail", async () => {
    const scope = feedCacheScope()!;
    const fullHistory: Item[] = [
      item("1@a#0", 1, "第 1 轮提问", "user", "2026-12-02T11:30:00Z"),
      item("2@a#0", 2, "第 1 轮回答", "assistant", "2026-12-02T11:30:05Z"),
      item("3@a#0", 3, "第 2 轮提问", "user", "2026-12-02T11:31:00Z"),
      item("4@a#0", 4, "第 2 轮回答", "assistant", "2026-12-02T11:31:05Z"),
      item("5@a#0", 5, "第 3 轮提问", "user", "2026-12-02T11:32:00Z"),
      item("6@a#0", 6, "第 3 轮回答", "assistant", "2026-12-02T11:32:05Z"),
      item("7@a#0", 7, "第 4 轮提问", "user", "2026-12-02T11:33:00Z"),
      item("8@a#0", 8, "第 4 轮回答", "assistant", "2026-12-02T11:33:05Z"),
    ];

    let shown!: Transcript;
    const snapshots: { seqs: number[]; hasMore: boolean }[] = [];
    function Probe() {
      shown = useTranscript("m", "agy-conv", { cache: { scope, manager: "" } });
      snapshots.push({ seqs: shown.items.map((i) => i.seq), hasMore: shown.hasMore });
      return null;
    }

    act(() => root.render(<Probe />));
    // Initial load has all 4 turns (seq 1..8) and has_more: false.
    await act(async () => apiCalls.shift()!.resolve({ items: fullHistory, has_more: false, history: "agy-base-2", to_seq: 8 }));
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6, 7, 8]);
    expect(shown.hasMore).toBe(false);
    snapshots.length = 0;

    // User sends turn 5: AGY flips to :live:, refreshTransient requests ?turns=2 and receives ONLY seq 7..9 with has_more: true.
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "agy-conv",
        items: [item("9@live#0", 9, "第 5 轮提问", "user", "2026-12-02T11:34:00Z")],
        from_seq: 8,
        to_seq: 9,
        history: "agy-base-2:live:1:0",
      } as ItemsEvent);
    });
    await act(async () => apiCalls.shift()!.resolve({
      items: [
        item("7@live#0", 7, "第 4 轮提问", "user", "2026-12-02T11:33:00Z"),
        item("8@live#0", 8, "第 4 轮回答", "assistant", "2026-12-02T11:33:05Z"),
        item("9@live#0", 9, "第 5 轮提问", "user", "2026-12-02T11:34:00Z"),
      ],
      has_more: true,
      history: "agy-base-2:live:1:0",
      to_seq: 9,
    }));
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9]);
    expect(shown.hasMore).toBe(false);

    // AGY settles to base history, again returning only the newest 2 turns (seq 7..10) with has_more: true.
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "agy-conv",
        items: [],
        from_seq: 9,
        to_seq: 10,
        history: "agy-base-2",
      } as ItemsEvent);
    });
    await act(async () => apiCalls.shift()!.resolve({
      items: [
        item("7@settled#0", 7, "第 4 轮提问", "user", "2026-12-02T11:33:00Z"),
        item("8@settled#0", 8, "第 4 轮回答", "assistant", "2026-12-02T11:33:05Z"),
        item("9@settled#0", 9, "第 5 轮提问", "user", "2026-12-02T11:34:00Z"),
        item("10@settled#0", 10, "第 5 轮回答", "assistant", "2026-12-02T11:34:10Z"),
      ],
      has_more: true,
      history: "agy-base-2",
      to_seq: 10,
    }));
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9, 10]);
    expect(shown.hasMore).toBe(false);
    // At no point after initial load were turns 1..3 evicted or hasMore flipped to true.
    expect(snapshots.length).toBeGreaterThan(0);
    expect(snapshots.every((s) => s.seqs.length >= 8 && !s.hasMore)).toBe(true);
  });

  it("preserves streaming text, loaded turns and hasMore=false across AGY :revision: switches and send-reconcile subscribe replays", async () => {
    const scope = feedCacheScope()!;
    const fullHistory: Item[] = [
      item("1@a#0", 1, "第 1 轮提问", "user", "2026-12-02T11:30:00Z"),
      item("2@a#0", 2, "第 1 轮回答", "assistant", "2026-12-02T11:30:05Z"),
      item("3@a#0", 3, "第 2 轮提问", "user", "2026-12-02T11:31:00Z"),
      item("4@a#0", 4, "第 2 轮回答", "assistant", "2026-12-02T11:31:05Z"),
      item("5@a#0", 5, "第 3 轮提问", "user", "2026-12-02T11:32:00Z"),
      item("6@a#0", 6, "第 3 轮回答", "assistant", "2026-12-02T11:32:05Z"),
    ];

    let shown!: Transcript;
    function Probe() {
      shown = useTranscript("m", "agy-rev", { cache: { scope, manager: "" }, assistant: true });
      return null;
    }

    act(() => root.render(<Probe />));
    await act(async () => apiCalls.shift()!.resolve({ items: fullHistory, has_more: false, history: "agy:rev:revision:aaaa1111", to_seq: 6 }));
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6]);
    expect(shown.hasMore).toBe(false);

    // Turn 4 starts streaming live text.
    act(() => {
      listener!.delta!("第 4 轮正在流式输出…");
    });
    expect(shown.streaming).toBe("第 4 轮正在流式输出…");

    // 1) A send-reconcile subscribe replay without since_seq delivers only the newest 2 turns with has_more=true.
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "agy-rev",
        items: [
          item("5@a#0", 5, "第 3 轮提问", "user", "2026-12-02T11:32:00Z"),
          item("6@a#0", 6, "第 3 轮回答", "assistant", "2026-12-02T11:32:05Z"),
          item("7@live#0", 7, "第 4 轮提问", "user", "2026-12-02T11:33:00Z"),
        ],
        has_more: true,
        from_seq: 5,
        to_seq: 7,
        history: "agy:rev:revision:aaaa1111",
      } as ItemsEvent);
    });
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6, 7]);
    expect(shown.hasMore).toBe(false);
    // Older turn's assistant text (seq 6) MUST NOT kill turn 4's live streaming text.
    expect(shown.streaming).toBe("第 4 轮正在流式输出…");

    // 2) AGY planner step updates in place, changing :revision:aaaa1111 -> :revision:bbbb2222.
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "agy-rev",
        items: [],
        from_seq: 7,
        to_seq: 7,
        history: "agy:rev:revision:bbbb2222",
      } as ItemsEvent);
    });
    // Must stay loading=false and keep streaming intact while refreshTransient is in flight.
    expect(shown.loading).toBe(false);
    expect(shown.streaming).toBe("第 4 轮正在流式输出…");

    // refreshTransient returns turns 3 & 4 (user only so far) with has_more=true: older turns 1..2 & streaming survive.
    await act(async () => apiCalls.shift()!.resolve({
      items: [
        item("5@a#0", 5, "第 3 轮提问", "user", "2026-12-02T11:32:00Z"),
        item("6@a#0", 6, "第 3 轮回答", "assistant", "2026-12-02T11:32:05Z"),
        item("7@exp#0", 7, "第 4 轮提问", "user", "2026-12-02T11:33:00Z"),
      ],
      has_more: true,
      history: "agy:rev:revision:bbbb2222",
      to_seq: 7,
    }));
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6, 7]);
    expect(shown.hasMore).toBe(false);
    expect(shown.streaming).toBe("第 4 轮正在流式输出…");

    // 3) Turn 4 assistant answer finally lands -> clears streaming cleanly while preserving turns 1..4.
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "agy-rev",
        items: [item("8@exp#0", 8, "第 4 轮最终回复", "assistant", "2026-12-02T11:33:05Z")],
        from_seq: 7,
        to_seq: 8,
        history: "agy:rev:revision:bbbb2222",
      } as ItemsEvent);
    });
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6, 7, 8]);
    expect(shown.hasMore).toBe(false);
    expect(shown.streaming).toBe("");
  });

  it("requests enough turns to preserve all loaded turns when a genuine :branch: rewrite fires", async () => {
    const scope = feedCacheScope()!;
    const fourTurns: Item[] = [
      item("1@a#0", 1, "T1", "user"), item("2@a#0", 2, "A1", "assistant"),
      item("3@a#0", 3, "T2", "user"), item("4@a#0", 4, "A2", "assistant"),
      item("5@a#0", 5, "T3", "user"), item("6@a#0", 6, "A3", "assistant"),
      item("7@a#0", 7, "T4", "user"), item("8@a#0", 8, "A4", "assistant"),
    ];

    let shown!: Transcript;
    function Probe() {
      shown = useTranscript("m", "agy-branch", { cache: { scope, manager: "" }, assistant: true });
      return null;
    }

    act(() => root.render(<Probe />));
    await act(async () => apiCalls.shift()!.resolve({ items: fourTurns, has_more: false, history: "agy:b:branch:1111", to_seq: 8 }));
    expect(shown.items).toHaveLength(8);

    // Genuine :branch: change triggers rewritten(): must keep loading=false and request turns=5 (4 loaded + 1).
    act(() => {
      listener!.items!({
        machine_id: "m",
        session_id: "agy-branch",
        items: [],
        from_seq: 0,
        to_seq: 9,
        history: "agy:b:branch:2222",
      } as ItemsEvent);
    });
    expect(shown.loading).toBe(false);
    expect(shown.items).toHaveLength(8);
    expect(apiCalls).toHaveLength(1);
    expect(apiCalls[0].path).toContain("turns=5&fold_work=1&lazy_images=1");

    await act(async () => apiCalls.shift()!.resolve({
      items: [...fourTurns, item("9@b#0", 9, "T5", "user")],
      has_more: false,
      history: "agy:b:branch:2222",
      to_seq: 9,
    }));
    expect(shown.items.map((i) => i.seq)).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9]);
    expect(shown.hasMore).toBe(false);
  });

  it("suppresses historical HandoffCards while loading with empty items, while preserving empty-chat and current-turn cards", () => {
    const oldFeed: FeedItem[] = [
      { id: "h-old-1", conversation: "main", at: "2026-11-20T08:00:00Z", kind: "task", ref: "todo-old-1", body: { title: "旧任务1" } },
      { id: "h-old-2", conversation: "main", at: "2026-11-25T08:00:00Z", kind: "task", ref: "todo-old-2", body: { title: "旧任务2" } },
    ];
    const currentFeed: FeedItem = { id: "h-now", conversation: "main", at: "2026-12-01T12:01:00Z", kind: "task", ref: "todo-now", body: { title: "本轮任务" } };
    const allFeed = [...oldFeed, currentFeed];

    // While loading with no baseline items yet: MUST dump 0 historical HandoffCards.
    const duringLoading = displayLines([], allFeed, transcriptFeedFrom([], false, true));
    expect(duringLoading.filter((l) => l.kind === "feed")).toEqual([]);

    // Brand-new empty conversation after loading finishes: feed renders normally.
    const emptyLoaded = displayLines([], [currentFeed], transcriptFeedFrom([], false, false));
    expect(emptyLoaded.filter((l) => l.kind === "feed").map((l) => l.id)).toEqual(["feed-h-now"]);

    // Paginated conversation with hasMore=true: hides old cards, keeps current-turn HandoffCard.
    const pageItems = [item("10@a#0", 10, "提问", "user", "2026-12-01T12:00:00Z")];
    const lines = chatLines(pageItems);
    const paginated = displayLines(lines, allFeed, transcriptFeedFrom(pageItems, true, false));
    expect(paginated.filter((l) => l.kind === "feed").map((l) => l.id)).toEqual(["feed-h-now"]);

    // After loadEarlier reaches start (hasMore=false): all historical cards appear.
    const full = displayLines(lines, allFeed, transcriptFeedFrom(pageItems, false, false));
    expect(full.filter((l) => l.kind === "feed").map((l) => l.id)).toEqual(["feed-h-old-1", "feed-h-old-2", "feed-h-now"]);
  });
});

describe("Issue 2: completed Pass/verify cards move from Needs you to Done", () => {
  const at = "2026-12-01T10:00:00Z";
  const now = Date.parse("2026-12-01T10:05:00Z");

  it("places verify/user_check asks in Done while keeping needs_user, open plans, and permission asks in Needs you", () => {
    const verifyAccepted: Todo = {
      id: "t-verify-accepted",
      title: "部署首页改版",
      origin: "main",
      created_at: at,
      updated_at: at,
      done_at: at,
      done_by: "review",
      supervision: { supervisor: "main", state: "accepted", updated_at: at, reviews: [{ at, verdict: "accepted" }] },
      ask: { verdict: "✅ 做完了：已部署，按下面验收", asked_at: at },
    };
    const verifyOpen: Todo = {
      id: "t-verify-open",
      title: "验证配置更新",
      origin: "main",
      stage: "verify",
      created_at: at,
      updated_at: at,
      ask: { outcome: "user_check", verdict: "做完了：已部署，按下面验收", asked_at: at },
    };
    const decideTodo: Todo = {
      id: "t-decide",
      title: "选择灰度比例",
      origin: "main",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "main", state: "needs_user", updated_at: at, reviews: [{ at, verdict: "needs_user" }] },
      ask: { outcome: "decide", verdict: "需要你决定：10% 还是 50%", recommend: "10%", asked_at: at },
    };
    const permTodo: Todo = {
      id: "t-perm",
      title: "执行数据库迁移",
      origin: "main",
      created_at: at,
      updated_at: at,
      agents: [{ machine_id: "m1", session_id: "s-perm", linked_at: at }],
    };
    const permSession = { machine_id: "m1", session_id: "s-perm", title: "Migration", state: "needs_you", status: "blocked", updated_at: at } as Session;
    const permIx = { id: "ix-perm", machine_id: "m1", session_id: "s-perm", kind: "permission", tool: "Bash", created_at: at } as Interaction;
    const openPlan: TaskPlan = {
      id: "plan-1",
      conversation: "main",
      state: "open",
      created_at: at,
      tasks: [{ title: "待开始任务", machine: "m1", cwd: "/repo", prompt: "do work" }],
    };

    const entries = assistantEntries({
      conversation: "main",
      main: "main",
      todos: [verifyAccepted, verifyOpen, decideTodo, permTodo],
      sessions: [permSession],
      interactions: [permIx],
      plans: { [openPlan.id]: openPlan },
      feed: [],
      now,
    });

    const needsIds = entries.needsYou.map((i) => i.kind === "task" ? i.todo.id : i.kind === "plan" ? i.plan.id : i.key);
    const doneIds = entries.done.map((i) => i.kind === "task" ? i.todo.id : i.key);

    expect(needsIds).toContain("t-decide");
    expect(needsIds).toContain("t-perm");
    expect(needsIds).toContain("plan-1");
    expect(needsIds).not.toContain("t-verify-accepted");
    expect(needsIds).not.toContain("t-verify-open");

    expect(doneIds).toContain("t-verify-accepted");
    expect(doneIds).toContain("t-verify-open");

    // Clearing the verify card in Done removes it cleanly.
    const doneRow = entries.done.find((i) => i.kind === "task" && i.todo.id === "t-verify-accepted")!;
    if (doneRow.kind === "task") {
      clearDoneTasks([{ todo: doneRow.todo, signature: doneRow.signature, doneAt: doneRow.doneAt }]);
    }
    const afterClear = assistantEntries({
      conversation: "main",
      main: "main",
      todos: [verifyAccepted, verifyOpen, decideTodo, permTodo],
      sessions: [permSession],
      interactions: [permIx],
      plans: { [openPlan.id]: openPlan },
      feed: [],
      clearedDone: getDoneCleared(),
      now,
    });
    expect(afterClear.done.map((i) => i.kind === "task" ? i.todo.id : i.key)).toEqual(["t-verify-open"]);
  });

  it("keeps the Pass button available in TaskPanel even after the completed verify task released its agent", () => {
    const releasedVerifyTodo: Todo = {
      id: "t-verify-released",
      title: "已部署待点通过",
      origin: "main",
      created_at: at,
      updated_at: at,
      done_at: at,
      done_by: "review",
      agents: [{ machine_id: "m1", session_id: "s-old", linked_at: at, released_at: at }],
      supervision: { supervisor: "main", state: "accepted", updated_at: at, reviews: [{ at, verdict: "accepted" }] },
      ask: { verdict: "✅ 做完了：已部署，按下面验收", asked_at: at },
    };
    Object.assign(getState(), { todos: [releasedVerifyTodo] });

    act(() => root.render(<TaskPanel todoId="t-verify-released" onClose={() => {}} />));

    expect(host.textContent).toContain("已部署，按下面验收");
    expect(host.textContent).toContain(t("assistant-brief.accept"));
  });
});

describe("Issue 3: sent image previews persist across optimistic, echoed and reload states", () => {
  const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII=";
  const pendingImg: Item = { id: "pending:m1#0", seq: 0, role: "user", kind: "image", image: { mime: "image/png", data: png } };

  it("preserves sent inline image when transcript echoes text-only without <attached_images> or image items", () => {
    rememberSentImages("m1", "s1", "client-1", [pendingImg]);
    const echoedItems: Item[] = [
      { id: "12@live#0", seq: 12, role: "user", kind: "text", text: "看看这张图", client_msg_id: "client-1", ts: "2026-12-01T12:00:00Z" },
    ];
    const hydrated = hydrateSentImages(segments(echoedItems), "m1", "s1");
    expect(hydrated[0].user?.images).toHaveLength(1);

    act(() => root.render(<UserBubble msg={hydrated[0].user!} mid="m1" sid="s1" />));
    const imgs = [...host.querySelectorAll("img")];
    expect(imgs).toHaveLength(1);
    expect(imgs[0].getAttribute("src")).toContain("data:image/png;base64,");
  });

  it("also preserves sent inline image via bound item id when echoed item omits client_msg_id", () => {
    rememberSentImages("m1", "s1", "client-2", [pendingImg]);
    expect(bindEchoedImages("m1", "s1", "client-2", "15@abc#0")).toBe(true);
    const echoedItems: Item[] = [
      { id: "15@abc#0", seq: 15, role: "user", kind: "text", text: "无 id 回显", ts: "2026-12-01T12:00:00Z" },
    ];
    const hydrated = hydrateSentImages(segments(echoedItems), "m1", "s1");
    expect(hydrated[0].user?.images).toHaveLength(1);
  });

  it("uses authoritative <attached_images> without duplicating once persisted and across full page reload", () => {
    rememberSentImages("m1", "s1", "client-3", [pendingImg]);
    const persistedItems: Item[] = [
      {
        id: "20@exp#0",
        seq: 20,
        role: "user",
        kind: "text",
        text: "看看这张图\n\n<attached_images>\n/Users/demo/.persona/uploads/2026-12-01/abcd1234.png\n</attached_images>",
        client_msg_id: "client-3",
        ts: "2026-12-01T12:00:00Z",
      },
    ];
    const hydrated = hydrateSentImages(segments(persistedItems), "m1", "s1");
    expect(hydrated[0].user?.photos).toEqual(["/Users/demo/.persona/uploads/2026-12-01/abcd1234.png"]);
    expect(hydrated[0].user?.images).toEqual([]); // no duplicate inline image when photos exist

    // Simulate full page reload (in-memory sent-images cleared): thumbnail still renders via AttachedPhotos.
    clearSentImagesForTests();
    const afterReload = hydrateSentImages(segments(persistedItems), "m1", "s1");
    act(() => root.render(<UserBubble msg={afterReload[0].user!} mid="m1" sid="s1" />));
    const imgs = [...host.querySelectorAll("img")];
    expect(imgs).toHaveLength(1);
    expect(imgs[0].getAttribute("src")).toContain("/api/v1/machines/m1/file/thumb");
    expect(imgs[0].getAttribute("src")).toContain("abcd1234.png");
  });

  it("preserves sent inline image across AGY :live: -> :settled: id changes, text-only echoes without client_msg_id, and F5 reload", () => {
    const sentAt = Date.parse("2026-12-02T11:36:00Z");
    rememberSentImages("m1", "agy-1", "client-agy-1", [pendingImg], "请用 2 句话确认看到我发的测试图片即可。", sentAt);
    expect(bindEchoedImages("m1", "agy-1", "client-agy-1", "15@hist:live:15:1#0")).toBe(true);

    // 1) After AGY settles, item id loses :live: suffix and client_msg_id is omitted.
    const settledItems: Item[] = [
      { id: "15@hist#0", seq: 15, role: "user", kind: "text", text: "请用 2 句话确认看到我发的测试图片即可。", ts: "2026-12-02T11:36:02Z" },
    ];
    expect(hydrateSentImages(segments(settledItems), "m1", "agy-1")[0].user?.images).toHaveLength(1);

    // 2) Simulated F5 reload (in-memory store cleared, sessionStorage retained) with brand-new item id and no client_msg_id.
    resetSentImagesMemoryForTests();
    const reloadedItems: Item[] = [
      { id: "15@reloaded#0", seq: 15, role: "user", kind: "text", text: "请用 2 句话确认看到我发的测试图片即可。", ts: "2026-12-02T11:36:02Z" },
    ];
    const afterReload = hydrateSentImages(segments(reloadedItems), "m1", "agy-1");
    expect(afterReload[0].user?.images).toHaveLength(1);

    // 3) ChatLine hydration (actual render path of ChatView -> ChatLineView -> SegmentView) also preserves the image.
    const hydratedLines = hydrateSentImageLines(chatLines(reloadedItems, { live: false }), "m1", "agy-1");
    expect(hydratedLines[0]?.kind).toBe("segment");
    const segUser = hydratedLines[0]?.kind === "segment" ? hydratedLines[0].seg.user : undefined;
    expect(segUser?.images).toHaveLength(1);

    act(() => root.render(<UserBubble msg={segUser!} mid="m1" sid="agy-1" />));
    const imgs = [...host.querySelectorAll("img")];
    expect(imgs).toHaveLength(1);
    expect(imgs[0].getAttribute("src")).toContain("data:image/png;base64,");
  });
});
