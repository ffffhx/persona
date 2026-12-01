// Headless Chrome E2E regression test for preserving unpinned reading position across conversation switches
// (both same-tab URL reloads and SPA switches) while keeping fresh/re-pinned conversations pinned at bottom.
// Runs against a built web/dist served over loopback (e.g. `python3 -m http.server 41739 --bind 127.0.0.1 --directory web/dist`).
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { chromium } from "../node_modules/playwright-core/index.mjs";

const address = process.argv[2] || "http://127.0.0.1:41739/";
const base = new URL(address);
const MID = "demo";
const SID = "main-chat";
const SID2 = "other-chat";
const CHAT = "[data-chat-scroll]";

const chrome = [
  process.env.CHROME_BIN,
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium",
  "/usr/bin/chromium-browser",
].filter(Boolean).find((p) => existsSync(p));

const mk = (prefix, n) => Array.from({ length: n }, (_, i) => [
  { id: `${prefix}u-${i}#0`, seq: i * 2 + 1, ts: `2026-11-30T0${Math.floor(i / 10)}:${String(i % 60).padStart(2, "0")}:00Z`, role: "user", kind: "text", text: `${prefix} 第 ${i + 1} 轮提问` },
  {
    id: `${prefix}a-${i}#0`,
    seq: i * 2 + 2,
    ts: `2026-11-30T0${Math.floor(i / 10)}:${String(i % 60).padStart(2, "0")}:10Z`,
    role: "assistant",
    kind: "text",
    text: `**${prefix} 第 ${i + 1} 轮回复**\n\n` + Array(5).fill("这是一段用于把对话撑高的正文，确保内容明显超过一屏。").join("\n\n"),
  },
]).flat();

const items1 = mk("A", 28);
const items2 = mk("B", 12);
const s1 = { machine_id: MID, session_id: SID, title: "Assistant", agent: "assistant", assistant: true, status: "idle", state: "idle", updated_at: items1.at(-1).ts, capabilities: { read: true, send: true } };
const s2 = { machine_id: MID, session_id: SID2, title: "Other", agent: "assistant", assistant: true, status: "idle", state: "idle", updated_at: items2.at(-1).ts, capabilities: { read: true, send: true } };
const machine = { id: MID, name: "Demo Host", online: true };

const browser = await chromium.launch({ headless: true, ...(chrome ? { executablePath: chrome } : {}), args: ["--no-sandbox"] });

