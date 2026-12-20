// Checkups & Metric Trends tab for /health: interactive metric trend chart + expandable checkup reports + CRUD dialog.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { Button, cx, Dialog, IconButton, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Empty, Field, inputClass, SectionTitle, Tag, textareaClass } from "../../views/assistant/parts";
import {
  createCheckupReport,
  deleteCheckupReport,
  deriveSeriesFromReports,
  formatRefRange,
  metricStatusOf,
  updateCheckupReport,
  type CheckupReport,
  type CheckupReportInput,
  type HealthMetric,
  type MetricSeries,
  type MetricStatus,
} from "./health-api";
import { HealthTrendChart, metricStatusLabel, metricStatusTone } from "./HealthTrendChart";

interface MetricRowDraft {
  name: string;
  category: string;
  value: string;
  unit: string;
  ref_min: string;
  ref_max: string;
  status: MetricStatus | "";
}

interface ReportFormState {
  report_date: string;
  institution: string;
  title: string;
  summary: string;
  metrics: MetricRowDraft[];
}

function todayIso(): string {
  const d = new Date();
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

function emptyMetric(): MetricRowDraft {
  return { name: "", category: "", value: "", unit: "", ref_min: "", ref_max: "", status: "" };
}

function emptyReportForm(): ReportFormState {
  return {
    report_date: todayIso(),
    institution: "",
    title: "",
    summary: "",
    metrics: [emptyMetric()],
  };
}

function reportToForm(r: CheckupReport): ReportFormState {
  return {
    report_date: r.report_date?.slice(0, 10) || todayIso(),
    institution: r.institution ?? "",
    title: r.title,
    summary: r.summary ?? "",
    metrics: (r.metrics ?? []).length
      ? (r.metrics ?? []).map((m) => ({
          name: m.name,
          category: m.category ?? "",
          value: m.value !== null && m.value !== undefined ? String(m.value) : m.value_text ?? "",
          unit: m.unit ?? "",
          ref_min: typeof m.ref_min === "number" ? String(m.ref_min) : "",
          ref_max: typeof m.ref_max === "number" ? String(m.ref_max) : "",
          status: m.status ?? "",
        }))
      : [emptyMetric()],
  };
}

function parseOptionalNumber(raw: string): number | null {
  const s = raw.trim();
  if (!s) return null;
  const n = Number(s);
  return Number.isFinite(n) ? n : null;
}

export function HealthReportsTrends({
  reports,
  series,
  onChange,
}: {
  reports: CheckupReport[];
  series: MetricSeries[];
  onChange: () => Promise<void>;
}) {
  const allSeries = useMemo(() => (series.length > 0 ? series : deriveSeriesFromReports(reports)), [series, reports]);
  const [selectedName, setSelectedName] = useState<string>(() => allSeries[0]?.name ?? "");
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [form, setForm] = useState<ReportFormState>(emptyReportForm);
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState<CheckupReport | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);

  useEffect(() => {
    if (!allSeries.length) {
      setSelectedName("");
      return;
    }
    if (!allSeries.some((s) => s.name === selectedName)) {
      const abnormalFirst = allSeries.find((s) => s.latest_status && s.latest_status !== "normal");
      setSelectedName((abnormalFirst ?? allSeries[0]).name);
    }
  }, [allSeries, selectedName]);

  const selectedSeries = useMemo(
    () => allSeries.find((s) => s.name === selectedName) ?? allSeries[0] ?? null,
    [allSeries, selectedName],
  );

  const toggleExpand = (id: string) => {
    setExpanded((cur) => ({ ...cur, [id]: !cur[id] }));
  };

  const openAdd = () => {
    setEditingId(null);
    setForm(emptyReportForm());
    setDialogOpen(true);
  };

  const openEdit = (r: CheckupReport) => {
    setEditingId(r.id);
    setForm(reportToForm(r));
    setDialogOpen(true);
  };

  const setField = <K extends keyof ReportFormState>(k: K, v: ReportFormState[K]) => {
    setForm((cur) => ({ ...cur, [k]: v }));
  };

  const addMetricRow = () => {
    setForm((cur) => ({ ...cur, metrics: [...cur.metrics, emptyMetric()] }));
  };

  const updateMetricRow = (idx: number, patch: Partial<MetricRowDraft>) => {
    setForm((cur) => ({
      ...cur,
      metrics: cur.metrics.map((m, i) => (i === idx ? { ...m, ...patch } : m)),
    }));
  };

  const removeMetricRow = (idx: number) => {
    setForm((cur) => ({ ...cur, metrics: cur.metrics.filter((_, i) => i !== idx) }));
  };

  const save = async () => {
    if (!form.title.trim()) return;
    setSaving(true);
    try {
      const metrics: HealthMetric[] = form.metrics
        .filter((m) => m.name.trim())
        .map((m) => {
          const num = parseOptionalNumber(m.value);
          const refMin = parseOptionalNumber(m.ref_min);
          const refMax = parseOptionalNumber(m.ref_max);
          const draft: HealthMetric = {
            name: m.name.trim(),
            category: m.category.trim() || undefined,
            value: num,
            value_text: num === null && m.value.trim() ? m.value.trim() : undefined,
            unit: m.unit.trim() || undefined,
            ref_min: refMin,
            ref_max: refMax,
            status: m.status || undefined,
            measured_at: form.report_date.trim() || todayIso(),
          };
          draft.status = metricStatusOf(draft);
          return draft;
        });

      const payload: CheckupReportInput = {
        report_date: form.report_date.trim() || todayIso(),
        institution: form.institution.trim() || undefined,
        title: form.title.trim(),
        summary: form.summary.trim() || undefined,
        metrics,
      };
      if (editingId) {
        await updateCheckupReport(editingId, payload);
        toast(t("health.checkup_updated"), "ok");
      } else {
        await createCheckupReport(payload);
        toast(t("health.checkup_created"), "ok");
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
      await deleteCheckupReport(deleting.id);
      toast(t("health.report_deleted", { title: deleting.title }), "ok");
      setDeleting(null);
      await onChange();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <div className="space-y-6" data-testid="health-reports-trends">
      {/* Metric Trend Section */}
      <section className="rounded-card bg-surface p-4 shadow-card">
        <SectionTitle right={allSeries.length > 0 ? <span className="text-[11.5px] text-ink-3 tabular-nums">{t("health.metrics_count", { count: allSeries.length })}</span> : undefined}>
          {t("health.trends_title")}
        </SectionTitle>

        {allSeries.length === 0 ? (
          <Empty icon="chart" title={t("health.trends_empty_title")}>
            {t("health.trends_empty_body")}
          </Empty>
        ) : (
          <div className="space-y-3.5">
            <div className="flex flex-wrap gap-1.5" role="group" aria-label={t("health.select_metric")}>
              {allSeries.map((s) => {
                const active = s.name === selectedSeries?.name;
                const abnormal = s.latest_status && s.latest_status !== "normal";
                return (
                  <button
                    key={s.name}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setSelectedName(s.name)}
                    className={cx(
                      "inline-flex h-7 items-center gap-1.5 rounded-full px-2.5 text-[12px] font-medium transition-colors",
                      active ? "bg-accent-tint text-accent-ink" : "bg-inset text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
                    )}
                  >
                    {abnormal && (
                      <span
                        aria-hidden
                        className={cx("size-1.5 rounded-full", s.latest_status === "high" ? "bg-red" : "bg-orange")}
                      />
                    )}
                    <span>{s.name}</span>
                  </button>
                );
              })}
            </div>
            {selectedSeries && <HealthTrendChart series={selectedSeries} />}
          </div>
        )}
      </section>

      {/* Checkup Reports List */}
      <section>
        <div className="mb-2.5 flex items-center justify-between gap-2 px-1">
          <div className="flex items-center gap-2">
            <h2 className="text-[12px] font-medium text-ink-3">{t("health.checkup_reports_title")}</h2>
            {reports.length > 0 && (
              <span className="text-[11.5px] text-ink-3 tabular-nums">
                {t("health.reports_count", { count: reports.length })}
              </span>
            )}
          </div>
          <Button size="sm" tone="primary" icon="plus" onClick={openAdd} testId="health-add-report">
            {t("health.add_report")}
          </Button>
        </div>

        {reports.length === 0 ? (
          <div className="rounded-card bg-surface shadow-card">
            <Empty
              icon="file"
              title={t("health.checkups_empty_title")}
              action={<Button tone="primary" icon="plus" onClick={openAdd}>{t("health.add_report")}</Button>}
            >
              {t("health.checkups_empty_body")}
            </Empty>
          </div>
        ) : (
          <div className="space-y-2.5">
            {reports.map((rep) => {
              const isOpen = Boolean(expanded[rep.id]);
              const metrics = rep.metrics ?? [];
              const abnormalCount = metrics.filter((m) => metricStatusOf(m) !== "normal").length;

              return (
                <article key={rep.id} className="overflow-hidden rounded-card bg-surface shadow-card" data-testid={`health-report-${rep.id}`}>
                  <button
                    type="button"
                    aria-expanded={isOpen}
                    onClick={() => toggleExpand(rep.id)}
                    className="flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-hover"
                  >
                    <Icon name="chevronRight" size={14} className={cx("shrink-0 text-ink-3 transition-transform", isOpen && "rotate-90")} />
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-[13.5px] font-semibold text-ink">{rep.title}</span>
                        {metrics.length > 0 && (
                          abnormalCount > 0 ? (
                            <Tag tone="red">{t("health.abnormal_count", { count: abnormalCount })}</Tag>
                          ) : (
                            <Tag tone="green">{t("health.all_normal")}</Tag>
                          )
                        )}
                      </div>
                      <p className="mt-0.5 truncate text-[12px] text-ink-3 tabular-nums">
                        {[rep.report_date?.slice(0, 10), rep.institution].filter(Boolean).join(" · ")}
                      </p>
                    </div>
                    <span className="shrink-0 text-[11.5px] text-ink-3 tabular-nums">
                      {t("health.metrics_count", { count: metrics.length })}
                    </span>
                  </button>

                  {isOpen && (
                    <div className="border-t border-line px-4 py-3 space-y-3">
                      {rep.summary && (
                        <p className="whitespace-pre-wrap text-[12.5px] leading-relaxed text-ink-2">{rep.summary}</p>
                      )}

                      {metrics.length > 0 && (
                        <div className="overflow-x-auto rounded-control border border-line">
                          <table className="w-full text-left text-[12px] tabular-nums">
                            <thead>
                              <tr className="border-b border-line bg-inset text-[11px] text-ink-3">
                                <th className="px-3 py-2 font-medium">{t("health.col_metric")}</th>
                                <th className="px-3 py-2 text-right font-medium">{t("health.col_value")}</th>
                                <th className="px-3 py-2 text-right font-medium">{t("health.col_reference")}</th>
                                <th className="px-3 py-2 font-medium">{t("health.col_status")}</th>
                              </tr>
                            </thead>
                            <tbody className="divide-y divide-line bg-surface">
                              {metrics.map((m, i) => {
                                const st = metricStatusOf(m);
                                const valDisplay = m.value !== null && m.value !== undefined ? String(m.value) : m.value_text || "—";
                                return (
                                  <tr key={m.id ?? `${m.name}-${i}`}>
                                    <td className="px-3 py-2">
                                      <span className="font-medium text-ink">{m.name}</span>
                                      {m.category && <span className="ml-1.5 text-[11px] text-ink-3">{m.category}</span>}
                                    </td>
                                    <td className={cx("px-3 py-2 text-right font-medium", st === "high" ? "text-red" : st === "low" || st === "abnormal" ? "text-orange" : "text-ink")}>
                                      {valDisplay}
                                      {m.unit ? <span className="ml-1 text-[11px] font-normal text-ink-3">{m.unit}</span> : null}
                                    </td>
                                    <td className="px-3 py-2 text-right text-ink-3">{formatRefRange(m)}</td>
                                    <td className="px-3 py-2">
                                      <Tag tone={metricStatusTone(st)}>{metricStatusLabel(st)}</Tag>
                                    </td>
                                  </tr>
                                );
                              })}
                            </tbody>
                          </table>
                        </div>
                      )}

                      <div className="flex items-center justify-end gap-2">
                        <Button size="sm" tone="secondary" icon="pencil" onClick={() => openEdit(rep)}>
                          {t("health.edit")}
                        </Button>
                        <Button size="sm" tone="quiet" icon="trash" className="text-red" onClick={() => setDeleting(rep)}>
                          {t("health.delete")}
                        </Button>
                      </div>
                    </div>
                  )}
                </article>
              );
            })}
          </div>
        )}
      </section>

      {/* Add / Edit Report Modal */}
      <Dialog
        open={dialogOpen}
        onClose={() => setDialogOpen(false)}
        title={editingId ? t("health.edit_report") : t("health.add_report")}
        width={640}
        footer={
          <>
            <Button tone="quiet" onClick={() => setDialogOpen(false)}>{t("common.cancel")}</Button>
            <Button tone="primary" busy={saving} disabled={!form.title.trim()} onClick={() => void save()} testId="health-report-save">
              {t("health.save")}
            </Button>
          </>
        }
      >
        <div className="space-y-3">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Field label={t("health.report_date")}>
              <input
                type="date"
                value={form.report_date}
                onChange={(e) => setField("report_date", e.target.value)}
                aria-label={t("health.report_date")}
                className={inputClass}
              />
            </Field>
            <Field label={t("health.report_institution")}>
              <input
                value={form.institution}
                onChange={(e) => setField("institution", e.target.value)}
                aria-label={t("health.report_institution")}
                className={inputClass}
              />
            </Field>
          </div>

          <Field label={t("health.report_title")}>
            <input
              value={form.title}
              onChange={(e) => setField("title", e.target.value)}
              placeholder={t("health.report_title_placeholder")}
              aria-label={t("health.report_title")}
              className={inputClass}
            />
          </Field>

          <Field label={t("health.report_summary")}>
            <textarea
              rows={2}
              value={form.summary}
              onChange={(e) => setField("summary", e.target.value)}
              aria-label={t("health.report_summary")}
              className={textareaClass}
            />
          </Field>

          <div className="rounded-control bg-inset p-3 space-y-2">
            <div className="flex items-center justify-between">
              <span className="text-[12px] font-medium text-ink-2">{t("health.report_metrics")}</span>
              <Button size="sm" tone="quiet" icon="plus" onClick={addMetricRow}>{t("health.add_metric")}</Button>
            </div>
            {form.metrics.map((m, idx) => (
              <div key={idx} className="space-y-1.5 rounded-control bg-surface p-2.5 shadow-hairline">
                <div className="flex items-center gap-1.5">
                  <input
                    value={m.name}
                    onChange={(e) => updateMetricRow(idx, { name: e.target.value })}
                    placeholder={t("health.col_metric")}
                    aria-label={t("health.col_metric")}
                    className={cx(inputClass, "flex-1")}
                  />
                  <input
                    value={m.category}
                    onChange={(e) => updateMetricRow(idx, { category: e.target.value })}
                    placeholder={t("health.metric_category")}
                    aria-label={t("health.metric_category")}
                    className={cx(inputClass, "w-28")}
                  />
                  <IconButton icon="x" label={t("health.remove_row")} size={26} iconSize={12} onClick={() => removeMetricRow(idx)} />
                </div>
                <div className="grid grid-cols-2 gap-1.5 sm:grid-cols-5">
                  <input
                    value={m.value}
                    onChange={(e) => updateMetricRow(idx, { value: e.target.value })}
                    placeholder={t("health.col_value")}
                    aria-label={t("health.col_value")}
                    className={cx(inputClass, "tabular-nums")}
                  />
                  <input
                    value={m.unit}
                    onChange={(e) => updateMetricRow(idx, { unit: e.target.value })}
                    placeholder={t("health.metric_unit")}
                    aria-label={t("health.metric_unit")}
                    className={inputClass}
                  />
                  <input
                    value={m.ref_min}
                    onChange={(e) => updateMetricRow(idx, { ref_min: e.target.value })}
                    placeholder={t("health.metric_ref_min")}
                    aria-label={t("health.metric_ref_min")}
                    className={cx(inputClass, "tabular-nums")}
                  />
                  <input
                    value={m.ref_max}
                    onChange={(e) => updateMetricRow(idx, { ref_max: e.target.value })}
                    placeholder={t("health.metric_ref_max")}
                    aria-label={t("health.metric_ref_max")}
                    className={cx(inputClass, "tabular-nums")}
                  />
                  <select
                    value={m.status}
                    onChange={(e) => updateMetricRow(idx, { status: e.target.value as MetricStatus | "" })}
                    aria-label={t("health.col_status")}
                    className={inputClass}
                  >
                    <option value="">{t("health.status_auto")}</option>
                    <option value="normal">{t("health.status_normal")}</option>
                    <option value="high">{t("health.status_high")}</option>
                    <option value="low">{t("health.status_low")}</option>
                  </select>
                </div>
              </div>
            ))}
          </div>
        </div>
      </Dialog>

      {/* Delete report dialog */}
      <Dialog
        open={deleting !== null}
        onClose={() => setDeleting(null)}
        title={t("health.delete_report_title")}
        footer={
          <>
            <Button tone="quiet" onClick={() => setDeleting(null)}>{t("common.cancel")}</Button>
            <Button tone="danger" icon="trash" busy={deleteBusy} onClick={() => void confirmDelete()} testId="health-report-delete-confirm">
              {t("health.delete")}
            </Button>
          </>
        }
      >
        <p className="text-[13px] leading-relaxed text-ink-2">
          {t("health.delete_report_body", { title: deleting?.title ?? "" })}
        </p>
      </Dialog>
    </div>
  );
}
