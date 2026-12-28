import { useSyncExternalStore } from "react";
import { formatDate, t } from "../../i18n";
import { api, credentialOwner, enc, errorText } from "../../lib/api";
import { defaultManager, stampedHeaders, sameManager } from "../../lib/manager-choice";
import { useRoster } from "../../lib/managers";
import { getState, hubHas, putTodo, refreshTodos, useStore } from "../../lib/store";
import { activeDecisionLater, laterRound, type Todo, type TodoDecisionLater } from "../../lib/todos";
import { Button, toast } from "../../ui/atoms";
import { resolveTargetTasksCapability } from "./target-capability";

// Active decision-later writes keyed by (owner, route kind, manager, id, round) so rapid clicks,
// separate mounted views, and detached toast Undo actions deduplicate per target without blocking
// or leaking busy state across other tasks, rounds, or accounts.
const activeWrites = new Map<string, number>();
const writeListeners = new Set<() => void>();
let writeSeq = 0;

function notifyWrites() {
  writeListeners.forEach((listener) => listener());
}

function subscribeWrites(listener: () => void) {
  writeListeners.add(listener);
  return () => { writeListeners.delete(listener); };
}

function writeScopeKey(owner: string, core: boolean, manager: string, id?: string, round?: string): string {
  return id && round ? `${owner}\0${core ? "tasks" : "todos"}\0${manager}\0${id}\0${round}` : "";
}

function resumeTime(later: TodoDecisionLater) {
  return formatDate(later.later_until, { dateStyle: "medium", timeStyle: "short" });
}

/** The quiet line of a decision put aside with Later: when it shows again. */
export function decisionLaterLine(later: TodoDecisionLater): string {
  return t("assistant-task-actions.later_until", { time: resumeTime(later) });
}

/** Acknowledged writes and the toast share one owner, manager and round, even after the caller unmounts. */
export function useDecisionLater({
  id, manager: ownerManager, round, core, onSaved, onPending,
}: {
  id?: string;
  manager?: string;
  round?: string;
  core?: { canWrite: boolean };
  onSaved?: (value: TodoDecisionLater | undefined) => void;
  onPending?: (pending: boolean) => void;
}) {
  const supported = useStore((s) => core ? core.canWrite : hubHas(s.features, "todo_decision_later"));
  const owner = credentialOwner();
  const manager = ownerManager || defaultManager();
  const scopeKey = writeScopeKey(owner, Boolean(core), manager, id, round);
  const busy = useSyncExternalStore(
    subscribeWrites,
    () => Boolean(scopeKey && activeWrites.has(scopeKey)),
    () => false,
  );
  const admission = {
    get current() {
      return !scopeKey || activeWrites.has(scopeKey);
    },
  };
  const current = () => credentialOwner() === owner;

  function saved(value: TodoDecisionLater | undefined, receipt?: TodoDecisionLater) {
    if (!current()) return;
    const row = getState().todos.find((todo) => todo.id === id && sameManager(todo.manager, manager));
    if (row && laterRound(row) === round && (!receipt || row.decision_later?.receipt === receipt.receipt)) {
      putTodo({ ...row, decision_later: value });
    }
    onSaved?.(value);
    void refreshTodos();
  }

  async function write(receipt?: TodoDecisionLater) {
    if (!supported || admission.current || !id || !round || !current()) return;
    const token = ++writeSeq;
    activeWrites.set(scopeKey, token);
    notifyWrites();
    if (!receipt) onPending?.(true);
    const path = `/${core ? "tasks" : "todos"}/${enc(id)}/decision-later`;
    try {
      if (receipt) {
        await api(path, {
          method: "DELETE", json: { round_at: receipt.round_at, receipt: receipt.receipt },
          headers: stampedHeaders(manager), isAuthContextCurrent: current,
        });
        saved(undefined, receipt);
      } else {
        const value = await api<TodoDecisionLater>(path, {
          method: "PUT", json: { round_at: round }, headers: stampedHeaders(manager), isAuthContextCurrent: current,
        });
        if (!current()) return;
        saved(value);
        toast(t("assistant-task-actions.later_until", { time: resumeTime(value) }), "ok", {
          label: t("assistant-task-actions.undo_dismiss"),
          durationMs: 8000,
          run: () => write(value),
        });
      }
    } catch (error) {
      if (current()) {
        toast(t(receipt ? "assistant-task-actions.later_restore_failed" : "assistant-task-actions.later_save_failed",
          { error: errorText(error) }), "error");
        void refreshTodos();
      }
    } finally {
      if (current() && !receipt) onPending?.(false);
      if (activeWrites.get(scopeKey) === token) {
        activeWrites.delete(scopeKey);
        notifyWrites();
      }
    }
  }

  return { canDefer: supported && Boolean(id && round), busy, defer: () => void write(), resume: (receipt: TodoDecisionLater) => void write(receipt) };
}

/** `compact` is a list row's line: the row's smaller type, and the full touch height only on a touch screen. */
export function DecisionLaterNotice({ later, busy, onResume, compact = false }: { later: TodoDecisionLater; busy: boolean; onResume?: () => void; compact?: boolean }) {
  return (
    <div data-testid="decision-later-notice" className={compact
      ? "flex min-w-0 flex-wrap items-center gap-x-2 rounded-control bg-inset pl-2"
      : "flex min-w-0 flex-wrap items-center gap-x-3 rounded-control bg-inset px-3 py-1"}>
      <p className={compact ? "min-w-0 flex-1 py-1 text-submeta text-ink-2" : "min-w-0 flex-1 text-meta text-ink-2"}>
        {decisionLaterLine(later)}
      </p>
      {onResume && <Button tone="quiet" size={compact ? "sm" : undefined} busy={busy}
        className={compact ? "pointer-coarse:min-h-11" : "min-h-11"} onClick={onResume}>
        {t("assistant-task-actions.later_resume")}
      </Button>}
    </div>
  );
}

/** The to-dos whose current decision the owner put aside with Later, by the hub's receipt (activeDecisionLater):
 *  a Tasks list row carries no decision round itself, so its page reads them once for all its rows. */
export function usePostponedDecisions(): readonly Todo[] {
  return useStore((s) => s.todos.filter((todo) => activeDecisionLater(todo)));
}

/** A row's to-do among the postponed ones: the same id on the same manager. */
export function postponedDecision(postponed: readonly Todo[], id: string, manager: string | undefined): Todo | undefined {
  return postponed.find((todo) => todo.id === id && sameManager(todo.manager, manager));
}

/** A Tasks row's postponed decision: when it shows again, and Show now through the row's own manager. The gate is the
 *  detail's: that manager takes Core Task writes and offers the Later routes; without them there is no `resume` and
 *  the line stays. */
export function useTaskRowDecisionLater({ todo, manager, onSaved }: { todo: Todo; manager?: string; onSaved?: () => void }) {
  const roster = useRoster();
  const target = manager?.trim() || roster?.default;
  const canWrite = resolveTargetTasksCapability({ roster, linkManager: target }).canWrite &&
    roster?.managers.some((m) => m.id === target && m.online && m.tasks_decision_later_v1 === true) === true;
  const later = activeDecisionLater(todo);
  const deferral = useDecisionLater({ id: todo.id, manager: target, round: laterRound(todo), core: { canWrite }, onSaved });
  return { later, busy: deferral.busy, resume: later && deferral.canDefer ? () => deferral.resume(later) : undefined };
}
