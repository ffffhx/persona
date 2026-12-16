// node e2e/agy-replay.mjs [dist] [chrome] [--scroll]. Production bundle, synthetic data, no network.
import { chromium } from "playwright-core";
import { resolve } from "node:path";
import assert from "node:assert/strict";

const root = resolve(process.argv[2] || "dist");
const scroll = process.argv.includes("--scroll");
const origin = "https://persona.invalid";
const ts = n => new Date(Date.UTC(2026, 10, 1) + n * 1000).toISOString();
const items = [];
for (let i = 0; i < 1600; i++) {
  const add = (role, kind, text, rest) => {
    const seq = items.length + 1;
    items.push({ id: "p" + seq, seq, role, kind, text, ts: ts(seq), ...rest });
  };
  add("user", "text", "Review " + i, { client_msg_id: "u" + i });
  for (let k = 0; k < 2; k++) {
    const call = "use" + items.length;
    add("assistant", "tool_use", "", { tool_name: "Bash", tool_input: { command: "git status" }, tool_use_id: call });
    add("user", "tool_result", "test workflow output clean\n".repeat(87), { tool_use_id: call });
  }
  add("assistant", "text", "Draft summary " + i);
  add("assistant", "text", "Result " + i + "\n\n| step | result |\n|---|---|\n| build | ok |\n| tests | passed |\n\n> > > > quoted from the thread");
}
const session = { machine_id: "demo", session_id: "demo-main", title: "Persona", cwd: "/tmp/example", assistant: true,
  started_by_persona: true, state: "working", status: "working", updated_at: ts(items.length), state_since: ts(items.length), capabilities: { send: true, read: true } };
