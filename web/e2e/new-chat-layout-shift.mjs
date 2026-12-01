// Headless Chrome E2E reproduction & regression test for new-chat layout shifts.
// Covers 4 scenarios:
//   1) Empty main chat -> first turn (TokenCalendar, MainRuntimeBadge, Starter->ChatView handoff, AssistantActionBar/WrapUpChips)
//   2) Archive old main chat -> new main chat (NewMainDialog -> empty centered Starter -> first turn)
//   3) Few messages -> full screen overflow (NavRail --chat-nav-clearance & scrollbar-gutter: stable)
//   4) Inserting cards into conversation stream (ask_user selection card, task plan card with brief, review conclusion card)
//
// Usage:
//   node web/e2e/new-chat-layout-shift.mjs [http://127.0.0.1:41739/] [--measure-only]
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { chromium } from "../node_modules/playwright-core/index.mjs";

const args = process.argv.slice(2);
const measureOnly = args.includes("--measure-only");
const address = args.find((a) => !a.startsWith("--")) || "http://127.0.0.1:41739/";
const base = new URL(address);

const MID = "demo";
const CHAT = "[data-chat-scroll]";

const chrome = [
  process.env.CHROME_BIN,
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium",
  "/usr/bin/chromium-browser",
].filter(Boolean).find((p) => existsSync(p));

const delay = (ms) => new Promise((r) => setTimeout(r, ms));

const USAGE_DAYS = {
  usage: {
    zone: "UTC",
    stored: true,
    days: Array.from({ length: 30 }, (_, i) => ({
      date: `2026-11-${String(i + 1).padStart(2, "0")}`,
      in: 50_000 + i * 1000,
      out: 20_000 + i * 500,
      cache_write: 100_000,
      cache_read: 400_000,
    })),
  },
};

function makeSession(sid, extra = {}) {
  return {
    machine_id: MID,
    session_id: sid,
    title: "",
    agent: "assistant",
    assistant: true,
    status: "idle",
    state: "idle",
    updated_at: "2026-12-01T07:00:00Z",
    capabilities: { read: true, send: true },
    ...extra,
  };
}

function makeMessages(prefix, count) {
  return Array.from({ length: count }, (_, i) => [
    {
      id: `${prefix}u-${i}#0`,
      seq: i * 2 + 1,
      ts: `2026-12-01T07:${String(i).padStart(2, "0")}:00Z`,
      role: "user",
      kind: "text",
      text: `${prefix} User question #${i + 1}: checking layout stability across new chat transitions.`,
    },
    {
      id: `${prefix}a-${i}#0`,
      seq: i * 2 + 2,
      ts: `2026-12-01T07:${String(i).padStart(2, "0")}:10Z`,
      role: "assistant",
      kind: "text",
      text: `**${prefix} Reply #${i + 1}**\n\n` + Array(3).fill("This paragraph keeps the conversation realistic and measurable in headless Chrome.").join("\n\n"),
    },
  ]).flat();
}

const LAZY_CHUNK_PATTERN = /\/assets\/(TokenCalendar|MainRuntimeBadge|TaskEntries|HandoffCard|TaskBrief|ReviewConclusion|ViewBody)[^/]*\.js/;

