// Run against a freshly built dist served on loopback. Only static assets reach that server.
// node web/e2e/chat-scroll-chaos-gate.mjs http://127.0.0.1:4173
import assert from "node:assert/strict";
import { setTimeout as delay } from "node:timers/promises";
import { chromium } from "playwright-core";

const base = new URL(process.argv[2] ?? "http://127.0.0.1:4173");
assert.ok(["127.0.0.1", "localhost", "[::1]"].includes(base.hostname));
const main = "gate-main", other = "gate-other", mid = "demo";
const png = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAIAAAAECAIAAAArjXluAAAAEElEQVR4nGP4L6gERAzYKACM5AmRiSm7jwAAAABJRU5ErkJggg==", "base64");
const stable = "Previous answer stays on screen";
const oldTask = "Archived handoff from last week";
const history = "gate-history";
const card = { fallback: "Chart", sections: [{ items: [{ type: "html", key: "chart", height: 640, html: '<div style="height:640px">chart</div>' }] }] };
const photo = "\n\n<attached_images>\n/tmp/gate/photo.png\n</attached_images>";
const session = (id) => ({ session_id: id, machine_id: mid, title: id, state: "idle", status: "idle", assistant: true, agent: "agy", launcher: "agy-pro", started_by_persona: true, capabilities: { read: true, send: true, interrupt: true }, cwd: "/work", updated_at: new Date().toISOString() });

function item(seq, role, text, extra) {
  return { seq, id: `m${seq}#0`, ts: new Date(Date.now() - (200 - seq) * 10000).toISOString(), role, kind: "text", text, ...extra };
}
const tool = (seq) => item(seq, "assistant", "", { kind: "tool_use", tool_name: "Bash", tool_use_id: `call-${seq}`, tool_input: { command: "pwd" } });
const result = (seq) => item(seq, "user", "/work", { kind: "tool_result", tool_use_id: `call-${seq - 1}` });