const browser = await chromium.launch({ executablePath: process.argv.slice(3).find(arg => arg !== "--scroll") || process.env.PERSONA_E2E_CHROMIUM, args: ["--no-proxy-server"] });
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block" });
  let socket;
  const errors = [];
  let sent = false;
  await context.addInitScript(() => {
    localStorage.setItem("persona.token", "synthetic-token");
    window.tasks = [];
    new PerformanceObserver(l => l.getEntries().forEach(e => window.tasks.push(e.duration))).observe({ type: "longtask" });
  });
  await context.route("**/*", route => {
    const u = new URL(route.request().url()), path = u.pathname;
    if (u.origin !== origin) return route.abort();
    if (path.startsWith("/launcher-funding/")) return route.fulfill({ json: {} });
    if (!path.startsWith("/api/v1/")) return route.fulfill({ path: root + (path === "/" ? "/index.html" : path) });
    const end = sent ? items.length : items.length - 7;
    const json = path.endsWith("/machines") ? { machines: [{ id: "demo", online: true, name: "Demo", os: "linux" }] }
      : path.endsWith("/sessions") ? { sessions: [session] }
      : path.endsWith("/assistant") ? { machine_id: "demo", main: session.session_id, conversations: [session], tasks: [], memory: [] }
      : path.endsWith("/demo-main") ? { session }
      : path.endsWith("/items") && !u.searchParams.has("before_seq") && !u.searchParams.has("after_seq")
        ? { items: items.slice(items.length - (scroll ? 321 : 51) * 7, end), history: "agy:demo", has_more: true, to_seq: end }
        : { items: [], has_more: false };
    return route.fulfill({ json });
  });
  await context.routeWebSocket("**/api/v1/ws*", ws => {
    socket = ws;
    ws.send(JSON.stringify({ type: "hello", server_version: "synthetic", hub_name: "Demo", features: [] }));
  });
  const page = await context.newPage();
  page.on("pageerror", e => errors.push(e.message));
  await page.goto(origin);
  if (scroll) {
    await page.waitForFunction(() => document.querySelectorAll("[data-segment]").length === 320);
    await page.waitForTimeout(1600);
    const result = await page.evaluate(async () => {
      const sc = document.querySelector("[data-chat-scroll]"), body = sc.querySelector("[data-chat-content]");
      const rect = sc.getBoundingClientRect();
      const rows = [...body.querySelectorAll("[data-segment]")];
      const m = { frames: 0, blank: 0, detached: 0, dx: 0, dh: 0, maxDrawn: 0, parked: 0, nodes: 0 };
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -1400, bubbles: true }));
      const frame = () => new Promise(resolve => requestAnimationFrame(() => {
        const b = sc.getBoundingClientRect();
        m.frames++;
        if (!sc.isConnected || !body.isConnected || rows.some(r => !r.isConnected)) m.detached++;
        if (!+getComputedStyle(sc).opacity || !+getComputedStyle(body).opacity || !b.height ||
            rows.some(row => {
              if (row.childElementCount) return false;
              const r = row.getBoundingClientRect();
              return r.bottom > b.top && r.top < b.bottom;
            })) m.blank++;
        m.maxDrawn = Math.max(m.maxDrawn, rows.filter(row => row.childElementCount).length);
        m.dx = Math.max(m.dx, Math.abs(b.left - rect.left), Math.abs(b.width - rect.width));
        m.dh = Math.max(m.dh, Math.abs(b.height - rect.height));
        resolve();
      }));
      for (const n of [120, 270, 35, 175, 304]) {
        const target = rows[n];
        sc.scrollTop += target.getBoundingClientRect().top - rect.top - 110;
        for (let i = 0; i < 14; i++) await frame();
        if (!target.textContent.includes("Review " + (1279 + n))) throw Error("Missing target " + n);
        for (let i = 0; i < 25; i++) {
          sc.scrollTop -= 105;
          await frame();
        }
      }
      for (let i = 0; i < 24; i++) await frame();
      m.parked = rows.filter(row => !row.childElementCount).length;
      m.nodes = document.getElementsByTagName("*").length;
      return m;
    });
    const cdp = await context.newCDPSession(page);
    await cdp.send("HeapProfiler.collectGarbage");
    const heapMiB = Math.round((await cdp.send("Runtime.getHeapUsage")).usedSize / (1024 * 1024));
    console.log(JSON.stringify({ ...result, heapMiB, errors }));
    assert.deepEqual(errors, []);
    assert.ok(!result.blank && !result.detached && result.dx <= 1 && result.dh <= 1);
    assert.ok(result.parked > 260 && result.maxDrawn < 90);
  } else {
    await page.waitForFunction(() => document.querySelectorAll("[data-segment]").length === 50);
    await page.waitForTimeout(800);
    await page.evaluate(() => {
      const sc = document.querySelector("[data-chat-scroll]");
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -1600, bubbles: true }));
      sc.scrollTop -= 1600;
    });
    await page.waitForTimeout(500);
    await page.evaluate(() => {
      const sc = document.querySelector("[data-chat-scroll]"), body = sc.querySelector("[data-chat-content]");
      const rect = sc.getBoundingClientRect();
      const anchor = [...body.querySelectorAll("[data-segment]")].find(e => e.getBoundingClientRect().top >= rect.top);
      const top = anchor.getBoundingClientRect().top;
      window.tasks.length = 0;
      const m = window.sample = { frames: 0, blank: 0, detached: 0, dx: 0, dh: 0, drift: 0, maxSegments: 0, maxGap: 0 };
      let last;
      requestAnimationFrame(function frame(t) {
        if (last) m.maxGap = Math.max(m.maxGap, Math.round(t - last));
        last = t;
        const b = sc.getBoundingClientRect();
        m.frames++;
        if (!sc.isConnected || !body.isConnected || !anchor.isConnected) m.detached++;
        if (!b.height || !body.clientHeight || !+getComputedStyle(sc).opacity || !+getComputedStyle(body).opacity) m.blank++;
        m.maxSegments = Math.max(m.maxSegments, body.querySelectorAll("[data-segment]").length);
        m.dx = Math.max(m.dx, Math.abs(b.left - rect.left), Math.abs(b.width - rect.width));
        m.dh = Math.max(m.dh, Math.abs(b.height - rect.height));
        m.drift = Math.max(m.drift, Math.abs(anchor.getBoundingClientRect().top - top));
        if (!m.done) requestAnimationFrame(frame);
      });
    });
    sent = true;
    const send = batch => socket.send(JSON.stringify({ type: "items", session_id: session.session_id, machine_id: "demo",
      from_seq: 0, to_seq: items.length, history: "agy:demo", items: batch }));
    send(items);
    await page.waitForFunction(() => document.querySelector("[data-chat-content]").textContent.includes("Review 1599"));
    await page.waitForTimeout(450);
    send(items.slice(-14));
    await page.waitForTimeout(950);
    const result = await page.evaluate(() => {
      window.sample.done = true;
      return { ...window.sample, segments: document.querySelectorAll("[data-segment]").length, longestTask: Math.max(0, ...window.tasks) };
    });
    console.log(JSON.stringify({ ...result, errors }));
    assert.deepEqual(errors, []);
    assert.equal(result.segments, 51);
    assert.ok(result.frames > 10 && result.maxSegments === 51 && !result.blank && !result.detached);
    assert.ok(result.dx <= 1 && result.dh <= 1 && result.drift <= 1);
    assert.ok(result.longestTask < 1000);
  }
} finally {
  await browser.close();
}
