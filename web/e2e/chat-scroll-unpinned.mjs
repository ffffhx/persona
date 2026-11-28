// Headless Chrome E2E regression test for unpinned conversation scroll stability and jump-free upward scrolling.
// Runs against a built web/dist served over loopback (e.g. `npx vite preview --port 41739`).
// Pass `--force-anchor-none` to verify by falsification that Case B2 catches real visual jumps when anchoring is broken.
//
// Scenarios verified:
// 1) Initial bottom settle (gap <= 2).
// 2) Case A: Small upward wheel (-45 px, inside 80 px threshold) + idle non-streaming message ->
//    scrollTop & visible top line unchanged, "New messages" pill shown.
// 3) Case B1a (P1-1 regression): Unpinned near bottom (gap ~45 px) + simultaneous above-viewport (+100 px)
//    AND below-viewport (+20 px) height growth in one frame -> stays unpinned, gap does not collapse to 0,
//    and visible line stays anchored within <= 2 px.
// 4) Case B: Scrolled to middle -> idle new message + below-viewport (+500 px) growth -> scrollTop & visible line unchanged.
// 5) Case B1b: Explicit above-viewport (+300 px) growth while unpinned in middle -> visible top line stays anchored
//    within <= 2 px and view stays unpinned.
// 6) Case B2 (NON-TAUTOLOGICAL visual jump check): Continuous discrete upward wheel steps (-120 px each) across
//    realistic .seg-cv segments (fenced code blocks, tables, lists). On every step, compares the ACTUAL screen-space
//    displacement (yAfter - yBefore) of the mid-viewport visible element directly against the sent wheel delta (+120 px),
//    NEVER deriving expectation from (dTop - dH). Asserts .seg-cv height changes actually occurred AND 0 visual jumps (> 8 px).
// 7) Case C: Click "New messages" pill -> jumps to bottom, hides pill, subsequent message auto-follows.
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { chromium } from "../node_modules/playwright-core/index.mjs";

const args = process.argv.slice(2);
const forceAnchorNone = args.includes("--force-anchor-none");
const address = args.find((a) => !a.startsWith("--")) || "http://127.0.0.1:41739/";
const base = new URL(address);
const MID = "demo";
const SID = "main-chat";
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

const codeBlock =
  "```ts\n" +
  Array.from({ length: 24 }, (_, k) => `export function step${k}(input: string): string { return input.trim().toUpperCase(); }`).join("\n") +
  "\n```";

const mdTable = [
  "| Module | Path | Risk | Status | Notes |",
  "| --- | --- | --- | --- | --- |",
  ...Array.from({ length: 12 }, (_, k) => `| Component ${k} | src/views/mod${k}.tsx | P${k % 3} | Verified | Verification notes wrapping across multiple lines |`),
].join("\n");

const baseItems = Array.from({ length: 28 }, (_, i) => {
  const variant = i % 4;
  const body =
    variant === 0
      ? `### Code Analysis ${i + 1}\n\n${codeBlock}\n\nSummary paragraph after code block.`
      : variant === 1
      ? `### Comparison Table ${i + 1}\n\n${mdTable}\n\nKey takeaway after table.`
      : variant === 2
      ? Array.from({ length: 10 }, (_, k) => `- Bullet item ${k + 1} in turn ${i + 1}: verifying scroll stability across content-visibility segments.`).join("\n")
      : `**Reply ${i + 1}**\n\n` +
        Array(4).fill("Paragraph text to keep the conversation well taller than the viewport and exercise content-visibility segments.").join("\n\n");
  return [
    {
      id: `u-${i}#0`,
      seq: i * 2 + 1,
      ts: `2026-11-27T01:${String(i).padStart(2, "0")}:00Z`,
      role: "user",
      kind: "text",
      text: `User turn ${i + 1}: verifying history scroll stability.`,
    },
    {
      id: `a-${i}#0`,
      seq: i * 2 + 2,
      ts: `2026-11-27T01:${String(i).padStart(2, "0")}:10Z`,
      role: "assistant",
      kind: "text",
      text: body,
    },
  ];
}).flat();

const session = {
  machine_id: MID,
  session_id: SID,
  title: "Assistant",
  agent: "assistant",
  assistant: true,
  status: "idle",
  state: "idle",
  updated_at: baseItems.at(-1).ts,
  capabilities: { read: true, send: true },
};
const machine = { id: MID, name: "Demo Host", online: true };

