// Production main chat. Invoked by chat-long-tasks.mjs --interaction against its synthetic hub.
export function historyFixture(turns, ts, say) {
  const items = [];
  for (let t = 0; t < turns; ++t) {
    const seq = 4 * t + 1;
    const id = "u" + seq;
    const todos = ["Read", "Review", "Test"].map(content => ({ content, status: "completed" }));
    items.push(
      { id: id + "#0", seq, ts: ts(seq), role: "user", kind: "text", text: "Review " + t, client_msg_id: id },
      { id: id + "#1", seq, ts: ts(seq), role: "user", kind: "image", image: { lazy: true, mime: "image/jpeg", width: 2560, height: 1440 } },
      { id: id + "-call", seq: seq + 1, ts: ts(seq + 1), role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_use_id: id, tool_input: { todos } },
      { id: id + "-result", seq: seq + 2, ts: ts(seq + 2), role: "user", kind: "tool_result", tool_use_id: id, text: "ok" },
      { id: id + "-answer", seq: seq + 3, ts: ts(seq + 3), role: "assistant", kind: "text", text: say(t) },
    );
  }
  return items;
}

export async function measureInteraction(page, cpu) {
  const client = await page.context().newCDPSession(page);
  await client.send("Performance.enable");
  const metrics = async () => Object.fromEntries((await client.send("Performance.getMetrics")).metrics.map(m => [m.name, m.value]));
  const field = page.locator("main textarea:visible").first();
  await page.evaluate(() => {
    for (const button of document.querySelectorAll('[data-work-group="done"] > button[aria-expanded="false"]')) button.click();
  });
  await page.waitForSelector("[data-plan-card]", { state: "attached" });
  await page.waitForTimeout(900);
  const jump = page.locator("[data-jump-pill]");
  if (await jump.isVisible()) await jump.click();
  await page.waitForTimeout(700);
  await field.fill("First line\nSecond line\nThird line ");
  await page.waitForTimeout(1200);
  await client.send("Emulation.setCPUThrottlingRate", { rate: cpu });
  // The window input listener runs after the controlled field's React handler. "next" is
  // time to the next animation callback, not a hardware presentation timestamp.
  const counts = await field.evaluate(input => {
    const sc = document.querySelector("[data-chat-scroll]");
    const body = sc.querySelector("[data-chat-content]");
    const bounds = sc.getBoundingClientRect();
    const data = window.sample = { keys: [], next: [], frames: [], detached: 0, blank: 0, dx: 0, dh: 0, gap: 0, reads: 0, collapses: 0, changes: 0 };
    const rect = Element.prototype.getBoundingClientRect;
    Element.prototype.getBoundingClientRect = function () {
      if (this.hasAttribute("data-segment")) data.reads++;
      return rect.call(this);
    };
    const scrollHeight = Object.getOwnPropertyDescriptor(Element.prototype, "scrollHeight").get;
    Object.defineProperty(input, "scrollHeight", { get() {
      if (input.style.height === "0px") data.collapses++;
      return scrollHeight.call(input);
    } });
    new MutationObserver(records => { data.changes += records.length; }).observe(body, { subtree: true, childList: true, characterData: true });
    let start;
    input.addEventListener("keydown", () => { start = performance.now(); }, true);
    window.addEventListener("input", () => {
      const t = start;
      data.keys.push(performance.now() - t);
      requestAnimationFrame(() => data.next.push(performance.now() - t));
    });
    const initialTop = sc.scrollTop;
    let last;
    const sample = time => {
      const b = sc.getBoundingClientRect();
      if (!sc.isConnected || !body.isConnected || !input.isConnected) data.detached++;
      if (!b.height || !body.clientHeight || +getComputedStyle(sc).opacity === 0 || +getComputedStyle(body).opacity === 0) data.blank++;
      data.dx = Math.max(data.dx, Math.abs(b.left - bounds.left), Math.abs(b.width - bounds.width));
      data.dh = Math.max(data.dh, Math.abs(b.height - bounds.height));
      if (data.scroll) {
        if (last) data.frames.push(time - last);
        last = time;
        data.travel = initialTop - sc.scrollTop;
        sc.scrollTop -= 130;
      } else data.gap = Math.max(data.gap, sc.scrollHeight - sc.clientHeight - sc.scrollTop);
      if (data.frames.length < 180) requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
    const count = selector => body.querySelectorAll(selector).length;
    return { nodes: count("*"), segments: count("[data-segment]"), skippedEligible: count(".seg-cv"), images: count("img"), cards: count("[data-plan-card]"), ticks: document.querySelector("[data-nav-rail]")?.dataset.navTotal };
  });
  const before = await metrics();
  await page.keyboard.type("abcdefghijklmnopqrstuvwxyz0123456789", { delay: 35 });
  await page.waitForTimeout(350);
  const typed = await metrics();
  await page.evaluate(() => { window.sample.scroll = true; });
  await page.waitForFunction(() => window.sample.frames.length >= 180);
  const after = await metrics();
  const { keys, next, frames, ...stats } = await page.evaluate(() => {
    const images = [...document.querySelectorAll("[data-chat-content] img")];
    return { ...window.sample, loaded: images.filter(i => i.naturalWidth === 2560).length, broken: images.filter(i => i.complete && !i.naturalWidth).length };
  });
  const p95 = a => [...a].sort((a, b) => a - b)[Math.ceil(a.length * .95) - 1];
  return { cpu, ...counts, ...stats, keys: keys.length, keyP95: p95(keys), nextP95: p95(next),
    layouts: typed.LayoutCount - before.LayoutCount, layoutMs: (typed.LayoutDuration - before.LayoutDuration) * 1000,
    scrollScriptMs: (after.ScriptDuration - typed.ScriptDuration) * 1000, fps: 1000 * frames.length / frames.reduce((a, b) => a + b),
    frameP95: p95(frames), over25: frames.filter(t => t > 25).length, over50: frames.filter(t => t > 50).length };
}
