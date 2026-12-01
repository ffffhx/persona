// Persistent cleared state for the "Done" status capsule (Sidebar & Chat dock).
// Clearing removes completed entries from the Done capsule without deleting the
// to-do or its conversation history. Entries stay cleared across reloads until
// the to-do is reopened or produces a new completion round / task result.
import { useSyncExternalStore } from "react";
import { BASE } from "./base";
import { credentialEpoch } from "./credential-epoch";
import { defaultManager } from "./manager-choice";
import { getState } from "./store";
import { latestReview } from "./supervision";
import { readResult } from "./task-result-read";
import { setTodoSeen, todoSeenOn } from "./todo-seen";
import type { Todo } from "./todos";
import type { Session } from "./types";

const MAX_CLEARED = 2000;
const storageKey = () => `persona.done-cleared:${BASE}:${credentialEpoch()}`;

export type DoneClearedMap = Readonly<Record<string, string>>;

let cachedKey = "";
let snapshot: Record<string, string> = {};
const listeners = new Set<() => void>();

function readFromStorage(key: string): Record<string, string> {
  try {
    const raw = localStorage.getItem(key);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
    const out: Record<string, string> = {};
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof v === "string") out[k] = v;
    }
    return out;
  } catch {
    return {};
  }
}

function ensureLoaded(): Record<string, string> {
  const key = storageKey();
  if (key !== cachedKey) {
    cachedKey = key;
    snapshot = readFromStorage(key);
  }
  return snapshot;
}

function persist(next: Record<string, string>) {
  const key = storageKey();
  const entries = Object.entries(next);
  const bounded = entries.length > MAX_CLEARED ? Object.fromEntries(entries.slice(entries.length - MAX_CLEARED)) : next;
  cachedKey = key;
  snapshot = bounded;
  try {
    if (Object.keys(bounded).length === 0) localStorage.removeItem(key);
    else localStorage.setItem(key, JSON.stringify(bounded));
  } catch {
    // Keep the in-memory cleared set if storage is unavailable or full.
  }
  listeners.forEach((l) => l());
}

if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key === storageKey()) {
      cachedKey = "";
      ensureLoaded();
      listeners.forEach((l) => l());
    }
  });
}

export function doneClearKey(todo: Pick<Todo, "id" | "manager">): string {
  return `${todo.manager || ""}:${todo.id}`;
}

/** Stable signature of the completion round shown in the Done capsule. Unrelated
 *  metadata changes (like seen_at or updated_at) do not change it, while a reopen,
 *  a new review/close, or a newly published task_result does. */
export function doneSignature(todo: Todo, agents: readonly Session[] = [], retired: readonly Session[] = []): string {
  const review = latestReview(todo.supervision);
  const resultIds = (todo.task_results ?? []).map((r) => r.id).sort();
  const legacyTurns = resultIds.length
    ? []
    : [...agents, ...retired]
        .map((s) => s.work?.turn_at || "")
        .filter(Boolean)
        .sort();
  return JSON.stringify([
    todo.reopened_at || "",
    todo.done_at || "",
    todo.done_by || "",
    todo.supervision?.state || "",
    review?.at || "",
    review?.verdict || "",
    todo.delivery?.state || "",
    todo.delivery?.at || "",
    todo.ask?.outcome || "",
    todo.ask?.asked_at || "",
    todo.check?.verdict || "",
    todo.check?.at || "",
    resultIds,
    legacyTurns.at(-1) || "",
  ]);
}

export function getDoneCleared(): DoneClearedMap {
  return ensureLoaded();
}

export function useDoneCleared(): DoneClearedMap {
  return useSyncExternalStore(
    (listener) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    getDoneCleared,
    getDoneCleared,
  );
}

export function isDoneCleared(cleared: DoneClearedMap | undefined, todo: Pick<Todo, "id" | "manager">, signature: string): boolean {
  if (!cleared) return false;
  return cleared[doneClearKey(todo)] === signature;
}

/** Clears one or more completed tasks from the Done capsule and persists the
 *  cleared watermarks locally while also acknowledging unread task_results / seen_at. */
export function clearDoneTasks(items: readonly { todo: Todo; signature: string }[]) {
  if (!items.length) return;
  const current = ensureLoaded();
  const next: Record<string, string> = { ...current };
  for (const { todo, signature } of items) {
    next[doneClearKey(todo)] = signature;
  }
  persist(next);

  const canSeen = todoSeenOn(getState().features);
  const defManager = defaultManager();
  let seenCalls = 0;
  for (const { todo } of items) {
    const unreadResults = (todo.task_results ?? []).filter((r) => !r.seen && r.text.trim());
    for (const r of unreadResults) {
      readResult(todo, r.id);
    }
    if (!unreadResults.length && canSeen && !todo.seen_at && (!todo.manager || todo.manager === defManager) && seenCalls < 20) {
      seenCalls++;
      void setTodoSeen(todo.id, true).catch(() => {});
    }
  }
}

/** Test helper: clears both in-memory cache and current storage entry. */
export function resetDoneCleared() {
  const key = storageKey();
  cachedKey = "";
  snapshot = {};
  try { localStorage.removeItem(key); } catch { /* ignore */ }
  listeners.forEach((l) => l());
}
