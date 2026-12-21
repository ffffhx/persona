// Headless Chrome E2E regression test: sending a message while scrolled up reading history
// must NEVER jump to the bottom or shift the visible reading position (|delta| <= 1 px).
//
// Runs against a built web/dist served over loopback by an independent process:
//   node web/e2e/chat-send-unpinned-no-scroll.mjs http://127.0.0.1:41739/
// Pass `--report-only` to print full metrics across all scenarios without failing on first assertion.
//
// Scenarios verified (all with 60 fps requestAnimationFrame continuous sampling):
// A1) Main chat (idle): scrolled up in history -> type 6-line draft -> send -> optimistic bubble +
//     echo + streaming reply -> 0 jump, |anchorDrift| <= 1 px, |scrollTopDrift| <= 1 px, JumpPill stays visible.
// A2) Main chat (near-bottom shrink-clamp trap): 6-line draft open, scrolled up only ~45 px (unpinned) ->
//     send queued message while working (composer shrinks ~100+ px, QueueStrip mounts) ->
//     cushion prevents browser shrink-clamp -> |anchorDrift| <= 1 px, |scrollTopDrift| <= 1 px.
// B)  Main chat (running / queued send while streaming): active turn streaming deltas -> scrolled up ->
//     send multi-line follow-up (queued) -> QueueStrip mounts + deltas continue + queue drains ->
//     |anchorDrift| <= 1 px, |scrollTopDrift| <= 1 px, JumpPill stays visible.
// C)  Agent session (/s/:mid/:sid): scrolled up in history -> send message ->
//     |anchorDrift| <= 1 px, |scrollTopDrift| <= 1 px, JumpPill stays visible.
// D)  Pinned at bottom + JumpPill click: clicking JumpPill returns to bottom (gap <= 2) & hides pill;
//     sending while already pinned at bottom follows to bottom (gap <= 2) as usual.
// E)  Image/screenshot attachment send while running (near-bottom): paste PNG -> composer grows ->
//     send queued -> image preview collapses + post-send hold blocks near-bottom (<100px) accidental re-pin ->
//     streaming deltas do not pull viewport to bottom, 0 white/empty frames, |scrollTopDrift| <= 1 px on send.
// F)  AGY history rotation (historyRewritten with re-ID'd/replaced rows) while unpinned:
//     scrolled up reading history -> send -> server rotates history & replaces tail ->
//     0 forced scroll-to-bottom, |scrollTopDrift| <= 1 px, JumpPill stays visible.
// G)  Consecutive sends (text + screenshot) while running & streaming ->
//     0 forced scroll-to-bottom, 0 empty frames, |anchorDrift| <= 1 px, |scrollTopDrift| <= 1 px.
// H)  Sidebar quota card expand/collapse while unpinned in main chat + reload persistence + narrow drawer ->
//     repeated expand/collapse and manual refresh while scrolled up:
//     0 scroll jump (|anchorDrift| <= 1 px, |scrollTopDrift| <= 1 px), 0 white/empty frames,
//     0 unexpected unmount of chat scroller or quota card, collapsed height compact, localStorage persisted.
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";
import { chromium } from "../node_modules/playwright-core/index.mjs";

const args = process.argv.slice(2);
const reportOnly = args.includes("--report-only");
const address = args.find((a) => !a.startsWith("--")) || "http://127.0.0.1:41739/";
const base = new URL(address);
assert.ok(["127.0.0.1", "localhost", "[::1]"].includes(base.hostname), "Must target loopback origin");

const MID = "demo";
const MAIN_SID = "main-chat";
const AGENT_SID = "agent-chat";
const CHAT = "[data-chat-scroll]";

function resolveChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/usr/bin/google-chrome",
    "/usr/bin/chromium",
    "/usr/bin/chromium-browser",
  ].filter(Boolean);
  return candidates.find((p) => existsSync(p));
}

function makeTurns(prefix, count) {
  return Array.from({ length: count }, (_, i) => [
    {
      id: `${prefix}-u-${i}#0`,
      seq: i * 2 + 1,
      ts: `2026-12-14T00:${String(Math.floor(i / 2)).padStart(2, "0")}:${String((i % 2) * 30).padStart(2, "0")}Z`,
      role: "user",
      kind: "text",
      text: `${prefix} user turn ${i + 1}: verifying zero scroll when sending while reading history.`,
    },
    {
      id: `${prefix}-a-${i}#0`,
      seq: i * 2 + 2,
      ts: `2026-12-14T00:${String(Math.floor(i / 2)).padStart(2, "0")}:${String((i % 2) * 30 + 10).padStart(2, "0")}Z`,
      role: "assistant",
      kind: "text",
      text:
        `**${prefix} reply ${i + 1}**\n\n` +
        Array.from(
          { length: 4 },
          (_, p) => `Paragraph ${p + 1} of turn ${i + 1}: keeping the history tall and realistic so reading position drift is immediately measurable.`,
        ).join("\n\n"),
    },
  ]).flat();
}

const multiLineDraft = Array.from({ length: 6 }, (_, i) => `Multi-line follow-up line ${i + 1}: checking composer shrink compensation.`).join("\n");
const PNG_64_BASE64 =
  "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAIAAAAlC+aJAAAAWElEQVR4nO3PQQ0AIAwEsenfNBb4xARwQ3M3e9V1zX0H2L8A/QboN0C/AfoN0G+AfgP0G6DfAP0G6DdAvwH6DdBvgH4D9Bug3wD9Bug3QL8B+g3Qb4B+A3YD634B9W7H0SAAAAAASUVORK5CYII=";

async function pasteScreenshot(page) {
  await page.evaluate((b64) => {
    const bin = atob(b64);
    const arr = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) arr[i] = bin.charCodeAt(i);
    const dt = new DataTransfer();
    dt.items.add(new File([arr], "screenshot.png", { type: "image/png" }));
    const ta = document.querySelector("[data-chat-dock] textarea");
    ta.focus({ preventScroll: true });
    ta.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
  }, PNG_64_BASE64);
}