async function fixture(context) {
  const sessions = [session(main), session(other)];
  const machine = { id: mid, name: "Gate", online: true, os: "linux" };
  const items = Array.from({ length: 16 }, (_, i) => {
    const seq = 10 + i * 4;
    return [item(seq, "user", `Question ${seq}`), tool(seq + 1), result(seq + 2), item(seq + 3, "assistant", `Answer ${seq}`)];
  }).flat();
  items.push(item(74, "user", "Draw chart"), item(75, "assistant", "```persona-view\n" + JSON.stringify(card) + "\n```"),
    item(76, "user", "Previous question" + photo), item(77, "assistant", stable));
  const older = Array.from({ length: 6 }, (_, i) => item(4 + i, i % 2 ? "assistant" : "user", `Earlier ${i}`));
  const sends = [], sockets = new Set();
  let activeHistory = history, hasMore = true, earlierCalls = 0, returning = false, restorePages = 0;
  const release = Promise.withResolvers();
  const push = (type, data) => { for (const ws of sockets) ws.send(JSON.stringify({ type, machine_id: mid, session_id: main, ...data })); };
  const publish = (...rows) => {
    items.push(...rows);
    push("items", { items: rows, history: activeHistory, from_seq: rows[0].seq - 1, to_seq: rows.at(-1).seq });
  };
  await context.addInitScript(() => {
    if (window.top !== window) return;
    localStorage.setItem("persona.token", "synthetic-gate-token");
    localStorage.setItem("persona.language", "zh-Hans");
  });
  await context.routeWebSocket("**/api/v1/ws**", (ws) => {
    sockets.add(ws);
    ws.send(JSON.stringify({ type: "hello", protocol: 1, server_version: "test", features: ["assistant_views", "assistant_html_bridge"] }));
    ws.onMessage((raw) => { if (String(raw).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" })); });
    ws.onClose(() => sockets.delete(ws));
  });
  const archived = new Date(Date.now() - 7 * 86400000).toISOString();
  await context.route("**/*", async (r) => {
    const url = new URL(r.request().url());
    if (url.origin !== base.origin) return r.abort();
    if (!url.pathname.startsWith("/api/")) return r.continue();
    const path = url.pathname.replace("/api/v1", "");
    if (/\/file\/(thumb|download)$/.test(path)) return r.fulfill({ contentType: "image/png", body: png });
    if (path.endsWith("/messages") && r.request().method() === "POST") {
      sends.push(r.request().postDataJSON());
      await delay(160);
      return r.fulfill({ json: { delivered: true } });
    }
    if (path.endsWith("/items")) {
      const previous = url.searchParams.get("before_seq");
      let rows = path.includes(other) ? [item(1, "user", "Other conversation")] : items;
      if (previous) {
        if (returning) restorePages++;
        if (hasMore && +previous === items[0].seq) {
          earlierCalls++;
          await release.promise;
          hasMore = false;
          items.unshift(...older);
        }
        rows = rows.filter((row) => row.seq < +previous);
      } else if (url.searchParams.has("after_seq")) {
        rows = rows.filter((row) => row.seq > Number(url.searchParams.get("after_seq")));
      } else if (returning && !path.includes(other)) {
        await delay(300);
        rows = items.slice(-8);
      } else if (activeHistory !== history) await delay(200);
      return r.fulfill({ json: { items: rows, history: activeHistory, has_more: !path.includes(other) && (hasMore || returning && !previous), more_after: false, from_seq: rows[0]?.seq, to_seq: rows.at(-1)?.seq } });
    }
    const feed = { id: "old-event", kind: "task", ref: "old", conversation: main, at: archived, body: { title: oldTask, wake: "created" } };
    const data = path === "/machines" ? { machines: [machine] }
      : path === "/sessions" ? { sessions }
      : path === "/assistant" ? { machine_id: mid, main, conversations: sessions, tasks: [], memory: [] }
      : path.endsWith("/feed") ? { items: [feed], plans: {}, task_cards: [] }
      : path === "/todos" ? { todos: [{ id: "old", title: oldTask, origin: main, created_at: archived, done_at: archived }] }
      : path === "/interactions" ? { interactions: [] }
      : path.startsWith("/sessions/") ? { session: sessions[path.includes(other) ? 1 : 0] } : {};
    return r.fulfill({ json: data });
  });
  return {
    sends, publish, push, release,
    reopen() { returning = true; },
    get restorePages() { return restorePages; },
    get earlierCalls() { return earlierCalls; },
    setHistory(h) { activeHistory = h; },
    next: () => items.at(-1).seq + 1,
  };
}

// Install once per context. Look up nodes afresh every frame, including across SPA routes.
// Keep the identity of the real iframe and reply line, not their React keys.
function startProbe({ stable, oldTask, otherPath }) {
  const p = window.probe = { frames: [], previous: stable, reply: "", anchor: null };
  const ids = new WeakMap();
  let seq = 0;
  function id(el) {
    if (!el) return null;
    if (!ids.has(el)) ids.set(el, ++seq);
    return ids.get(el);
  }
  function sample(t) {
    const sc = document.querySelector("[data-chat-scroll]");
    const shell = sc?.querySelector('[data-assistant-card="html"]');
    const lines = [...(sc?.querySelectorAll("[data-line]") ?? [])];
    const row = (txt) => txt && lines.find((el) => el.textContent.includes(txt));
    const anchor = p.anchor && sc?.querySelector(`[data-line="${CSS.escape(p.anchor)}"]`)?.firstElementChild;
    const photos = sc?.querySelectorAll("[data-user-bubble] img");
    const lastPhoto = photos?.length > 1 ? photos[photos.length - 1] : null;
    p.frames.push({ t, stage: p.stage, top: sc?.scrollTop, h: shell?.getBoundingClientRect().height,
      frame: id(shell?.querySelector("iframe")), edge: shell && shell.getBoundingClientRect().bottom - sc.getBoundingClientRect().top,
      previous: !!row(p.previous)?.firstElementChild?.getBoundingClientRect().height,
      reply: id(row(p.reply)), old: sc?.textContent.includes(oldTask), feedback: sc?.querySelector("[data-message-feedback]")?.dataset.messageFeedback,
      photoHeight: lastPhoto?.closest("button")?.offsetHeight, decoded: lastPhoto?.complete && lastPhoto.naturalHeight > 0,
      pending: !!sc?.querySelector("[data-user-bubble]:not([data-items])"),
      gap: sc && sc.scrollHeight - sc.clientHeight - sc.scrollTop, anchor: anchor?.getBoundingClientRect().top, other: location.pathname === otherPath || !!row("Other conversation") });
    requestAnimationFrame(sample);
  }
  requestAnimationFrame(sample);
}

async function run(browser, dpr) {
  const context = await browser.newContext({ viewport: { width: 1280, height: 840 }, deviceScaleFactor: dpr, serviceWorkers: "block" });
  try {
    const hub = await fixture(context);
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => { errors.push(e.message); console.error(e.message); });
    await page.goto(base.href);
    const shell = page.locator('[data-assistant-card="html"]');
    await shell.locator('[data-html-frame-height="640"]').waitFor({ state: "attached" });
    const baseline = await shell.evaluate((el) => el.getBoundingClientRect().height);
    assert.equal(await page.evaluate(() => devicePixelRatio), dpr);
    await page.waitForFunction(() => document.querySelector("[data-attached-photos] img")?.naturalHeight > 0);
    await page.evaluate(startProbe, { stable, oldTask, otherPath: `/persona/${other}` });
    // Calibrate the tail space while pinned, then vary only the card's painted edge.
    // No scrollTop injection. Each outside dwell exceeds the runtime's teardown debounce.
    await page.waitForTimeout(600);
    const pill = page.locator("[data-jump-pill]");
    if (await pill.isVisible()) await pill.click();
    await page.waitForFunction(() => {
      const sc = document.querySelector("[data-chat-scroll]");
      return sc.scrollHeight - sc.clientHeight - sc.scrollTop <= 1;
    });
    const pad = await shell.evaluate((el) => {
      const sc = el.closest("[data-chat-scroll]");
      return el.getBoundingClientRect().bottom - sc.getBoundingClientRect().top - 4;
    });
    await page.addStyleTag({ content: `[data-items~="m77#0"] { padding-bottom: ${pad}px }` });
    await page.waitForFunction(() => Math.abs(window.probe.frames.at(-1)?.edge - 4) <= 1);
    const boundary = await shell.evaluate((el) => el.getBoundingClientRect().bottom - el.closest("[data-chat-scroll]").getBoundingClientRect().top);
    const start = await page.evaluate(() => probe.frames.length);
    for (const offset of [-0.5, 0.5, -0.5, 0.5]) {
      await shell.evaluate((el, y) => { el.style.transform = `translateY(${y}px)`; }, offset - boundary);
      await page.waitForTimeout(1250);
    }
    const boundaryFrames = await page.evaluate((i) => probe.frames.slice(i), start);
    const boundaryIds = new Set(boundaryFrames.map((f) => f.frame).filter(Boolean));
    const heightDrift = Math.max(...boundaryFrames.map((f) => Math.abs(f.h - baseline)));
    console.log(JSON.stringify({ dpr, boundaryMounts: boundaryIds.size, heightDrift }));
    assert.ok(boundaryIds.size === 1 && heightDrift < 0.01, "boundary re-mounted or collapsed the HTML shell");
    assert.ok([-0.5, 0.5].every((edge) => boundaryFrames.some((f) => Math.abs(f.edge - edge) < 0.01)));
    const rounds = [];
    const input = page.locator("[data-chat-dock] textarea").first();
    for (const [i, msg] of ["One line", Array.from({ length: 8 }, (_, i) => `Long draft line ${i}`).join("\n"), "Inspect this image"].entries()) {
      if (i === 2) await page.locator('[data-chat-dock] input[type="file"]').first().setInputFiles({ buffer: png, mimeType: "image/png", name: "photo.png" });
      await input.fill(msg);
      const reply = `Gate reply ${i + 1}`;
      const from = await page.evaluate(({ previous, reply }) => { Object.assign(probe, { previous, reply }); return probe.frames.length; }, { previous: i ? `Gate reply ${i}` : stable, reply });
      await page.waitForTimeout(510);
      const draftHeight = await input.evaluate((el) => el.clientHeight);
      await page.getByTestId("composer-send").click();
      await page.waitForFunction(() => window.probe.frames.at(-1)?.pending);
      assert.equal(hub.sends.length, i + 1);
      const sent = hub.sends[i];
      assert.equal(sent.text.trim(), msg);
      if (i === 1) assert.ok(await input.evaluate((el) => el.clientHeight) < draftHeight);
      if (i === 2) assert.equal(sent.images.length, 1);
      await page.waitForTimeout(250);
      hub.setHistory(`${history}:live:${i + 1}:0`);
      const seq = hub.next();
      hub.publish(item(seq, "user", msg + (i === 2 ? photo : ""), { client_msg_id: sent.client_msg_id }));
      await page.waitForTimeout(350);
      hub.publish(tool(seq + 1), result(seq + 2));
      hub.push("delta", { text: reply });
      await page.waitForFunction(() => !!probe.frames.at(-1)?.reply);
      const body = reply + "\n\n" + Array.from({ length: 8 }, (_, n) => `Stream paragraph ${n}`).join("\n\n");
      hub.push("delta", { text: body });
      await page.waitForTimeout(250);
      hub.setHistory(history);
      hub.publish(item(seq + 3, "assistant", body));
      hub.push("delta", { text: "" });
      await page.waitForFunction((id) => !!document.querySelector(`[data-items~="${id}"]`), `m${seq + 3}#0`);
      await page.waitForTimeout(5010);
      const frames = await page.evaluate((i) => probe.frames.slice(i), from);
      const reversals = frames.filter((f, j) => j && f.top < frames[j - 1].top - 0.01);
      const intervals = frames.slice(1).map((f, j) => f.t - frames[j].t).sort((a, b) => a - b);
      const fps = Math.round(1000 / intervals[Math.floor(intervals.length / 2)]);
      const stat = { frames: frames.length, fps, reversals: reversals.length, blank: frames.filter((f) => !f.previous).length, flashes: frames.filter((f) => f.old).length,
        distinctNodeIds: new Set(frames.map((f) => f.reply).filter(Boolean)).size };
      console.log(JSON.stringify({ dpr, round: i + 1, ...stat, backwardSteps: reversals.map((f) => [f.top, f.feedback]) }));
      assert.ok(fps >= 59 && frames.length >= (frames.at(-1).t - frames[0].t) * 0.052, "rAF capture below 52 fps");
      assert.deepEqual([stat.reversals, stat.blank, stat.flashes, stat.distinctNodeIds], [0, 0, 0, 1]);
      assert.ok(frames.some((f) => f.pending) && frames.some((f) => f.feedback === "processing"), "send lifecycle missing");
      if (i === 2) {
        assert.ok(frames.some((f) => f.pending && f.decoded));
        assert.ok(frames.at(-1).decoded);
        assert.deepEqual([...new Set(frames.filter((f) => f.photoHeight).map((f) => f.photoHeight))], [96]);
      }
      rounds.push(stat);
    }
    const life = await page.evaluate((start) => probe.frames.slice(start).map(({ frame, h }) => ({ frame, h })), start);
    assert.equal(new Set(life.map((f) => f.frame).filter(Boolean)).size, 1);
    assert.equal(life.filter((f, i) => !f.frame && life[i - 1]?.frame).length, 1);
    assert.ok(life.every((f) => Math.abs(f.h - baseline) < 0.01));

    const sc = page.locator("[data-chat-scroll]");
    const rect = await sc.boundingBox();
    await page.mouse.move(rect.x + rect.width / 2, rect.y + rect.height / 2);
    await page.mouse.wheel(0, 180 - await sc.evaluate((el) => el.scrollTop));
    await page.waitForFunction(() => { const el = document.querySelector("[data-chat-scroll]"); return el.scrollTop < 300 && !!document.querySelector("[data-jump-pill]"); });
    const reading = await sc.evaluate((el) => {
      const row = [...el.querySelectorAll("[data-line]")].find((r) => r.firstElementChild?.getBoundingClientRect().bottom > el.getBoundingClientRect().top + 1);
      probe.stage = "stream";
      probe.anchor = row.dataset.line;
      return { id: probe.anchor, y: row.firstElementChild.getBoundingClientRect().top, from: probe.frames.length };
    });
    hub.push("delta", { text: "Concurrent background stream" });
    await page.getByText("Concurrent background stream", { exact: true }).first().waitFor({ state: "attached" });
    await page.waitForTimeout(350);
    assert.equal(hub.earlierCalls, 1);
    await page.evaluate(() => probe.stage = "prepend");
    hub.release.resolve();
    await page.getByText("Earlier 5", { exact: true }).first().waitFor({ state: "attached" });
    await page.waitForTimeout(350);
    assert.ok(await sc.getByText(oldTask, { exact: true }).count(), "historical card fixture must render once all history is loaded");
    await page.evaluate(() => probe.stage = "disclosure");
    const visibleToggle = await sc.evaluateHandle((el) => [...el.querySelectorAll('[data-work-group] > button[aria-expanded="false"]')].find((b) => {
      const r = b.getBoundingClientRect(), view = el.getBoundingClientRect();
      return r.width && r.top > Math.max(view.top, probe.frames.at(-1).anchor) + 15 && r.bottom < view.bottom - 15;
    }));
    const toggle = visibleToggle.asElement();
    assert.ok(toggle, "missing visible tool disclosure");
    await toggle.click();
    assert.equal(await toggle.getAttribute("aria-expanded"), "true");
    await page.waitForTimeout(300);
    await toggle.click();
    assert.equal(await toggle.getAttribute("aria-expanded"), "false");
    await page.waitForTimeout(300);
    const route = (path) => page.evaluate((path) => { history.pushState(null, "", path); dispatchEvent(new PopStateEvent("popstate")); }, path);
    await page.evaluate(() => probe.stage = "switch");
    await route(`/persona/${other}`);
    await page.getByText("Other conversation", { exact: true }).first().waitFor();
    await page.evaluate(() => probe.stage = "restore");
    hub.reopen();
    await route("/");
    await page.waitForFunction(() => probe.frames.at(-1)?.anchor != null && !probe.frames.at(-1).other);
    await page.waitForTimeout(1000);
    const readingFrames = await page.evaluate((i) => probe.frames.slice(i).filter((f) => !f.other), reading.from);
    const maxDrift = Math.max(...readingFrames.map((f) => Math.abs((f.anchor ?? Infinity) - reading.y)));
    if (maxDrift > 1) console.error({ reading, changes: readingFrames.filter((f,i) => !i || f.anchor !== readingFrames[i-1].anchor || f.stage !== readingFrames[i-1].stage).map(({ stage,anchor,top,t }) => ({ stage,anchor,top,t })) });
    assert.ok(maxDrift <= 1, `reading anchor drift ${maxDrift}px`);
    assert.equal(hub.restorePages, 0, "SPA return should already have the reader’s page");
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({ dpr, rounds, maxDrift, readingFrames: readingFrames.length, earlier: 6 * hub.earlierCalls, unmounts: 1, remounts: 0 }));

  } catch (error) {
    const page = context.pages()[0];
    if (page) console.error("Last frame", await page.evaluate(() => window.probe?.frames.at(-1)));
    throw error;
  } finally { await context.close(); }
}

// Live task card popup under "正在工作…" while pinned at the bottom:
// guards both auto-started task_plan (task_plan(started) -> feedTask -> feedPlan(started) -> agent linked)
// and direct agent_start (feedTask -> async GET /todos -> agent working).
async function runTaskCardPopScenarios(browser, dpr) {
  for (const kind of ["auto_start_plan", "direct_agent_start"]) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 840 }, deviceScaleFactor: dpr, locale: "zh-CN", serviceWorkers: "block" });
    try {
      const now = Date.now();
      const iso = (offsetMs) => new Date(now + offsetMs).toISOString();
      const mainSession = {
        ...session(main),
        title: "助手",
        state: "working",
        status: "working",
        updated_at: iso(-1000),
        activity_at: iso(-1000),
      };
      const existingWorker = {
        machine_id: mid,
        session_id: "worker-existing",
        title: "Existing background task",
        state: "working",
        status: "working",
        cwd: "/work",
        updated_at: iso(-5000),
        activity_at: iso(-5000),
      };
      let sessions = [mainSession, existingWorker];
      let todos = [
        {
          id: "todo-existing",
          title: "Existing background task",
          origin: main,
          created_at: iso(-300_000),
          updated_at: iso(-5000),
          agents: [{ machine_id: mid, session_id: "worker-existing", linked_at: iso(-300_000) }],
        },
        ...Array.from({ length: 3 }, (_, i) => ({
          id: `todo-done-${i}`,
          title: `Completed task ${i}`,
          origin: main,
          created_at: iso(-3600_000),
          updated_at: iso(-1800_000),
          done_at: iso(-1800_000),
          done_by: "auto",
        })),
      ];
      const baseItems = [];
      for (let i = 0; i < 12; i++) {
        const seq = i * 2 + 1;
        baseItems.push(
          { seq, id: `u${seq}#0`, ts: iso(-(40 - i * 2) * 60_000), role: "user", kind: "text", text: `历史消息第 ${i + 1} 轮：请问如何拆分配置？` },
          { seq: seq + 1, id: `a${seq + 1}#0`, ts: iso(-(39 - i * 2) * 60_000), role: "assistant", kind: "text", text: `第 ${i + 1} 轮回复：建议先确认规则分组和节点路由策略，避免冲突。` },
        );
      }
      baseItems.push({ seq: 100, id: "u-cur#0", ts: iso(-38_000), role: "user", kind: "text", text: "按推荐方案拆一下并派 Agent 执行" });
      let feed = [];
      let plans = {};
      const sockets = new Set();
      const sendWs = (payload) => {
        const raw = JSON.stringify(payload);
        for (const ws of sockets) ws.send(raw);
      };
      await context.addInitScript(() => {
        if (window.top !== window) return;
        localStorage.setItem("persona.token", "synthetic-gate-token");
        localStorage.setItem("persona.language", "zh-Hans");
      });
      await context.routeWebSocket("**/api/v1/ws**", (ws) => {
        sockets.add(ws);
        ws.send(JSON.stringify({ type: "hello", protocol: 1, server_version: "test", features: ["assistant_views", "sessions_list"] }));
        ws.onMessage((raw) => { if (String(raw).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" })); });
        ws.onClose(() => sockets.delete(ws));
      });
      await context.route("**/*", async (r) => {
        const url = new URL(r.request().url());
        if (url.origin !== base.origin) return r.abort();
        if (!url.pathname.startsWith("/api/")) return r.continue();
        const path = url.pathname.replace("/api/v1", "");
        if (path === "/machines") return r.fulfill({ json: { machines: [{ id: mid, name: "Gate", online: true, os: "linux" }] } });
        if (path === "/sessions" || path === "/sessions/summary") return r.fulfill({ json: { sessions } });
        if (path === "/assistant") return r.fulfill({ json: { machine_id: mid, main, conversations: [mainSession], tasks: [], memory: [] } });
        if (path.endsWith("/items")) return r.fulfill({ json: { items: baseItems, history, has_more: false, more_after: false, from_seq: baseItems[0].seq, to_seq: baseItems.at(-1).seq } });
        if (path.endsWith("/feed")) return r.fulfill({ json: { items: feed, plans, task_cards: [] } });
        if (path === "/todos") {
          await delay(80);
          return r.fulfill({ json: { todos } });
        }
        if (path === "/interactions") return r.fulfill({ json: { interactions: [] } });
        if (path.startsWith("/sessions/")) {
          const sid = path.split("/").at(-1);
          return r.fulfill({ json: { session: sessions.find((s) => s.session_id === sid) ?? mainSession } });
        }
        return r.fulfill({ json: {} });
      });

      const page = await context.newPage();
      page.setDefaultTimeout(10000);
      const errors = [];
      page.on("pageerror", (e) => { errors.push(e.message); console.error(e.message); });
      await page.goto(base.href);
      await page.waitForSelector("[data-chat-scroll]");
      await page.waitForSelector("[data-work-group]");
      await page.waitForSelector("[data-assistant-actionbar]");
      await page.waitForFunction(() => {
        const sc = document.querySelector("[data-chat-scroll]");
        return sc && sc.scrollHeight - sc.clientHeight - sc.scrollTop <= 1;
      });
      await delay(200);

      await page.evaluate(() => {
        const ids = new WeakMap();
        let seq = 0;
        const domId = (el) => {
          if (!el) return null;
          if (!ids.has(el)) ids.set(el, ++seq);
          return ids.get(el);
        };
        const frames = [];
        window.__taskPopProbe = { frames, stop: false };
        const sample = () => {
          const sc = document.querySelector("[data-chat-scroll]");
          const planCount = document.querySelectorAll("[data-plan-actions]").length;
          const handoffs = [...document.querySelectorAll("[data-handoff-card]")].map((el) => {
            const titleEl = el.querySelector(".font-semibold");
            return {
              domId: domId(el),
              tag: el.tagName,
              attr: el.getAttribute("data-handoff-card"),
              title: titleEl?.textContent?.trim() || "",
              text: el.textContent?.trim().replace(/\s+/g, " ") || "",
              state: el.querySelector("[data-handoff-state]")?.getAttribute("data-handoff-state") || "",
            };
          });
          frames.push({
            scrollTop: sc ? sc.scrollTop : null,
            scrollHeight: sc ? sc.scrollHeight : null,
            gap: sc ? sc.scrollHeight - sc.clientHeight - sc.scrollTop : null,
            planCount,
            handoffs,
          });
          if (!window.__taskPopProbe.stop) requestAnimationFrame(sample);
        };
        requestAnimationFrame(sample);
      });

      await delay(60);
      if (kind === "auto_start_plan") {
        const planId = "plan_gate_auto";
        const todoId = "todo_gate_auto";
        const workerId = "worker-gate-auto";
        const taskTitle = "拆分本地代理模块并校验配置";
        const startedPlan = {
          id: planId,
          conversation: main,
          state: "started",
          created_at: iso(0),
          updated_at: iso(10),
          tasks: [{
            title: taskTitle,
            prompt: "拆分模块并验证配置语法",
            machine: mid,
            cwd: "/work",
            why: "用户明确授权自动执行",
            todo_id: todoId,
            brief: { goal: "拆分模块", done_when: ["拆分完成"], expect_minutes: 5 },
          }],
        };
        const taskFeedItem = { id: "feed_auto_task", conversation: main, at: iso(25), kind: "task", ref: todoId, body: { title: taskTitle } };
        const planFeedItem = { id: "feed_auto_plan", conversation: main, at: iso(50), kind: "plan", ref: planId, body: { plan: startedPlan } };
        plans = { [planId]: startedPlan };
        todos = [
          ...todos,
          { id: todoId, title: taskTitle, plan_id: planId, origin: main, created_at: iso(10), updated_at: iso(10), agents: [] },
        ];
        // Fixed server order: task_plan(started) -> feedTask -> feedPlan(started)
        sendWs({ type: "task_plan", plan: startedPlan });
        await delay(25);
        feed = [taskFeedItem];
        sendWs({ type: "assistant_feed", item: taskFeedItem });
        await delay(25);
        feed = [taskFeedItem, planFeedItem];
        sendWs({ type: "assistant_feed", item: planFeedItem });
        await page.waitForSelector(`[data-handoff-card="todo:${todoId}"]`);
        await delay(140);
        // Agent starts and links: starting -> working in-place
        const worker = {
          machine_id: mid,
          session_id: workerId,
          title: taskTitle,
          state: "working",
          status: "working",
          cwd: "/work",
          updated_at: new Date().toISOString(),
          activity_at: new Date().toISOString(),
        };
        sessions = [...sessions, worker];
        todos = todos.map((t) => (t.id === todoId ? { ...t, agents: [{ machine_id: mid, session_id: workerId, title: taskTitle, linked_at: new Date().toISOString() }] } : t));
        sendWs({ type: "sessions", machine_id: mid, sessions });
        sendWs({ type: "todos" });
        await page.waitForSelector(`[data-handoff-card="${mid}/${workerId}"] [data-handoff-state="working"]`);
      } else {
        const todoId = "todo_gate_direct";
        const workerId = "worker-gate-direct";
        const taskTitle = "直接启动排查线上闪动根因";
        const taskFeedItem = { id: "feed_direct_task", conversation: main, at: iso(10), kind: "task", ref: todoId, body: { title: taskTitle } };
        feed = [taskFeedItem];
        // Keep todo in /todos ready for the async GET /todos triggered by feedTask (80ms delay)
        todos = [
          ...todos,
          { id: todoId, title: taskTitle, origin: main, created_at: iso(10), updated_at: iso(10), agents: [] },
        ];
        sendWs({ type: "assistant_feed", item: taskFeedItem });
        await page.waitForSelector(`[data-handoff-card="todo:${todoId}"]`);
        await delay(140);
        // Agent links and starts working: starting -> working in-place
        const worker = {
          machine_id: mid,
          session_id: workerId,
          title: taskTitle,
          state: "working",
          status: "working",
          cwd: "/work",
          updated_at: new Date().toISOString(),
          activity_at: new Date().toISOString(),
        };
        sessions = [...sessions, worker];
        todos = todos.map((t) => (t.id === todoId ? { ...t, agents: [{ machine_id: mid, session_id: workerId, title: taskTitle, linked_at: new Date().toISOString() }] } : t));
        sendWs({ type: "sessions", machine_id: mid, sessions });
        sendWs({ type: "todos" });
        await page.waitForSelector(`[data-handoff-card="${mid}/${workerId}"] [data-handoff-state="working"]`);
      }
      await delay(200);

      const frames = await page.evaluate(() => {
        window.__taskPopProbe.stop = true;
        return window.__taskPopProbe.frames;
      });
      const planCardFrames = frames.filter((f) => f.planCount > 0).length;
      const reversals = frames.filter((f, j) => j > 0 && f.scrollTop !== null && frames[j - 1].scrollTop !== null && f.scrollTop < frames[j - 1].scrollTop - 0.01);
      const maxHandoffCount = Math.max(0, ...frames.map((f) => f.handoffs.length));
      const goneFlashFrames = frames.filter((f) =>
        f.handoffs.some((h) => h.text.includes("没有这个任务了") || h.title === "任务" || h.title === "Task"),
      ).length;
      const distinctHandoffDomIds = [...new Set(frames.flatMap((f) => f.handoffs.map((h) => h.domId)).filter(Boolean))];
      const maxGap = Math.max(0, ...frames.map((f) => (f.gap ?? 0)));
      const stat = {
        dpr,
        scenario: kind,
        frames: frames.length,
        planCardFrames,
        reversals: reversals.length,
        maxHandoffCount,
        goneFlashFrames,
        distinctHandoffDomIds: distinctHandoffDomIds.length,
        maxGap: Math.round(maxGap * 100) / 100,
      };
      console.log(JSON.stringify(stat));
      assert.equal(planCardFrames, 0, `${kind}: transient PlanCard flashed (${planCardFrames} frames)`);
      assert.equal(reversals.length, 0, `${kind}: scrollTop reversed ${reversals.length} times`);
      assert.equal(maxHandoffCount, 1, `${kind}: expected single HandoffCard, saw ${maxHandoffCount}`);
      assert.equal(goneFlashFrames, 0, `${kind}: flashed '没有这个任务了' or fallback title (${goneFlashFrames} frames)`);
      assert.equal(distinctHandoffDomIds.length, 1, `${kind}: HandoffCard remounted (${distinctHandoffDomIds.length} distinct DOM nodes)`);
      assert.ok(maxGap <= 1, `${kind}: stick-to-bottom gap ${maxGap}px > 1px`);
      assert.ok(frames.at(-1)?.handoffs.some((h) => h.state === "working"), `${kind}: final card did not reach working state`);
      assert.deepEqual(errors, []);
    } finally {
      await context.close();
    }
  }
}

const browser = await chromium.launch(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : { channel: "chrome" });
try {
  const failures = [];
  for (const dpr of [1, 2]) {
    try {
      await run(browser, dpr);
      await runTaskCardPopScenarios(browser, dpr);
    } catch (error) { failures.push(error); }
  }
  if (failures.length) throw new AggregateError(failures, "Chat scroll gate failed");
}
finally { await browser.close(); }
