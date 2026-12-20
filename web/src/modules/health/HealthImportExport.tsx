// Import & Export tab for /health: JSON backup export, doctor-ready Markdown export & preview, idempotent JSON import with dry-run preview.
import { useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { Button, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { textareaClass } from "../../views/assistant/parts";
import {
  exportHealthJson,
  importHealthData,
  type HealthExportBundle,
  type HealthImportResult,
} from "./health-api";

const SCHEMA_EXAMPLE = JSON.stringify(
  {
    schema_version: 1,
    profile: { blood_type: "O+", allergies: ["Pollen"], optometry: { right_eye: { sph: "-1.50" }, left_eye: { sph: "-1.25" }, pd: "62 mm" } },
    events: [{ dedup_key: "evt-sample-1", occurred_at: "2026-01-15T09:00:00Z", kind: "symptom", title: "Sample entry", temperature_c: 37.8 }],
    reports: [{ dedup_key: "rep-sample-1", report_date: "2026-01-10", title: "Annual Checkup", metrics: [{ name: "Hemoglobin", value: 142, unit: "g/L", ref_min: 120, ref_max: 160 }] }],
  },
  null,
  2,
);

function todayStamp(): string {
  const d = new Date();
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

function downloadFile(filename: string, content: string, mime: string) {
  const blob = new Blob([content], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function HealthImportExport({
  getMarkdown,
  onCopySummary,
  copying,
  onImported,
}: {
  getMarkdown: () => Promise<string>;
  onCopySummary: () => void;
  copying?: boolean;
  onImported: () => Promise<void>;
}) {
  const [exportingJson, setExportingJson] = useState(false);
  const [exportingMd, setExportingMd] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [markdownPreview, setMarkdownPreview] = useState("");

  const fileInput = useRef<HTMLInputElement>(null);
  const [rawJson, setRawJson] = useState("");
  const [parseError, setParseError] = useState("");
  const [dryRunResult, setDryRunResult] = useState<HealthImportResult | null>(null);
  const [previewingImport, setPreviewingImport] = useState(false);
  const [importing, setImporting] = useState(false);
  const [schemaOpen, setSchemaOpen] = useState(false);

  const handleExportJson = async () => {
    setExportingJson(true);
    try {
      const data = await exportHealthJson();
      downloadFile(`persona-health-backup-${todayStamp()}.json`, JSON.stringify(data, null, 2), "application/json");
      toast(t("health.export_json_done"), "ok");
    } catch (e) {
      toast(t("health.export_failed", { error: errorText(e) }), "error");
    } finally {
      setExportingJson(false);
    }
  };

  const handleExportMarkdown = async () => {
    setExportingMd(true);
    try {
      const md = await getMarkdown();
      setMarkdownPreview(md);
      downloadFile(`health-summary-${todayStamp()}.md`, md, "text/markdown;charset=utf-8");
      toast(t("health.export_md_done"), "ok");
    } catch (e) {
      toast(t("health.export_failed", { error: errorText(e) }), "error");
    } finally {
      setExportingMd(false);
    }
  };

  const toggleMarkdownPreview = async () => {
    const next = !previewOpen;
    setPreviewOpen(next);
    if (next) {
      setPreviewLoading(true);
      try {
        setMarkdownPreview(await getMarkdown());
      } catch (e) {
        toast(t("health.export_failed", { error: errorText(e) }), "error");
      } finally {
        setPreviewLoading(false);
      }
    }
  };

  const handlePickFile = async (file?: File) => {
    if (!file) return;
    try {
      const text = await file.text();
      setRawJson(text);
      setParseError("");
      setDryRunResult(null);
    } catch (e) {
      setParseError(errorText(e));
    }
  };

  const parseBundle = (): HealthExportBundle | null => {
    const trimmed = rawJson.trim();
    if (!trimmed) {
      setParseError(t("health.import_empty_error"));
      return null;
    }
    try {
      const parsed = JSON.parse(trimmed) as unknown;
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        setParseError(t("health.import_invalid_json"));
        return null;
      }
      setParseError("");
      return parsed as HealthExportBundle;
    } catch {
      setParseError(t("health.import_invalid_json"));
      return null;
    }
  };

  const handleDryRun = async () => {
    const bundle = parseBundle();
    if (!bundle) return;
    setPreviewingImport(true);
    try {
      const res = await importHealthData(bundle, true);
      setDryRunResult(res);
    } catch (e) {
      toast(t("health.import_failed", { error: errorText(e) }), "error");
    } finally {
      setPreviewingImport(false);
    }
  };

  const handleConfirmImport = async () => {
    const bundle = parseBundle();
    if (!bundle) return;
    setImporting(true);
    try {
      const res = await importHealthData(bundle, false);
      setDryRunResult(null);
      setRawJson("");
      await onImported();
      toast(
        t("health.import_done", {
          events: res.events_inserted,
          reports: res.reports_inserted,
          skipped: res.events_skipped + res.reports_skipped,
        }),
        "ok",
      );
    } catch (e) {
      toast(t("health.import_failed", { error: errorText(e) }), "error");
    } finally {
      setImporting(false);
    }
  };

  return (
    <div className="space-y-4" data-testid="health-import-export">
      {/* Export Card */}
      <section className="rounded-card bg-surface p-4 shadow-card space-y-3.5">
        <div>
          <h2 className="text-[14px] font-semibold text-ink">{t("health.export_title")}</h2>
          <p className="mt-0.5 text-[12.5px] leading-relaxed text-ink-2">{t("health.export_body")}</p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button tone="secondary" icon="download" busy={exportingJson} onClick={() => void handleExportJson()} testId="health-export-json">
            {t("health.export_json")}
          </Button>
          <Button tone="secondary" icon="file" busy={exportingMd} onClick={() => void handleExportMarkdown()} testId="health-export-md">
            {t("health.export_md")}
          </Button>
          <Button tone="secondary" icon="copy" busy={copying} onClick={onCopySummary} testId="health-copy-md">
            {t("health.copy_md")}
          </Button>
          <Button tone="quiet" expanded={previewOpen} onClick={() => void toggleMarkdownPreview()} testId="health-toggle-md-preview">
            {previewOpen ? t("health.hide_preview") : t("health.show_preview")}
          </Button>
        </div>

        {previewOpen && (
          <div className="rounded-control bg-inset p-3">
            {previewLoading ? (
              <p className="text-[12px] text-ink-3">{t("common.loading")}</p>
            ) : (
              <pre className="max-h-80 overflow-y-auto whitespace-pre-wrap font-mono text-[12px] leading-relaxed text-ink-2" data-testid="health-md-preview">
                {markdownPreview}
              </pre>
            )}
          </div>
        )}
      </section>

      {/* Import Card */}
      <section className="rounded-card bg-surface p-4 shadow-card space-y-3.5">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div>
            <h2 className="text-[14px] font-semibold text-ink">{t("health.import_title")}</h2>
            <p className="mt-0.5 text-[12.5px] leading-relaxed text-ink-2">{t("health.import_body")}</p>
          </div>
          <div>
            <input
              ref={fileInput}
              type="file"
              accept=".json,application/json"
              hidden
              data-testid="health-import-file"
              onChange={(e) => void handlePickFile(e.target.files?.[0]).finally(() => (e.target.value = ""))}
            />
            <Button size="sm" tone="secondary" icon="upload" onClick={() => fileInput.current?.click()}>
              {t("health.import_choose_file")}
            </Button>
          </div>
        </div>

        <textarea
          rows={7}
          value={rawJson}
          onChange={(e) => {
            setRawJson(e.target.value);
            setParseError("");
            setDryRunResult(null);
          }}
          placeholder={t("health.import_placeholder")}
          aria-label={t("health.import_textarea_label")}
          className={`${textareaClass} font-mono text-[12px]`}
          data-testid="health-import-textarea"
        />

        {parseError && (
          <p role="alert" className="text-[12px] text-red">{parseError}</p>
        )}

        <div className="flex flex-wrap items-center gap-2">
          <Button tone="secondary" busy={previewingImport} disabled={!rawJson.trim()} onClick={() => void handleDryRun()} testId="health-import-preview-btn">
            {t("health.import_preview")}
          </Button>
          <Button tone="primary" busy={importing} disabled={!rawJson.trim()} onClick={() => void handleConfirmImport()} testId="health-import-confirm-btn">
            {t("health.import_confirm")}
          </Button>
        </div>

        {dryRunResult && (
          <div className="rounded-control bg-inset p-3.5 space-y-2" data-testid="health-import-preview-box">
            <p className="text-[12.5px] font-semibold text-ink">{t("health.import_preview_heading")}</p>
            <div className="grid grid-cols-1 gap-1.5 text-[12px] text-ink-2 sm:grid-cols-2 tabular-nums">
              <div className="flex items-center justify-between gap-2 rounded-control bg-surface px-3 py-1.5 shadow-hairline">
                <span>{t("health.import_stat_profile")}</span>
                <span className="font-medium text-ink">{dryRunResult.profile_updated ? t("health.yes") : t("health.no")}</span>
              </div>
              <div className="flex items-center justify-between gap-2 rounded-control bg-surface px-3 py-1.5 shadow-hairline">
                <span>{t("health.import_stat_metrics")}</span>
                <span className="font-medium text-ink">{dryRunResult.metrics_inserted}</span>
              </div>
              <div className="flex items-center justify-between gap-2 rounded-control bg-surface px-3 py-1.5 shadow-hairline">
                <span>{t("health.import_stat_events")}</span>
                <span className="font-medium text-ink">
                  {t("health.import_add_skip", { add: dryRunResult.events_inserted, skip: dryRunResult.events_skipped })}
                </span>
              </div>
              <div className="flex items-center justify-between gap-2 rounded-control bg-surface px-3 py-1.5 shadow-hairline">
                <span>{t("health.import_stat_reports")}</span>
                <span className="font-medium text-ink">
                  {t("health.import_add_skip", { add: dryRunResult.reports_inserted, skip: dryRunResult.reports_skipped })}
                </span>
              </div>
            </div>
          </div>
        )}

        <div className="border-t border-line pt-2.5">
          <button
            type="button"
            aria-expanded={schemaOpen}
            onClick={() => setSchemaOpen((v) => !v)}
            className="flex items-center gap-1.5 text-[12px] font-medium text-ink-3 hover:text-ink"
          >
            <Icon name="chevronRight" size={12} className={schemaOpen ? "rotate-90 transition-transform" : "transition-transform"} />
            {t("health.import_schema_toggle")}
          </button>
          {schemaOpen && (
            <pre className="mt-2 overflow-x-auto rounded-control bg-inset p-3 font-mono text-[11.5px] leading-relaxed text-ink-2">
              {SCHEMA_EXAMPLE}
            </pre>
          )}
        </div>
      </section>
    </div>
  );
}