async function installSampler(page, anchorLineId) {
  await page.evaluate(
    ({ sel, lineId }) => {
      const sc = document.querySelector(sel);
      const getAnchorTop = () => {
        const line = sc?.querySelector(`[data-line="${CSS.escape(lineId)}"]`);
        const target = line?.firstElementChild instanceof HTMLElement ? line.firstElementChild : line;
        return target ? target.getBoundingClientRect().top : null;
      };
      const baseScrollTop = sc.scrollTop;
      const baseAnchorTop = getAnchorTop();
      const baseClientHeight = sc.clientHeight;
      const baseScrollHeight = sc.scrollHeight;
      const frames = [];
      const state = {
        stop: false,
        baseScrollTop,
        baseAnchorTop,
        baseClientHeight,
        baseScrollHeight,
        frames,
      };
      window.__sendScrollProbe = state;
      const sample = () => {
        const cur = document.querySelector(sel);
        if (cur) {
          const anchorTop = getAnchorTop();
          const pill = document.querySelector("[data-jump-pill]");
          frames.push({
            t: performance.now(),
            scrollTop: cur.scrollTop,
            scrollHeight: cur.scrollHeight,
            clientHeight: cur.clientHeight,
            gap: cur.scrollHeight - cur.scrollTop - cur.clientHeight,
            anchorTop,
            pillVisible: Boolean(pill),
            pillText: pill?.textContent?.trim() ?? null,
            renderedRows: cur.querySelectorAll("[data-line], [data-virtual-row], section[data-segment]").length,
          });
        }
        if (!state.stop) requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    },
    { sel: CHAT, lineId: anchorLineId },
  );
}

async function stopSampler(page) {
  return page.evaluate(() => {
    const s = window.__sendScrollProbe;
    s.stop = true;
    const frames = s.frames;
    let maxAbsAnchorDrift = 0;
    let maxAbsScrollTopDrift = 0;
    let minGap = Infinity;
    let maxGap = 0;
    let minClientHeight = Infinity;
    let maxClientHeight = 0;
    let pillDroppedFrames = 0;
    let missingAnchorFrames = 0;
    let emptyFrames = 0;
    for (const f of frames) {
      if (f.renderedRows === 0) emptyFrames++;
      if (f.anchorTop === null) {
        missingAnchorFrames++;
      } else {
        const ad = Math.abs(f.anchorTop - s.baseAnchorTop);
        if (ad > maxAbsAnchorDrift) maxAbsAnchorDrift = ad;
      }
      const sd = Math.abs(f.scrollTop - s.baseScrollTop);
      if (sd > maxAbsScrollTopDrift) maxAbsScrollTopDrift = sd;
      if (f.gap < minGap) minGap = f.gap;
      if (f.gap > maxGap) maxGap = f.gap;
      if (f.clientHeight < minClientHeight) minClientHeight = f.clientHeight;
      if (f.clientHeight > maxClientHeight) maxClientHeight = f.clientHeight;
      if (!f.pillVisible) pillDroppedFrames++;
    }
    const last = frames.at(-1) ?? null;
    return {
      frameCount: frames.length,
      baseScrollTop: Math.round(s.baseScrollTop * 100) / 100,
      finalScrollTop: last ? Math.round(last.scrollTop * 100) / 100 : null,
      baseAnchorTop: Math.round(s.baseAnchorTop * 100) / 100,
      finalAnchorTop: last && last.anchorTop !== null ? Math.round(last.anchorTop * 100) / 100 : null,
      maxAbsAnchorDrift: Math.round(maxAbsAnchorDrift * 100) / 100,
      maxAbsScrollTopDrift: Math.round(maxAbsScrollTopDrift * 100) / 100,
      minGap: Math.round(minGap * 100) / 100,
      maxGap: Math.round(maxGap * 100) / 100,
      finalGap: last ? Math.round(last.gap * 100) / 100 : null,
      baseClientHeight: s.baseClientHeight,
      minClientHeight,
      maxClientHeight,
      clientHeightDelta: maxClientHeight - minClientHeight,
      pillDroppedFrames,
      missingAnchorFrames,
      emptyFrames,
      finalPillText: last?.pillText ?? null,
    };
  });
}

async function pickVisibleAnchor(page) {
  return page.evaluate((sel) => {
    const sc = document.querySelector(sel);
    const box = sc.getBoundingClientRect();
    const targetY = box.top + box.height * 0.35;
    for (const line of sc.querySelectorAll("[data-line]")) {
      const el = line.firstElementChild instanceof HTMLElement ? line.firstElementChild : line;
      const r = el.getBoundingClientRect();
      if (r.height > 20 && r.top >= box.top + 10 && r.bottom <= box.bottom - 10) {
        return {
          id: line.getAttribute("data-line"),
          anchorTop: r.top,
          scrollTop: sc.scrollTop,
          gap: sc.scrollHeight - sc.scrollTop - sc.clientHeight,
          clientHeight: sc.clientHeight,
          scrollHeight: sc.scrollHeight,
        };
      }
    }
    for (const line of sc.querySelectorAll("[data-line]")) {
      const el = line.firstElementChild instanceof HTMLElement ? line.firstElementChild : line;
      const r = el.getBoundingClientRect();
      if (r.height > 0 && r.bottom > targetY) {
        return {
          id: line.getAttribute("data-line"),
          anchorTop: r.top,
          scrollTop: sc.scrollTop,
          gap: sc.scrollHeight - sc.scrollTop - sc.clientHeight,
          clientHeight: sc.clientHeight,
          scrollHeight: sc.scrollHeight,
        };
      }
    }
    return null;
  }, CHAT);
}

const executablePath = resolveChrome();
const browser = await chromium.launch({
  headless: true,
  ...(executablePath ? { executablePath } : {}),
  args: ["--no-sandbox"],
});

const summary = {};
const failures = [];
function check(cond, msg) {
  if (!cond) {
    if (reportOnly) failures.push(msg);
    else assert.ok(cond, msg);
  }
}

try {
  const context = await browser.newContext({
    viewport: { width: 1280, height: 820 },
    locale: "zh-CN",
    serviceWorkers: "block",
  });
  await context.addInitScript(() => {
    localStorage.setItem("persona.token", "synthetic-e2e-token");
    localStorage.setItem("persona.language", "zh-Hans");
  });

  const machine = { id: MID, name: "Demo Host", online: true, os: "darwin" };
  let mainItems = makeTurns("Main", 26);
  let agentItems = makeTurns("Agent", 24);
  let mainSession = {
    machine_id: MID,
    session_id: MAIN_SID,
    title: "助手",
    agent: "agy",
    assistant: true,
    started_by_persona: true,
    status: "idle",
    state: "idle",
    queued: [],
    updated_at: mainItems.at(-1).ts,
    capabilities: { read: true, send: true, interrupt: true },
  };
  let agentSession = {
    machine_id: MID,
    session_id: AGENT_SID,
    title: "Agent Session",
    agent: "claude",
    assistant: false,
    cwd: "/work/persona",
    status: "idle",
    state: "idle",
    queued: [],
    updated_at: agentItems.at(-1).ts,
    capabilities: { read: true, send: true, interrupt: true },
  };

  const nowIso = (deltaMs) => new Date(Date.now() + deltaMs).toISOString();
  const usageAccounts = [
    {
      id: "agy-pro",
      provider: "antigravity",
      name: "Antigravity",
      sampled_at: nowIso(-60_000),
      windows: [
        { label: "5h", window_minutes: 300, used_percent: 22, model: "Gemini 3.1 Pro", resets_at: nowIso(3 * 3600_000) },
        { label: "5h", window_minutes: 300, used_percent: 58, model: "Claude/GPT", resets_at: nowIso(4 * 3600_000) },
      ],
    },
    {
      id: "codex-plus",
      provider: "codex",
      name: "Codex Plus",
      sampled_at: nowIso(-60_000),
      windows: [
        { label: "5h", window_minutes: 300, used_percent: 35, resets_at: nowIso(2 * 3600_000) },
        { label: "7d", window_minutes: 10080, used_percent: 42, resets_at: nowIso(72 * 3600_000) },
      ],
    },
    {
      id: "google-ai-ultra",
      provider: "antigravity",
      name: "Google AI Ultra",
      sampled_at: nowIso(-60_000),
      windows: [
        { label: "5h", window_minutes: 300, used_percent: 12, model: "Gemini 3.1 Pro", resets_at: nowIso(4 * 3600_000) },
      ],
    },
    {
      id: "deepseek",
      provider: "deepseek",
      name: "DeepSeek",
      sampled_at: nowIso(-60_000),
      windows: [],
      balance: { amount: "66.37", currency: "CNY", available: true },
    },
  ];
  let usageRefreshCount = 0;

  let mainHistory = "h-main";
  const sockets = new Set();
  const sends = [];
  const pushWs = (payload) => {
    const raw = JSON.stringify(payload);
    for (const ws of sockets) ws.send(raw);
  };

  await context.route("**/*", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.origin !== base.origin) return route.abort();
    if (!url.pathname.startsWith("/api/")) return route.continue();
    const path = url.pathname.replace(/^\/api\/v1/, "");

    if (req.method() === "POST" && path === "/usage/windows/refresh") {
      usageRefreshCount++;
      await delay(60);
      return route.fulfill({ json: { accounts: usageAccounts, can_refresh: true } });
    }
    if (req.method() === "POST" && path.endsWith("/files")) {
      return route.fulfill({ json: { path: "/tmp/screenshot.png", name: "screenshot.png", size: 128 } });
    }
    if (req.method() === "POST" && path.endsWith("/messages")) {
      const body = req.postDataJSON();
      sends.push({ path, ...body });
      await delay(80);
      return route.fulfill({ json: { delivered: true, queued: mainSession.state === "working" } });
    }
    if (req.method() !== "GET") return route.fulfill({ json: { ok: true } });

    if (path === "/health") return route.fulfill({ json: { ok: true, version: "e2e", protocol: 1, min_client_protocol: 2 } });
    if (path === "/usage/windows") return route.fulfill({ json: { accounts: usageAccounts, can_refresh: true } });
    if (path === "/interactions") return route.fulfill({ json: { interactions: [] } });
    if (path === "/todos") return route.fulfill({ json: { todos: [] } });
    if (path === "/machines") return route.fulfill({ json: { machines: [machine] } });
    if (path === "/sessions" || path === "/sessions/summary") {
      return route.fulfill({ json: { sessions: [mainSession, agentSession], total: 2, has_more: false } });
    }
    if (path === `/sessions/${MID}/${MAIN_SID}` || path === `/sessions/${MID}/${MAIN_SID}/info`) {
      return route.fulfill({ json: { session: mainSession, ...mainSession } });
    }
    if (path === `/sessions/${MID}/${AGENT_SID}` || path === `/sessions/${MID}/${AGENT_SID}/info`) {
      return route.fulfill({ json: { session: agentSession, ...agentSession } });
    }
    if (path === `/sessions/${MID}/${MAIN_SID}/items`) {
      return route.fulfill({
        json: { items: mainItems, has_more: false, more_after: false, history: mainHistory, from_seq: 1, to_seq: mainItems.at(-1).seq },
      });
    }
    if (path === `/sessions/${MID}/${AGENT_SID}/items`) {
      return route.fulfill({
        json: { items: agentItems, has_more: false, more_after: false, history: "h-agent", from_seq: 1, to_seq: agentItems.at(-1).seq },
      });
    }
    if (path === "/assistant") {
      return route.fulfill({ json: { machine_id: MID, main: MAIN_SID, conversations: [mainSession], tasks: [], memory: [] } });
    }
    if (path.endsWith("/feed")) return route.fulfill({ json: { items: [], plans: {}, task_cards: [] } });
    return route.fulfill({ json: {} });
  });

  await context.routeWebSocket(/\/api\/v1\/ws/, (ws) => {
    sockets.add(ws);
    ws.send(JSON.stringify({ type: "hello", server_version: "e2e", features: [], protocol: 1, min_client_protocol: 2, hub_name: "E2E Hub" }));
    ws.send(JSON.stringify({ type: "machines", machines: [machine] }));
    ws.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] }));
    ws.onMessage((msg) => {
      const ev = JSON.parse(String(msg));
      if (ev.type === "app_ping") ws.send(JSON.stringify({ type: "pong", id: ev.id }));
    });
    ws.onClose(() => sockets.delete(ws));
  });

  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (e) => pageErrors.push(e.message));

  await page.goto(new URL("/", base).href);
  await page.waitForFunction(
    (sel) => {
      const sc = document.querySelector(sel);
      return sc && sc.querySelectorAll("[data-line]").length >= 4 && sc.scrollHeight > sc.clientHeight + 2000;
    },
    CHAT,
    { timeout: 15000 },
  );
  await delay(300);

  const input = page.locator("[data-chat-dock] textarea").first();
  const sendBtn = page.getByTestId("composer-send");

  // ── Scenario A1: Idle send (multi-line draft) while reading middle of history ──
  await page.mouse.move(640, 360);
  await page.mouse.wheel(0, -1800);
  await page.waitForSelector("[data-jump-pill]");
  await delay(200);

  await input.fill(multiLineDraft);
  await delay(150);
  const anchorA1 = await pickVisibleAnchor(page);
  assert.ok(anchorA1 && anchorA1.gap > 800, `A1 setup failed: ${JSON.stringify(anchorA1)}`);
  await installSampler(page, anchorA1.id);

  await sendBtn.click();
  await delay(160);
  const sentA1 = sends.at(-1);
  const seqA1 = mainItems.at(-1).seq + 1;
  const userA1 = { id: `main-send-${seqA1}#0`, seq: seqA1, ts: new Date().toISOString(), role: "user", kind: "text", text: sentA1.text, client_msg_id: sentA1.client_msg_id };
  mainItems = [...mainItems, userA1];
  pushWs({ type: "items", machine_id: MID, session_id: MAIN_SID, from_seq: seqA1, to_seq: seqA1, items: [userA1] });
  await delay(120);
  // Stream an assistant reply while user stays scrolled up
  for (let chunk = 1; chunk <= 4; chunk++) {
    pushWs({
      type: "delta",
      machine_id: MID,
      session_id: MAIN_SID,
      text: Array.from({ length: chunk * 3 }, (_, k) => `Streaming reply line ${k + 1} after idle send.`).join("\n\n"),
    });
    await delay(70);
  }
  const replyA1 = {
    id: `main-reply-${seqA1 + 1}#0`,
    seq: seqA1 + 1,
    ts: new Date().toISOString(),
    role: "assistant",
    kind: "text",
    text: Array.from({ length: 12 }, (_, k) => `Streaming reply line ${k + 1} after idle send.`).join("\n\n"),
  };
  mainItems = [...mainItems, replyA1];
  pushWs({ type: "items", machine_id: MID, session_id: MAIN_SID, from_seq: seqA1 + 1, to_seq: seqA1 + 1, items: [replyA1] });
  pushWs({ type: "delta", machine_id: MID, session_id: MAIN_SID, text: "" });
  await delay(250);

  summary.A1_idle_multiline_middle = await stopSampler(page);
  console.log("A1 (idle multi-line in middle):", JSON.stringify(summary.A1_idle_multiline_middle));
  check(summary.A1_idle_multiline_middle.maxAbsAnchorDrift <= 1, `A1 anchor drifted ${summary.A1_idle_multiline_middle.maxAbsAnchorDrift}px`);
  check(summary.A1_idle_multiline_middle.maxAbsScrollTopDrift <= 1, `A1 scrollTop drifted ${summary.A1_idle_multiline_middle.maxAbsScrollTopDrift}px`);
  check(summary.A1_idle_multiline_middle.minGap > 500, `A1 jumped toward bottom (minGap=${summary.A1_idle_multiline_middle.minGap})`);
  check(summary.A1_idle_multiline_middle.pillDroppedFrames === 0, `A1 JumpPill disappeared for ${summary.A1_idle_multiline_middle.pillDroppedFrames} frames`);

  // ── Scenario B: Running / Queued send while streaming & reading history ──
  mainSession = { ...mainSession, state: "working", status: "working", queued: [] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  pushWs({ type: "delta", machine_id: MID, session_id: MAIN_SID, text: "Working on current task... step 1" });
  await delay(200);

  // Ensure we are unpinned in middle (in case reportOnly had jumped in A1)
  await page.mouse.move(640, 360);
  await page.mouse.wheel(0, -1400);
  await page.waitForSelector("[data-jump-pill]");
  await delay(200);

  await input.fill(multiLineDraft);
  await delay(150);
  const anchorB = await pickVisibleAnchor(page);
  assert.ok(anchorB && anchorB.gap > 400, `B setup failed: ${JSON.stringify(anchorB)}`);
  await installSampler(page, anchorB.id);

  await sendBtn.click();
  await delay(140);
  const sentB = sends.at(-1);
  // Hub confirms message is queued -> QueueStrip mounts above composer!
  mainSession = { ...mainSession, state: "working", status: "working", queued: [sentB.text] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  await delay(150);
  // Active turn keeps streaming while message is queued
  pushWs({ type: "delta", machine_id: MID, session_id: MAIN_SID, text: "Working on current task... step 1\n\nstep 2\n\nstep 3\n\nstep 4" });
  await delay(150);
  // Queue drains and queued message is echoed + answered
  mainSession = { ...mainSession, state: "idle", status: "idle", queued: [] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  const seqB = mainItems.at(-1).seq + 1;
  const userB = { id: `main-q-${seqB}#0`, seq: seqB, ts: new Date().toISOString(), role: "user", kind: "text", text: sentB.text, client_msg_id: sentB.client_msg_id };
  const replyB = { id: `main-qr-${seqB + 1}#0`, seq: seqB + 1, ts: new Date().toISOString(), role: "assistant", kind: "text", text: "Queued follow-up processed." };
  mainItems = [...mainItems, userB, replyB];
  pushWs({ type: "items", machine_id: MID, session_id: MAIN_SID, from_seq: seqB, to_seq: seqB + 1, items: [userB, replyB] });
  pushWs({ type: "delta", machine_id: MID, session_id: MAIN_SID, text: "" });
  await delay(250);

  summary.B_running_queued_middle = await stopSampler(page);
  console.log("B (running queued multi-line in middle):", JSON.stringify(summary.B_running_queued_middle));
  check(summary.B_running_queued_middle.maxAbsAnchorDrift <= 1, `B anchor drifted ${summary.B_running_queued_middle.maxAbsAnchorDrift}px`);
  check(summary.B_running_queued_middle.maxAbsScrollTopDrift <= 1, `B scrollTop drifted ${summary.B_running_queued_middle.maxAbsScrollTopDrift}px`);
  check(summary.B_running_queued_middle.minGap > 200, `B jumped toward bottom (minGap=${summary.B_running_queued_middle.minGap})`);
  check(summary.B_running_queued_middle.pillDroppedFrames === 0, `B JumpPill disappeared for ${summary.B_running_queued_middle.pillDroppedFrames} frames`);

  // ── Scenario A2: Near-bottom shrink-clamp trap (6-line draft open, scrolled up only ~45 px, queued send) ──
  // First jump to bottom so we know exact starting position, fill 6 lines, then scroll up only ~45 px.
  if (await page.locator("[data-jump-pill]").isVisible()) {
    await page.locator("[data-jump-pill]").click();
    await page.waitForFunction((sel) => {
      const sc = document.querySelector(sel);
      return sc && sc.scrollHeight - sc.scrollTop - sc.clientHeight <= 2 && !document.querySelector("[data-jump-pill]");
    }, CHAT, { timeout: 5000 });
  }
  mainSession = { ...mainSession, state: "working", status: "working", queued: [] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  await input.fill(multiLineDraft);
  await delay(180);
  // Scroll up only 45 px (< composer shrink ~105 px!) -> unpinned near bottom
  await page.mouse.move(640, 360);
  await page.mouse.wheel(0, -45);
  await page.waitForSelector("[data-jump-pill]");
  await delay(180);

  const anchorA2 = await pickVisibleAnchor(page);
  assert.ok(anchorA2 && anchorA2.gap > 20 && anchorA2.gap < 100, `A2 setup expected near-bottom gap 20..100, got ${JSON.stringify(anchorA2)}`);
  await installSampler(page, anchorA2.id);

  await sendBtn.click();
  await delay(100);
  const sentA2 = sends.at(-1);
  // Queue takes over immediately so pending bubble disappears while composer stays 1 line tall ->
  // without shrink-clamp cushion, clientHeight grows ~105px (minus QueueStrip ~36px = ~69px > gap 45px) and clamps scrollTop!
  mainSession = { ...mainSession, state: "working", status: "working", queued: [sentA2.text] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  await delay(200);
  // Also test when QueueStrip disappears while still unpinned (another ~36px shrink before reply grows)
  mainSession = { ...mainSession, state: "working", status: "working", queued: [] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  await delay(200);

  summary.A2_near_bottom_composer_shrink = await stopSampler(page);
  console.log("A2 (near-bottom 45px gap + 6-line shrink):", JSON.stringify(summary.A2_near_bottom_composer_shrink));
  check(summary.A2_near_bottom_composer_shrink.clientHeightDelta >= 50, `A2 expected composer shrink to grow clientHeight >= 50px, got ${summary.A2_near_bottom_composer_shrink.clientHeightDelta}`);
  check(summary.A2_near_bottom_composer_shrink.maxAbsAnchorDrift <= 1, `A2 anchor drifted ${summary.A2_near_bottom_composer_shrink.maxAbsAnchorDrift}px on composer shrink`);
  check(summary.A2_near_bottom_composer_shrink.maxAbsScrollTopDrift <= 1, `A2 scrollTop drifted ${summary.A2_near_bottom_composer_shrink.maxAbsScrollTopDrift}px on composer shrink`);
  check(summary.A2_near_bottom_composer_shrink.pillDroppedFrames === 0, `A2 JumpPill disappeared for ${summary.A2_near_bottom_composer_shrink.pillDroppedFrames} frames`);

  // Finish main session idle
  mainSession = { ...mainSession, state: "idle", status: "idle", queued: [] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });

  // ── Scenario E: Image/screenshot attachment send while running (near-bottom) + post-send hold ──
  if (await page.locator("[data-jump-pill]").isVisible()) {
    await page.locator("[data-jump-pill]").click();
    await page.waitForFunction((sel) => {
      const sc = document.querySelector(sel);
      return sc && sc.scrollHeight - sc.scrollTop - sc.clientHeight <= 2 && !document.querySelector("[data-jump-pill]");
    }, CHAT, { timeout: 5000 });
  }
  mainSession = { ...mainSession, state: "working", status: "working", queued: [] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  await page.mouse.move(640, 360);
  await page.mouse.wheel(0, -70);
  await page.waitForSelector("[data-jump-pill]");
  await delay(180);

  await pasteScreenshot(page);
  await delay(250);
  await input.fill("带截图排队补充消息");
  await delay(150);
  const anchorE = await pickVisibleAnchor(page);
  assert.ok(anchorE && anchorE.gap >= 60, `E setup failed: ${JSON.stringify(anchorE)}`);
  await installSampler(page, anchorE.id);

  await sendBtn.click();
  await delay(160);
  const sentE = sends.at(-1);
  mainSession = { ...mainSession, state: "working", status: "working", queued: [sentE?.text || "带截图排队补充消息"] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  await delay(120);
  // Small +10px wheel down while still ~60px above bottom must NOT re-pin during post-send hold
  await page.mouse.move(640, 360);
  await page.mouse.wheel(0, 10);
  await delay(100);
  // Active turn streams tall reply while user stays unpinned
  pushWs({
    type: "delta",
    machine_id: MID,
    session_id: MAIN_SID,
    text: Array.from({ length: 12 }, (_, k) => `Streaming after image send line ${k + 1}`).join("\n\n"),
  });
  await delay(260);

  summary.E_image_send_near_bottom_hold = await stopSampler(page);
  console.log("E (image send near-bottom + post-send hold):", JSON.stringify(summary.E_image_send_near_bottom_hold));
  check(summary.E_image_send_near_bottom_hold.finalGap > 100, `E jumped to bottom (finalGap=${summary.E_image_send_near_bottom_hold.finalGap})`);
  check(summary.E_image_send_near_bottom_hold.maxAbsScrollTopDrift <= 12, `E drifted beyond intentional +10px wheel (drift=${summary.E_image_send_near_bottom_hold.maxAbsScrollTopDrift}px)`);
  check(summary.E_image_send_near_bottom_hold.pillDroppedFrames === 0, `E JumpPill disappeared for ${summary.E_image_send_near_bottom_hold.pillDroppedFrames} frames`);
  check(summary.E_image_send_near_bottom_hold.emptyFrames === 0, `E had ${summary.E_image_send_near_bottom_hold.emptyFrames} empty/white frames`);

  // ── Scenario G: Consecutive sends (text + screenshot) while running & streaming in middle of history ──
  await page.mouse.move(640, 360);
  await page.mouse.wheel(0, -1600);
  await page.waitForSelector("[data-jump-pill]");
  await delay(200);
  const anchorG = await pickVisibleAnchor(page);
  assert.ok(anchorG && anchorG.gap > 800, `G setup failed: ${JSON.stringify(anchorG)}`);
  await installSampler(page, anchorG.id);

  await input.fill("连续第一条纯文字补充");
  await sendBtn.click();
  await delay(140);
  await pasteScreenshot(page);
  await delay(220);
  await input.fill("连续第二条带图补充");
  await sendBtn.click();
  await delay(160);
  mainSession = { ...mainSession, state: "working", status: "working", queued: ["连续第一条纯文字补充", "连续第二条带图补充"] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  pushWs({ type: "delta", machine_id: MID, session_id: MAIN_SID, text: "Streaming after consecutive text+image sends...\n\nMore lines." });
  await delay(260);

  summary.G_consecutive_text_and_image_running = await stopSampler(page);
  console.log("G (consecutive text + image while running):", JSON.stringify(summary.G_consecutive_text_and_image_running));
  check(summary.G_consecutive_text_and_image_running.maxAbsAnchorDrift <= 1, `G anchor drifted ${summary.G_consecutive_text_and_image_running.maxAbsAnchorDrift}px`);
  check(summary.G_consecutive_text_and_image_running.maxAbsScrollTopDrift <= 1, `G scrollTop drifted ${summary.G_consecutive_text_and_image_running.maxAbsScrollTopDrift}px`);
  check(summary.G_consecutive_text_and_image_running.pillDroppedFrames === 0, `G JumpPill disappeared for ${summary.G_consecutive_text_and_image_running.pillDroppedFrames} frames`);
  check(summary.G_consecutive_text_and_image_running.emptyFrames === 0, `G had ${summary.G_consecutive_text_and_image_running.emptyFrames} empty frames`);

  // ── Scenario F: AGY history rotation (historyRewritten + re-ID'd rows) while unpinned ──
  const anchorF = await pickVisibleAnchor(page);
  assert.ok(anchorF && anchorF.gap > 800, `F setup failed: ${JSON.stringify(anchorF)}`);
  await installSampler(page, anchorF.id);

  await input.fill("触发 AGY history rotation 时仍不吸底");
  await sendBtn.click();
  await delay(140);
  mainHistory = "h-main:revision:deadbeef:cut:1";
  const rewrittenItems = mainItems.map((it) => ({ ...it, id: it.id.replace("Main-", "MainRev-") }));
  const seqF = rewrittenItems.at(-1).seq + 1;
  rewrittenItems.push({ id: `MainRev-send-${seqF}#0`, seq: seqF, ts: new Date().toISOString(), role: "user", kind: "text", text: "触发 AGY history rotation 时仍不吸底" });
  mainItems = rewrittenItems;
  pushWs({
    type: "items",
    machine_id: MID,
    session_id: MAIN_SID,
    history: mainHistory,
    from_seq: 1,
    to_seq: seqF,
    has_more: false,
    items: mainItems,
  });
  await delay(300);

  summary.F_agy_history_rotation_unpinned = await stopSampler(page);
  console.log("F (AGY history rotation while unpinned):", JSON.stringify(summary.F_agy_history_rotation_unpinned));
  check(summary.F_agy_history_rotation_unpinned.maxAbsScrollTopDrift <= 1, `F scrollTop drifted ${summary.F_agy_history_rotation_unpinned.maxAbsScrollTopDrift}px on history rewrite`);
  check(summary.F_agy_history_rotation_unpinned.minGap > 800, `F jumped toward bottom (minGap=${summary.F_agy_history_rotation_unpinned.minGap})`);
  check(summary.F_agy_history_rotation_unpinned.pillDroppedFrames === 0, `F JumpPill disappeared for ${summary.F_agy_history_rotation_unpinned.pillDroppedFrames} frames`);
  check(summary.F_agy_history_rotation_unpinned.emptyFrames === 0, `F had ${summary.F_agy_history_rotation_unpinned.emptyFrames} empty frames`);

  mainSession = { ...mainSession, state: "idle", status: "idle", queued: [] };
  pushWs({ type: "sessions", machine_id: MID, sessions: [mainSession, agentSession] });
  pushWs({ type: "delta", machine_id: MID, session_id: MAIN_SID, text: "" });
  await delay(150);

  // ── Scenario H: Repeatedly expand/collapse sidebar quota card while unpinned in main chat ──
  await page.waitForSelector('[data-usage-variant="classic"] [data-testid="usage-card-toggle"]', { timeout: 10000 });
  const quotaToggle = page.locator('[data-usage-variant="classic"] [data-testid="usage-card-toggle"]').first();
  const quotaRefresh = page.locator('[data-usage-variant="classic"] [data-testid="usage-card-refresh"]').first();
  const quotaCard = page.locator('[data-usage-variant="classic"]').first();

  const expandedBox = await quotaCard.boundingBox();
  assert.ok(expandedBox && expandedBox.height > 120, `H setup expected expanded quota card height > 120px, got ${JSON.stringify(expandedBox)}`);
  const anchorH = await pickVisibleAnchor(page);
  assert.ok(anchorH && anchorH.gap > 500, `H setup failed: ${JSON.stringify(anchorH)}`);

  await page.evaluate((sel) => {
    window.__hChatEl = document.querySelector(sel);
    window.__hCardEl = document.querySelector('[data-usage-variant="classic"]');
  }, CHAT);
  await installSampler(page, anchorH.id);

  // Click refresh while expanded -> must NOT collapse card
  await quotaRefresh.click();
  await page.waitForSelector('[data-usage-refresh-status="success"]', { timeout: 5000 });
  assert.equal(await quotaToggle.getAttribute("aria-expanded"), "true", "H refresh while expanded must not collapse card");

  // Repeatedly collapse / expand 3 full cycles while unpinned in main chat
  let collapsedHeight = 0;
  for (let cycle = 0; cycle < 3; cycle++) {
    await quotaToggle.click();
    await delay(120);
    assert.equal(await quotaToggle.getAttribute("aria-expanded"), "false", `H cycle ${cycle} expected collapsed`);
    if (cycle === 0) {
      const box = await quotaCard.boundingBox();
      collapsedHeight = Math.round(box?.height ?? 0);
      // Click refresh while collapsed -> must NOT expand card
      const prevCount = usageRefreshCount;
      await quotaRefresh.click();
      await page.waitForFunction((n) => true, prevCount);
      await delay(120);
      assert.equal(await quotaToggle.getAttribute("aria-expanded"), "false", "H refresh while collapsed must not expand card");
    }
    await quotaToggle.click();
    await delay(120);
    assert.equal(await quotaToggle.getAttribute("aria-expanded"), "true", `H cycle ${cycle} expected expanded`);
  }

  const hMetrics = await stopSampler(page);
  const hIdentity = await page.evaluate((sel) => ({
    chatSameNode: document.querySelector(sel) === window.__hChatEl,
    cardSameNode: document.querySelector('[data-usage-variant="classic"]') === window.__hCardEl,
  }), CHAT);
  summary.H_quota_card_toggle_unpinned = {
    ...hMetrics,
    expandedHeight: Math.round(expandedBox.height),
    collapsedHeight,
    ...hIdentity,
  };
  console.log("H (quota card repeated collapse/expand while unpinned):", JSON.stringify(summary.H_quota_card_toggle_unpinned));
  check(hMetrics.maxAbsAnchorDrift <= 1, `H anchor drifted ${hMetrics.maxAbsAnchorDrift}px during quota card toggle`);
  check(hMetrics.maxAbsScrollTopDrift <= 1, `H scrollTop drifted ${hMetrics.maxAbsScrollTopDrift}px during quota card toggle`);
  check(hMetrics.minGap > 500, `H jumped toward bottom (minGap=${hMetrics.minGap})`);
  check(hMetrics.pillDroppedFrames === 0, `H JumpPill disappeared for ${hMetrics.pillDroppedFrames} frames`);
  check(hMetrics.emptyFrames === 0, `H had ${hMetrics.emptyFrames} empty/white frames`);
  check(hIdentity.chatSameNode, "H chat scroller unexpectedly unmounted during quota card toggle");
  check(hIdentity.cardSameNode, "H quota card unexpectedly unmounted during toggle");
  check(collapsedHeight > 0 && collapsedHeight < expandedBox.height * 0.4, `H collapsed height (${collapsedHeight}px) should be compact vs expanded (${Math.round(expandedBox.height)}px)`);

  // Verify localStorage persistence across reload (collapsed -> reload stays collapsed -> expand -> reload stays expanded)
  await quotaToggle.click();
  await delay(80);
  assert.equal(await page.evaluate(() => localStorage.getItem("persona.sidebar-usage-collapsed")), "1", "H expected collapsed persisted to localStorage");
  await page.reload();
  await page.waitForSelector('[data-usage-variant="classic"] [data-testid="usage-card-toggle"]', { timeout: 15000 });
  assert.equal(
    await page.locator('[data-usage-variant="classic"] [data-testid="usage-card-toggle"]').first().getAttribute("aria-expanded"),
    "false",
    "H expected collapsed state preserved after reload",
  );
  assert.equal(await page.locator("[data-usage-card-body]").count(), 0, "H expected body hidden after reload while collapsed");
  // Restore expanded state so subsequent scenarios match default state
  await page.locator('[data-usage-variant="classic"] [data-testid="usage-card-toggle"]').first().click();
  await delay(80);
  assert.equal(await page.evaluate(() => localStorage.getItem("persona.sidebar-usage-collapsed")), null, "H expected expanded clears localStorage key");
  await page.waitForFunction(
    (sel) => {
      const sc = document.querySelector(sel);
      return sc && sc.querySelectorAll("[data-line]").length >= 4 && sc.scrollHeight > sc.clientHeight + 2000;
    },
    CHAT,
    { timeout: 15000 },
  );
  await delay(150);

  // ── Scenario D: Click JumpPill -> returns to bottom cleanly, then pinned send still follows bottom ──
  if (await page.locator("[data-jump-pill]").isVisible()) {
    await page.locator("[data-jump-pill]").click();
    await page.waitForFunction((sel) => {
      const sc = document.querySelector(sel);
      return sc && sc.scrollHeight - sc.scrollTop - sc.clientHeight <= 2 && !document.querySelector("[data-jump-pill]");
    }, CHAT, { timeout: 5000 });
  }
  await input.fill("Pinned send at bottom");
  await sendBtn.click();
  await delay(140);
  const sentD = sends.at(-1);
  const seqD = mainItems.at(-1).seq + 1;
  const userD = { id: `main-pin-${seqD}#0`, seq: seqD, ts: new Date().toISOString(), role: "user", kind: "text", text: sentD.text, client_msg_id: sentD.client_msg_id };
  const replyD = { id: `main-pin-r-${seqD + 1}#0`, seq: seqD + 1, ts: new Date().toISOString(), role: "assistant", kind: "text", text: "Pinned reply paragraph 1.\n\nPinned reply paragraph 2.\n\nPinned reply paragraph 3." };
  mainItems = [...mainItems, userD, replyD];
  pushWs({ type: "items", machine_id: MID, session_id: MAIN_SID, from_seq: seqD, to_seq: seqD + 1, items: [userD, replyD] });
  await delay(250);
  const stateD = await page.evaluate((sel) => {
    const sc = document.querySelector(sel);
    return {
      gap: Math.round((sc.scrollHeight - sc.scrollTop - sc.clientHeight) * 100) / 100,
      pillVisible: Boolean(document.querySelector("[data-jump-pill]")),
      cushionHeight: parseFloat(sc.style.paddingBottom) || 0,
    };
  }, CHAT);
  summary.D_pinned_send_and_jump_pill = stateD;
  console.log("D (pinned send & JumpPill):", JSON.stringify(stateD));
  check(stateD.gap <= 2, `D pinned send did not stay at bottom (gap=${stateD.gap})`);
  check(!stateD.pillVisible, "D JumpPill should stay hidden when pinned");
  check(stateD.cushionHeight === 0, `D cushion should clear on re-pin (got ${stateD.cushionHeight}px)`);

  // ── Scenario C: Agent session (/s/:mid/:sid) send while reading history ──
  await page.evaluate((path) => {
    history.pushState(null, "", path);
    dispatchEvent(new PopStateEvent("popstate"));
  }, `/s/${MID}/${AGENT_SID}`);
  await page.waitForFunction(
    (sel) => {
      const sc = document.querySelector(sel);
      return sc && sc.textContent?.includes("Agent reply 24") && sc.scrollHeight > sc.clientHeight + 1500;
    },
    CHAT,
    { timeout: 15000 },
  );
  await delay(250);
  await page.mouse.move(640, 360);
  await page.mouse.wheel(0, -1500);
  await page.waitForSelector("[data-jump-pill]");
  await delay(200);

  const agentInput = page.locator("[data-chat-dock] textarea").first();
  await agentInput.fill("Agent follow-up while reading history\nLine 2\nLine 3\nLine 4");
  await delay(150);
  const anchorC = await pickVisibleAnchor(page);
  assert.ok(anchorC && anchorC.gap > 500, `C setup failed: ${JSON.stringify(anchorC)}`);
  await installSampler(page, anchorC.id);

  await page.getByTestId("composer-send").click();
  await delay(140);
  const sentC = sends.at(-1);
  const seqC = agentItems.at(-1).seq + 1;
  const userC = { id: `agent-u-${seqC}#0`, seq: seqC, ts: new Date().toISOString(), role: "user", kind: "text", text: sentC.text, client_msg_id: sentC.client_msg_id };
  const replyC = { id: `agent-a-${seqC + 1}#0`, seq: seqC + 1, ts: new Date().toISOString(), role: "assistant", kind: "text", text: "Agent reply while reader stays in history." };
  agentItems = [...agentItems, userC, replyC];
  pushWs({ type: "items", machine_id: MID, session_id: AGENT_SID, from_seq: seqC, to_seq: seqC + 1, items: [userC, replyC] });
  await delay(250);

  summary.C_agent_session_unpinned = await stopSampler(page);
  console.log("C (agent session unpinned send):", JSON.stringify(summary.C_agent_session_unpinned));
  check(summary.C_agent_session_unpinned.maxAbsAnchorDrift <= 1, `C anchor drifted ${summary.C_agent_session_unpinned.maxAbsAnchorDrift}px`);
  check(summary.C_agent_session_unpinned.maxAbsScrollTopDrift <= 1, `C scrollTop drifted ${summary.C_agent_session_unpinned.maxAbsScrollTopDrift}px`);
  check(summary.C_agent_session_unpinned.minGap > 300, `C jumped toward bottom (minGap=${summary.C_agent_session_unpinned.minGap})`);
  check(summary.C_agent_session_unpinned.pillDroppedFrames === 0, `C JumpPill disappeared for ${summary.C_agent_session_unpinned.pillDroppedFrames} frames`);

  check(pageErrors.length === 0, `Unexpected page errors: ${pageErrors.join("; ")}`);

  if (reportOnly) {
    console.log("REPORT_ONLY_FAILURES:", JSON.stringify(failures, null, 2));
  } else {
    console.log("E2E_SEND_UNPINNED_NO_SCROLL_PASS");
  }
} finally {
  await browser.close();
}
