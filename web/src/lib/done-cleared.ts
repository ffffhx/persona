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

const MAX_BULK_RESULT_ACKS = 50;
const storageKey = () => `persona.done-cleared:${BASE}:${credentialEpoch()}`;

export interface DoneClearedState {
  /** Per-task exact completion signatures (used for single clears and timeless entries). */
  items: Readonly<Record<string, string>>;
  /** Per-manager "clear all" watermarks (ms): any completed task with doneAt <= watermark is cleared in O(1) space. */
  clearedAllAt: Readonly<Record<string, number>>;
}

export type DoneClearedMap = DoneClearedState | Readonly<Record<string, string>>;

export interface DoneClearTarget {
  todo: Todo;
  signature: string;
  doneAt?: number;
}

const EMPTY_STATE: DoneClearedState = { items: {}, clearedAllAt: {} };

let cachedKey = "";
let snapshot: DoneClearedState = EMPTY_STATE;
const listeners = new Set<() => void>();

function normalizeState(raw: unknown): DoneClearedState {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return EMPTY_STATE;
  const obj = raw as Record<string, unknown>;
  if ("items" in obj || "clearedAllAt" in obj) {
    const items: Record<string, string> = {};
    if (obj.items && typeof obj.items === "object" && !Array.isArray(obj.items)) {
      for (const [k, v] of Object.entries(obj.items as Record<string, unknown>)) {
        if (typeof v === "string") items[k] = v;
      }
    }
    const clearedAllAt: Record<string, number> = {};
    if (obj.clearedAllAt && typeof obj.clearedAllAt === "object" && !Array.isArray(obj.clearedAllAt)) {
      for (const [k, v] of Object.entries(obj.clearedAllAt as Record<string, unknown>)) {
        if (typeof v === "number" && Number.isFinite(v)) clearedAllAt[k] = v;
      }
    }
    return { items, clearedAllAt };
  }
  // Backward compatibility with flat Record<string, string> format.
  const items: Record<string, string> = {};
  for (const [k, v] of Object.entries(obj)) {
    if (typeof v === "string") items[k] = v;
  }
  return { items, clearedAllAt: {} };
}

function readFromStorage(key: string): DoneClearedState {
  try {
    const raw = localStorage.getItem(key);
    if (!raw) return EMPTY_STATE;
    return normalizeState(JSON.parse(raw));
  } catch {
    return EMPTY_STATE;
  }
}

function ensureLoaded(): DoneClearedState {
  const key = storageKey();
  if (key !== cachedKey) {
    cachedKey = key;
    snapshot = readFromStorage(key);
  }
  return snapshot;
}

function persist(next: DoneClearedState) {
  const key = storageKey();
  cachedKey = key;
  snapshot = next;
  const empty = Object.keys(next.items).length === 0 && Object.keys(next.clearedAllAt).length === 0;
  try {
    if (empty) localStorage.removeItem(key);
    else localStorage.setItem(key, JSON.stringify(next));
  } catch {
    // Keep the in-memory cleared state if storage is unavailable or exceeds browser quota.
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

function parseMs(at?: string | null): number {
  if (!at) return 0;
  const v = Date.parse(at);
  return Number.isNaN(v) ? 0 : v;
}

export function doneClearKey(todo: Pick<Todo, "id" | "manager">): string {
  return `${todo.manager || ""}:${todo.id}`;
}

/** Completion-round timestamp (ms) used for O(1) "clear all" watermarks. Deliberately ignores
 *  unrelated metadata timestamps like seen_at or updated_at so metadata updates never resurrect cleared tasks. */
export function doneTimestamp(todo: Todo, agents: readonly Session[] = [], retired: readonly Session[] = []): number {
  const review = latestReview(todo.supervision);
  let latest = Math.max(
    parseMs(todo.reopened_at),
    parseMs(todo.done_at),
    parseMs(review?.at),
    parseMs(todo.delivery?.at),
    parseMs(todo.ask?.asked_at),
    parseMs(todo.check?.at),
  );
  if (!(todo.task_results?.length)) {
    for (const s of [...agents, ...retired]) {
      latest = Math.max(latest, parseMs(s.work?.turn_at));
    }
  }
  return latest;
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

export function getDoneCleared(): DoneClearedState {
  return ensureLoaded();
}

export function useDoneCleared(): DoneClearedState {
  return useSyncExternalStore(
    (listener) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    getDoneCleared,
    getDoneCleared,
  );
}

export function isDoneCleared(
  cleared: DoneClearedMap | undefined,
  todo: Pick<Todo, "id" | "manager">,
  signature: string,
  doneAt = 0,
): boolean {
  if (!cleared) return false;
  const state = normalizeState(cleared);
  if (state.items[doneClearKey(todo)] === signature) return true;
  const watermark = state.clearedAllAt[todo.manager || ""];
  return watermark !== undefined && doneAt > 0 && doneAt <= watermark;
}

function syncServerSeen(items: readonly DoneClearTarget[]) {
  const canSeen = todoSeenOn(getState().features);
  const defManager = defaultManager();
  let seenCalls = 0;
  let resultAcks = 0;
  for (const { todo } of items) {
    const unreadResults = (todo.task_results ?? []).filter((r) => !r.seen && r.text.trim());
    for (const r of unreadResults) {
      if (resultAcks >= MAX_BULK_RESULT_ACKS) break;
      resultAcks++;
      readResult(todo, r.id);
    }
    if (!unreadResults.length && canSeen && !todo.seen_at && (!todo.manager || todo.manager === defManager) && seenCalls < 20) {
      seenCalls++;
      void setTodoSeen(todo.id, true).catch(() => {});
    }
  }
}

/** Clears one or more specific completed tasks by exact completion signature (no arbitrary 2,000-item truncation). */
export function clearDoneTasks(items: readonly DoneClearTarget[]) {
  if (!items.length) return;
  const current = ensureLoaded();
  const nextItems: Record<string, string> = { ...current.items };
  for (const { todo, signature } of items) {
    nextItems[doneClearKey(todo)] = signature;
  }
  persist({ items: nextItems, clearedAllAt: current.clearedAllAt });
  syncServerSeen(items);
}

/** Clears all currently visible completed tasks in O(1) storage per manager via completion-timestamp watermarks,
 *  so clearing thousands of items never truncates or resurrects after page reload. Timeless items still keep exact keys. */
export function clearAllDoneTasks(items: readonly DoneClearTarget[]) {
  if (!items.length) return;
  const current = ensureLoaded();
  const nextItems: Record<string, string> = { ...current.items };
  const nextWatermarks: Record<string, number> = { ...current.clearedAllAt };
  for (const item of items) {
    const manager = item.todo.manager || "";
    const at = item.doneAt ?? doneTimestamp(item.todo);
    if (at > 0) {
      nextWatermarks[manager] = Math.max(nextWatermarks[manager] ?? 0, at);
      delete nextItems[doneClearKey(item.todo)];
    } else {
      nextItems[doneClearKey(item.todo)] = item.signature;
    }
  }
  persist({ items: nextItems, clearedAllAt: nextWatermarks });
  syncServerSeen(items);
}

/** Test helper: clears both in-memory cache and current storage entry. */
export function resetDoneCleared() {
  const key = storageKey();
  cachedKey = "";
  snapshot = EMPTY_STATE;
  try { localStorage.removeItem(key); } catch { /* ignore */ }
  listeners.forEach((l) => l());
}
