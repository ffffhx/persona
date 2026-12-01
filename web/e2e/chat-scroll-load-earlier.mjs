// Headless Chrome E2E regression test for scroll position preservation when prepending earlier history (loadEarlier).
// Verifies that Chrome's native CSS overflow-anchor is NOT double-compensated (which previously jumped scrollTop by ~2x
// the prepended height), and that both mid-scroll (scrollTop > 0, overflow-anchor active) and scrollTop === 0 (where
// Chrome suppresses overflow-anchor) keep the first visible row pinned within <= 2 px and ΔscrollTop ≈ ΔscrollHeight.
// Runs against a built web/dist served by an SPA server (e.g. spa-server.py) on loopback.
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { chromium } from "../node_modules/playwright-core/index.mjs";

const address = process.argv[2] || "http://127.0.0.1:41743/";
const base = new URL(address);
const MID = "demo";
const SID = "main-chat";
const CHAT = "[data-chat-scroll]";

const chrome = [
  process.env.CHROME_BIN,
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium",
  "/usr/bin/chromium-browser",
].filter(Boolean).find((p) => existsSync(p));

const mk = (from, to) => Array.from({ length: to - from + 1 }, (_, k) => {
  const i = from + k;
  return [
    { id: `u-${i}#0`, seq: i * 2 + 1, ts: `2026-11-30T0${Math.floor(i / 20)}:${String(i % 60).padStart(2, "0")}:00Z`, role: "user", kind: "text", text: `第 ${i + 1} 轮提问` },
    {
      id: `a-${i}#0`,
      seq: i * 2 + 2,
      ts: `2026-11-30T0${Math.floor(i / 20)}:${String(i % 60).padStart(2, "0")}:10Z`,
      role: "assistant",
      kind: "text",
      text: `**第 ${i + 1} 轮回复**\n\n` + Array(4).fill("正文内容，用来把对话撑高。").join("\n\n"),
    },
  ];
}).flat();

// Three pages: page1 (20..39), older1 (10..19), older2 (0..9) so we verify both mid-scroll and scrollTop===0 prepends.
const page1 = mk(20, 39);
const older1 = mk(10, 19);
const older2 = mk(0, 9);

const session = { machine_id: MID, session_id: SID, title: "Assistant", agent: "assistant", assistant: true, status: "idle", state: "idle", updated_at: page1.at(-1).ts, capabilities: { read: true, send: true } };
const machine = { id: MID, name: "Demo Host", online: true };

const browser = await chromium.launch({ headless: true, ...(chrome ? { executablePath: chrome } : {}), args: ["--no-sandbox"] });

const snap = (page) => page.evaluate((sel) => {
  const sc = document.querySelector(sel);
  const vt = sc.getBoundingClientRect().top;
  let fv = null;
  for (const el of sc.querySelectorAll("[data-line]")) {
    const t = el.firstElementChild instanceof HTMLElement ? el.firstElementChild : el;
    const r = t.getBoundingClientRect();
    if (r.height > 0 && r.bottom > vt + 1) {
      fv = { id: el.getAttribute("data-line"), top: r.top - vt };
      break;
    }
  }
  return {
    scrollTop: sc.scrollTop,
    scrollHeight: sc.scrollHeight,
    gap: Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight),
    fv,
    lines: sc.querySelectorAll("[data-line]").length,
  };
}, CHAT);

