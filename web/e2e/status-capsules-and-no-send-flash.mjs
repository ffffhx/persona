// Real headless Chrome E2E verification for:
// 1. 3-state status capsules (进行中 / 要你处理 / 已完成) shared by Sidebar & Main Chat dock,
//    pending_review kept in 进行中, parked/someday filtered out, and Done single/all clear persisted across reload.
// 2. 0-flash message send on idle chats (transient queued QueueStrip suppressed & PlanPill suppressed before echo),
//    while real busy-turn queueing still shows QueuePanel immediately.
// Usage: node web/e2e/status-capsules-and-no-send-flash.mjs <loopback-web-origin> <artifactDir> [--chromium <executable>]
import assert from "node:assert/strict";
import { mkdir, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const chromiumAt = args.includes("--chromium") ? args.splice(args.indexOf("--chromium"), 2)[1] : undefined;
const [address, artifacts, ...extra] = args;
assert.ok(address && artifacts && !extra.length, "Supply loopback web origin and artifact directory");
const base = new URL(address);
assert.ok(["127.0.0.1", "localhost", "[::1]"].includes(base.hostname), "Use a loopback web server");
const output = resolve(artifacts);
await mkdir(output, { recursive: true });

const NOW = new Date();
const iso = (offsetMs) => new Date(NOW.getTime() + offsetMs).toISOString();
const AT = iso(-60 * 60_000);
const MAIN = "e2e-main";
const MACHINE = { id: "mac-e2e", name: "E2E Mac", online: true, os: "darwin" };

const makeMainSession = (patch = {}) => ({
  machine_id: MACHINE.id,
  session_id: MAIN,
  title: "Persona",
  state: "idle",
  status: "idle",
  cwd: "/work",
  updated_at: AT,
  started_by_persona: true,
  assistant: true,
  agent: "claude",
  capabilities: { send: true, interrupt: true },
  ...patch,
});

const WORKER_RUNNING = {
  machine_id: MACHINE.id,
  session_id: "worker-run",
  title: "Active worker",
  state: "working",
  status: "working",
  cwd: "/work",
  updated_at: AT,
};
const WORKER_REVIEW = {
  machine_id: MACHINE.id,
  session_id: "worker-review",
  title: "Review worker",
  state: "idle",
  status: "idle",
  cwd: "/work",
  updated_at: AT,
  goal: { objective: "Await blind review", status: "paused" },
};
const WORKER_PARKED = {
  machine_id: MACHINE.id,
  session_id: "worker-parked",
  title: "Parked worker",
  state: "working",
  status: "working",
  cwd: "/work",
  updated_at: AT,
};
const MAIN_PERM = {
  id: "ix-main-perm",
  machine_id: MACHINE.id,
  session_id: MAIN,
  kind: "permission",
  tool_name: "Bash",
  created_at: AT,
};

const TODOS = [
  {
    id: "t-run",
    title: "运行中任务",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    agents: [{ machine_id: MACHINE.id, session_id: WORKER_RUNNING.session_id, linked_at: AT }],
  },
  {
    id: "t-review",
    title: "排盲审待验收任务",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    agents: [{ machine_id: MACHINE.id, session_id: WORKER_REVIEW.session_id, linked_at: AT }],
    supervision: { supervisor: MAIN, state: "pending_review", pending_since: AT, updated_at: AT, reviews: [] },
  },
  {
    id: "t-needs",
    title: "需拍板任务",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    supervision: { supervisor: MAIN, state: "needs_user", updated_at: AT, reviews: [{ at: AT, verdict: "needs_user", note: "请确认方案" }] },
  },
  {
    id: "t-done-1",
    title: "已完成任务一",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    done_at: AT,
    done_by: "review",
    supervision: { supervisor: MAIN, state: "accepted", updated_at: AT, reviews: [{ at: AT, verdict: "accepted" }] },
  },
  {
    id: "t-done-2",
    title: "已完成任务二",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    done_at: AT,
    done_by: "auto",
  },
  {
    id: "t-parked",
    title: "搁置等待任务",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    agents: [{ machine_id: MACHINE.id, session_id: WORKER_PARKED.session_id, linked_at: AT }],
    ask: { outcome: "decide", asked_at: AT, verdict: "待外部拍板", recommend: "先等" },
    supervision: {
      supervisor: MAIN,
      state: "parked",
      updated_at: AT,
      parked: { reason: "等外部排期", until: iso(24 * 3600_000), waiting_on: "someone_else", count: 1 },
    },
  },
  {
    id: "t-someday",
    title: "稍后再做任务",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    someday_until: iso(48 * 3600_000),
    supervision: { supervisor: MAIN, state: "pending_review", updated_at: AT },
  },
];

// Turn 1 has an unfinished TodoWrite plan card right in the visible stream (no trailing answer folding it away),
// plus a tall spacer earlier so scrolling on the next send pushes the plan card out of the viewport.
const BASE_ITEMS = [
  { id: "u0#0", seq: 1, role: "user", kind: "text", text: "历史上下文", ts: iso(-20 * 60_000) },
  { id: "a0#0", seq: 2, role: "assistant", kind: "text", text: Array.from({ length: 18 }, (_, i) => `背景记录第 ${i + 1} 行`).join("\n\n"), ts: iso(-19 * 60_000) },
  { id: "u1#0", seq: 3, role: "user", kind: "text", text: "请按步骤排查并修复", ts: iso(-10 * 60_000) },
  {
    id: "tw#0",
    seq: 4,
    role: "assistant",
    kind: "tool_use",
    tool_name: "TodoWrite",
    tool_use_id: "c-tw",
    tool_input: {
      todos: [
        { content: "排查状态条", status: "completed", activeForm: "排查状态条" },
        { content: "修复闪卡", status: "in_progress", activeForm: "修复闪卡" },
        { content: "回归验证", status: "pending", activeForm: "回归验证" },
      ],
    },
    ts: iso(-9 * 60_000),
  },
  { id: "tw-r#0", seq: 5, role: "user", kind: "tool_result", tool_use_id: "c-tw", text: "ok", ts: iso(-9 * 60_000) },
];

const result = { status: "running" };
const browser = await chromium.launch(chromiumAt ? { executablePath: chromiumAt, args: ["--no-sandbox"] } : { channel: "chrome" });
const deadline = setTimeout(() => { result.status = "timeout"; void browser.close(); }, 120_000);

try {
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, locale: "zh-CN", colorScheme: "light" });
  await context.addInitScript(`localStorage.setItem('persona.token','e2e');localStorage.setItem('persona.language','zh-Hans');`);
  await context.route(/^https?:\/\/(?!127\.0\.0\.1|localhost|\[::1\])/, (route) => route.abort());

  let mainSession = makeMainSession();
  let items = [...BASE_ITEMS];
  let seq = BASE_ITEMS.length;
  const sockets = new Set();

  const broadcast = (payload) => {
    const raw = JSON.stringify(payload);
    for (const ws of sockets) {
      try { ws.send(raw); } catch { /* ignore closed */ }
    }
  };

  await context.routeWebSocket("**/api/v1/ws**", (ws) => {
    sockets.add(ws);
    ws.send(JSON.stringify({ type: "hello", server_version: "e2e", hub_name: "E2E Hub", features: [] }));
    ws.onMessage((m) => { if (String(m).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" })); });
    ws.onClose(() => sockets.delete(ws));
  });

  let sendCount = 0;
  await context.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1", "");
    if (req.method() === "POST" && path.endsWith("/messages")) {
      const body = JSON.parse(req.postData() || "{}");
      sendCount++;
      const text = String(body.text || "");
      const clientId = body.client_msg_id;
      if (sendCount === 1) {
        // Idle send: simulate Claude Code's 5ms command_lifecycle "queued" followed by 45ms "started".
        setTimeout(() => {
          mainSession = makeMainSession({ state: "working", status: "working", queued: [text], updated_at: new Date().toISOString() });
          broadcast({ type: "sessions", machine_id: MACHINE.id, sessions: [mainSession, WORKER_RUNNING, WORKER_REVIEW, WORKER_PARKED] });
        }, 5);
        setTimeout(() => {
          seq++;
          const userItem = { id: `u${seq}#0`, seq, role: "user", kind: "text", text, client_msg_id: clientId, ts: new Date().toISOString() };
          items = [...items, userItem];
          // Echo the user message while state briefly returns to idle (awaiting reply!) to test immediate busy queue on send #2.
          mainSession = makeMainSession({ state: "idle", status: "idle", queued: [], updated_at: new Date().toISOString() });
          broadcast({ type: "items", machine_id: MACHINE.id, session_id: MAIN, items: [userItem] });
          broadcast({ type: "sessions", machine_id: MACHINE.id, sessions: [mainSession, WORKER_RUNNING, WORKER_REVIEW, WORKER_PARKED] });
        }, 45);
      } else if (sendCount === 2) {
        // Busy send while awaiting reply from Turn 1 -> queued immediately.
        setTimeout(() => {
          mainSession = makeMainSession({ state: "idle", status: "idle", queued: [text], updated_at: new Date().toISOString() });
          broadcast({ type: "sessions", machine_id: MACHINE.id, sessions: [mainSession, WORKER_RUNNING, WORKER_REVIEW, WORKER_PARKED] });
        }, 10);
      } else {
        // Third send adds a 2nd queued item, then withdraws back to 1 item to verify zero flicker on shrink.
        const firstQueued = mainSession.queued?.[0] || "顺便补个 E2E";
        setTimeout(() => {
          mainSession = makeMainSession({ state: "working", status: "working", queued: [firstQueued, text], updated_at: new Date().toISOString() });
          broadcast({ type: "sessions", machine_id: MACHINE.id, sessions: [mainSession, WORKER_RUNNING, WORKER_REVIEW, WORKER_PARKED] });
        }, 10);
        setTimeout(() => {
          mainSession = makeMainSession({ state: "working", status: "working", queued: [firstQueued], updated_at: new Date().toISOString() });
          broadcast({ type: "sessions", machine_id: MACHINE.id, sessions: [mainSession, WORKER_RUNNING, WORKER_REVIEW, WORKER_PARKED] });
        }, 80);
      }
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ delivered: true }) });
    }
    if (req.method() !== "GET") {
      return route.fulfill({ status: 200, contentType: "application/json", body: "{}" });
    }
    const data = path === "/machines" ? { machines: [MACHINE] }
      : path === "/sessions" ? { sessions: [mainSession, WORKER_RUNNING, WORKER_REVIEW, WORKER_PARKED] }
      : path === "/interactions" ? { interactions: [MAIN_PERM] }
      : path === "/assistant" ? { machine_id: MACHINE.id, main: MAIN, conversations: [mainSession], tasks: [], memory: [] }
      : path.endsWith("/feed") ? { items: [], plans: {}, task_cards: [] }
      : path === "/todos" ? { todos: TODOS }
      : path.endsWith("/items") ? { items, has_more: false }
      : /^\/sessions\/[^/]+\/[^/]+$/.test(path) ? { session: mainSession }
      : {};
    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(data) });
  });

  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (e) => pageErrors.push(String(e)));

  await page.goto(new URL("/", base).href);
  await page.waitForFunction(() => document.querySelectorAll("[data-assistant-actionbar]").length === 2, { timeout: 15_000 });

  // ── Check 1: 3-state capsules in BOTH sidebar and main chat composer dock ──
  const readBars = () => page.evaluate(() =>
    [...document.querySelectorAll("[data-assistant-actionbar]")].map((bar) =>
      [...bar.querySelectorAll("[data-tray-entry]")].map((b) => ({
        key: b.getAttribute("data-tray-entry"),
        text: b.textContent?.trim(),
      })),
    ),
  );
  const initialBars = await readBars();
  assert.equal(initialBars.length, 2, "Expected sidebar and composer actionbars");
  // Main chat has 1 needs_user task + 1 own permission card -> BOTH Sidebar and Composer MUST say 要你处理2!
  // Parked task (even with working agent + open decide) is excluded; goal-paused executor + pending_review stays in 进行中!
  for (const bar of initialBars) {
    assert.deepEqual(bar.map((x) => x.key), ["running", "needs", "done"]);
    assert.deepEqual(bar.map((x) => x.text), ["进行中2", "要你处理2", "已完成2"]);
  }

  // Open 进行中 on composer bar: verify pending_review is inside 进行中 and parked/someday are excluded.
  const composerBar = page.locator("[data-assistant-actionbar]").last();
  await composerBar.locator('[data-tray-entry="running"]').click();
  const runningText = await composerBar.locator("[data-tray-list]").textContent();
  assert.ok(runningText?.includes("运行中任务"), "running task missing");
  assert.ok(runningText?.includes("排盲审待验收任务"), "pending_review task dropped out of running");
  assert.ok(!runningText?.includes("搁置等待任务"), "parked task leaked into running");
  assert.ok(!runningText?.includes("稍后再做任务"), "someday task leaked into running");

  // Open 已完成: single clear + clear all + reload persistence.
  await composerBar.locator('[data-tray-entry="done"]').click();
  await composerBar.locator('[data-clear-done="t-done-1"]').click();
  await page.waitForFunction(() =>
    [...document.querySelectorAll('[data-tray-entry="done"]')].every((b) => b.textContent?.trim() === "已完成1"),
  );
  await composerBar.locator('[data-testid="clear-all-done"]').click();
  await page.waitForFunction(() =>
    [...document.querySelectorAll('[data-tray-entry="done"]')].every((b) => b.textContent?.trim() === "已完成"),
  );
  await composerBar.locator('[data-tray-entry="done"]').click(); // close tray

  // Reload page: cleared Done items MUST stay cleared (0).
  await page.reload();
  await page.waitForFunction(() => document.querySelectorAll("[data-assistant-actionbar]").length === 2, { timeout: 15_000 });
  const barsAfterReload = await readBars();
  for (const bar of barsAfterReload) {
    assert.deepEqual(bar.map((x) => x.text), ["进行中2", "要你处理2", "已完成"]);
  }

  // ── Check 2: 0-flash idle send (QueueStrip & PlanPill) + immediate busy QueuePanel ──
  await page.waitForSelector("textarea", { timeout: 10_000 });
  // Expand the plan's work step if folded so the PlanCard is visibly rendered in the viewport before sending.
  if (!(await page.locator("[data-plan-id]").count())) {
    const foldToggle = page.locator("[data-chat-scroll] button[aria-expanded='false']").last();
    if (await foldToggle.count()) await foldToggle.click();
  }
  await page.locator("[data-plan-id]").waitFor({ timeout: 5_000 });
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

  const textarea = page.locator("textarea").last();
  // Send a tall message so auto-scroll pushes Turn 1's PlanCard out of view before echo arrives!
  const longMsg = Array.from({ length: 24 }, (_, i) => `新消息内容行 ${i + 1}`).join("\n");
  await textarea.fill(longMsg);
  // Start observing right before pressing Enter so pre-send typing mutations are excluded.
  await page.evaluate(() => {
    window.__flashLog = {
      planCardPresentBeforeSend: Boolean(document.querySelector("[data-plan-id]")),
      planPillBeforeSend: Boolean(document.querySelector("[data-plan-pill]")),
      queue: 0,
      planPill: 0,
      planPillAddedAfterSend: 0,
    };
    let hadPlanPill = window.__flashLog.planPillBeforeSend;
    const obs = new MutationObserver(() => {
      if (document.querySelector("[data-queue-panel], [data-queue-strip]")) window.__flashLog.queue++;
      const hasPlanPill = Boolean(document.querySelector("[data-plan-pill]"));
      if (hasPlanPill && !hadPlanPill) window.__flashLog.planPillAddedAfterSend++;
      if (hasPlanPill) window.__flashLog.planPill++;
      hadPlanPill = hasPlanPill;
    });
    obs.observe(document.body, { childList: true, subtree: true, attributes: true });
    window.__flashObserver = obs;
  });

  // Send message 1 from idle state (triggers 5ms queued -> 45ms started + scrolls PlanCard out of view)
  await textarea.press("Enter");
  await page.waitForTimeout(550);

  const idleFlashes = await page.evaluate(() => ({
    ...window.__flashLog,
    planPillAfterSend: Boolean(document.querySelector("[data-plan-pill]")),
  }));
  assert.equal(idleFlashes.planCardPresentBeforeSend, true, "Expected Turn 1 PlanCard to be mounted before send");
  assert.equal(idleFlashes.planPillBeforeSend, false, "Expected PlanPill to be hidden while PlanCard is in view");
  assert.equal(idleFlashes.queue, 0, `QueueStrip flashed ${idleFlashes.queue} times on idle send`);
  assert.equal(idleFlashes.planPill, 0, `PlanPill flashed ${idleFlashes.planPill} times on idle send`);
  assert.equal(idleFlashes.planPillAddedAfterSend, 0, `PlanPill appeared ${idleFlashes.planPillAddedAfterSend} times after Enter`);
  assert.equal(idleFlashes.planPillAfterSend, false, "PlanPill must stay hidden after sending a new message");

  // Send message 2 while Turn 1 already echoed & is awaiting reply (state="idle") -> QueuePanel MUST appear immediately (<200ms, NOT 350ms)!
  const busySendStart = Date.now();
  await textarea.fill("顺便补个 E2E");
  await textarea.press("Enter");
  await page.locator("[data-queue-panel]").waitFor({ timeout: 5_000 });
  const awaitingQueueMountMs = Date.now() - busySendStart;
  assert.ok(awaitingQueueMountMs < 250, `Expected immediate awaiting-reply QueuePanel (<250ms), took ${awaitingQueueMountMs}ms`);
  const queueText = await page.locator("[data-queue-panel]").textContent();
  assert.ok(queueText?.includes("顺便补个 E2E"), `Expected busy queued text in QueuePanel, got: ${queueText}`);

  // Send message 3 so queue grows 1 -> 2 -> shrinks back to 1: confirmed QueuePanel MUST NEVER disappear!
  await page.evaluate(() => {
    window.__queueDropsDuringShrink = 0;
    const obs = new MutationObserver(() => {
      if (!document.querySelector("[data-queue-panel]")) window.__queueDropsDuringShrink++;
    });
    obs.observe(document.body, { childList: true, subtree: true });
    window.__shrinkObserver = obs;
  });
  await textarea.fill("第二条排队消息");
  await textarea.press("Enter");
  await page.waitForTimeout(250);
  const queueDropsDuringShrink = await page.evaluate(() => {
    window.__shrinkObserver?.disconnect();
    return window.__queueDropsDuringShrink;
  });
  assert.equal(queueDropsDuringShrink, 0, `QueuePanel disappeared ${queueDropsDuringShrink} times when shrinking 2->1`);
  assert.ok(await page.locator("[data-queue-panel]").isVisible(), "QueuePanel should stay visible after shrinking 2->1");

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join("; ")}`);

  result.status = "pass";
  result.checks = {
    initialBars,
    barsAfterReload,
    idleSendQueueFlashes: idleFlashes.queue,
    idleSendPlanPillAddedAfterSend: idleFlashes.planPillAddedAfterSend,
    idleSendPlanPillAfterSend: idleFlashes.planPillAfterSend,
    planCardPresentBeforeSend: idleFlashes.planCardPresentBeforeSend,
    planPillBeforeSend: idleFlashes.planPillBeforeSend,
    awaitingQueueMountMs,
    queueDropsDuringShrink,
    busyQueueShown: true,
    pageErrors: pageErrors.length,
  };
  await context.close();
} catch (error) {
  result.status = result.status === "timeout" ? "timeout" : "fail";
  result.error = String(error?.stack || error);
} finally {
  clearTimeout(deadline);
  await writeFile(`${output}/results.json`, JSON.stringify(result, null, 2));
  await browser.close().catch(() => {});
  console.log(JSON.stringify(result, null, 2));
  process.exit(result.status === "pass" ? 0 : 1);
}
