// Run after npm run build. Synthetic HTTP + WebSocket only, in an isolated Chrome profile.
import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { chromium } from "playwright-core";
import { preview } from "vite";

const out = process.env.SHOTS;
if (out) mkdirSync(out, { recursive: true });
const baseline = !!process.env.BASELINE;
const browser = await chromium.launch({ channel: "chrome", args: ["--disable-background-networking"] });
const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } });
try {
  for (const width of [390, 1096]) {
    const ctx = await browser.newContext({ viewport: { width, height: 900 }, locale: "zh-CN", serviceWorkers: "block" });
    const time = Date.now();
    const iso = (s) => new Date(time - s * 1000).toISOString();
    const key = { machine_id: "demo", session_id: "chat" };
    const main = { ...key, title: "Persona", assistant: true, agent: "agy", launcher: "agy-ultra", status: "working", state: "working", updated_at: iso(0), state_since: iso(12), capabilities: { read: true, approve: true, send: true, interrupt: true } };
    const data = {
      "/machines": { machines: [{ id: "demo", name: "Demo", online: true }] },
      "/sessions": { sessions: [main] }, "/interactions": { interactions: [] },
      "/assistant": { machine_id: "demo", main: "chat", conversations: [main] },
      "/assistant/conversations/chat/feed": { items: [] }, "/todos": { todos: [] },
    };
    const items = [{ id: "1#0", seq: 1, role: "user", kind: "text", ts: iso(12), text: "帮我梳理一下今天的项目进度。" }];
    await ctx.addInitScript(() => {
      localStorage.setItem("persona.token", "synthetic-e2e");
      localStorage.setItem("persona.language", "zh-Hans");
    });
    let socket, offline = false;
    const errors = [];
    await ctx.routeWebSocket("**/*", (ws) => {
      if (offline) return;
      socket = ws;
      ws.send(JSON.stringify({ type: "hello", server_version: "e2e", hub_name: "Demo", features: [] }));
    });
    await ctx.route("**/*", (route) => {
      const url = new URL(route.request().url());
      if (url.hostname !== "127.0.0.1") return route.abort();
      if (!url.pathname.startsWith("/api/")) return route.continue();
      const path = url.pathname.replace("/api/v1", "");
      return route.fulfill({ json: path.endsWith("/items") ? { items, history: "h", to_seq: items.at(-1).seq } : data[path] ?? {} });
    });
    const page = await ctx.newPage();
    page.on("pageerror", (e) => errors.push(e.message));
    await page.goto(server.resolvedUrls.local[0]);
    const chat = page.locator("[data-chat-scroll]");
    const row = chat.locator('[data-work-group="live"]').first();
    await row.waitFor({ timeout: 12000 });
    const wait = (ms = 250) => page.waitForTimeout(ms);
    await wait(500);
    const snap = async (i) => {
      await wait(450);
      if (out) await page.screenshot({ path: out + "/" + width + "-" + i + ".png" });
      if (!baseline) assert.equal(await row.locator("[data-phase]").getAttribute("data-phase"), i);
    };
    const send = (type, body) => socket.send(JSON.stringify({ type, ...key, ...body }));
    const session = (patch) => send("session", { session: Object.assign(main, patch) });
    const append = (...steps) => {
      const from_seq = items.at(-1).seq;
      const batch = steps.map((step, i) => ({ id: (from_seq+i+1)+"#0", seq: from_seq+i+1, ...step }));
      items.push(...batch);
      send("items", { items: batch, from_seq, to_seq: items.at(-1).seq, history: "h" });
    };
    const probe = async (reading = false) => row.evaluate((el, reading) => {
      const chat = el.closest("[data-chat-scroll]");
      const frame = window.sample = { frames: 0, blank: 0, remount: 0, dx: 0, overflow: 0, anchorY: 0, scrollDrift: 0, resize: 0 };
      const { x, y: initialY } = el.getBoundingClientRect();
      const pinned = !reading && chat.scrollHeight > chat.clientHeight;
      frame.pinnedGap = frame.headerY = 0;
      const parent = el.closest("[data-segment]");
      const button = el.querySelector("button");
      const dock = document.querySelector("[data-chat-dock]");
      const anchor = reading && Array.from(chat.querySelectorAll("[data-line] > [data-segment]")).find(n => {
        const r = n.getBoundingClientRect();
        return r.height > 0 && r.top > chat.getBoundingClientRect().top && r.top < chat.getBoundingClientRect().bottom;
      });
      if (reading && !anchor) throw Error("no visible reading anchor");
      const y = anchor && anchor.getBoundingClientRect().y;
      const top = chat.scrollTop;
      const w = chat.clientWidth;
      const left = dock.getBoundingClientRect().x;
      function tick() {
        frame.frames++;
        const cur = document.querySelector('[data-chat-scroll] [data-work-group="live"]');
        if (cur !== el || !chat.isConnected || !parent.isConnected || !button.isConnected || !dock.isConnected || (reading && !anchor.isConnected)) frame.remount++;
        if (!cur || [chat, parent, cur, cur.querySelector("button"), dock].some(n => !n.getClientRects().length || getComputedStyle(n).opacity === "0" || getComputedStyle(n).visibility === "hidden")) frame.blank++;
        if (cur) frame.dx = Math.max(frame.dx, Math.abs(cur.getBoundingClientRect().x - x), Math.abs(dock.getBoundingClientRect().x - left));
        if (pinned) frame.pinnedGap = Math.max(frame.pinnedGap, chat.scrollHeight - chat.clientHeight - chat.scrollTop);
        if (!pinned && !reading && cur) frame.headerY = Math.max(frame.headerY, Math.abs(cur.getBoundingClientRect().y - initialY));
        frame.resize = Math.max(frame.resize, Math.abs(chat.clientWidth - w));
        if (reading) {
          frame.anchorY = Math.max(frame.anchorY, Math.abs(anchor.getBoundingClientRect().y - y));
          frame.scrollDrift = Math.max(frame.scrollDrift, Math.abs(chat.scrollTop - top));
        }
        if (chat.scrollWidth > chat.clientWidth + 1 || document.documentElement.scrollWidth > innerWidth + 1) frame.overflow++;
        window.raf = requestAnimationFrame(tick);
      }
      tick();
    }, reading);
    const stop = async (mode) => {
      const sample = await page.evaluate(() => { cancelAnimationFrame(window.raf); return window.sample; });
      console.log(JSON.stringify({ chrome: browser.version(), width, mode, sample, errors }));
      if (!baseline) {
        assert.ok(sample.frames > 30 && !sample.blank && !sample.remount && !sample.overflow && sample.dx <= 1 && sample.resize <= 1);
        assert.ok(sample.pinnedGap <= 1 && sample.headerY <= 1);
        assert.equal(sample.anchorY, 0);
        assert.equal(sample.scrollDrift, 0);
        assert.deepEqual(errors, []);
      }
    };
    await probe();
    await snap("thinking");
    if (!baseline) {
      assert.equal(await row.locator(".live-collapse").evaluate(el => getComputedStyle(el).transitionDuration.split(", ")[0]), "0.18s");
      const clock = row.locator(".live-time");
      const seconds = parseInt(await clock.textContent());
      await wait(1100);
      assert.ok(parseInt(await clock.textContent()) > seconds);
    }
    const ix = { ...key, kind: "permission", id: "approve", created_at: iso(8), always_honored: false, tool_input: { channel: "项目群" }, tool_name: "larkx_send", tool_title: "发送飞书群消息" };
    send("interaction", { interaction: ix });
    session({ state: "needs_you" });
    await wait();
    if (!baseline) assert.match(await row.innerText(), /等待你确认/);
    send("interaction", { interaction: { ...ix, approval_target: "phone", approval_can_cancel: true } });
    await snap("approval");
    if (!baseline) assert.match(await row.innerText(), /如需改文案请在手机点取消/);
    send("interaction_resolved", { id: ix.id });
    await wait(120);
    if (!baseline) assert.doesNotMatch(await row.innerText(), /确认/);
    session({ state: "working" });
    await wait();
    send("live", { live: { retrying: true } });
    await wait();
    if (!baseline) assert.equal(await row.locator(".live-copy").textContent(), "正在自动重试");
    send("live", { live: { retrying: true, retry_error: "network", retry_attempt: 2 } });
    await snap("retry");
    if (!baseline) {
      assert.match(await row.innerText(), /第 2 次重试/);
      await page.emulateMedia({ colorScheme: "dark" });
      await wait();
      if (out) await page.screenshot({ path: out + "/" + width + "-dark.png" });
      await page.emulateMedia({ colorScheme: "light" });
    }
    send("live", { live: null });

    const queued = ["再列一下还没解决的问题。", "最后整理成一份周报。"];
    session({ queued });
    await wait(550);
    if (out) await page.screenshot({ path: out + "/" + width + "-queue.png" });
    if (!baseline) {
      assert.deepEqual(await chat.locator("[data-queued-ahead]").allTextContents(), ["排队中 · 前方还有 1 条", "排队中 · 前方还有 2 条"]);
      assert.match(await page.locator("[data-queue-summary]").innerText(), /当前处理第 1 条，另有 2 条排队/);
    }
    session({ queued: [queued[1]] });
    await wait();
    session({ queued: [] });
    await wait();
    const tool = (id, age, name) => ({ role: "assistant", kind: "tool_use", tool_use_id: id, tool_name: name, ts: iso(age) });
    const result = (id, age) => ({ role: "user", kind: "tool_result", tool_use_id: id, text: "ok", ts: iso(age) });
    append(tool("a", 12, "读取发布清单"), result("a", 9), tool("b", 9, "搜索相关提交"), result("b", 6), tool("c", 6, "比对变更文件"), result("c", 2), tool("d", 2, "核对发布清单"));
    await wait(400);
    await row.locator("button").first().click({ timeout: 3000 });
    await snap("tool");
    if (!baseline) {
      assert.equal(await row.locator("[data-step-status=done]").count(), 3);
      assert.equal(await row.locator("[data-step-status=running]").count(), 1);
    }
    await row.locator("button").first().click();
    await wait();
    append({ ...result("d", 0), is_error: true });
    await wait();
    await row.locator("button").first().click();
    await wait(350);
    if (!baseline) {
      assert.equal(await row.locator("[data-step-status=failed]").count(), 1);
      assert.equal(await row.locator("[data-step-status=done] .live-time").first().textContent(), "3s");
    }
    await row.locator("button").first().click();
    await wait(300);
    send("live", { live: { retrying: true } });
    await wait();
    send("delta", { text: "正在整理" });
    await snap("reply");
    await stop("active");
    if (!baseline) {
      send("delta", { text: "" });
      append({ role: "assistant", kind: "text", ts: iso(0), text: "正在整理" });
      session({ state: "idle", status: "idle" });
      await wait(850);
      assert.match(await chat.innerText(), /已工作/);
      assert.equal(await chat.locator("[data-phase]").count(), 0);

      // An active turn below the viewport must never pull a reader away from an old answer.
      items.splice(0, items.length, ...Array.from({ length: 61 }, (_, i) => ({
        id: (i+1)+"#0", seq: i+1, role: i%2 ? "assistant" : "user", kind: "text",
        text: "消息 " + (i+1) + " 项目进度与后续安排。".repeat(i%2 ? 16 : 1), ts: iso(90-i),
      })));
      Object.assign(main, { state: "working", status: "working" });
      await page.reload();
      await row.locator("[data-phase]").waitFor();
      await wait(600);
      await probe();
      session({ queued });
      await wait(650);
      session({ queued: queued.slice(1) });
      await wait();
      session({ queued: [] });
      await wait();
      await stop("pinned");
      await chat.hover();
      await page.mouse.wheel(0, -1500);
      await wait(550);
      assert.ok(await chat.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop > 500));
      await probe(true);
      send("live", { live: { retrying: true } });
      await wait();
      session({ queued: ["相同消息", "相同消息", "转发"], queued_relayed: 1 });
      await wait(500);
      assert.equal(await chat.locator("[data-queued-ahead]").count(), 2);
      send("live", { live: null });
      append(tool("e", 5, "读取清单"));
      await wait();
      await row.locator(".live-bar").evaluate(el => el.click());
      await wait(400);
      assert.equal(await row.locator("[data-step-status=running]").count(), 1);
      await row.locator(".live-bar").evaluate(el => el.click());
      session({ queued: [], queued_relayed: 0 });
      await wait(400);
      await stop("reading");
      assert.deepEqual(errors, []);
      await page.emulateMedia({ reducedMotion: "reduce" });
      assert.equal(await row.locator(".live-bar .live-dot").evaluate(el => getComputedStyle(el).animationName), "none");
      offline = true;
      await socket.close();
      await row.locator('[data-phase="offline"]').waitFor({ timeout: 6000 });
      const frozen = await row.locator(".live-bar .live-time").textContent();
      await wait(1200);
      assert.equal(await row.locator(".live-bar .live-time").textContent(), frozen);
      assert.deepEqual(errors, []);
      console.log(width, "clock, resolved, retry recovery, failure, completion, relay, reduced motion and offline freeze passed");
    }
    await ctx.close();
  }
} finally {
  await browser.close();
  await server.close();
}
