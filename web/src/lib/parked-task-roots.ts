import type { RunningItem } from "./assistant-entries";
import type { Todo } from "./todos";

/** Assign each task to its highest visible ancestor in the same tray, through off-tray intermediates. */
export function trayTaskRoots(items: readonly RunningItem[], todos: readonly Todo[] = []): Map<string, string> {
  const roots = new Map<string, string>();
  for (const item of items) if (item.kind === "task") roots.set(item.todo.id, item.todo.id);
  if (roots.size < 2) return roots;
  const parents = new Map<string, string | undefined>();
  for (const item of items) if (item.kind === "task") parents.set(item.todo.id, item.todo.part_of?.trim());
  for (const todo of todos) parents.set(todo.id, todo.part_of?.trim());
  for (const id of roots.keys()) {
    const path = [id];
    let root = id;
    let parent = parents.get(id);
    while (parent) {
      const cycle = path.indexOf(parent);
      if (cycle >= 0) {
        // Cycle members remain individually visible. A tail attaches to the first visible member it reaches.
        if (cycle === 0) root = id;
        else root = path.slice(cycle).find((key) => roots.has(key)) ?? root;
        break;
      }
      path.push(parent);
      if (roots.has(parent)) root = parent;
      parent = parents.get(parent);
    }
    roots.set(id, root);
  }
  return roots;
}

export { trayTaskRoots as parkedTaskRoots };

/** Waiting's number: its visible roots, each once, without what the assistant rechecks by itself at a set time. Such
 *  a row (wait party `assistant`, or a row with no wait of its own under a root that has one) asks nothing of anyone,
 *  so it is listed and never counted (tray.go selfRecheck). A wait that names no party counts as it always did. */
export function parkedCount(items: readonly RunningItem[], todos: readonly Todo[] = []): number {
  const roots = trayTaskRoots(items, todos);
  const byId = new Map<string, Todo>();
  for (const item of items) if (item.kind === "task") byId.set(item.todo.id, item.todo);
  const counted = new Set<string>();
  for (const item of items) {
    if (item.kind !== "task") continue;
    const root = roots.get(item.todo.id) ?? item.todo.id;
    const wait = item.todo.wait ?? byId.get(root)?.wait;
    if (wait?.party !== "assistant") counted.add(root);
  }
  return counted.size;
}
