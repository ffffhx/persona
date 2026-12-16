// Run from web after npm run build. Only static assets reach the loopback server.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";
import { preview } from "vite";

const browser = await chromium.launch({ channel: "chrome" });
const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } });
try {
  const ctx = await browser.newContext({ locale: "zh-CN", serviceWorkers: "block" });
  const at = new Date().setHours(12, 0, 0, 0) - 86400000;
  const iso = (ms) => new Date(ms).toISOString();
  const day = 86400000;
  const turn = (seq, time) => [
    { id: `u${seq}#0`, seq, role: "user", kind: "text", ts: iso(time), text: `Question ${seq}` },
    { id: `a${seq}#0`, seq: seq + 1, role: "assistant", kind: "text", ts: iso(time + 1000), text: "Answer\n\n".repeat(5) },
  ];
  const latest = Array.from({ length: 9 }, (_, i) => turn(5 + i * 2, at + 60000 * i)).flat();
  const older = [...turn(1, at - day * 2), ...turn(3, at - 600000)];
  const main = { machine_id: "demo", session_id: "chat", title: "Persona", assistant: true, agent: "codex", status: "idle", state: "idle", updated_at: latest.at(-1).ts, capabilities: { send: true } };
  const worker = { machine_id: "demo", session_id: "worker", title: "Worker", status: "offline", state: "offline", updated_at: iso(at) };
  const todo = { id: "task", title: "Work", origin: "chat", created_at: iso(at), updated_at: iso(at), done_at: iso(at), agents: [{ ...worker, linked_at: iso(at) }] };
  const data = {
    "/machines": { machines: [{ id: "demo", name: "Demo", online: true }] },
    "/sessions": { sessions: [main, worker] },
    "/interactions": { interactions: [] },
    "/assistant": { machine_id: "demo", main: "chat", conversations: [main] },
    "/assistant/conversations/chat/feed": { items: [{ id: "handoff", kind: "task", conversation: "chat", at: iso(at + 5000), ref: "task" }] },
    "/todos": { todos: [todo] },
  };
  const prefix = "outbox-msg:demo/chat/";
  await ctx.addInitScript(({ prefix, entries }) => {
    localStorage.setItem("persona.token", "synthetic-e2e");
    localStorage.setItem("persona.language", "zh-Hans");
    for (const e of entries) localStorage.setItem(prefix + e.id, JSON.stringify({ images: 0, ...e }));
  }, { prefix, entries: [
    { id: "old", state: "failed", newId: true, text: "Old failure", at: at - day },
    { id: "receipt", state: "sending", text: "Delivered", at: at + 10000 },
    { id: "echo", text: "Question 7", at: at + 59900 },
    { id: "repeat", text: "Question 21", at: at + 480500 },
  ] });
  const release = Promise.withResolvers();
  const reads = [], posts = [], errors = [];
  await ctx.routeWebSocket("**/api/v1/ws**", (ws) => {
    ws.send(JSON.stringify({ type: "hello", server_version: "e2e", hub_name: "Demo", features: [] }));
  });
  await ctx.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.hostname !== "127.0.0.1") return route.abort();
    if (!url.pathname.startsWith("/api/")) return route.continue();
    const path = url.pathname.replace("/api/v1", "");
    if (path.endsWith("/messages")) posts.push(path);
    if (path.startsWith("/ops/")) {
      const id = path.slice(5);
      reads.push(id);
      return route.fulfill({ json: { id, kind: "message", target: { path: "/api/v1/sessions/demo/chat/messages" }, state: id === "receipt" ? "done" : "pending" } });
    }
    if (path.endsWith("/items")) {
      const before = url.searchParams.has("before_seq");
      if (before) await release.promise;
      const items = before ? older : latest;
      return route.fulfill({ json: { items, has_more: !before, history: "h", to_seq: items.at(-1).seq } });
    }
    return route.fulfill({ json: data[path] ?? {} });
  });
  const page = await ctx.newPage();
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(server.resolvedUrls.local[0]);
  const chat = page.locator("[data-chat-scroll]");
  await chat.locator("[data-handoff-card]").first().waitFor({ state: "attached" });
  await page.waitForTimeout(500);
  const initial = await chat.evaluate((el) => ({
    ids: [...el.querySelectorAll("[data-outbox]")].map((n) => n.dataset.outbox),
    card: el.querySelector("[data-handoff-card]").textContent,
    uncertain: !!el.querySelector('[data-outbox="repeat"] [data-in-doubt]'),
    alerts: el.querySelectorAll("[data-outbox] [role=alert]").length,
  }));
  await chat.evaluate((el) => {
    const x = el.getBoundingClientRect().x;
    const frame = window.sample = { frames: 0, misplaced: 0, blank: 0, remount: 0, dx: 0 };
    function tick() {
      frame.frames++;
      if (el.querySelector('[data-outbox="old"]') && !el.querySelector('[data-user-bubble][data-items~="u1#0"]')) frame.misplaced++;
      if (el !== document.querySelector("[data-chat-scroll]")) frame.remount++;
      if (!el.querySelector("[data-line]") || getComputedStyle(el).opacity === "0") frame.blank++;
      frame.dx = Math.max(frame.dx, Math.abs(el.getBoundingClientRect().x - x));
      window.raf = requestAnimationFrame(tick);
    }
    tick();
    el.scrollTop = 120;
  });
  await page.waitForTimeout(200);
  release.resolve();
  await chat.getByText("Question 1", { exact: true }).first().waitFor({ state: "attached" });
  await page.waitForTimeout(350);
  const result = await chat.evaluate((el, prefix) => {
    cancelAnimationFrame(window.raf);
    const text = el.textContent;
    const old = text.indexOf("Old failure");
    return { ...window.sample, order: ["Question 1", "Old failure", "Question 3", "Question 5"].map((t) => text.indexOf(t)),
      days: [...el.querySelectorAll(".text-center.text-label")].map((d) => [d.textContent, text.indexOf(d.textContent) < old]),
      cleared: ["receipt", "echo"].every((id) => !localStorage.getItem(prefix + id)) };
  }, prefix);
  console.log(JSON.stringify({ initial, reads, posts, errors, result }));
  assert.deepEqual(initial.ids, ["repeat"]);
  assert.ok(initial.uncertain && !initial.alerts && result.cleared);
  assert.ok(initial.card.includes("已完成") && !/新建|未运行/.test(initial.card));
  assert.equal(reads.filter((id) => id === "receipt").length, 1);
  assert.deepEqual([...posts, ...errors], []);
  assert.ok(result.order.every((n, i, arr) => n >= 0 && (!i || n > arr[i - 1])));
  assert.deepEqual(result.days.map(([, before]) => before), [true, true, false]);
  assert.ok(result.frames > 5 && !result.misplaced && !result.blank && !result.remount && result.dx <= 1);
} finally {
  await browser.close();
  await server.close();
}
