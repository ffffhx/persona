import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { observeResult, readResult } from "../../lib/task-result-read";
import type { TaskResult, Todo } from "../../lib/todos";

function Result({ todo, result }: { todo: Todo; result: TaskResult }) {
  const body = useRef<HTMLParagraphElement>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (!body.current || result.seen) return;
    const onError = (event: Event) => {
      if ((event as CustomEvent).detail.result === result.id) setFailed(true);
    };
    window.addEventListener("persona:result-read-error", onError);
    const stop = observeResult(body.current, () => readResult(todo, result.id));
    return () => { stop?.(); window.removeEventListener("persona:result-read-error", onError); };
  }, [todo, result]);
  return <article className="border-b border-line px-3 py-2" data-task-result={result.id}>
    <p className="whitespace-pre-wrap break-words" ref={body}>{result.text}</p>
    {!result.seen && <button type="button" className="text-xs text-accent" onClick={() => readResult(todo, result.id)}>
      {t(failed ? "sidebar-task-results.retry" : "sidebar-task-results.mark")}
    </button>}
  </article>;
}

export default function TaskResultReads({ todo }: { todo: Todo }) {
  const [open, setOpen] = useState(false);
  const readable = todo.task_results?.filter(r => r.text.trim());
  if (!readable?.length) return null;
  return <details onToggle={e => setOpen(e.currentTarget.open)} className="max-h-64 overflow-y-auto text-sm">
    <summary className="cursor-pointer px-3 py-2">{t("sidebar-task-results.results")}</summary>
    {open && readable.map(result => <Result key={result.id} todo={todo} result={result} />)}
  </details>;
}
