// Lazy todo creation, link bindings, and detail due-date formatting: kept out of first-screen `todos.ts`
// so LinkTodoDialog / TaskPanelDetails / task-repositories code stays off FIRST_SCREEN_BUDGET.
import { formatDate, t } from "../i18n";
import { api, enc } from "./api";
import { currentHeaders, MANAGER_HEADER } from "./manager-choice";
import { getState } from "./store";
import { normalizeTaskWriteReply } from "./task-write-ack";
import { apiTaskTwin } from "./task-twin";
import { personalItemToTodo, taskDomainBackboneEnabled, type PersonalItemLike } from "./todo-domain-wire";
import { todoDueDay, type Todo, type TodoCreateOptions, type TodoImage } from "./todos";

/** A todo's due date as the list and the detail show it ("Thu, Nov 12, 18:00", or the day alone; the year only when it
 * is not this one); undefined without one. */
export function todoDueText(todo: Todo, now = Date.now()): string | undefined {
  const at = todo.due_at ? Date.parse(todo.due_at) : NaN;
  const day = todoDueDay(todo);
  const when = !Number.isNaN(at) ? at : day;
  if (when === undefined) return undefined;
  const sameYear = new Date(when).getFullYear() === new Date(now).getFullYear();
  return formatDate(when, {
    weekday: "short",
    month: "short",
    day: "numeric",
    year: sameYear ? undefined : "numeric",
    ...(!Number.isNaN(at) ? { hour: "2-digit", minute: "2-digit" } : {}),
  });
}

type TodoCreateResponse = { todo?: Todo; state?: string };

/** A 202 receipt is not a created to-do. An older manager may also accept the request while ignoring its new image
 * field; never call that a success or leave its image-less to-do behind (#11084). `domain` names the route the create
 * actually used, so the image-mismatch compensation DELETE goes to the same domain (Core `/tasks` twin or the
 * Personal module item), reusing the same manager/auth request options. */
export async function confirmTodoCreate(
  result: TodoCreateResponse,
  images: TodoCreateOptions["images"],
  request: Parameters<typeof api>[1],
  domain: "task" | "personal" = "task",
): Promise<Todo> {
  if (request?.isAuthContextCurrent && !request.isAuthContextCurrent()) throw new Error("The editor connection changed");
  if (result.state === "pending" || result.state === "unknown") throw new Error(t("lib-todos.create_unconfirmed"));
  const todo = result.todo;
  if (!todo || typeof todo.id !== "string" || !todo.id) throw new Error(t("lib-todos.create_unconfirmed"));
  if (images?.length) {
    const stored = todo.images ?? [];
    const matches = stored.length === images.length && images.every((wanted) => stored.some((image) => image.id === wanted.id && image.mime === wanted.mime));
    if (!matches) {
      try {
        const encoded = enc(todo.id);
        if (domain === "personal") {
          await api(`/modules/personal-todos/items/${encoded}`, { ...request, method: "DELETE" });
        } else {
          await apiTaskTwin(`/tasks/${encoded}`, `/todos/${encoded}`, { ...request, method: "DELETE" });
        }
      } catch {
        throw new Error(t("lib-todos.images_cleanup_failed"));
      }
      throw new Error(t("lib-todos.images_not_saved"));
    }
  }
  return todo;
}

/** Confirm a Core `POST /tasks` create whose receipt is the narrow scalar `{ task: TaskWritten }`. */
export async function confirmCoreTaskCreate(
  result: TodoCreateResponse,
  images: TodoCreateOptions["images"],
  request: Parameters<typeof api>[1],
): Promise<Todo> {
  let todo = result.todo;
  if (images?.length && todo?.id && !todo.images?.length) {
    const encoded = enc(todo.id);
    const detail = await apiTaskTwin<{ task?: { images?: TodoImage[] }; todo?: { images?: TodoImage[] } }>(
      `/tasks/${encoded}`,
      `/todos/${encoded}`,
      { ...request },
    );
    const detailImages = detail.task?.images ?? detail.todo?.images;
    if (Array.isArray(detailImages)) todo = { ...todo, images: detailImages };
  }
  return confirmTodoCreate({ todo }, images, request, "task");
}

function taskCreateDomainEnabled(): boolean {
  return taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel);
}

function createdTodoFromReply(raw: unknown): Todo | undefined {
  const normalized = normalizeTaskWriteReply(raw);
  if (normalized.todo) return normalized.todo as Todo;
  const legacy = raw as TodoCreateResponse | null;
  return legacy?.todo;
}

export async function createTodo(title: string, notes?: string, due?: { due_at?: string; due_date?: string }, options?: TodoCreateOptions): Promise<Todo> {
  const withImages = Boolean(options?.images?.length);
  const managerHeaders = options?.manager ? { [MANAGER_HEADER]: options.manager } : currentHeaders();
  const headers = withImages ? { ...managerHeaders, "X-Persona-Op-Id": options!.operationId! } : managerHeaders;
  const plan = options?.plan;
  const domain: "task" | "personal" = options?.domain ?? (plan?.item_type === "personal" ? "personal" : "task");
  const body = {
    title: title.trim(),
    notes: notes?.trim() || undefined,
    ...due,
    ...(plan?.item_type ? { item_type: plan.item_type } : {}),
    ...(plan?.direction_id ? { direction_id: plan.direction_id } : {}),
    ...(plan?.priority ? { priority: plan.priority } : {}),
    ...(withImages ? { images: options!.images } : {}),
  };

  if (domain === "personal") {
    const raw = await api<{ item?: unknown }>(`/modules/personal-todos/items`, { method: "POST", headers, json: body });
    const item = raw?.item as PersonalItemLike | undefined;
    const todo = item ? personalItemToTodo(item, options?.manager) : undefined;
    return confirmTodoCreate({ todo }, options?.images, { headers }, "personal");
  }

  if (options?.domain === "task" || taskCreateDomainEnabled()) {
    const raw = await apiTaskTwin<unknown>("/tasks", "/todos", { method: "POST", headers, json: body });
    const todo = createdTodoFromReply(raw);
    return confirmCoreTaskCreate({ todo }, options?.images, { headers });
  }

  const r = await api<TodoCreateResponse>("/todos", { method: "POST", headers, json: body });
  return confirmTodoCreate(r, options?.images, { headers });
}

export async function linkAgentToTodo(todoId: string, mid: string, sid: string): Promise<void> {
  const id = enc(todoId);
  const { apiTaskTwin: twin, taskOwnerHeaders } = await import("./task-twin");
  await twin(`/tasks/${id}/agents/${enc(mid)}/${enc(sid)}`, `/todos/${id}/agents/${enc(mid)}/${enc(sid)}`, {
    method: "PUT", headers: taskOwnerHeaders(id),
  });
}

export async function linkSpaceToTodo(
  todoId: string,
  mid: string,
  space: string,
): Promise<{ ok: boolean; linked: number }> {
  const id = enc(todoId);
  const { apiTaskTwin: twin, taskOwnerHeaders } = await import("./task-twin");
  return await twin<{ ok: boolean; linked: number }>(`/tasks/${id}/spaces/${enc(mid)}/${enc(space)}`, `/todos/${id}/spaces/${enc(mid)}/${enc(space)}`, {
    method: "PUT",
    headers: taskOwnerHeaders(id),
  });
}