// Release each response only after measuring the viewport reached by real wheel input.
const firstPage = Promise.withResolvers();
const secondPage = Promise.withResolvers();
let earlierCalls = 0;
try {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 820 }, locale: "zh-CN", serviceWorkers: "block" });
  await ctx.addInitScript(() => {
    localStorage.setItem("persona.token", "synthetic-e2e-token");
    localStorage.setItem("persona.language", "zh");
  });
  await ctx.route("**/*", async (r) => {
    const u = new URL(r.request().url());
    if (!u.pathname.startsWith("/api/")) return r.continue();
    if (r.request().method() !== "GET") return r.fulfill({ json: { ok: true } });
    const p = u.pathname.replace(/^\/api\/v1/, "");
    if (p.startsWith(`/sessions/${MID}/${SID}/items`)) {
      const before = Number(u.searchParams.get("before_seq") || "0");
      if (before) {
        earlierCalls++;
        if (before === page1[0].seq) {
          await firstPage.promise;
          return r.fulfill({ json: { items: older1, has_more: true, more_after: false, history: "h1", from_seq: older1[0].seq, to_seq: older1.at(-1).seq } });
        }
        assert.equal(before, older1[0].seq);
        await secondPage.promise;
        return r.fulfill({ json: { items: older2, has_more: false, more_after: false, history: "h1", from_seq: older2[0].seq, to_seq: older2.at(-1).seq } });
      }
      return r.fulfill({ json: { items: page1, has_more: true, more_after: false, history: "h1", from_seq: page1[0].seq, to_seq: page1.at(-1).seq } });
    }
    const d = {
      "/health": { version: "e2e" },
      "/machines": { machines: [machine] },
      "/sessions": { sessions: [session], total: 1, has_more: false },
      [`/sessions/${MID}/${SID}/info`]: session,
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
    return r.fulfill({ json: d[p] ?? {} });
  });
  await ctx.routeWebSocket(/\/api\/v1\/ws/, (s) => {
    s.send(JSON.stringify({ type: "hello", server_version: "e2e", features: [], protocol: 1, hub_name: "E2E Hub" }));
    s.send(JSON.stringify({ type: "machines", machines: [machine] }));
    s.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [session] }));
    s.onMessage((m) => {
      const e = JSON.parse(String(m));
      if (e.type === "app_ping") s.send(JSON.stringify({ type: "pong", id: e.id }));
    });
  });

  const page = await ctx.newPage();
  const errs = [];
  page.on("pageerror", (e) => errs.push(e.message));
  await page.goto(new URL(`/s/${MID}/${SID}`, base).href);
  await page.waitForFunction((sel) => {
    const sc = document.querySelector(sel);
    return sc && sc.querySelectorAll("[data-user-bubble]").length >= 18;
  }, CHAT, { timeout: 25000 });
  await page.waitForTimeout(800);

  await page.mouse.move(640, 400);

  // 1) Wheel up near top (scrollTop in (0, 300), triggering older1 while Chrome overflow-anchor is active).
  let prev = await snap(page);
  for (let i = 0; i < 45; i++) {
    await page.mouse.wheel(0, -150);
    await page.waitForTimeout(60);
    const cur = await snap(page);
    if (cur.scrollTop < 300 && cur.scrollTop > 0) {
      prev = cur;
      break;
    }
    prev = cur;
  }
  assert(prev.scrollTop > 0 && prev.scrollTop < 300 && prev.fv, "expected an anchor inside the pagination threshold");
  assert.equal(prev.lines, 20);
  firstPage.resolve();
  await page.waitForFunction((sel) => document.querySelector(sel)?.querySelectorAll("[data-line]").length >= 30, CHAT, { timeout: 10000 });
  await page.waitForTimeout(500);
  const after1 = await snap(page);
  const dTop1 = after1.scrollTop - prev.scrollTop;
  const dH1 = after1.scrollHeight - prev.scrollHeight;
  assert(after1.fv);
  const fvDrift1 = Math.abs(after1.fv.top - prev.fv.top);
  console.log("1. Prepend (mid-scroll):", JSON.stringify({ prev, after1, dTop1, dH1, fvDrift1 }));
  assert.equal(after1.fv?.id, prev.fv?.id, `first visible row changed: ${prev.fv?.id} -> ${after1.fv?.id}`);
  assert(fvDrift1 <= 2, `first visible row drifted by ${fvDrift1} px (> 2 px)`);
  assert(Math.abs(dTop1 - dH1) <= 2, `scrollTop delta (${dTop1}) != scrollHeight delta (${dH1})`);

  const rowTop = (id) => page.evaluate(({ sel, lineId }) => {
    const sc = document.querySelector(sel);
    const el = sc?.querySelector(`[data-line="${CSS.escape(lineId)}"]`);
    const t = el?.firstElementChild instanceof HTMLElement ? el.firstElementChild : el;
    if (!sc || !t) return null;
    return t.getBoundingClientRect().top - sc.getBoundingClientRect().top;
  }, { sel: CHAT, lineId: id });

  // 2) Wheel all the way to scrollTop === 0 (where Chrome suppresses native overflow-anchor), triggering older2.
  let prev2 = await snap(page);
  for (let i = 0; i < 45; i++) {
    await page.mouse.wheel(0, -180);
    await page.waitForTimeout(40);
    const cur = await snap(page);
    prev2 = cur;
    if (cur.scrollTop === 0) break;
  }
  assert.equal(prev2.scrollTop, 0);
  assert.equal(prev2.lines, 30);
  secondPage.resolve();
  assert(prev2.fv?.id, "expected a visible anchor row at scrollTop=0");
  await page.waitForFunction((sel) => document.querySelector(sel)?.querySelectorAll("[data-line]").length >= 40, CHAT, { timeout: 10000 });
  await page.waitForTimeout(500);
  const after2 = await snap(page);
  const anchorTopAfter2 = await rowTop(prev2.fv.id);
  const dTop2 = after2.scrollTop - prev2.scrollTop;
  const dH2 = after2.scrollHeight - prev2.scrollHeight;
  const fvDrift2 = Math.abs((anchorTopAfter2 ?? Infinity) - prev2.fv.top);
  console.log("2. Prepend (at scrollTop=0):", JSON.stringify({ prev2, after2, anchorId: prev2.fv.id, anchorTopAfter2, dTop2, dH2, fvDrift2 }));
  assert(fvDrift2 <= 2, `anchor row ${prev2.fv.id} drifted at top by ${fvDrift2} px (> 2 px)`);
  assert(Math.abs(dTop2 - dH2) <= 2, `scrollTop delta at top (${dTop2}) != scrollHeight delta (${dH2})`);

  assert.equal(earlierCalls, 2, `expected 2 loadEarlier fetches, got ${earlierCalls}`);
  assert.equal(errs.length, 0, `unexpected page errors: ${errs.join(" | ")}`);
  console.log("E2E_SCROLL_LOAD_EARLIER_PASS");
} finally {
  await browser.close();
}
