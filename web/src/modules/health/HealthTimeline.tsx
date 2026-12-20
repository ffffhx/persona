// Symptoms, visits, medications, vaccines & notes reverse-chronological timeline for /health.
import { useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { Button, cx, Dialog, IconButton, toast } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { Empty, Field, IconTile, inputClass, Tag, textareaClass } from "../../views/assistant/parts";
import {
  createHealthEvent,
  deleteHealthEvent,
  EVENT_KINDS,
  EVENT_SEVERITIES,
  EVENT_SOURCES,
  updateHealthEvent,
  type HealthEvent,
  type HealthEventInput,
  type HealthEventKind,
  type HealthMedication,
  type HealthSeverity,
} from "./health-api";

const KIND_ICON: Record<HealthEventKind, { icon: IconName; tone: "accent" | "red" | "muted" | "green" | "orange" }> = {
  symptom: { icon: "thermometer", tone: "orange" },
  visit: { icon: "heart", tone: "accent" },
  medication: { icon: "tag", tone: "green" },
  checkup: { icon: "activity", tone: "accent" },
  vaccine: { icon: "shield", tone: "green" },
  note: { icon: "pencil", tone: "muted" },
};

function kindLabel(kind: HealthEventKind): string {
  switch (kind) {
    case "symptom": return t("health.kind_symptom");
    case "visit": return t("health.kind_visit");
    case "medication": return t("health.kind_medication");
    case "checkup": return t("health.kind_checkup");
    case "vaccine": return t("health.kind_vaccine");
    case "note": return t("health.kind_note");
  }
}

function severityLabel(sev: HealthSeverity): string {
  switch (sev) {
    case "mild": return t("health.severity_mild");
    case "moderate": return t("health.severity_moderate");
    case "severe": return t("health.severity_severe");
  }
}

function sourceLabel(src: string): string {
  switch (src) {
    case "chat":
    case "main_chat":
      return t("health.source_main_chat");
    case "doubao": return t("health.source_doubao");
    case "1password": return t("health.source_1password");
    case "manual": return t("health.source_manual");
    case "import": return t("health.source_import");
    default: return src;
  }
}

function toRfc3339(local: string): string {
  const raw = local.trim();
  if (!raw) return new Date().toISOString();
  const parsed = new Date(raw);
  return Number.isNaN(parsed.getTime()) ? new Date().toISOString() : parsed.toISOString();
}

function formatOccurredAt(iso: string): string {
  if (!iso) return "";
  if (iso.length >= 16 && iso.includes("T")) return `${iso.slice(0, 10)} ${iso.slice(11, 16)}`;
  return iso.slice(0, 10);
}

function toDatetimeLocal(iso?: string): string {
  if (!iso) {
    const now = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}T${pad(now.getHours())}:${pad(now.getMinutes())}`;
  }
  if (iso.includes("T")) return iso.slice(0, 16);
  return `${iso.slice(0, 10)}T09:00`;
}

interface EventFormState {
  occurred_at: string;
  kind: HealthEventKind;
  title: string;
  severity: HealthSeverity | "";
  temperature_c: string;
  symptoms: string;
  medications: HealthMedication[];
  hospital_or_doctor: string;
  diagnosis: string;
  follow_up_date: string;
  source: string;
  notes: string;
}

function emptyForm(): EventFormState {
  return {
    occurred_at: toDatetimeLocal(),
    kind: "symptom",
    title: "",
    severity: "",
    temperature_c: "",
    symptoms: "",
    medications: [],
    hospital_or_doctor: "",
    diagnosis: "",
    follow_up_date: "",
    source: "manual",
    notes: "",
  };
}

function eventToForm(ev: HealthEvent): EventFormState {
  return {
    occurred_at: toDatetimeLocal(ev.occurred_at),
    kind: ev.kind,
    title: ev.title,
    severity: ev.severity ?? "",
    temperature_c: typeof ev.temperature_c === "number" ? String(ev.temperature_c) : "",
    symptoms: (ev.symptoms ?? []).join(", "),
    medications: (ev.medications ?? []).map((m) => ({ ...m })),
    hospital_or_doctor: ev.hospital_or_doctor ?? "",
    diagnosis: ev.diagnosis ?? "",
    follow_up_date: ev.follow_up_date ?? "",
    source: ev.source ?? "manual",
    notes: ev.notes ?? "",
  };
}

export function HealthTimeline({
  events,
  onChange,
}: {
  events: HealthEvent[];
  onChange: () => Promise<void>;
}) {
  const [kindFilter, setKindFilter] = useState<HealthEventKind | "all">("all");
  const [query, setQuery] = useState("");
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [form, setForm] = useState<EventFormState>(emptyForm);
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState<HealthEvent | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return events.filter((ev) => {
      if (kindFilter !== "all" && ev.kind !== kindFilter) return false;
      if (!q) return true;
      const haystack = [
        ev.title,
        ev.diagnosis,
        ev.hospital_or_doctor,
        ev.notes,
        ...(ev.symptoms ?? []),
        ...(ev.medications ?? []).map((m) => `${m.name} ${m.dose ?? ""}`),
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();
      return haystack.includes(q);
    });
  }, [events, kindFilter, query]);

  const openAdd = () => {
    setEditingId(null);
    setForm(emptyForm());
    setDialogOpen(true);
  };

  const openEdit = (ev: HealthEvent) => {
    setEditingId(ev.id);
    setForm(eventToForm(ev));
    setDialogOpen(true);
  };

  const setField = <K extends keyof EventFormState>(k: K, v: EventFormState[K]) => {
    setForm((cur) => ({ ...cur, [k]: v }));
  };

  const addMed = () => {
    setForm((cur) => ({ ...cur, medications: [...cur.medications, { name: "", dose: "", frequency: "" }] }));
  };

  const updateMed = (idx: number, patch: Partial<HealthMedication>) => {
    setForm((cur) => ({
      ...cur,
      medications: cur.medications.map((m, i) => (i === idx ? { ...m, ...patch } : m)),
    }));
  };

  const removeMed = (idx: number) => {
    setForm((cur) => ({ ...cur, medications: cur.medications.filter((_, i) => i !== idx) }));
  };

  const save = async () => {
    if (!form.title.trim()) return;
    setSaving(true);
    try {
      const tempNum = form.temperature_c.trim() ? Number(form.temperature_c.trim()) : null;
      const payload: HealthEventInput = {
        occurred_at: toRfc3339(form.occurred_at),
        kind: form.kind,
        title: form.title.trim(),
        severity: form.severity || undefined,
        temperature_c: tempNum !== null && Number.isFinite(tempNum) ? tempNum : null,
        symptoms: form.symptoms
          .split(/[\n,;]+/)
          .map((s) => s.trim())
          .filter(Boolean),
        medications: form.medications
          .map((m) => ({ name: m.name.trim(), dose: m.dose?.trim() || undefined, frequency: m.frequency?.trim() || undefined }))
          .filter((m) => m.name),
        hospital_or_doctor: form.hospital_or_doctor.trim() || undefined,
        diagnosis: form.diagnosis.trim() || undefined,
        follow_up_date: form.follow_up_date.trim() || undefined,
        source: form.source || "manual",
        notes: form.notes.trim() || undefined,
      };
      if (editingId) {
        await updateHealthEvent(editingId, payload);
        toast(t("health.event_updated"), "ok");
      } else {
        await createHealthEvent(payload);
        toast(t("health.event_created"), "ok");
      }
      setDialogOpen(false);
      await onChange();
    } catch (e) {
      toast(t("health.save_failed", { error: errorText(e) }), "error");
    } finally {
      setSaving(false);
    }
  };

  const confirmDelete = async () => {
    if (!deleting) return;
    setDeleteBusy(true);
    try {
      await deleteHealthEvent(deleting.id);
      toast(t("health.event_deleted", { title: deleting.title }), "ok");
      setDeleting(null);
      await onChange();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <div className="space-y-4" data-testid="health-timeline">
      {/* Toolbar */}
      <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label={t("health.filter_kind")}>
          <button
            type="button"
            onClick={() => setKindFilter("all")}
            aria-pressed={kindFilter === "all"}
            className={cx(
              "h-7 rounded-full px-2.5 text-[12px] font-medium transition-colors",
              kindFilter === "all" ? "bg-accent-tint text-accent-ink" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
            )}
          >
            {t("health.filter_all")}
          </button>
          {EVENT_KINDS.map((k) => (
            <button
              key={k}
              type="button"
              onClick={() => setKindFilter(k)}
              aria-pressed={kindFilter === k}
              className={cx(
                "h-7 rounded-full px-2.5 text-[12px] font-medium transition-colors",
                kindFilter === k ? "bg-accent-tint text-accent-ink" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
              )}
            >
              {kindLabel(k)}
            </button>
          ))}
        </div>

        <div className="flex items-center gap-2">
          <label className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-control bg-surface px-2.5 shadow-btn sm:w-52 sm:flex-none">
            <Icon name="search" size={13} className="shrink-0 text-ink-3" />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t("health.search_events_placeholder")}
              aria-label={t("health.search_events")}
              className="min-w-0 flex-1 bg-transparent text-[12.5px] text-ink outline-none placeholder:text-ink-3"
            />
            {query && <IconButton icon="x" label={t("health.clear")} size={20} iconSize={11} onClick={() => setQuery("")} />}
          </label>
          <Button tone="primary" icon="plus" onClick={openAdd} testId="health-add-event">
            {t("health.add_event")}
          </Button>
        </div>
      </div>

      {/* Event list */}
      {filtered.length === 0 ? (
        <div className="rounded-card bg-surface shadow-card">
          <Empty
            icon="activity"
            title={events.length === 0 ? t("health.events_empty_title") : t("health.events_no_match")}
            action={
              events.length === 0 ? (
                <Button tone="primary" icon="plus" onClick={openAdd}>{t("health.add_event")}</Button>
              ) : undefined
            }
          >
            {events.length === 0 ? t("health.events_empty_body") : t("health.events_no_match_body")}
          </Empty>
        </div>
      ) : (
        <div className="space-y-2.5">
          {filtered.map((ev) => {
            const visual = KIND_ICON[ev.kind] ?? KIND_ICON.note;
            const temp = typeof ev.temperature_c === "number" && Number.isFinite(ev.temperature_c) ? ev.temperature_c : null;
            const tempTone = temp !== null ? (temp >= 38 ? "red" : temp >= 37.3 ? "orange" : "neutral") : null;
            const sevTone = ev.severity === "severe" ? "red" : ev.severity === "moderate" ? "orange" : ev.severity === "mild" ? "green" : null;

            return (
              <article key={ev.id} className="rounded-card bg-surface p-4 shadow-card" data-testid={`health-event-${ev.id}`}>
                <div className="flex items-start gap-3">
                  <IconTile icon={visual.icon} tone={visual.tone} />
                  <div className="min-w-0 flex-1 space-y-2">
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <h3 className="text-[14px] font-semibold text-ink">{ev.title}</h3>
                          <Tag tone="neutral">{kindLabel(ev.kind)}</Tag>
                          {ev.severity && sevTone && <Tag tone={sevTone}>{severityLabel(ev.severity)}</Tag>}
                          {temp !== null && tempTone && (
                            <span
                              className={cx(
                                "inline-flex h-5 items-center gap-1 rounded-full px-2 text-[11px] font-medium tabular-nums",
                                tempTone === "red" ? "bg-red-tint text-red shadow-hairline" : tempTone === "orange" ? "bg-orange-tint text-orange" : "bg-field text-ink-2",
                              )}
                            >
                              <Icon name="thermometer" size={11} />
                              {`${temp.toFixed(1)}°C`}
                            </span>
                          )}
                        </div>
                        <div className="mt-1 flex flex-wrap items-center gap-2 text-[11.5px] text-ink-3 tabular-nums">
                          <span>{formatOccurredAt(ev.occurred_at)}</span>
                          {ev.source && (
                            <span className="inline-flex items-center rounded-full bg-inset px-1.5 py-0.5 text-[11px] text-ink-2">
                              {sourceLabel(ev.source)}
                            </span>
                          )}
                          {ev.follow_up_date && (
                            <span className="inline-flex items-center gap-1 rounded-full bg-accent-tint px-2 py-0.5 text-[11px] font-medium text-accent-ink">
                              <Icon name="calendar" size={11} />
                              {t("health.follow_up_tag", { date: ev.follow_up_date })}
                            </span>
                          )}
                        </div>
                      </div>
                      <div className="flex shrink-0 items-center gap-1">
                        <IconButton icon="pencil" label={t("health.edit")} size={26} iconSize={13} onClick={() => openEdit(ev)} />
                        <IconButton icon="trash" label={t("health.delete")} size={26} iconSize={13} onClick={() => setDeleting(ev)} />
                      </div>
                    </div>

                    {(ev.hospital_or_doctor || ev.diagnosis) && (
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[12.5px] text-ink-2">
                        {ev.hospital_or_doctor && (
                          <span className="inline-flex items-center gap-1">
                            <Icon name="location" size={12} className="text-ink-3" />
                            {ev.hospital_or_doctor}
                          </span>
                        )}
                        {ev.diagnosis && (
                          <span className="font-medium text-ink">
                            {t("health.diagnosis_prefix", { text: ev.diagnosis })}
                          </span>
                        )}
                      </div>
                    )}

                    {ev.symptoms && ev.symptoms.length > 0 && (
                      <div className="flex flex-wrap gap-1.5">
                        {ev.symptoms.map((s) => (
                          <Tag key={s} tone="orange">{s}</Tag>
                        ))}
                      </div>
                    )}

                    {ev.medications && ev.medications.length > 0 && (
                      <div className="flex flex-wrap gap-1.5">
                        {ev.medications.map((m, idx) => (
                          <span key={`${m.name}-${idx}`} className="inline-flex items-center gap-1 rounded-full bg-green-tint px-2.5 py-0.5 text-[11.5px] font-medium text-green">
                            {[m.name, m.dose, m.frequency].filter(Boolean).join(" · ")}
                          </span>
                        ))}
                      </div>
                    )}

                    {ev.notes && (
                      <p className="whitespace-pre-wrap text-[12.5px] leading-relaxed text-ink-2">{ev.notes}</p>
                    )}
                  </div>
                </div>
              </article>
            );
          })}
        </div>
      )}

      {/* Add / Edit Event Modal */}
      <Dialog
        open={dialogOpen}
        onClose={() => setDialogOpen(false)}
        title={editingId ? t("health.edit_event") : t("health.add_event")}
        width={560}
        footer={
          <>
            <Button tone="quiet" onClick={() => setDialogOpen(false)}>{t("common.cancel")}</Button>
            <Button tone="primary" busy={saving} disabled={!form.title.trim()} onClick={() => void save()} testId="health-event-save">
              {t("health.save")}
            </Button>
          </>
        }
      >
        <div className="space-y-3">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Field label={t("health.event_occurred_at")}>
              <input
                type="datetime-local"
                value={form.occurred_at}
                onChange={(e) => setField("occurred_at", e.target.value)}
                aria-label={t("health.event_occurred_at")}
                className={inputClass}
              />
            </Field>
            <Field label={t("health.event_kind")}>
              <select
                value={form.kind}
                onChange={(e) => setField("kind", e.target.value as HealthEventKind)}
                aria-label={t("health.event_kind")}
                className={inputClass}
              >
                {EVENT_KINDS.map((k) => (
                  <option key={k} value={k}>{kindLabel(k)}</option>
                ))}
              </select>
            </Field>
          </div>

          <Field label={t("health.event_title")}>
            <input
              value={form.title}
              onChange={(e) => setField("title", e.target.value)}
              placeholder={t("health.event_title_placeholder")}
              aria-label={t("health.event_title")}
              className={inputClass}
            />
          </Field>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <Field label={t("health.event_severity")}>
              <select
                value={form.severity}
                onChange={(e) => setField("severity", e.target.value as HealthSeverity | "")}
                aria-label={t("health.event_severity")}
                className={inputClass}
              >
                <option value="">{t("health.not_set")}</option>
                {EVENT_SEVERITIES.map((s) => (
                  <option key={s} value={s}>{severityLabel(s)}</option>
                ))}
              </select>
            </Field>
            <Field label={t("health.event_temperature")}>
              <input
                type="number"
                step="0.1"
                value={form.temperature_c}
                onChange={(e) => setField("temperature_c", e.target.value)}
                placeholder="37.2"
                aria-label={t("health.event_temperature")}
                className={cx(inputClass, "tabular-nums")}
              />
            </Field>
            <Field label={t("health.event_source")}>
              <select
                value={form.source}
                onChange={(e) => setField("source", e.target.value)}
                aria-label={t("health.event_source")}
                className={inputClass}
              >
                {EVENT_SOURCES.map((s) => (
                  <option key={s} value={s}>{sourceLabel(s)}</option>
                ))}
              </select>
            </Field>
          </div>

          <Field label={t("health.event_symptoms")} note={t("health.list_hint")}>
            <input
              value={form.symptoms}
              onChange={(e) => setField("symptoms", e.target.value)}
              aria-label={t("health.event_symptoms")}
              className={inputClass}
            />
          </Field>

          <div className="rounded-control bg-inset p-3 space-y-2">
            <div className="flex items-center justify-between">
              <span className="text-[12px] font-medium text-ink-2">{t("health.event_medications")}</span>
              <Button size="sm" tone="quiet" icon="plus" onClick={addMed}>{t("health.add_medication")}</Button>
            </div>
            {form.medications.map((m, idx) => (
              <div key={idx} className="flex items-center gap-1.5">
                <input
                  value={m.name}
                  onChange={(e) => updateMed(idx, { name: e.target.value })}
                  placeholder={t("health.med_name")}
                  aria-label={t("health.med_name")}
                  className={cx(inputClass, "flex-1")}
                />
                <input
                  value={m.dose ?? ""}
                  onChange={(e) => updateMed(idx, { dose: e.target.value })}
                  placeholder={t("health.med_dose")}
                  aria-label={t("health.med_dose")}
                  className={cx(inputClass, "w-24")}
                />
                <input
                  value={m.frequency ?? ""}
                  onChange={(e) => updateMed(idx, { frequency: e.target.value })}
                  placeholder={t("health.med_frequency")}
                  aria-label={t("health.med_frequency")}
                  className={cx(inputClass, "w-28")}
                />
                <IconButton icon="x" label={t("health.remove_row")} size={26} iconSize={12} onClick={() => removeMed(idx)} />
              </div>
            ))}
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Field label={t("health.event_hospital")}>
              <input
                value={form.hospital_or_doctor}
                onChange={(e) => setField("hospital_or_doctor", e.target.value)}
                aria-label={t("health.event_hospital")}
                className={inputClass}
              />
            </Field>
            <Field label={t("health.event_diagnosis")}>
              <input
                value={form.diagnosis}
                onChange={(e) => setField("diagnosis", e.target.value)}
                aria-label={t("health.event_diagnosis")}
                className={inputClass}
              />
            </Field>
          </div>

          <Field label={t("health.event_follow_up")}>
            <input
              type="date"
              value={form.follow_up_date}
              onChange={(e) => setField("follow_up_date", e.target.value)}
              aria-label={t("health.event_follow_up")}
              className={inputClass}
            />
          </Field>

          <Field label={t("health.event_notes")}>
            <textarea
              rows={3}
              value={form.notes}
              onChange={(e) => setField("notes", e.target.value)}
              aria-label={t("health.event_notes")}
              className={textareaClass}
            />
          </Field>
        </div>
      </Dialog>

      {/* Delete confirmation */}
      <Dialog
        open={deleting !== null}
        onClose={() => setDeleting(null)}
        title={t("health.delete_event_title")}
        footer={
          <>
            <Button tone="quiet" onClick={() => setDeleting(null)}>{t("common.cancel")}</Button>
            <Button tone="danger" icon="trash" busy={deleteBusy} onClick={() => void confirmDelete()} testId="health-event-delete-confirm">
              {t("health.delete")}
            </Button>
          </>
        }
      >
        <p className="text-[13px] leading-relaxed text-ink-2">
          {t("health.delete_event_body", { title: deleting?.title ?? "" })}
        </p>
      </Dialog>
    </div>
  );
}