async function createHarness(browser, state, { viewport = { width: 1024, height: 820 }, delayLazyMs = 150 } = {}) {
  const ctx = await browser.newContext({
    viewport,
    locale: "zh-CN",
    serviceWorkers: "block",
  });
  await ctx.addInitScript(() => {
    localStorage.setItem("persona.token", "synthetic-e2e-token");
    localStorage.setItem("persona.language", "zh");
  });

  let ws = null;

  await ctx.route("**/*", async (route) => {
    const req = route.request();
    const u = new URL(req.url());
    if (!u.pathname.startsWith("/api/")) {
      if (delayLazyMs > 0 && LAZY_CHUNK_PATTERN.test(u.pathname)) {
        await delay(delayLazyMs);
      }
      return route.continue();
    }

    const path = u.pathname.replace(/^\/api\/v1/, "");
    const method = req.method();

    if (path === "/assistant/conversations" && method === "POST") {
      const body = req.postDataJSON();
      await delay(state.startDelayMs ?? 200);
      const sid = state.nextMainSid();
      const s = makeSession(sid, { status: "working", state: "working" });
      state.main = sid;
      state.sessions.set(sid, s);
      state.items.set(sid, [
        {
          id: `${sid}-u0#0`,
          seq: 1,
          ts: new Date().toISOString(),
          role: "user",
          kind: "text",
          text: body.prompt || "hello",
        },
      ]);
      state.feeds.set(sid, []);
      if (ws) {
        ws.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [...state.sessions.values()] }));
      }
      return route.fulfill({ json: { session: s } });
    }

    if (path === "/assistant/main/new" && method === "POST") {
      const oldMain = state.main;
      state.main = "";
      if (oldMain && state.sessions.has(oldMain)) {
        state.sessions.set(oldMain, { ...state.sessions.get(oldMain), archived: true });
      }
      return route.fulfill({ json: { ok: true, archived: oldMain, carried: true } });
    }

    if (method !== "GET") {
      return route.fulfill({ json: { ok: true } });
    }

    if (path === "/assistant" && u.searchParams.get("view") === "main-runtime") {
      await delay(state.mainRuntimeDelayMs ?? 180);
      if (!state.main) return route.fulfill({ json: { state: "unknown" } });
      return route.fulfill({
        json: {
          session_id: state.main,
          machine_id: MID,
          state: "running",
          source: "native",
          harness: "claude",
        },
      });
    }

    if (path === "/usage/days") {
      await delay(state.usageDelayMs ?? 180);
      return route.fulfill({ json: USAGE_DAYS });
    }

    if (path === "/assistant") {
      return route.fulfill({
        json: {
          machine_id: MID,
          main: state.main || "",
          main_machine_id: MID,
          conversations: [...state.sessions.values()],
        },
      });
    }

    if (path === "/assistant/readiness") {
      return route.fulfill({ json: { ready: true, mode: "ready" } });
    }

    const itemsMatch = path.match(/^\/sessions\/([^/]+)\/([^/]+)\/items$/);
    if (itemsMatch) {
      const sid = itemsMatch[2];
      const list = state.items.get(sid) ?? [];
      return route.fulfill({
        json: { items: list, has_more: false, more_after: false, history: `h-${sid}`, from_seq: 1, to_seq: list.length },
      });
    }

    const infoMatch = path.match(/^\/sessions\/([^/]+)\/([^/]+)\/info$/);
    if (infoMatch) {
      const sid = infoMatch[2];
      return route.fulfill({ json: state.sessions.get(sid) ?? makeSession(sid) });
    }

    const feedMatch = path.match(/^\/assistant\/conversations\/([^/]+)\/feed$/);
    if (feedMatch) {
      const sid = feedMatch[1];
      return route.fulfill({ json: { items: state.feeds.get(sid) ?? [] } });
    }

    const staticData = {
      "/health": { version: "e2e" },
      "/machines": { machines: [{ id: MID, name: "Demo Host", online: true }] },
      "/sessions": { sessions: [...state.sessions.values()], total: state.sessions.size, has_more: false },
      "/interactions": { interactions: state.interactions ?? [] },
      "/todos": { todos: state.todos ?? [] },
      "/inbox": { items: state.inbox ?? [] },
      "/managers": { managers: [], default_id: "" },
      "/workspaces": { workspaces: [] },
      "/extensions": { extensions: [] },
      "/pins": { spaces: [], sessions: [], sections: [] },
      "/mutes": { spaces: [], sessions: [], allowed: [] },
      "/agents/sessions": { sessions: [] },
      "/personas": { personas: [] },
      "/looks": { looks: [], current: { id: "" } },
      "/usage/windows": { accounts: [] },
      "/assistant/models": { launchers: [] },
    };
    return route.fulfill({ json: staticData[path] ?? {} });
  });

  await ctx.routeWebSocket(/\/api\/v1\/ws/, (socket) => {
    ws = socket;
    socket.send(JSON.stringify({
      type: "hello",
      server_version: "e2e",
      features: ["assistant_main_new", "assistant_main_clear", "assistant_views"],
      protocol: 1,
      hub_name: "E2E Hub",
    }));
    socket.send(JSON.stringify({ type: "machines", machines: [{ id: MID, name: "Demo Host", online: true }] }));
    socket.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [...state.sessions.values()] }));
    socket.onMessage((m) => {
      const e = JSON.parse(String(m));
      if (e.type === "app_ping") socket.send(JSON.stringify({ type: "pong", id: e.id }));
    });
  });

  const page = await ctx.newPage();
  page.setDefaultTimeout(15_000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));

  return {
    ctx,
    page,
    errors,
    sendWs(msg) {
      assert.ok(ws, "WebSocket not connected");
      ws.send(JSON.stringify(msg));
    },
  };
}

/**
 * Installs a per-rAF geometry sampler inside the page that tracks bounding boxes of key elements
 * over a duration or until stopped, returning min/max/deltas.
 */
