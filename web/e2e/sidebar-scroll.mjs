// node web/e2e/sidebar-scroll.mjs <loopback-web-origin>
// The app receives real session and to-do notifications through a fixture socket.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";

const origin = process.argv[2];
assert(/^http:\/\/(localhost|127\.0\.0\.1):\d+$/.test(origin), "pass a loopback web origin");
const machine = { id: "demo", name: "Demo", online: true };
const now = Date.now();
const agent = (id, timestamp) => ({
  machine_id: machine.id, session_id: id, title: id, cwd: "/demo",
  status: "working", state: "working", updated_at: new Date(timestamp).toISOString(),
});
const sessions = Array.from({ length: 36 }, (_, i) => agent(`agent-${i}`, now - i * 1000));
const todos = [];
const browser = await chromium.launch({ channel: "chrome" });
try {
  const context = await browser.newContext({ viewport: { width: 1280, height: 680 }, locale: "zh-CN", serviceWorkers: "block" });
  await context.addInitScript(() => {
    localStorage.setItem("persona.token", "sidebar-test");
    localStorage.setItem("persona.agentGrouping", "todo");
    localStorage.setItem("persona.agentSort", "updated");
    localStorage.setItem("fold:todo:none", "0");
  });
  await context.route("**/api/**", (route) => {
    const path = new URL(route.request().url()).pathname.slice("/api/v1".length);
    const fixture = {
      "/machines": { machines: [machine] }, "/sessions": { sessions }, "/todos": { todos },
      "/pins": { spaces: [], sessions: [] }, "/mutes": { spaces: [], sessions: [] },
      "/interactions": { interactions: [] }, "/agents/sessions": { sessions: [] },
      "/sessions/demo/agent-35/info": sessions[35], "/sessions/demo/agent-35/items": { items: [] },
    };
    return route.fulfill({ json: fixture[path] ?? {} });
  });
  let socket;
  const push = (event) => socket.send(JSON.stringify(event));
  await context.routeWebSocket("**/api/v1/ws*", (ws) => {
    socket = ws;
    push({ type: "hello", features: [], protocol: 1 });
    push({ type: "machines", machines: [machine] });
    push({ type: "sessions", machine_id: machine.id, sessions });
  });
  const page = await context.newPage();
  await page.goto(origin + "/s/demo/agent-35");
  const list = page.locator("[data-sidebar-rows]");
  const row = (id) => list.locator(`a[href="/s/demo/${id}"]`);
  await row("agent-35").waitFor();
  const top = () => list.evaluate((el) => el.scrollTop);
  const box = await list.boundingBox();
  const y = (id) => row(id).evaluate((el) => el.getBoundingClientRect().top);
  // Explicit navigation still locates an Agent at the far end of the list.
  await page.waitForFunction(() => document.querySelector("[data-sidebar-rows]").scrollTop > 0);
  assert((await y("agent-35")) < box.y + box.height);
  // A scrollbar or an assistive scroll can move the viewport without a wheel event.
  await list.evaluate((el) => { el.scrollTop = 0; });
  const inserted = agent("new-agent", now + 1000);
  sessions.push(inserted);
  push({ type: "session", session: inserted });
  await row(inserted.session_id).waitFor();
  await page.waitForTimeout(450); // past the old 350 ms reveal retry
  assert.equal(await top(), 0, "background creation pulled the reader away from the top");

  // Read an older row. Use a real wheel after positioning so the saved offset
  // includes a partially scrolled row. Check its screen coordinate after each push.
  // Exercise the fallback on browsers without native scroll anchoring.
  await page.addStyleTag({ content: "[data-sidebar-rows] { overflow-anchor: none !important }" });
  await row("agent-15").evaluate((el) => el.scrollIntoView({ block: "center" }));
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, -47);
  await page.waitForTimeout(200);
  let before = await y("agent-15");
  assert(before > box.y && before < box.y + box.height);
  const stable = async (action) => {
    await page.waitForTimeout(450);
    const shift = (await y("agent-15")) - before;
    assert(Math.abs(shift) <= 1, `${action} displaced the visible row by ${shift}px`);
    console.log(`${action}: visible row shift ${shift}px`);
  };
  const second = agent("another-agent", now + 1500);
  sessions.push(second);
  push({ type: "session", session: second });
  await row(second.session_id).waitFor();
  await stable("Agent inserted above viewport");
  const updated = agent("agent-31", now + 2000);
  sessions[31] = updated;
  push({ type: "session", session: updated });
  await page.waitForFunction(() => document.querySelector('[data-tree-branch="todo:none"] a[href^="/s/"]')?.pathname.endsWith("/agent-31"));
  await stable("Agent reordered above viewport");
  todos.push({ id: "urgent", title: "New task", created_at: new Date(now).toISOString(),
    agents: [{ machine_id: machine.id, session_id: inserted.session_id, linked_at: inserted.updated_at }] });
  push({ type: "todos" });
  await list.locator('[data-tree-branch="todo:urgent"]').waitFor();
  await stable("Task inserted above viewport");
  // Changing a task also changes the height above the reader when its Agent moves to it.
  todos[0].agents.push({ machine_id: machine.id, session_id: "agent-30", linked_at: inserted.updated_at });
  push({ type: "todos" });
  await list.locator('[data-tree-branch="todo:urgent"] a[href="/s/demo/agent-30"]').waitFor();
  await stable("Agent regrouped under updated task");

  // A second checkout takes the repository from a flat WindowedRows to separate
  // worktree branches. Prove the link itself was replaced, then check its position.
  await list.getByRole("radio", { name: "按仓库", exact: true }).click();
  await row("agent-15").evaluate(el => el.scrollIntoView({ block: "center" }));
  await page.waitForTimeout(450);
  before = await y("agent-15");
  assert(before > box.y && before < box.y + box.height);
  const oldRow = await row("agent-15").elementHandle();
  const branch = { ...agent("branch-agent", now + 3000), cwd: "/demo/.worktrees/other" };
  sessions.push(branch);
  push({ type: "session", session: branch });
  await row(branch.session_id).waitFor();
  assert.equal(await oldRow.evaluate(el => el.isConnected), false, "fixture must remount the sampled rows");
  await stable("Flat repository became a worktree tree");

  // Grow the actual last row, after the scroller was at its previous maximum.
  await list.evaluate(el => { el.scrollTop = el.scrollHeight; });
  await page.waitForTimeout(150);
  const height = await list.evaluate(el => el.scrollHeight);
  await list.locator('a[href="/terminal"]').last().evaluate(el => { el.style.paddingBottom = "80px"; });
  await page.waitForFunction(old => document.querySelector("[data-sidebar-rows]").scrollHeight > old + 40, height);
  await page.waitForTimeout(150);
  const gap = await list.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop);
  assert(gap <= 1, `growing the last row left a ${gap}px gap`);
  console.log(`Last row grew: bottom gap ${gap}px`);

  await page.setViewportSize({ width: 390, height: 760 });
  await page.reload();
  await page.locator("[data-sidebar-column][inert]").waitFor({ state: "attached" });
  await row("agent-35").waitFor({ state: "attached" });
  await list.evaluate(el => { el.scrollTop = 140; });
  await page.waitForTimeout(150);
  assert.equal(await top(), 140);
  await page.getByRole("button", { name: "侧边栏", exact: true }).click();
  await page.locator("[data-sidebar-column]:not([inert])").waitFor();
  await page.waitForFunction(() => {
    const scroller = document.querySelector("[data-sidebar-rows]");
    const link = scroller.querySelector('a[href="/s/demo/agent-35"]');
    const r = link.getBoundingClientRect(), b = scroller.getBoundingClientRect();
    return r.top >= b.top && r.bottom <= b.bottom && scroller.scrollTop > 140;
  });
  console.log(`Narrow drawer reopened: offset 140 → ${await top()}px, selected Agent in view`);
} finally {
  await browser.close();
}
