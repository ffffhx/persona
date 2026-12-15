import { sameManager } from "./manager-choice";
import type { Todo } from "./todos";

// A snapshot can back thousands of chat rows. Index it once and let it go
// with the store. Preserve find() order even for ids shared across managers.
const snapshots = new WeakMap<Todo[], { byId: Map<string, Todo>; unread: Map<string, Todo[]> }>();

function index(todos: Todo[]) {
  const cached = snapshots.get(todos);
  if (cached) return cached;
  const byId = new Map<string, Todo>();
  const unread = new Map<string, Todo[]>();
  for (const todo of todos) {
    if (!byId.has(todo.id)) byId.set(todo.id, todo);
    for (const r of todo.task_results ?? []) {
      if (r.seen || !r.item_id) continue;
      const matches = unread.get(r.item_id);
      if (!matches) unread.set(r.item_id, [todo]);
      else if (matches.at(-1) !== todo) matches.push(todo);
    }
  }
  const result = { byId, unread };
  snapshots.set(todos, result);
  return result;
}

export function chatTodo(todos: Todo[], id?: string) {
  return id ? index(todos).byId.get(id) : undefined;
}

export function unreadDelivery(todos: Todo[], manager: string | undefined, mid: string, sid: string, item: string) {
  return index(todos).unread.get(item)?.find(todo => sameManager(todo.manager, manager) &&
    todo.task_results?.some(r => !r.seen && r.machine_id === mid && r.session_id === sid && r.item_id === item));
}
