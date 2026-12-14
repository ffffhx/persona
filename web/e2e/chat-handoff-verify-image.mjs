// Real headless Chrome E2E verification against built web/dist for all 3 fixes:
// 1. Sending a message + AGY `:live:` / `:settled:` history change: 0 historical [新建] HandoffCards flash, previous turn never blanks.
// 2. Mixed tasks (needs_user + open plan + verify/user_check Pass card): "要你处理" excludes verify card, "已完成" includes it, and clicking it still exposes "通过".
// 3. Web image send: optimistic preview -> persisted backend echo (<attached_images>) -> page reload: image stays present with complete && naturalWidth > 0.
// Usage: node web/e2e/chat-handoff-verify-image.mjs <loopback-web-origin> <artifactDir> [--chromium <executable>]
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

// 1x1 red PNG (valid decoded dimensions: 1x1 -> naturalWidth === 1)
const PNG_B64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
const PNG_BUF = Buffer.from(PNG_B64, "base64");

const NOW = new Date();
const iso = (offsetMs) => new Date(NOW.getTime() + offsetMs).toISOString();
const AT = iso(-60 * 60_000);
const MAIN = "agy-pro-e2e-main";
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
  agent: "agy",
  launcher: "agy-pro",
  capabilities: { send: true, interrupt: true },
  ...patch,
});

// 6 historical [新建] HandoffCards from earlier days that MUST NEVER flash when sending a message!
const HISTORICAL_FEED = Array.from({ length: 6 }, (_, i) => ({
  id: `hist-handoff-${i + 1}`,
  conversation: MAIN,
  at: iso(-(7 - i) * 24 * 3600_000),
  kind: "task",
  ref: `todo-hist-${i + 1}`,
  body: { title: `历史旧任务 ${i + 1}`, wake: "created" },
}));

const TODOS = [
  // Historical todos for the 6 old handoff cards (already archived/done so they don't pollute capsules)
  ...Array.from({ length: 6 }, (_, i) => ({
    id: `todo-hist-${i + 1}`,
    title: `历史旧任务 ${i + 1}`,
    origin: MAIN,
    created_at: iso(-(7 - i) * 24 * 3600_000),
    updated_at: iso(-(7 - i) * 24 * 3600_000),
    done_at: iso(-(7 - i) * 24 * 3600_000),
    done_by: "",
  })),
  // Scenario 2: needs_user decision -> MUST stay in 要你处理
  {
    id: "t-needs-decide",
    title: "需拍板方案任务",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    supervision: { supervisor: MAIN, state: "needs_user", updated_at: AT, reviews: [{ at: AT, verdict: "needs_user", note: "请选择灰度比例" }] },
    ask: { outcome: "decide", verdict: "需要你决定：先 10% 还是直接全量", recommend: "先 10%", asked_at: AT },
  },
  // Scenario 2: completed verify/user_check card (only button is Pass) -> MUST move to 已完成, NOT 要你处理
  {
    id: "t-verify-pass",
    title: "已部署待点通过任务",
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    done_at: AT,
    done_by: "review",
    agents: [{ machine_id: MACHINE.id, session_id: "s-released-worker", linked_at: AT, released_at: AT }],
    supervision: { supervisor: MAIN, state: "accepted", updated_at: AT, reviews: [{ at: AT, verdict: "accepted", note: "已部署上线" }] },
    ask: { verdict: "✅ 做完了：已部署，按下面验收", asked_at: AT },
  },
];

const PLANS = {
  "plan-wait-1": {
    id: "plan-wait-1",
    conversation: MAIN,
    state: "open",
    created_at: AT,
    tasks: [{ title: "待点开始的计划任务", machine: MACHINE.id, cwd: "/work", prompt: "run checks" }],
  },
};

const BASE_HISTORY = "agy:main:full:step-ids-v2";
let currentHistory = BASE_HISTORY;
let items = [
  { id: "10@base#0", seq: 10, role: "user", kind: "text", text: "上一轮历史提问", ts: iso(-5 * 60_000) },
  // Fill the viewport so the historical handoffs stay outside the loaded window.
  { id: "11@base#0", seq: 11, role: "assistant", kind: "text", text: "上一轮稳定回复内容\n\n" + "历史段落\n\n".repeat(26), ts: iso(-4 * 60_000) },
];
let seq = 11;

const result = { status: "running" };
const browser = await chromium.launch(chromiumAt ? { executablePath: chromiumAt, args: ["--no-sandbox"] } : { channel: "chrome" });
const deadline = setTimeout(() => { result.status = "timeout"; void browser.close(); }, 120_000);

