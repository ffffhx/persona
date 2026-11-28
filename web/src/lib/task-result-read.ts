import { api, ApiError, enc } from "./api";
import { credentialEpoch } from "./credential-epoch";
import { BASE } from "./base";
import { defaultManager, stampedHeaders } from "./manager-choice";
import { confirmTaskResult, getState, pendingTodoSnapshot } from "./store";
import type { Todo } from "./todos";

type Receipt = { owner: string; manager: string; todo: string; result: string };
const prefix = `persona.task-result-read:${BASE}:`;
const inflight = new Set<string>();
const waiting = new Map<string, Receipt>();
const keyOf = (r: Receipt) => prefix + JSON.stringify([r.owner, r.manager, r.todo, r.result]);

export function readResult(todo: Todo, id: string) {
  if (!todo.task_results?.some(r => r.id === id && r.text.trim() && !r.seen)) return;
  const receipt = { owner: credentialEpoch(), manager: todo.manager || defaultManager(), todo: todo.id, result: id };
  const key = keyOf(receipt);
  waiting.set(key, receipt);
  try { localStorage.setItem(key, JSON.stringify(receipt)); } catch { /* in-memory retry while storage is unavailable */ }
  void submit(receipt);
}

function forget(key: string) {
  waiting.delete(key);
  try { localStorage.removeItem(key); } catch { /* storage is optional */ }
}

async function submit(receipt: Receipt) {
  const key = keyOf(receipt);
  if (receipt.owner !== credentialEpoch()) return;
  if (inflight.has(key)) return;
  const current = () => getState().todos.find(t => t.id === receipt.todo && (t.manager || defaultManager()) === receipt.manager);
  const todo = current();
  if (!todo) return;
  if (todo.task_results?.find(r => r.id === receipt.result)?.seen) return forget(key);
  inflight.add(key);
  try {
    const ack = await api<{ result_id: string }>(`/todos/${enc(receipt.todo)}/results/${enc(receipt.result)}/seen`,
      { method: "PUT", headers: stampedHeaders(receipt.manager) });
    if (ack.result_id !== receipt.result) throw new Error("unexpected result receipt");
    if (receipt.owner !== credentialEpoch()) return;
    // The list already on the wire may include a sibling publication. Apply it before closing the unread row.
    await pendingTodoSnapshot();
    if (receipt.owner !== credentialEpoch()) return;
    confirmTaskResult(receipt.manager, receipt.todo, ack.result_id);
    forget(key);
  } catch (error) {
    window.dispatchEvent(new CustomEvent("persona:result-read-error", { detail: receipt }));
    if (error instanceof ApiError && [401, 403, 404].includes(error.status)) {
      const { toast } = await import("../ui/atoms");
      toast(error.message, "error");
      forget(key);
    }
  } finally {
    inflight.delete(key);
  }
}

export function retryResultReads() {
  try {
    for (let i = 0; i < localStorage.length; ++i) {
      const key = localStorage.key(i);
      if (!key?.startsWith(prefix)) continue;
      const r = JSON.parse(localStorage.getItem(key) || "null") as Receipt | null;
      if (r && key === keyOf(r)) waiting.set(key, r);
    }
  } catch { /* the live page still owns its in-memory retries */ }
  for (const receipt of waiting.values()) void submit(receipt);
}

// A tracked node represents one actual result. A hidden tab or a sibling
// outside its scroll container cannot acknowledge anything.
export function observeResult(el: Element, visible: () => void) {
  if (typeof IntersectionObserver === "undefined") return;
  let inside = false;
  const check = () => {
    if (inside && !document.hidden && el.isConnected && !el.closest("[hidden],[inert],[aria-hidden=true]")) visible();
  };
  const observer = new IntersectionObserver(entries => {
    inside = entries.some(e => e.isIntersecting && e.intersectionRect.height > 0 && e.intersectionRect.width > 0);
    check();
  });
  observer.observe(el);
  document.addEventListener("visibilitychange", check);
  return () => { observer.disconnect(); document.removeEventListener("visibilitychange", check); };
}
