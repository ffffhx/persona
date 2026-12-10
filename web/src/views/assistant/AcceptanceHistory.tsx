import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { stampedHeaders } from "../../lib/manager-choice";
import { refreshTodos } from "../../lib/store";
import { Button, Dialog, toast } from "../../ui/atoms";

interface Notice {
  id: string;
  title: string;
  outcome: "done" | "cannot";
  asked_at: string;
  folded: boolean;
  reason?: string;
}

interface History {
  items: Notice[];
  min_age_days: number;
  fold_after_days: number;
}

const batchLimit = 1000;

// Mount a new preview for every opening and owner. Only rounds in that preview can be acknowledged.
export function AcceptanceHistory({ manager }: { manager: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return <HistoryEntry key={JSON.stringify([owner, manager])} owner={owner} manager={manager} />;
}

function HistoryEntry({ manager, owner }: { manager: string; owner: string }) {
  const [open, setOpen] = useState(false);
  return <>
    <Button onClick={() => setOpen(true)}>{t("sidebar-task-results.history")}</Button>
    {open && <HistoryDialog manager={manager} owner={owner} onClose={() => setOpen(false)} />}
  </>;
}

function HistoryDialog({ manager, owner, onClose }: { manager: string; owner: string; onClose: () => void }) {
  const [preview, setPreview] = useState<History>();
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const busy = useRef(false);
  useEffect(() => {
    const controller = new AbortController();
    api<History>("/acceptance/history", { headers: stampedHeaders(manager), signal: controller.signal })
      .then(data => { if (!controller.signal.aborted) setPreview(data); })
      .catch(e => { if (!controller.signal.aborted) setError(errorText(e)); });
    return () => controller.abort();
  }, [manager]);
  const batch = preview?.items.slice(0, batchLimit) ?? [];
  const done = batch.filter(item => item.outcome === "done").length;
  const folded = batch.filter(item => item.folded).length;
  const read = async () => {
    if (!batch.length || busy.current || owner !== credentialOwner()) return;
    busy.current = true;
    setSaving(true);
    setError("");
    try {
      const result = await api<{ marked: number; skipped: number }>("/acceptance/history/read", {
        method: "POST", headers: stampedHeaders(manager), json: { items: batch.map(({ id, asked_at }) => ({ id, asked_at })) },
      });
      if (owner !== credentialOwner()) return;
      void refreshTodos();
      toast(t("sidebar-task-results.history_result", result));
      onClose();
    } catch (e) {
      setError(errorText(e));
    } finally {
      busy.current = false;
      setSaving(false);
    }
  };
  return <Dialog open title={t("sidebar-task-results.history")} onClose={() => { if (!busy.current) onClose(); }}
    footer={<>
      <Button disabled={saving} onClick={onClose}>{t("common.cancel")}</Button>
      {batch.length > 0 && <Button busy={saving} tone="primary" onClick={() => void read()}>
        {t("sidebar-task-results.history_confirm", { n: batch.length })}
      </Button>}
    </>}>
    {!preview && !error && <p role="status">{t("common.loading")}</p>}
    {error && <p role="alert" className="text-sm text-attention">{error}</p>}
    {preview && <div className="space-y-3 text-sm">
      <p>{t("sidebar-task-results.history_scope", { days: preview.min_age_days })}</p>
      {batch.length === 0 ? <p>{t("sidebar-task-results.history_empty")}</p> : <>
        <p>{t("sidebar-task-results.history_counts", { done, cannot: batch.length - done })}</p>
        {preview.items.length > batch.length && <p>{t("sidebar-task-results.history_limit", { total: preview.items.length, n: batch.length })}</p>}
        <NoticeList items={batch.filter(item => !item.folded)} />
        {folded > 0 && <details>
          <summary className="cursor-pointer text-ink-2">{t("sidebar-task-results.history_folded", { days: preview.fold_after_days, n: folded })}</summary>
          <NoticeList items={batch.filter(item => item.folded)} />
        </details>}
      </>}
    </div>}
  </Dialog>;
}

function NoticeList({ items }: { items: Notice[] }) {
  if (!items.length) return null;
  return <ul className="divide-y divide-line">{items.map(item =>
    <li key={item.id} className="flex items-baseline gap-2 py-1.5">
      <div className="min-w-0 flex-1 break-words">
        {item.title}
        {item.reason && <p className="whitespace-pre-line text-label text-ink-2">{item.reason}</p>}
      </div>
      <span className="shrink-0 text-label text-ink-2">{t(item.outcome === "done" ? "sidebar-task-results.history_done" : "sidebar-task-results.history_cannot")}</span>
    </li>)}</ul>;
}