async function startSampler(page, selectors) {
  await page.evaluate((sels) => {
    window.__shiftSamples = [];
    window.__shiftRunning = true;
    const sample = () => {
      const snap = { t: performance.now(), els: {} };
      for (const [name, sel] of Object.entries(sels)) {
        const el = document.querySelector(sel);
        if (el) {
          const r = el.getBoundingClientRect();
          const cs = getComputedStyle(el);
          snap.els[name] = {
            top: r.top,
            left: r.left,
            right: r.right,
            bottom: r.bottom,
            width: r.width,
            height: r.height,
            paddingRight: parseFloat(cs.paddingRight) || 0,
            scrollTop: el.scrollTop,
            scrollHeight: el.scrollHeight,
            clientHeight: el.clientHeight,
            clientWidth: el.clientWidth,
            offsetWidth: el.offsetWidth,
          };
        }
      }
      window.__shiftSamples.push(snap);
      if (window.__shiftRunning) requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  }, selectors);
}

async function stopSampler(page) {
  return page.evaluate(() => {
    window.__shiftRunning = false;
    return window.__shiftSamples || [];
  });
}

function summarizeShift(samples, key, { skipFirstMs = 0 } = {}) {
  const valid = samples.filter((s) => s.els[key]);
  if (valid.length < 2) return { count: valid.length, dy: 0, dx: 0, dw: 0, dRight: 0, dHeight: 0, maxFrameDy: 0 };
  const t0 = valid[0].t;
  const filtered = valid.filter((s) => s.t - t0 >= skipFirstMs);
  if (filtered.length < 2) return { count: filtered.length, dy: 0, dx: 0, dw: 0, dRight: 0, dHeight: 0, maxFrameDy: 0 };
  const tops = filtered.map((s) => s.els[key].top);
  const lefts = filtered.map((s) => s.els[key].left);
  const rights = filtered.map((s) => s.els[key].right);
  const widths = filtered.map((s) => s.els[key].width);
  const heights = filtered.map((s) => s.els[key].height);
  let maxFrameDy = 0;
  for (let i = 1; i < filtered.length; i++) {
    maxFrameDy = Math.max(maxFrameDy, Math.abs(filtered[i].els[key].top - filtered[i - 1].els[key].top));
  }
  return {
    count: filtered.length,
    firstTop: Math.round(tops[0] * 10) / 10,
    lastTop: Math.round(tops.at(-1) * 10) / 10,
    dy: Math.round((Math.max(...tops) - Math.min(...tops)) * 10) / 10,
    dx: Math.round((Math.max(...lefts) - Math.min(...lefts)) * 10) / 10,
    dRight: Math.round((Math.max(...rights) - Math.min(...rights)) * 10) / 10,
    dw: Math.round((Math.max(...widths) - Math.min(...widths)) * 10) / 10,
    dHeight: Math.round((Math.max(...heights) - Math.min(...heights)) * 10) / 10,
    maxFrameDy: Math.round(maxFrameDy * 10) / 10,
  };
}

const browser = await chromium.launch({
  headless: true,
  ...(chrome ? { executablePath: chrome } : {}),
  args: ["--no-sandbox"],
});

const report = {};

try {
  // ── Scenario 1: Empty main chat -> first turn ──────────────────────────────
  {
    let seq = 1;
    const state = {
      main: "",
      sessions: new Map(),
      items: new Map(),
      feeds: new Map(),
      inbox: [
        {
          id: "inb-1",
          title: "Pending wrap-up item",
          source: "lark",
          handoffs: [{ session_id: "new-main-1", at: "2026-12-01T07:00:00Z" }],
        },
      ],
      nextMainSid: () => `new-main-${seq++}`,
    };
    const h = await createHarness(browser, state);
    try {
      await h.page.goto(new URL("/", base).href);
      await h.page.waitForSelector("[data-new-conversation] textarea");

      // Phase 1A: Observe empty centered state as TokenCalendar + MainRuntimeBadge load asynchronously
      await startSampler(h.page, {
        composer: "[data-new-conversation] textarea",
        title: "[data-new-conversation] h1",
      });
      await h.page.waitForTimeout(700);
      const emptySamples = await stopSampler(h.page);
      const emptyComposer = summarizeShift(emptySamples, "composer");
      const emptyTitle = summarizeShift(emptySamples, "title");

      // Phase 1B: Send first message -> Starter docked -> ChatView mounts -> MainRuntimeBadge + AssistantActionBar + NavRail settle
      await h.page.fill("[data-new-conversation] textarea", "帮我看看今天有什么安排");
      await h.page.click('button[aria-label="发送"]');
      await h.page.waitForSelector("[data-start-pending] [data-user-bubble]");
      // Let FLIP animation (220ms) finish if still running before start resolves, or capture immediately upon ChatView transition
      await h.page.waitForTimeout(80);
      await startSampler(h.page, {
        bubble: "[data-user-bubble]",
        scroller: "[data-chat-scroll]",
        content: "[data-chat-content]",
        composer: "textarea",
        dock: "[data-chat-dock]",
      });
      // Wait for ChatView to mount and all async slots (MainRuntimeBadge, AssistantActionBar, WrapUpChips, NavRail) to settle
      await h.page.waitForSelector("[data-chat-dock] textarea");
      await h.page.waitForTimeout(700);
      const handoffSamples = await stopSampler(h.page);

      // Separate: Starter->ChatView handoff (all frames) vs ChatView-only post-mount settle
      const chatOnlySamples = handoffSamples.filter((s) => s.els.scroller && s.els.dock);
      report.scenario1_empty_to_first_turn = {
        emptySettleComposerDy: emptyComposer.dy,
        emptySettleTitleDy: emptyTitle.dy,
        handoffBubbleDy: summarizeShift(handoffSamples, "bubble").dy,
        handoffBubbleDx: summarizeShift(handoffSamples, "bubble").dRight,
        chatSettleBubbleDy: summarizeShift(chatOnlySamples, "bubble").dy,
        chatSettleScrollerTopDy: summarizeShift(chatOnlySamples, "scroller").dy,
        chatSettleComposerTopDy: summarizeShift(chatOnlySamples, "composer").dy,
        chatSettleDockHeightDiff: summarizeShift(chatOnlySamples, "dock").dHeight,
        chatSettleContentPaddingRightDiff: (() => {
          const prs = chatOnlySamples.filter((s) => s.els.content).map((s) => s.els.content.paddingRight);
          return prs.length ? Math.round((Math.max(...prs) - Math.min(...prs)) * 10) / 10 : 0;
        })(),
        errors: h.errors,
      };
    } finally {
      await h.ctx.close();
    }
  }

  // ── Scenario 2: Archive old main chat -> new main chat ─────────────────────
  {
    const oldSid = "old-main-1";
    let seq = 1;
    const state = {
      main: oldSid,
      sessions: new Map([[oldSid, makeSession(oldSid)]]),
      items: new Map([[oldSid, makeMessages("OLD", 6)]]),
      feeds: new Map([[oldSid, []]]),
      nextMainSid: () => `archived-new-main-${seq++}`,
    };
    const h = await createHarness(browser, state);
    try {
      await h.page.goto(new URL("/", base).href);
      await h.page.waitForSelector("[data-chat-scroll] [data-user-bubble]");
      await h.page.waitForTimeout(400);

      // Open main assistant title menu -> click "新建主对话…" -> confirm in NewMainDialog
      const moreBtn = h.page.locator("[data-assistant-name-menu]");
      await moreBtn.click();
      await h.page.getByRole("menuitem", { name: /新建主对话|New main chat/ }).click();
      const confirmBtn = h.page.getByRole("dialog").getByRole("button", { name: /新建主对话|New main chat/ });
      await confirmBtn.click();

      // Immediately upon landing on centered Starter, start sampling empty-state settle
      await h.page.waitForSelector("[data-new-conversation] textarea");
      await startSampler(h.page, {
        composer: "[data-new-conversation] textarea",
        title: "[data-new-conversation] h1",
      });
      await h.page.waitForTimeout(700);
      const emptySamples = await stopSampler(h.page);

      // Now send first message in the newly created main chat
      await h.page.fill("[data-new-conversation] textarea", "归档后的第一条消息");
      await h.page.click('button[aria-label="发送"]');
      await h.page.waitForSelector("[data-start-pending] [data-user-bubble]");
      await h.page.waitForTimeout(80);
      await startSampler(h.page, {
        bubble: "[data-user-bubble]",
        scroller: "[data-chat-scroll]",
        composer: "textarea",
        dock: "[data-chat-dock]",
      });
      await h.page.waitForSelector("[data-chat-dock] textarea");
      await h.page.waitForTimeout(700);
      const handoffSamples = await stopSampler(h.page);
      const chatOnlySamples = handoffSamples.filter((s) => s.els.scroller && s.els.dock);

      report.scenario2_archive_to_new = {
        emptySettleComposerDy: summarizeShift(emptySamples, "composer").dy,
        emptySettleTitleDy: summarizeShift(emptySamples, "title").dy,
        handoffBubbleDy: summarizeShift(handoffSamples, "bubble").dy,
        chatSettleBubbleDy: summarizeShift(chatOnlySamples, "bubble").dy,
        chatSettleScrollerTopDy: summarizeShift(chatOnlySamples, "scroller").dy,
        chatSettleComposerTopDy: summarizeShift(chatOnlySamples, "composer").dy,
        chatSettleDockHeightDiff: summarizeShift(chatOnlySamples, "dock").dHeight,
        errors: h.errors,
      };
    } finally {
      await h.ctx.close();
    }
  }

  // ── Scenario 3: Few messages -> full screen overflow (horizontal reflow) ───
  {
    const sid = "grow-main-1";
    const state = {
      main: sid,
      sessions: new Map([[sid, makeSession(sid)]]),
      items: new Map([[sid, []]]),
      feeds: new Map([[sid, []]]),
      nextMainSid: () => sid,
    };
    // 1024px viewport with sidebar open leaves ~760px chat pane -> NavRail clearance > 32px!
    const h = await createHarness(browser, state, { viewport: { width: 1024, height: 820 } });
    try {
      await h.page.goto(new URL("/", base).href);
      await h.page.waitForSelector("[data-chat-scroll] [data-chat-content]");
      await h.page.waitForTimeout(450);

      const gutterStyle = await h.page.evaluate(() => getComputedStyle(document.querySelector("[data-chat-scroll]")).scrollbarGutter);
      const beforeFirst = await h.page.evaluate(() => {
        const sc = document.querySelector("[data-chat-scroll]");
        const ct = document.querySelector("[data-chat-content]");
        const cs = getComputedStyle(ct);
        return {
          clientWidth: sc.clientWidth,
          offsetWidth: sc.offsetWidth,
          scrollHeight: sc.scrollHeight,
          clientHeight: sc.clientHeight,
          paddingRight: parseFloat(cs.paddingRight) || 0,
          contentRight: ct.getBoundingClientRect().right - (parseFloat(cs.paddingRight) || 0),
        };
      });

      // Push 1st user message (triggers NavRail ticks 0 -> 1!)
      await startSampler(h.page, {
        content: "[data-chat-content]",
        bubble: "[data-user-bubble]",
        scroller: "[data-chat-scroll]",
      });
      const firstMsg = {
        id: "g-u0#0",
        seq: 1,
        ts: "2026-12-01T07:01:00Z",
        role: "user",
        kind: "text",
        text: "第一条消息：观察 NavRail 激活后 padding-right 是否跳变",
      };
      state.items.set(sid, [firstMsg]);
      h.sendWs({ type: "items", machine_id: MID, session_id: sid, items: [firstMsg] });
      await h.page.waitForSelector("[data-user-bubble]");
      await h.page.waitForTimeout(300);
      const afterFirstSamples = await stopSampler(h.page);
      const firstPaddingRightValues = afterFirstSamples.filter((s) => s.els.content).map((s) => s.els.content.paddingRight);
      const firstPaddingRightJump = firstPaddingRightValues.length
        ? Math.round((Math.max(...firstPaddingRightValues) - Math.min(...firstPaddingRightValues)) * 10) / 10
        : 0;

      // Push more messages to overflow viewport (few -> full screen)
      await startSampler(h.page, {
        content: "[data-chat-content]",
        scroller: "[data-chat-scroll]",
      });
      const more = makeMessages("GROW", 8).map((it, idx) => ({ ...it, seq: idx + 2 }));
      state.items.set(sid, [firstMsg, ...more]);
      h.sendWs({ type: "items", machine_id: MID, session_id: sid, items: more });
      await h.page.waitForFunction(() => {
        const sc = document.querySelector("[data-chat-scroll]");
        return sc && sc.scrollHeight > sc.clientHeight + 200;
      });
      await h.page.waitForTimeout(300);
      const overflowSamples = await stopSampler(h.page);
      const overflowClientWidths = overflowSamples.filter((s) => s.els.scroller).map((s) => s.els.scroller.clientWidth);
      const overflowClientWidthDiff = overflowClientWidths.length
        ? Math.round((Math.max(...overflowClientWidths) - Math.min(...overflowClientWidths)) * 10) / 10
        : 0;

      report.scenario3_few_to_full = {
        scrollbarGutter: gutterStyle,
        beforeFirstPaddingRight: beforeFirst.paddingRight,
        firstMsgPaddingRightJump: firstPaddingRightJump,
        firstMsgBubbleDx: summarizeShift(afterFirstSamples, "bubble").dRight,
        overflowClientWidthDiff,
        overflowContentWidthDiff: summarizeShift(overflowSamples, "content").dw,
        errors: h.errors,
      };
    } finally {
      await h.ctx.close();
    }
  }

  // ── Scenario 4: Inserting cards into conversation stream ───────────────────
  {
    const sid = "cards-main-1";
    const baseItems = makeMessages("CARD", 10);
    const state = {
      main: sid,
      sessions: new Map([[sid, makeSession(sid)]]),
      items: new Map([[sid, baseItems]]),
      feeds: new Map([[sid, []]]),
      interactions: [],
      todos: [],
      nextMainSid: () => sid,
    };
    const h = await createHarness(browser, state, { viewport: { width: 1024, height: 820 }, delayLazyMs: 180 });
    try {
      await h.page.goto(new URL("/", base).href);
      await h.page.waitForFunction(() => document.querySelectorAll("[data-user-bubble]").length >= 10);
      await h.page.waitForTimeout(500);

      // 4A-pinned: Push an ask_user selection card while pinned at bottom
      // Note: [data-line] uses display:contents, so sample its firstElementChild (`> *`) for real screen-space Y!
      const lastLineSelector = '[data-chat-content] [data-line]:last-of-type > *';
      await startSampler(h.page, {
        scroller: "[data-chat-scroll]",
        lastLine: lastLineSelector,
        dock: "[data-chat-dock]",
      });
      const ask1 = {
        id: "ix-ask-1",
        machine_id: MID,
        session_id: sid,
        kind: "question",
        tool_name: "ask_user",
        questions: [
          {
            header: "发布策略",
            question: "你希望先走灰度还是直接全量？",
            options: [
              { label: "先灰度 10%", description: "观察 30 分钟后再推进" },
              { label: "直接全量", description: "立即发布到所有节点" },
              { label: "暂缓发布", description: "等明天早会确认" },
            ],
          },
        ],
        created_at: new Date().toISOString(),
      };
      state.interactions = [ask1];
      h.sendWs({ type: "interaction", interaction: ask1 });
      await h.page.waitForSelector("[data-pending-card]");
      await h.page.waitForTimeout(500);
      const askPinnedSamples = await stopSampler(h.page);

      // Analyze whether scrollTop lagged behind clientHeight shrink on the frame the card mounted!
      const askPinnedDetails = (() => {
        const valid = askPinnedSamples.filter((s) => s.els.scroller && s.els.lastLine);
        const h0 = valid[0]?.els.scroller.clientHeight ?? 0;
        let maxGapAfterShrink = 0;
        let shrinkFrameIdx = -1;
        for (let i = 0; i < valid.length; i++) {
          const sc = valid[i].els.scroller;
          if (sc.clientHeight < h0 - 10) {
            if (shrinkFrameIdx === -1) shrinkFrameIdx = i;
            const gap = Math.max(0, sc.scrollHeight - sc.scrollTop - sc.clientHeight);
            maxGapAfterShrink = Math.max(maxGapAfterShrink, gap);
          }
        }
        const postShrink = shrinkFrameIdx >= 0 ? valid.slice(shrinkFrameIdx) : [];
        return {
          scrollerHeightDrop: Math.round((h0 - Math.min(...valid.map((s) => s.els.scroller.clientHeight))) * 10) / 10,
          maxGapAfterShrink: Math.round(maxGapAfterShrink * 10) / 10,
          postShrinkLastLineDy: summarizeShift(postShrink, "lastLine").dy,
          totalLastLineDy: summarizeShift(valid, "lastLine").dy,
        };
      })();

      // 4A-unpinned: Scroll up 300px, push a 2nd ask_user card -> visible top line must NOT jump!
      await h.page.mouse.move(500, 350);
      await h.page.mouse.wheel(0, -320);
      await h.page.waitForTimeout(250);
      const topLineId = await h.page.evaluate(() => {
        const sc = document.querySelector("[data-chat-scroll]");
        const vt = sc.getBoundingClientRect().top;
        for (const el of sc.querySelectorAll("[data-line]")) {
          const box = el.firstElementChild || el;
          const r = box.getBoundingClientRect();
          if (r.height > 0 && r.bottom > vt + 5) return el.getAttribute("data-line");
        }
        return null;
      });
      await startSampler(h.page, {
        topLine: `[data-line="${topLineId}"] > *`,
        scroller: "[data-chat-scroll]",
      });
      const ask2 = {
        id: "ix-ask-2",
        machine_id: MID,
        session_id: sid,
        kind: "question",
        tool_name: "ask_user",
        questions: [
          {
            header: "同步通知",
            question: "是否需要同步通知团队群？",
            options: [
              { label: "通知" },
              { label: "不通知" },
            ],
          },
        ],
        created_at: new Date(Date.now() + 1000).toISOString(),
      };
      state.interactions = [ask1, ask2];
      h.sendWs({ type: "interaction", interaction: ask2 });
      await h.page.waitForTimeout(450);
      const askUnpinnedSamples = await stopSampler(h.page);

      // 4B: Task plan card with `brief` (PlanBrief lazy chunk!) pushed into conversation stream
      state.interactions = [];
      h.sendWs({ type: "interaction_resolved", id: ask1.id });
      h.sendWs({ type: "interaction_resolved", id: ask2.id });
      await h.page.evaluate(() => {
        const sc = document.querySelector("[data-chat-scroll]");
        if (sc) sc.scrollTop = sc.scrollHeight;
      });
      await h.page.waitForTimeout(250);
      const planId = "plan-layout-1";
      const plan = {
        id: planId,
        conversation: sid,
        state: "open",
        tasks: [
          {
            title: "修复新会话布局跳变",
            machine: MID,
            cwd: "/workspace/persona",
            why: "消除空态与卡片插入跳变",
            brief: {
              goal: "修掉三条布局跳变路径并验证卡片插入稳定性",
              done_when: ["无头 Chrome 测量 4 个场景无跳变", "typecheck / lint / 单测全过"],
            },
          },
        ],
      };
      const planFeedItem = {
        id: "feed-plan-1",
        conversation: sid,
        kind: "plan",
        ref: planId,
        at: new Date(Date.now() + 2000).toISOString(),
        body: { plan },
      };
      await startSampler(h.page, {
        planCard: "[data-plan-actions]",
        scroller: "[data-chat-scroll]",
      });
      state.feeds.set(sid, [planFeedItem]);
      h.sendWs({ type: "task_plan", plan });
      h.sendWs({ type: "assistant_feed", item: planFeedItem });
      await h.page.waitForSelector("[data-plan-actions]");
      await h.page.waitForTimeout(550);
      const planSamples = await stopSampler(h.page);
      const planMountedSamples = planSamples.filter((s) => s.els.planCard);
      const planActionsShift = summarizeShift(planMountedSamples, "planCard");

      // 4C: Review conclusion card (BriefCard -> AcceptRow -> ReviewConclusionSlot lazy chunk!)
      const briefFeedItem = {
        id: "feed-brief-1",
        conversation: sid,
        kind: "brief",
        at: new Date(Date.now() + 3000).toISOString(),
        body: {
          period: "morning",
          accept: [
            {
              id: "todo-brief-1",
              title: "新会话布局修复验收",
              outcome: "done",
              verdict: "已完成",
              asked_at: new Date().toISOString(),
              waited_s: 120,
              conclusion: {
                summary: "已修复空态、异步槽位与水平重排三条路径",
                evidence: ["typecheck 通过", "headless Chrome 实测位移 0px"],
                links: [{ kind: "pr", label: "PR #42", url: "https://example.com/pr/42" }],
              },
            },
          ],
        },
      };
      await startSampler(h.page, {
        briefMeta: "[data-brief-meta]",
        briefRow: '[data-brief-row="accept"]',
        scroller: "[data-chat-scroll]",
      });
      state.feeds.set(sid, [planFeedItem, briefFeedItem]);
      h.sendWs({ type: "assistant_feed", item: briefFeedItem });
      await h.page.waitForSelector('[data-brief-row="accept"]');
      await h.page.waitForTimeout(550);
      const briefSamples = await stopSampler(h.page);
      const briefMountedSamples = briefSamples.filter((s) => s.els.briefRow);

      report.scenario4_cards_in_stream = {
        askPinned: askPinnedDetails,
        askUnpinnedTopLineDy: summarizeShift(askUnpinnedSamples, "topLine").dy,
        planCardActionsLateShiftDy: planActionsShift.dy,
        briefRowLateGrowthDh: summarizeShift(briefMountedSamples, "briefRow").dHeight,
        briefMetaLateShiftDy: summarizeShift(briefMountedSamples, "briefMeta").dy,
        errors: h.errors,
      };
    } finally {
      await h.ctx.close();
    }
  }

  // ═════════════════════════════════════════════════════════════════════════
  // SCENARIO 5: Live streaming -> persisted items (no key remount, no empty-gap frames)
  // ═════════════════════════════════════════════════════════════════════════
  {
    const MARK = "正在查看今天的安排";
    const todayTs = new Date().toISOString();

    const runLiveProbe = async (earlyStreamEnd) => {
      const sid = earlyStreamEnd ? "main-live-gap" : "main-live-key";
      const state = {
        main: sid,
        sessions: new Map([[sid, makeSession(sid)]]),
        items: new Map([[sid, []]]),
        feeds: new Map([[sid, []]]),
        nextMainSid: () => sid,
      };
      const h = await createHarness(browser, state);
      try {
        await h.page.goto(new URL("/", base).href);
        await h.page.waitForSelector(`${CHAT} [data-chat-content]`);
        await h.page.waitForTimeout(450);

        await h.page.evaluate((mark) => {
          window.__liveProbe = [];
          window.__liveSeq = 0;
          window.__liveIds = new WeakMap();
          const tick = () => {
            const content = document.querySelector("[data-chat-content]");
            let y = null;
            let present = false;
            let nodeId = null;
            let lines = [];
            if (content) {
              const lineEls = [...content.querySelectorAll("[data-line]")];
              lines = lineEls.map((e) => e.getAttribute("data-line"));
              for (const el of lineEls) {
                if ((el.textContent || "").includes(mark)) {
                  let box = el;
                  if (box.getBoundingClientRect().height === 0) {
                    const kid = [...el.querySelectorAll("*")].find((k) => k.getBoundingClientRect().height > 0);
                    if (kid) box = kid;
                  }
                  const r = box.getBoundingClientRect();
                  y = Math.round(r.top * 10) / 10;
                  present = r.height > 0;
                  if (present) {
                    if (!window.__liveIds.has(el)) window.__liveIds.set(el, ++window.__liveSeq);
                    nodeId = window.__liveIds.get(el);
                  }
                  break;
                }
              }
            }
            window.__liveProbe.push({ t: Math.round(performance.now()), y, present, nodeId, lines: lines.join(",") });
            window.__liveRaf = requestAnimationFrame(tick);
          };
          window.__liveRaf = requestAnimationFrame(tick);
        }, MARK);

        const userItem = { id: "p-u0#0", seq: 1, ts: todayTs, role: "user", kind: "text", text: "帮我看看今天的安排" };
        if (earlyStreamEnd) {
          state.items.set(sid, [userItem]);
          h.sendWs({ type: "items", machine_id: MID, session_id: sid, items: [userItem] });
          await h.page.waitForTimeout(250);
          h.sendWs({ type: "delta", machine_id: MID, session_id: sid, text: MARK });
          await h.page.waitForTimeout(350);
          // Stream ends BEFORE persisted reply item lands
          h.sendWs({ type: "delta", machine_id: MID, session_id: sid, text: "" });
          await h.page.waitForTimeout(400);
          const reply = { id: "p-a1", seq: 2, ts: todayTs, role: "assistant", kind: "text", text: MARK };
          state.items.set(sid, [userItem, reply]);
          h.sendWs({ type: "items", machine_id: MID, session_id: sid, items: [reply] });
          await h.page.waitForTimeout(450);
        } else {
          // Stream arrives while items is still empty ("live" placeholder), then userItem & reply land
          h.sendWs({ type: "delta", machine_id: MID, session_id: sid, text: MARK });
          await h.page.waitForTimeout(400);
          state.items.set(sid, [userItem]);
          h.sendWs({ type: "items", machine_id: MID, session_id: sid, items: [userItem] });
          await h.page.waitForTimeout(450);
          const reply = { id: "p-a1", seq: 2, ts: todayTs, role: "assistant", kind: "text", text: MARK };
          state.items.set(sid, [userItem, reply]);
          h.sendWs({ type: "items", machine_id: MID, session_id: sid, items: [reply] });
          await h.page.waitForTimeout(250);
          h.sendWs({ type: "delta", machine_id: MID, session_id: sid, text: "" });
          await h.page.waitForTimeout(350);
        }

        const res = await h.page.evaluate(() => {
          cancelAnimationFrame(window.__liveRaf);
          const frames = window.__liveProbe || [];
          const firstPresentIdx = frames.findIndex((f) => f.present);
          const afterAppear = firstPresentIdx >= 0 ? frames.slice(firstPresentIdx) : [];
          const absentAfterAppearFrames = afterAppear.filter((f) => !f.present).length;
          const present = afterAppear.filter((f) => f.present);
          let maxFrameDy = 0;
          for (let i = 1; i < present.length; i++) {
            maxFrameDy = Math.max(maxFrameDy, Math.abs(present[i].y - present[i - 1].y));
          }
          const distinctNodeIds = [];
          for (const f of present) if (distinctNodeIds.at(-1) !== f.nodeId) distinctNodeIds.push(f.nodeId);
          return {
            presentFrames: present.length,
            absentAfterAppearFrames,
            maxFrameDy: Math.round(maxFrameDy * 10) / 10,
            distinctNodeIds,
            firstY: present[0]?.y ?? null,
            lastY: present.at(-1)?.y ?? null,
          };
        });
        return { ...res, errors: h.errors };
      } finally {
        await h.ctx.close();
      }
    };

    report.scenario5_live_to_persisted = {
      keyHandoff: await runLiveProbe(false),
      earlyStreamEnd: await runLiveProbe(true),
    };
  }

  console.log(JSON.stringify(report, null, 2));

  if (!measureOnly) {
    // Assertions for regression mode (all shifts <= 2px)
    const s1 = report.scenario1_empty_to_first_turn;
    assert.ok(s1.emptySettleComposerDy <= 2, `S1 empty composer shifted ${s1.emptySettleComposerDy}px`);
    assert.ok(s1.emptySettleTitleDy <= 2, `S1 empty title shifted ${s1.emptySettleTitleDy}px`);
    assert.ok(s1.handoffBubbleDy <= 2, `S1 handoff bubble shifted vertically ${s1.handoffBubbleDy}px`);
    assert.ok(s1.handoffBubbleDx <= 2, `S1 handoff bubble shifted horizontally ${s1.handoffBubbleDx}px`);
    assert.ok(s1.chatSettleScrollerTopDy <= 2, `S1 scroller top shifted ${s1.chatSettleScrollerTopDy}px`);
    assert.ok(s1.chatSettleComposerTopDy <= 2, `S1 composer top shifted ${s1.chatSettleComposerTopDy}px`);
    assert.ok(s1.chatSettleDockHeightDiff <= 2, `S1 dock height shifted ${s1.chatSettleDockHeightDiff}px`);

    const s2 = report.scenario2_archive_to_new;
    assert.ok(s2.emptySettleComposerDy <= 2, `S2 archived->empty composer shifted ${s2.emptySettleComposerDy}px`);
    assert.ok(s2.emptySettleTitleDy <= 2, `S2 archived->empty title shifted ${s2.emptySettleTitleDy}px`);
    assert.ok(s2.handoffBubbleDy <= 2, `S2 archived->new handoff bubble shifted ${s2.handoffBubbleDy}px`);
    assert.ok(s2.chatSettleScrollerTopDy <= 2, `S2 scroller top shifted ${s2.chatSettleScrollerTopDy}px`);
    assert.ok(s2.chatSettleComposerTopDy <= 2, `S2 composer top shifted ${s2.chatSettleComposerTopDy}px`);
    assert.ok(s2.chatSettleDockHeightDiff <= 2, `S2 dock height shifted ${s2.chatSettleDockHeightDiff}px`);

    const s3 = report.scenario3_few_to_full;
    assert.equal(s3.scrollbarGutter, "stable", `S3 scrollbar-gutter expected 'stable', got '${s3.scrollbarGutter}'`);
    assert.ok(s3.firstMsgPaddingRightJump <= 1, `S3 padding-right jumped ${s3.firstMsgPaddingRightJump}px on 1st user message`);
    assert.ok(s3.firstMsgBubbleDx <= 2, `S3 bubble shifted horizontally ${s3.firstMsgBubbleDx}px`);
    assert.ok(s3.overflowClientWidthDiff <= 1, `S3 scroller clientWidth shifted ${s3.overflowClientWidthDiff}px on overflow`);

    const s4 = report.scenario4_cards_in_stream;
    assert.ok(s4.askPinned.maxGapAfterShrink <= 2, `S4 ask_user pinned frame lag gap ${s4.askPinned.maxGapAfterShrink}px`);
    assert.ok(s4.askPinned.postShrinkLastLineDy <= 2, `S4 ask_user pinned post-shrink jump ${s4.askPinned.postShrinkLastLineDy}px`);
    assert.ok(s4.askUnpinnedTopLineDy <= 2, `S4 ask_user unpinned top line shifted ${s4.askUnpinnedTopLineDy}px`);
    assert.ok(s4.planCardActionsLateShiftDy <= 2, `S4 plan card brief late shift ${s4.planCardActionsLateShiftDy}px`);
    assert.ok(s4.briefRowLateGrowthDh <= 2, `S4 conclusion card late growth ${s4.briefRowLateGrowthDh}px`);

    const s5 = report.scenario5_live_to_persisted;
    assert.deepEqual(s5.keyHandoff.distinctNodeIds, [1], `S5 live->persisted remounted DOM node: ${JSON.stringify(s5.keyHandoff.distinctNodeIds)}`);
    assert.ok(s5.keyHandoff.maxFrameDy <= 2, `S5 live->persisted shifted ${s5.keyHandoff.maxFrameDy}px`);
    assert.equal(s5.keyHandoff.absentAfterAppearFrames, 0, `S5 live->persisted had ${s5.keyHandoff.absentAfterAppearFrames} absent frames`);
    assert.deepEqual(s5.earlyStreamEnd.distinctNodeIds, [1], `S5 early stream end remounted DOM node: ${JSON.stringify(s5.earlyStreamEnd.distinctNodeIds)}`);
    assert.equal(s5.earlyStreamEnd.absentAfterAppearFrames, 0, `S5 early stream end had ${s5.earlyStreamEnd.absentAfterAppearFrames} absent frames`);
    assert.ok(s5.earlyStreamEnd.maxFrameDy <= 2, `S5 early stream end shifted ${s5.earlyStreamEnd.maxFrameDy}px`);
  }
} finally {
  await browser.close();
}
