// Run against an owned local production build with synthetic hub responses.
import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { resolve } from "node:path";
import { chromium } from "playwright-core";

const [address, artifacts, executablePath] = process.argv.slice(2);
const origin = new URL(address);
assert.ok(["127.0.0.1", "localhost"].includes(origin.hostname) && origin.protocol === "http:");
await mkdir(artifacts, { recursive: true });
const browser = await chromium.launch({ executablePath });
const at = "2026-10-01T08:00:00.123456Z";
const session = { machine_id: "demo", session_id: "home", title: "Persona", assistant: true, status: "idle", state: "idle", updated_at: at };
const decision = { id: "approval", title: "Choose a release window", origin: "home", created_at: at, updated_at: at,
  supervision: { state: "needs_user", updated_at: at, supervisor: "home" },
  ask: { outcome: "decide", asked_at: at, verdict: "Choose a release window", why_owner: "irreversible" } };
const history = Array.from({ length: 151 }, (_, i) => ({
  id: `notice-${i}`, title: `Report ${i}`, asked_at: at, outcome: i ? "done" : "cannot", folded: i < 149,
}));
try {
  for (const [width, colorScheme] of [[390, "dark"], [1280, "light"]]) {
    const context = await browser.newContext({ viewport: { width, height: 844 }, colorScheme, reducedMotion: "reduce", serviceWorkers: "block" });
    await context.addInitScript(() => {
      localStorage.setItem("persona.token", "synthetic");
      localStorage.setItem("persona.language", "en");
    });
    let marked = false;
    let writes = 0;
    const errors = [];
    await context.routeWebSocket("**/api/v1/ws**", ws => {
      ws.send(JSON.stringify({ type: "hello", server_version: "e2e", hub_name: "Demo", features: [] }));
    });
    await context.route("**/*", async route => {
      const url = new URL(route.request().url());
      if (url.origin !== origin.origin) return route.abort();
      if (!url.pathname.startsWith("/api/")) return route.continue();
      const path = url.pathname.replace("/api/v1", "");
      const method = route.request().method();
      let response = {};
      if (path === "/acceptance/history" && method === "GET") {
        response = { items: marked ? [] : history, min_age_days: 7, fold_after_days: 30 };
      } else if (path === "/acceptance/history/read" && method === "POST") {
        assert.deepEqual(route.request().postDataJSON(), { items: history.map(({ id, asked_at }) => ({ id, asked_at })) });
        assert.equal(route.request().headers()["x-persona-manager"], "assistant");
        writes++;
        marked = true;
        response = { marked: 150, skipped: 1 };
      } else if (method !== "GET" && /\/todos|\/acceptance/.test(path)) {
        errors.push("Unexpected task mutation " + path);
      } else if (path === "/machines") response = { machines: [{ id: "demo", name: "Demo", online: true, os: "darwin" }] };
      else if (path === "/sessions") response = { sessions: [session] };
      else if (path === "/interactions") response = { interactions: [] };
      else if (path === "/assistant") response = { machine_id: "demo", main: "home", conversations: [session], tasks: [], memory: [] };
      else if (path.endsWith("/feed")) response = { items: [], plans: {}, task_cards: [] };
      else if (path.endsWith("/items")) response = { items: [], has_more: false };
      else if (/^\/sessions\/[^/]+\/[^/]+$/.test(path)) response = { session };
      else if (path === "/todos") response = { todos: [decision] };
      return route.fulfill({ json: response });
    });
    const page = await context.newPage();
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(origin.origin);
    const bar = page.locator("[data-assistant-actionbar]:visible").last();
    await bar.locator('[data-tray-entry="needs"]').click();
    await bar.getByText(decision.title).first().waitFor();
    const open = bar.getByRole("button", { name: "Historical notices" });
    await open.click();
    const dialog = page.getByRole("dialog");
    await dialog.getByText("Completed: 150 · Could not complete: 1").waitFor();
    assert.equal(await dialog.locator("details").getAttribute("open"), null);
    const confirm = dialog.getByRole("button", { name: "Mark 151 as read" });
    assert.ok(await confirm.isEnabled());
    const bounds = await confirm.boundingBox();
    assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= width && bounds.y + bounds.height <= 845);
    await page.screenshot({ path: resolve(artifacts, `preview-${width}-${colorScheme}.png`) });
    await dialog.getByRole("button", { name: "Cancel" }).click();
    assert.equal(writes, 0);
    await open.click();
    await dialog.locator("summary").click();
    await dialog.getByText("Report 0", { exact: true }).waitFor();
    await confirm.click();
    await dialog.waitFor({ state: "detached" });
    assert.equal(writes, 1);
    await bar.getByText(decision.title).first().waitFor();
    const done = bar.locator('[data-tray-entry="done"]');
    assert.equal((await done.textContent()).trim(), "Done");
    await done.click();
    await open.click();
    await dialog.getByText("No historical notices to mark as read.").waitFor();
    assert.deepEqual(errors, []);
    await context.close();
    console.log(`PASS ${width}px ${colorScheme}: 151 previewed, cancellation wrote zero, one scoped batch, decision preserved`);
  }
} finally {
  await browser.close();
}