const executablePath = resolveChrome();
const browser = await chromium.launch({
  headless: true,
  ...(executablePath ? { executablePath } : {}),
  args: ["--no-sandbox"],
});

let wsRef = null;

try {
  const context = await browser.newContext({
    viewport: { width: 1280, height: 820 },
    locale: "en-US",
    serviceWorkers: "block",
  });
  await context.addInitScript(() => {
    localStorage.setItem("persona.token", "synthetic-e2e-token");
    localStorage.setItem("persona.language", "en");
  });

  await context.route("**/*", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (!url.pathname.startsWith("/api/")) return route.continue();
    if (req.method() !== "GET") return route.fulfill({ json: { ok: true } });
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const data = {
      "/health": { version: "e2e" },
      "/machines": { machines: [machine] },
      "/sessions": { sessions: [session], total: 1, has_more: false },
      [`/sessions/${MID}/${SID}/info`]: session,
      [`/sessions/${MID}/${SID}/items`]: {
        items: baseItems,
        has_more: false,
        more_after: false,
        history: "h1",
        from_seq: 1,
        to_seq: baseItems.length,
      },
      "/assistant": { machine_id: MID, main: SID, conversations: [session] },
      [`/assistant/conversations/${SID}/feed`]: { items: [] },
      "/interactions": { interactions: [] },
      "/todos": { todos: [] },
      "/managers": { managers: [], default_id: "" },
      "/workspaces": { workspaces: [] },
      "/extensions": { extensions: [] },
      "/pins": { spaces: [], sessions: [], sections: [] },
      "/mutes": { spaces: [], sessions: [], allowed: [] },
      "/agents/sessions": { sessions: [] },
      "/personas": { personas: [] },
      "/looks": { looks: [], current: { id: "" } },
      "/usage/windows": { accounts: [] },
    };
    return route.fulfill({ json: data[path] ?? {} });
  });

  await context.routeWebSocket(/\/api\/v1\/ws/, (socket) => {
    wsRef = socket;
    socket.send(JSON.stringify({ type: "hello", server_version: "e2e", features: [], protocol: 1, hub_name: "E2E Hub" }));
    socket.send(JSON.stringify({ type: "machines", machines: [machine] }));
    socket.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [session] }));
    socket.onMessage((msg) => {
      const ev = JSON.parse(String(msg));
      if (ev.type === "app_ping") socket.send(JSON.stringify({ type: "pong", id: ev.id }));
    });
  });

  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (e) => pageErrors.push(e.message));

  await page.goto(new URL("/", base).href);
  await page.waitForFunction(
    (sel) => {
      const sc = document.querySelector(sel);
      return sc && sc.querySelectorAll("[data-user-bubble]").length >= 28 && sc.scrollHeight > sc.clientHeight + 2000;
    },
    CHAT,
    { timeout: 15000 },
  );
  await page.waitForTimeout(300);

  if (forceAnchorNone) {
    await page.addStyleTag({ content: `${CHAT} { overflow-anchor: none !important; }` });
  }

  const snapshot = () =>
    page.evaluate((sel) => {
      const sc = document.querySelector(sel);
      const pill = document.querySelector("[data-jump-pill]");
      const viewTop = sc.getBoundingClientRect().top;
      let firstVisible = null;
      for (const el of sc.querySelectorAll("[data-line]")) {
        const target = el.firstElementChild instanceof HTMLElement ? el.firstElementChild : el;
        const rect = target.getBoundingClientRect();
        if (rect.height > 0 && rect.bottom > viewTop + 1) {
          firstVisible = {
            id: el.getAttribute("data-line"),
            topOffset: Math.round(rect.top - viewTop),
            text: (target.textContent || "").trim().slice(0, 60),
          };
          break;
        }
      }
      return {
        scrollTop: Math.round(sc.scrollTop),
        scrollHeight: sc.scrollHeight,
        clientHeight: sc.clientHeight,
        gap: Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight),
        overflowAnchor: getComputedStyle(sc).overflowAnchor,
        pillText: pill?.textContent?.trim() ?? null,
        hasNew: pill?.getAttribute("data-new-messages") ?? null,
        firstVisible,
      };
    }, CHAT);

  const s0 = await snapshot();
  console.log("1. Initial settled:", JSON.stringify(s0));
  assert.ok(s0.gap <= 2, `Expected initial bottom gap <= 2, got ${s0.gap}`);

  // Case A: Small upward wheel (-45 px, inside 80 px threshold) -> idle message must NOT yank back.
  await page.mouse.move(640, 400);
  await page.mouse.wheel(0, -45);
  await page.waitForTimeout(200);
  const sNear = await snapshot();
  console.log("2. After -45px wheel:", JSON.stringify(sNear));
  assert.ok(sNear.scrollTop < s0.scrollTop, "Should have scrolled up");
  assert.ok(sNear.pillText !== null, "Jump pill should appear after upward scroll");
  assert.ok(sNear.firstVisible, "Must capture visible top line");

  // Case B1a (P1-1 / EXP3 regression): While unpinned within 80 px of bottom, simultaneous above (+100 px) AND below (+20 px) growth
  // must NOT mis-trigger followsAgain and yank the reader back to bottom!
  if (!forceAnchorNone) {
    await page.evaluate((sel) => {
      const content = document.querySelector(`${sel} [data-chat-content]`);
      const above = document.createElement("div");
      above.setAttribute("data-e2e-above", "1");
      above.style.height = "100px";
      content.insertBefore(above, content.firstElementChild);
      const below = document.createElement("div");
      below.setAttribute("data-e2e-below", "1");
      below.style.height = "20px";
      content.appendChild(below);
    }, CHAT);
    await page.waitForTimeout(300);
    const sAfterBothGrow = await snapshot();
    console.log("2b. After simultaneous above(+100px)+below(+20px) near bottom:", JSON.stringify(sAfterBothGrow));
    assert.ok(sAfterBothGrow.pillText !== null, "Must stay unpinned on simultaneous above+below growth near bottom");
    assert.ok(sAfterBothGrow.gap >= 40, `Must NOT collapse gap to 0 (got gap=${sAfterBothGrow.gap})`);
    assert.equal(sAfterBothGrow.firstVisible?.id, sNear.firstVisible?.id, "Visible top line ID must stay unchanged");
    assert.ok(
      Math.abs((sAfterBothGrow.firstVisible?.topOffset ?? 0) - (sNear.firstVisible?.topOffset ?? 0)) <= 2,
      `Visible top line shifted by ${(sAfterBothGrow.firstVisible?.topOffset ?? 0) - (sNear.firstVisible?.topOffset ?? 0)} px`,
    );
  }

  // Push idle non-streaming message while near bottom (still unpinned).
  const sBeforeIdleNear = await snapshot();
  assert.ok(wsRef, "WebSocket must be connected");
  wsRef.send(
    JSON.stringify({
      type: "items",
      machine_id: MID,
      session_id: SID,
      from_seq: baseItems.length + 1,
      to_seq: baseItems.length + 2,
      items: [
        { id: "u-idle-1#0", seq: baseItems.length + 1, ts: "2026-11-27T02:00:00Z", role: "user", kind: "text", text: "Idle relayed message 1" },
        { id: "a-idle-1#0", seq: baseItems.length + 2, ts: "2026-11-27T02:00:05Z", role: "assistant", kind: "text", text: "Idle non-streaming reply 1\n\nLine 2\n\nLine 3" },
      ],
    }),
  );
  await page.waitForTimeout(400);
  const sNearAfter = await snapshot();
  console.log("3. After idle message near bottom:", JSON.stringify(sNearAfter));
  assert.equal(sNearAfter.scrollTop, sBeforeIdleNear.scrollTop, "scrollTop must not move on idle message near bottom");
  assert.deepEqual(sNearAfter.firstVisible, sBeforeIdleNear.firstVisible, "Visible top line must not move on idle message near bottom");
  assert.equal(sNearAfter.hasNew, "true", "Pill must show new messages");

  // Case B: Scroll into middle -> idle new message AND below-viewport (+500 px) growth keep both scrollTop and visible line fixed.
  await page.mouse.wheel(0, -1800);
  await page.waitForTimeout(300);
  const sMid = await snapshot();
  console.log("4. Scrolled to middle:", JSON.stringify(sMid));
  assert.ok(sMid.gap > 800, `Expected middle gap > 800, got ${sMid.gap}`);
  assert.ok(sMid.firstVisible, "Must capture middle visible top line");

  wsRef.send(
    JSON.stringify({
      type: "items",
      machine_id: MID,
      session_id: SID,
      from_seq: baseItems.length + 3,
      to_seq: baseItems.length + 4,
      items: [
        { id: "u-idle-2#0", seq: baseItems.length + 3, ts: "2026-11-27T02:01:00Z", role: "user", kind: "text", text: "Background report arrived while reading history" },
        {
          id: "a-idle-2#0",
          seq: baseItems.length + 4,
          ts: "2026-11-27T02:01:05Z",
          role: "assistant",
          kind: "text",
          text: "Summary card body\n\n" + Array(6).fill("More lines inserted at the bottom without streaming.").join("\n\n"),
        },
      ],
    }),
  );
  await page.waitForTimeout(400);
  const sMidAfterMsg = await snapshot();
  console.log("5. Middle after idle message:", JSON.stringify(sMidAfterMsg));
  assert.equal(sMidAfterMsg.scrollTop, sMid.scrollTop, "scrollTop must stay identical on idle message in middle");
  assert.deepEqual(sMidAfterMsg.firstVisible, sMid.firstVisible, "Visible top line must stay identical on idle message in middle");
  assert.equal(sMidAfterMsg.hasNew, "true");

  // Below-viewport +500 px height growth while unpinned.
  await page.evaluate((sel) => {
    const content = document.querySelector(`${sel} [data-chat-content]`);
    const grow = document.createElement("div");
    grow.style.height = "500px";
    grow.textContent = "Simulated loaded image / tall table";
    content.appendChild(grow);
  }, CHAT);
  await page.waitForTimeout(300);
  const sMidAfterGrow = await snapshot();
  console.log("6. Middle after +500px below growth:", JSON.stringify(sMidAfterGrow));
  assert.equal(sMidAfterGrow.scrollTop, sMid.scrollTop, "scrollTop must stay identical on below-viewport growth");
  assert.deepEqual(sMidAfterGrow.firstVisible, sMid.firstVisible, "Visible top line must stay identical on below-viewport growth");

  // Case B1b: Explicit above-viewport (+300 px) growth while unpinned in middle -> visible top line must stay anchored!
  if (!forceAnchorNone) {
    const sBeforeAbove = await snapshot();
    await page.evaluate((sel) => {
      const content = document.querySelector(`${sel} [data-chat-content]`);
      const above = document.createElement("div");
      above.style.height = "300px";
      above.textContent = "Simulated above-viewport image expansion";
      content.insertBefore(above, content.firstElementChild);
    }, CHAT);
    await page.waitForTimeout(300);
    const sAfterAbove = await snapshot();
    console.log("6a. Middle after +300px above-viewport growth:", JSON.stringify(sAfterAbove));
    assert.equal(sAfterAbove.firstVisible?.id, sBeforeAbove.firstVisible?.id, "Visible top line ID must stay unchanged on above-viewport growth");
    assert.ok(
      Math.abs((sAfterAbove.firstVisible?.topOffset ?? 0) - (sBeforeAbove.firstVisible?.topOffset ?? 0)) <= 2,
      `Visible top line drifted by ${(sAfterAbove.firstVisible?.topOffset ?? 0) - (sBeforeAbove.firstVisible?.topOffset ?? 0)} px on above-viewport growth`,
    );
    assert.ok(sAfterAbove.pillText !== null, "Must stay unpinned on above-viewport growth");
  }

  // Case B2 (NON-TAUTOLOGICAL visual jump check): Step upward by discrete 120 px wheel increments across .seg-cv segments.
  // Before each wheel(0, -120), record a mid-viewport element's actual viewport Y (yBefore); after settle, measure yAfter.
  // True screen-space movement MUST equal +120 px (tolerance +/- 8 px), independent of dTop or dH!
  const WHEEL_STEP = 120;
  const visualJumps = [];
  let nonZeroDHCount = 0;
  let maxAbsVisualError = 0;
  let maxAbsDH = 0;
  let stepsRun = 0;

  for (let step = 0; step < 90; step++) {
    const before = await page.evaluate((sel) => {
      const sc = document.querySelector(sel);
      if (sc.scrollTop <= 2) return { done: true };
      const box = sc.getBoundingClientRect();
      const mid = box.top + box.height * 0.5;
      let refId = null;
      let yBefore = 0;
      for (const line of sc.querySelectorAll("[data-line]")) {
        const el = line.firstElementChild instanceof HTMLElement ? line.firstElementChild : line;
        const r = el.getBoundingClientRect();
        if (r.height > 0 && r.bottom > mid && r.top < box.bottom) {
          refId = line.getAttribute("data-line");
          yBefore = r.top - box.top;
          break;
        }
      }
      return { done: false, refId, yBefore, topBefore: sc.scrollTop, hBefore: sc.scrollHeight };
    }, CHAT);
    if (before.done || !before.refId) break;

    await page.mouse.wheel(0, -WHEEL_STEP);
    await page.waitForTimeout(48);

    const after = await page.evaluate(
      ({ sel, refId }) => {
        const sc = document.querySelector(sel);
        const box = sc.getBoundingClientRect();
        const line = sc.querySelector(`[data-line="${CSS.escape(refId)}"]`);
        const el = line?.firstElementChild instanceof HTMLElement ? line.firstElementChild : line;
        const yAfter = el ? el.getBoundingClientRect().top - box.top : null;
        return { yAfter, topAfter: sc.scrollTop, hAfter: sc.scrollHeight };
      },
      { sel: CHAT, refId: before.refId },
    );

    stepsRun++;
    const dH = Math.round(after.hAfter - before.hBefore);
    if (Math.abs(dH) >= 3) nonZeroDHCount++;
    if (Math.abs(dH) > maxAbsDH) maxAbsDH = Math.abs(dH);

    // Only check unclamped steps (not hitting scrollTop = 0 ceiling).
    if (after.yAfter !== null && after.topAfter > 2 && before.topBefore >= WHEEL_STEP + 2) {
      const actualDy = Math.round(after.yAfter - before.yBefore);
      const visualError = actualDy - WHEEL_STEP;
      if (Math.abs(visualError) > maxAbsVisualError) maxAbsVisualError = Math.abs(visualError);
      if (Math.abs(visualError) > 8) {
        visualJumps.push({
          step,
          refId: before.refId,
          topBefore: Math.round(before.topBefore),
          topAfter: Math.round(after.topAfter),
          dH,
          actualDy,
          expectedDy: WHEEL_STEP,
          visualError,
        });
      }
    }
  }

  console.log(
    "6b. Continuous upward scroll (real screen-position check):",
    JSON.stringify({ forceAnchorNone, stepsRun, nonZeroDHCount, maxAbsDH, jumpCount: visualJumps.length, maxAbsVisualError, sampleJumps: visualJumps.slice(0, 5) }),
  );
  assert.ok(nonZeroDHCount > 0, "Expected at least one .seg-cv height realization (dH !== 0) during upward scroll");
  assert.equal(visualJumps.length, 0, `Expected 0 visual jumps (> 8 px) during continuous upward scroll, got ${JSON.stringify(visualJumps.slice(0, 5))}`);

  // Case C: Click "New messages" pill -> jumps to bottom, hides pill, resumes auto-follow.
  await page.locator("[data-jump-pill]").click();
  await page.waitForFunction(
    (sel) => {
      const sc = document.querySelector(sel);
      return sc.scrollHeight - sc.scrollTop - sc.clientHeight <= 2 && !document.querySelector("[data-jump-pill]");
    },
    CHAT,
    { timeout: 5000 },
  );
  wsRef.send(
    JSON.stringify({
      type: "items",
      machine_id: MID,
      session_id: SID,
      from_seq: baseItems.length + 5,
      to_seq: baseItems.length + 5,
      items: [{ id: "a-pinned#0", seq: baseItems.length + 5, ts: "2026-11-27T02:02:00Z", role: "assistant", kind: "text", text: "Pinned follow-up\n\nLine 2\n\nLine 3" }],
    }),
  );
  await page.waitForTimeout(300);
  const sFollowed = await snapshot();
  console.log("7. After re-pin and new message:", JSON.stringify(sFollowed));
  assert.ok(sFollowed.gap <= 2, `Expected auto-follow gap <= 2, got ${sFollowed.gap}`);
  assert.equal(sFollowed.pillText, null);
  assert.equal(pageErrors.length, 0, `Unexpected page errors: ${pageErrors.join("; ")}`);

  console.log("E2E_SCROLL_REGRESSION_PASS");
} finally {
  await browser.close();
}
