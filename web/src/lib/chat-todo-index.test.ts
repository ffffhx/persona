import { expect, it, vi } from "vitest";
import { chatTodo, unreadDelivery } from "./chat-todo-index";
import type { Todo } from "./todos";

const result = { id: "result", text: "", machine_id: "m", session_id: "s", item_id: "item" };
const task = (manager: string, extra = {}) => ({ id: "task", manager, task_results: [{ ...result, ...extra }] } as Todo);

it("preserves first match and scopes unread deliveries to their manager, machine and session", () => {
  const match = task("b");
  const todos = [task("a"), task("b", { seen: true }), task("b", { machine_id: "elsewhere" }),
    task("b", { session_id: "other" }), match, task("b")];
  expect(chatTodo(todos, "task")).toBe(todos[0]);
  expect(unreadDelivery(todos, "b", "m", "s", "item")).toBe(match);
  expect(unreadDelivery(todos, "a", "m", "s", "item")).toBe(todos[0]);
  expect(unreadDelivery(todos, "c", "m", "s", "item")).toBeUndefined();
  expect(unreadDelivery(todos, "b", "m", "s", "other")).toBeUndefined();
});

it("shares a single scan across historical replies and cards, invalidating on a new snapshot", () => {
  const todos = [task("b")];
  const scan = vi.spyOn(todos, Symbol.iterator);
  for (let i = 0; i < 1000; i++) {
    expect(chatTodo(todos, "task")).toBe(todos[0]);
    expect(unreadDelivery(todos, "b", "m", "s", String(i))).toBeUndefined();
  }
  expect(scan).toHaveBeenCalledTimes(1);
  expect(unreadDelivery([task("b", { seen: true })], "b", "m", "s", "item")).toBeUndefined();
});