try {
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, locale: "zh-CN", colorScheme: "light" });
  await context.addInitScript(`localStorage.setItem('persona.token','e2e');localStorage.setItem('persona.language','zh-Hans');`);
  await context.route(/^https?:\/\/(?!127\.0\.0\.1|localhost|\[::1\])/, (route) => route.abort());

  let mainSession = makeMainSession();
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

  // Delay GET /items slightly during :live: refresh to prove no flash even while GET is in flight!
  let itemsDelayMs = 0;
  let replayDuringRead;
  const textPosts = [];
  await context.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1", "");

    if (req.method() === "GET" && (path.endsWith("/file/thumb") || path.endsWith("/file/download"))) {
      return route.fulfill({ status: 200, contentType: "image/png", body: PNG_BUF });
    }

    if (req.method() === "POST" && path.endsWith("/messages")) {
      const body = JSON.parse(req.postData() || "{}");
      const text = String(body.text || "");
      const images = Array.isArray(body.images) ? body.images : [];
      const clientId = body.client_msg_id;
      if (!images.length) textPosts.push(clientId);
      const savedPath = "/Users/demo/.persona/uploads/2026-12-01/e2e-shot.png";
      const persistedText = images.length
        ? `${text.trim()}\n\n<attached_images>\n${savedPath}\n</attached_images>`
        : text;

      // Simulate an AGY live history switch right after send, with 250ms GET /items latency.
      itemsDelayMs = 250;
      setTimeout(() => {
        seq++;
        const liveSeq = seq;
        currentHistory = `${BASE_HISTORY}:live:${liveSeq}:0`;
        const liveUser = {
          id: `${liveSeq}@live#0`,
          seq: liveSeq,
          role: "user",
          kind: "text",
          text: persistedText,
          client_msg_id: clientId,
          ts: new Date().toISOString(),
        };
        items = [...items, liveUser];
        broadcast({
          type: "items",
          machine_id: MACHINE.id,
          session_id: MAIN,
          items: [liveUser],
          from_seq: 0,
          to_seq: liveSeq,
          history: currentHistory,
        });

        // A cursorless subscribe can replay the live row while the HTTP refresh is
        // already reading the native export. Reproduce that ordering on the text send.
        if (!images.length) {
          replayDuringRead = () => {
            broadcast({ type: "items", machine_id: MACHINE.id, session_id: MAIN, items,
              backlog: true, has_more: true, to_seq: liveSeq, history: currentHistory });
            currentHistory = BASE_HISTORY;
            items = [...items.slice(0, -1), { ...liveUser, id: `${liveSeq}@exported#0`, ts: new Date(Date.parse(liveUser.ts) + 100).toISOString() }];
          };
          return;
        }
        // Then settle back to base history with exported id
        setTimeout(() => {
          currentHistory = BASE_HISTORY;
          const exportedUser = { ...liveUser, id: `${liveSeq}@exported#0` };
          items = [...items.slice(0, -1), exportedUser];
          broadcast({
            type: "items",
            machine_id: MACHINE.id,
            session_id: MAIN,
            items: [],
            from_seq: 0,
            to_seq: liveSeq,
            history: currentHistory,
          });
        }, 400);
      }, 30);

      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ delivered: true }) });
    }

    if (req.method() !== "GET") {
      return route.fulfill({ status: 200, contentType: "application/json", body: "{}" });
    }

    if (path.endsWith("/items")) {
      // Only the tail read races the replay. Pagination must never return newer live rows.
      if (url.searchParams.has("before_seq")) {
        const before = Number(url.searchParams.get("before_seq"));
        return route.fulfill({ json: { items: items.filter((i) => i.seq < before), has_more: false, history: currentHistory } });
      }
      if (url.searchParams.has("user_inputs")) return route.fulfill({ json: { inputs: [], total: 0 } });
      replayDuringRead?.();
      replayDuringRead = undefined;
      if (itemsDelayMs > 0) await new Promise((r) => setTimeout(r, itemsDelayMs));
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ items, has_more: true, history: currentHistory, to_seq: seq }),
      });
    }

    const data = path === "/machines" ? { machines: [MACHINE] }
      : path === "/sessions" ? { sessions: [mainSession] }
      : path === "/interactions" ? { interactions: [] }
      : path === "/assistant" ? { machine_id: MACHINE.id, main: MAIN, conversations: [mainSession], tasks: [], memory: [] }
      : path.endsWith("/feed") ? { items: HISTORICAL_FEED, plans: PLANS, task_cards: [] }
      : path === "/todos" ? { todos: TODOS }
      : /^\/sessions\/[^/]+\/[^/]+$/.test(path) ? { session: mainSession }
      : {};
    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(data) });
  });

  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (e) => pageErrors.push(String(e)));

  await page.goto(new URL("/", base).href);
  await page.waitForFunction(() =>
    document.body.textContent?.includes("上一轮稳定回复内容")
    && document.querySelectorAll("[data-assistant-actionbar]").length === 2,
    { timeout: 15_000 },
  );

  // ── Scenario 2: Mixed task capsules (needs_user + open plan + verify/Pass) ──
  const readBars = () => page.evaluate(() =>
    [...document.querySelectorAll("[data-assistant-actionbar]")].map((bar) =>
      [...bar.querySelectorAll("[data-tray-entry]")].map((b) => ({
        key: b.getAttribute("data-tray-entry"),
        text: b.textContent?.trim(),
      })),
    ),
  );
  const bars = await readBars();
  assert.equal(bars.length, 2, "Expected both sidebar and composer actionbars");
  for (const bar of bars) {
    // 要你处理 = 2 (t-needs-decide + plan-wait-1), 已完成 = 1 (t-verify-pass)
    assert.deepEqual(bar.map((x) => x.text), ["进行中", "要你处理2", "已完成1"], `Unexpected capsule counts: ${JSON.stringify(bar)}`);
  }

  const composerBar = page.locator("[data-assistant-actionbar]").last();
  await composerBar.locator('[data-tray-entry="needs"]').click();
  const needsText = await composerBar.locator("[data-tray-list]").textContent();
  assert.ok(needsText?.includes("需拍板方案任务"), "needs_user task missing from 要你处理");
  assert.ok(needsText?.includes("待点开始的计划任务"), "open plan missing from 要你处理");
  assert.ok(!needsText?.includes("已部署待点通过任务"), "verify card leaked into 要你处理");

  await composerBar.locator('[data-tray-entry="done"]').click();
  const doneText = await composerBar.locator("[data-tray-list]").textContent();
  assert.ok(doneText?.includes("已部署待点通过任务"), "verify card missing from 已完成");

  // Click the verify card in 已完成 -> TaskPanel (or Todo page) opens and still shows the "通过" button!
  await composerBar.locator('[data-done-row="t-verify-pass"] button[data-task-slot]').click();
  await page.waitForFunction(() =>
    [...document.querySelectorAll("button")].some((b) => b.textContent?.trim() === "通过"),
    { timeout: 10_000 },
  );
  const passBtnVisible = await page.evaluate(() =>
    [...document.querySelectorAll("button")].some((b) => b.textContent?.trim() === "通过"),
  );
  assert.equal(passBtnVisible, true, "Pass button missing in opened TaskPanel for verify card");
  // Close TaskPanel and tray
  const closePanel = page.locator('[aria-label="关闭"]').first();
  if (await closePanel.count()) await closePanel.click();
  if (await composerBar.locator('[data-tray-entry="done"][aria-expanded="true"]').count()) {
    await composerBar.locator('[data-tray-entry="done"]').click();
  }

  // ── Scenario 1: Send text + AGY :live: history change -> 0 historical HandoffCard flash & previous turn never blanks ──
  await page.evaluate(() => {
    window.__flashStats = { maxHistHandoffs: 0, prevTurnMissingFrames: 0, checks: 0, bubbles: [] };
    const sample = () => {
      const content = document.querySelector("[data-chat-content]");
      if (!content) return;
      const text = content.textContent || "";
      const bubbles = [...content.querySelectorAll("[data-user-bubble]")].filter((b) => b.textContent.includes("好的"));
      if (bubbles.length >= window.__flashStats.bubbles.length) {
        window.__flashStats.bubbles = bubbles.map((b) => ({ id: b.dataset.items, time: b.querySelector("[data-latest-time]")?.textContent }));
      }
      const histMatches = (text.match(/历史旧任务 \d/g) || []).length;
      if (histMatches > window.__flashStats.maxHistHandoffs) window.__flashStats.maxHistHandoffs = histMatches;
      if (!text.includes("上一轮稳定回复内容")) window.__flashStats.prevTurnMissingFrames++;
      window.__flashStats.checks++;
    };
    sample();
    window.__flashObs = new MutationObserver(sample);
    window.__flashObs.observe(document.querySelector("[data-chat-content]"), { childList: true, subtree: true, characterData: true });
    window.__flashTimer = setInterval(sample, 16);
  });

  const input = page.locator("[data-chat-dock] textarea").first();
  await input.fill("好的");
  await input.press("Enter");
  await page.locator('[data-user-bubble][data-items="12@exported#0"]').waitFor();

  const flashStats = await page.evaluate(() => {
    clearInterval(window.__flashTimer);
    window.__flashObs?.disconnect();
    return window.__flashStats;
  });
  assert.equal(flashStats.maxHistHandoffs, 0, `Historical HandoffCards flashed! stats=${JSON.stringify(flashStats)}`);
  assert.equal(flashStats.prevTurnMissingFrames, 0, `Previous turn blanked out! stats=${JSON.stringify(flashStats)}`);
  assert.equal(textPosts.length, 1);
  assert.equal(flashStats.bubbles.length, 1, `One send rendered twice: ${JSON.stringify(flashStats.bubbles)}`);
  assert.ok(flashStats.checks > 10, `Expected continuous DOM sampling, got ${flashStats.checks}`);

  // Two intentional sends, with no intervening reply, must remain two separate bubbles.
  await input.fill("好的");
  await input.press("Enter");
  await page.locator('[data-user-bubble][data-items="13@exported#0"]').waitFor();
  const repeated = page.locator("[data-chat-content] [data-user-bubble]").filter({ hasText: "好的" });
  assert.equal(textPosts.length, 2);
  assert.notEqual(textPosts[0], textPosts[1]);
  result.repeated = await repeated.evaluateAll((nodes) => nodes.map((n) => n.dataset.items));
  assert.deepEqual(result.repeated, ["12@exported#0", "13@exported#0"]);
  assert.equal(await repeated.last().locator("[data-latest-time]").count(), 1);

  // ── Scenario 3: Send image on web -> optimistic -> persisted echo -> page reload ──
  const fileInput = page.locator('[data-chat-dock] input[type="file"]').first();
  await fileInput.setInputFiles({
    name: "e2e-shot.png",
    mimeType: "image/png",
    buffer: PNG_BUF,
  });
  await input.fill("请看这张网页上传的截图");
  await input.press("Enter");

  const checkChatImageLoaded = async (stage) => {
    await page.waitForFunction(() => {
      const imgs = [...document.querySelectorAll("[data-user-bubble] img")];
      return imgs.length > 0 && imgs.every((img) => img.complete && img.naturalWidth > 0);
    }, { timeout: 10_000 });
    return page.evaluate((st) => {
      const imgs = [...document.querySelectorAll("[data-user-bubble] img")];
      return {
        stage: st,
        count: imgs.length,
        srcs: imgs.map((i) => i.getAttribute("src")?.slice(0, 60)),
        dims: imgs.map((i) => ({ complete: i.complete, w: i.naturalWidth, h: i.naturalHeight })),
      };
    }, stage);
  };

  // Stage 3a: Optimistic pending state (immediately after Enter, before 30ms echo)
  const imgOptimistic = await checkChatImageLoaded("optimistic");
  assert.ok(imgOptimistic.count >= 1 && imgOptimistic.dims[0].complete && imgOptimistic.dims[0].w > 0);

  // Stage 3b: After persisted echo & AGY settle back to base history
  await page.waitForTimeout(900);
  const imgPersisted = await checkChatImageLoaded("persisted");
  assert.ok(imgPersisted.count >= 1 && imgPersisted.dims[0].complete && imgPersisted.dims[0].w > 0);

  // Stage 3c: Full page reload -> GET /items returns persisted <attached_images>
  itemsDelayMs = 0;
  await page.reload();
  await page.waitForFunction(() => document.body.textContent?.includes("请看这张网页上传的截图"), { timeout: 15_000 });
  const imgReloaded = await checkChatImageLoaded("reloaded");
  assert.ok(imgReloaded.count >= 1 && imgReloaded.dims[0].complete && imgReloaded.dims[0].w > 0);

  await page.screenshot({ path: resolve(output, "e2e-final.png") });
  assert.equal(pageErrors.length, 0, `Unexpected page errors: ${pageErrors.join("; ")}`);

  result.status = "passed";
  result.scenario1_flash = flashStats;
  result.scenario2_capsules = { bars, passBtnVisible };
  result.scenario3_images = { optimistic: imgOptimistic, persisted: imgPersisted, reloaded: imgReloaded };
  await writeFile(resolve(output, "result.json"), JSON.stringify(result, null, 2));
  console.log(JSON.stringify(result, null, 2));
} catch (err) {
  result.status = "failed";
  result.error = String(err?.stack || err);
  await writeFile(resolve(output, "result.json"), JSON.stringify(result, null, 2)).catch(() => {});
  console.error(err);
  process.exitCode = 1;
} finally {
  clearTimeout(deadline);
  await browser.close();
}