const snap = (page) => page.evaluate((sel) => {
  const sc = document.querySelector(sel);
  if (!sc) return null;
  const vt = sc.getBoundingClientRect().top;
  let fv = null;
  for (const el of sc.querySelectorAll("[data-line]")) {
    const t = el.firstElementChild instanceof HTMLElement ? el.firstElementChild : el;
    const r = t.getBoundingClientRect();
    if (r.height > 0 && r.bottom > vt + 1) {
      fv = { id: el.getAttribute("data-line"), top: Math.round(r.top - vt) };
      break;
    }
  }
  const pill = document.querySelector("[data-jump-pill]");
  return {
    scrollTop: Math.round(sc.scrollTop),
    gap: Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight),
    pill: pill ? pill.textContent?.trim() : null,
    fv,
  };
}, CHAT);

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
    const d = {
      "/health": { version: "e2e" },
      "/machines": { machines: [machine] },
      "/sessions": { sessions: [s1, s2], total: 2, has_more: false },
      [`/sessions/${MID}/${SID}/info`]: s1,
      [`/sessions/${MID}/${SID2}/info`]: s2,
      [`/sessions/${MID}/${SID}/items`]: { items: items1, has_more: false, more_after: false, history: "h1", from_seq: 1, to_seq: items1.length },
      [`/sessions/${MID}/${SID2}/items`]: { items: items2, has_more: false, more_after: false, history: "h2", from_seq: 1, to_seq: items2.length },
      "/assistant": { machine_id: MID, main: SID, conversations: [s1, s2] },
      [`/assistant/conversations/${SID}/feed`]: { items: [] },
      [`/assistant/conversations/${SID2}/feed`]: { items: [] },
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
    s.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [s1, s2] }));
    s.onMessage((m) => {
      const e = JSON.parse(String(m));
      if (e.type === "app_ping") s.send(JSON.stringify({ type: "pong", id: e.id }));
    });
  });

  const page = await ctx.newPage();
  await page.goto(new URL("/", base).href);
  await page.waitForFunction((sel) => {
    const sc = document.querySelector(sel);
    return sc && sc.querySelectorAll("[data-user-bubble]").length >= 28;
  }, CHAT, { timeout: 20000 });
  await page.waitForTimeout(500);

  // 1) Scroll up 400 px on main-chat.
  await page.mouse.move(640, 400);
  await page.mouse.wheel(0, -400);
  await page.waitForTimeout(500);
  const beforeSwitch = await snap(page);
  console.log("1. Scrolled up 400px:", JSON.stringify(beforeSwitch));
  assert(beforeSwitch && beforeSwitch.gap >= 350, `expected gap >= 350, got ${beforeSwitch?.gap}`);
  assert(beforeSwitch.pill !== null, "expected JumpPill visible after scrolling up");

  // 2) Switch to other-chat via SPA route (never visited -> must start pinned at bottom).
  await page.evaluate((path) => {
    history.pushState(null, "", path);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, `/persona/${SID2}`);
  await page.waitForFunction((sel) => {
    const sc = document.querySelector(sel);
    return sc && sc.querySelector('[data-line="seg:Bu-0#0"]');
  }, CHAT, { timeout: 15000 });
  await page.waitForTimeout(500);
  const onOther = await snap(page);
  console.log("2. On other-chat (fresh):", JSON.stringify(onOther));
  assert(onOther && onOther.gap <= 5, `fresh conversation should start pinned (gap <= 5), got ${onOther?.gap}`);
  assert.equal(onOther.pill, null, "fresh conversation should not show JumpPill");

  // 3) Switch back to main-chat via SPA -> reading position must be restored within ±50 px.
  await page.evaluate(() => {
    history.pushState(null, "", "/");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  await page.waitForFunction((sel) => {
    const sc = document.querySelector(sel);
    return sc && sc.querySelectorAll("[data-user-bubble]").length >= 28;
  }, CHAT, { timeout: 15000 });
  await page.waitForTimeout(800);
  const backSpa = await snap(page);
  console.log("3. Back on main-chat (SPA):", JSON.stringify(backSpa));
  assert(backSpa && backSpa.fv && String(backSpa.fv.id).includes("Au-"), "must be back on main-chat");
  assert(Math.abs(backSpa.gap - beforeSwitch.gap) <= 50, `SPA switch lost reading position: ${beforeSwitch.gap} -> ${backSpa.gap}`);
  assert(backSpa.pill !== null, "JumpPill should remain visible after returning to unpinned chat");

  // 4) Same-tab URL reload (matching repro-switch-drag.mjs) -> reading position must still be preserved within ±50 px.
  await page.goto(new URL(`/?mid=${MID}&sid=${SID}`, base).href);
  await page.waitForFunction((sel) => {
    const sc = document.querySelector(sel);
    return sc && sc.querySelectorAll("[data-user-bubble]").length >= 28;
  }, CHAT, { timeout: 15000 });
  await page.waitForTimeout(1000);
  const backReload = await snap(page);
  console.log("4. Back on main-chat (URL reload):", JSON.stringify(backReload));
  assert(backReload && backReload.fv && String(backReload.fv.id).includes("Au-"), "must be on main-chat after reload");
  assert(Math.abs(backReload.gap - beforeSwitch.gap) <= 50, `reload lost reading position: ${beforeSwitch.gap} -> ${backReload.gap}`);
  assert(backReload.pill !== null, "JumpPill should remain visible after reload");

  // 5) Click JumpPill -> returns to bottom and clears saved place so next switch returns pinned.
  await page.click("[data-jump-pill]");
  await page.waitForTimeout(600);
  const atBottom = await snap(page);
  console.log("5. After clicking JumpPill:", JSON.stringify(atBottom));
  assert(atBottom && atBottom.gap <= 5, `expected gap <= 5 after JumpPill, got ${atBottom?.gap}`);
  assert.equal(atBottom.pill, null, "JumpPill should hide after jumping to bottom");

  await page.evaluate((path) => {
    history.pushState(null, "", path);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, `/persona/${SID2}`);
  await page.waitForTimeout(500);
  await page.evaluate(() => {
    history.pushState(null, "", "/");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  await page.waitForFunction((sel) => {
    const sc = document.querySelector(sel);
    return sc && sc.querySelectorAll("[data-user-bubble]").length >= 28;
  }, CHAT, { timeout: 15000 });
  await page.waitForTimeout(500);
  const pinnedAgain = await snap(page);
  console.log("6. Back on main-chat after re-pinning:", JSON.stringify(pinnedAgain));
  assert(pinnedAgain && pinnedAgain.gap <= 5, `expected gap <= 5 after re-pin + switch, got ${pinnedAgain?.gap}`);
  assert.equal(pinnedAgain.pill, null, "JumpPill should stay hidden after re-pin + switch");

  console.log("E2E_SCROLL_SWITCH_PASS");
} finally {
  await browser.close();
}
