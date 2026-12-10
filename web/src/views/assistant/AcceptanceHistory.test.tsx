// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { AcceptanceHistory } from "./AcceptanceHistory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLElement;
const items = [
  { id: "a", title: "Finished draft", outcome: "done", asked_at: "2026-10-01T01:00:00.000001Z", folded: true },
  { id: "b", title: "Unavailable archive", outcome: "cannot", asked_at: "2026-11-01T01:00:00Z", folded: false },
];
let calls: { path: string; method: string; body?: unknown; manager: string | null }[];
function button(text: string) {
  return [...document.querySelectorAll("button")].find(b => b.textContent === text)!;
}
async function click(label: string) {
  await act(async () => button(label).click());
}
beforeEach(() => {
  calls = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit) => {
    const path = String(url).split("?")[0].replace("/api/v1", "");
    const method = init.method || "GET";
    calls.push({ path, method, body: init.body ? JSON.parse(String(init.body)) : undefined, manager: new Headers(init.headers).get("X-Persona-Manager") });
    const data = path === "/acceptance/history" ? { items, min_age_days: 7, fold_after_days: 30 }
      : path === "/acceptance/history/read" ? { marked: 1, skipped: 1 } : { todos: [] };
    return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
  }));
  act(() => root.render(<AcceptanceHistory manager="sample" />));
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});
it("previews types and exact counts, folds aged notices, and cancels without writing", async () => {
  await click(t("sidebar-task-results.history"));
  const dialog = document.querySelector("[role=dialog]")!;
  expect(dialog.textContent).toContain(t("sidebar-task-results.history_counts", { done: 1, cannot: 1 }));
  expect(dialog.querySelector("details")?.open).toBe(false);
  expect(dialog.querySelector("details li")?.textContent).toContain(items[0].title);
  await click(t("common.cancel"));
  expect(calls.map(c => c.method)).toEqual(["GET"]);
  expect(document.querySelector("[role=dialog]")).toBeNull();
});
it("posts only the previewed identity and full precision round once to the same manager", async () => {
  await click(t("sidebar-task-results.history"));
  const confirm = button(t("sidebar-task-results.history_confirm", { n: 2 }));
  await act(async () => { confirm.click(); confirm.click(); });
  expect(calls.filter(c => c.method === "POST")).toEqual([{
    path: "/acceptance/history/read", method: "POST", manager: "sample",
    body: { items: items.map(({ id, asked_at }) => ({ id, asked_at })) },
  }]);
  expect(document.querySelector("[role=dialog]")).toBeNull();
});
it("drops a preview when switching manager", async () => {
  await click(t("sidebar-task-results.history"));
  act(() => root.render(<AcceptanceHistory manager="other" />));
  expect(document.querySelector("[role=dialog]")).toBeNull();
  expect(calls.every(c => c.method === "GET")).toBe(true);
});
