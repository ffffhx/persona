// Main /health view: Private Health Records workspace (profile + optometry, symptoms & visits timeline, checkups & metric trends, import/export).
import { useCallback, useEffect, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { navigate } from "../../lib/router";
import { onHubEvent } from "../../lib/store";
import { Button, EASE, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Segmented } from "../../views/assistant/parts";
import {
  buildLocalDoctorSummary,
  exportHealthMarkdown,
  getHealthProfile,
  getMetricSeries,
  listCheckupReports,
  listHealthEvents,
  type CheckupReport,
  type HealthEvent,
  type HealthProfile,
  type MetricSeries,
} from "./health-api";
import { healthRoute } from "./health-route";
import { HealthImportExport } from "./HealthImportExport";
import { HealthProfileCard } from "./HealthProfileCard";
import { HealthReportsTrends } from "./HealthReportsTrends";
import { HealthTimeline } from "./HealthTimeline";

type HealthTab = "timeline" | "reports" | "io";

async function copyToClipboard(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.style.position = "fixed";
  ta.style.opacity = "0";
  document.body.append(ta);
  ta.select();
  document.execCommand("copy");
  ta.remove();
}

export function HealthRecords({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  const [tab, setTab] = useState<HealthTab>("timeline");
  const [profile, setProfile] = useState<HealthProfile>({});
  const [events, setEvents] = useState<HealthEvent[]>([]);
  const [reports, setReports] = useState<CheckupReport[]>([]);
  const [series, setSeries] = useState<MetricSeries[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [copying, setCopying] = useState(false);

  const loadAll = useCallback(async () => {
    try {
      const [p, ev, rep, ser] = await Promise.all([
        getHealthProfile(),
        listHealthEvents(),
        listCheckupReports(),
        getMetricSeries().catch(() => [] as MetricSeries[]),
      ]);
      setProfile(p);
      setEvents(ev);
      setReports(rep);
      setSeries(ser);
      setError("");
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadAll();
    return onHubEvent("hello", () => void loadAll());
  }, [loadAll]);

  const getMarkdown = useCallback(async (): Promise<string> => {
    try {
      const md = await exportHealthMarkdown();
      if (md.trim()) return md;
    } catch {
      // fall through to local summary
    }
    return buildLocalDoctorSummary(profile, events, reports, {
      heading: t("health.summary_heading"),
      basic: t("health.profile_title"),
      blood: t("health.blood_type"),
      allergies: t("health.allergies"),
      contraindications: t("health.drug_contraindications"),
      chronic: t("health.chronic_conditions"),
      optometry: t("health.optometry_title"),
      events: t("health.tab_timeline"),
      reports: t("health.checkup_reports_title"),
      none: t("health.none_recorded"),
    });
  }, [profile, events, reports]);

  const copyDoctorSummary = useCallback(async () => {
    setCopying(true);
    try {
      const md = await getMarkdown();
      await copyToClipboard(md);
      toast(t("health.summary_copied"), "ok");
    } catch (e) {
      toast(t("health.copy_failed", { error: errorText(e) }), "error");
    } finally {
      setCopying(false);
    }
  }, [getMarkdown]);

  const hasAbnormal = series.some((s) => s.latest_status && s.latest_status !== "normal");

  return (
    <div className="flex h-full flex-col" data-testid="health-records-page">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        <IconButton icon="sidebar" label={t("health.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        <h1 className="flex min-w-0 flex-1 items-center gap-2 truncate text-[14px] font-semibold text-ink">
          <Icon name="activity" size={15} className="shrink-0 text-accent-ink" />
          <span className="truncate">{t("health.title")}</span>
          <span className="hidden items-center gap-1 rounded-full bg-inset px-2 py-0.5 text-[11px] font-normal text-ink-3 sm:inline-flex">
            <Icon name="lock" size={10} />
            {t("health.private_badge")}
          </span>
        </h1>
        <Button
          size="sm"
          tone="secondary"
          icon="chat"
          onClick={() => navigate(healthRoute({ fresh: true }))}
          testId="health-open-chat"
        >
          {t("health.assistant_chat")}
        </Button>
        <IconButton icon="retry" label={t("health.refresh")} onClick={() => void loadAll()} />
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div
          className="mx-auto space-y-5 px-4 py-5 sm:px-6"
          style={{ maxWidth: 920, animation: `fade-up 260ms ${EASE} both` }}
        >
          {loading ? (
            <div className="flex justify-center py-16">
              <Loading />
            </div>
          ) : error ? (
            <div className="flex flex-col items-center justify-center gap-3 rounded-card bg-surface px-5 py-12 text-center shadow-card" role="alert">
              <p className="text-[13px] text-ink-2">{t("health.records_load_failed", { error })}</p>
              <Button icon="retry" onClick={() => void loadAll()}>{t("health.retry")}</Button>
            </div>
          ) : (
            <>
              <HealthProfileCard
                profile={profile}
                onSaved={setProfile}
                onCopySummary={() => void copyDoctorSummary()}
                copying={copying}
              />

              <div className="flex items-center justify-between gap-3">
                <Segmented<HealthTab>
                  label={t("health.sections_label")}
                  value={tab}
                  onChange={setTab}
                  options={[
                    { v: "timeline", label: t("health.tab_timeline") },
                    { v: "reports", label: t("health.tab_reports"), dot: hasAbnormal },
                    { v: "io", label: t("health.tab_io") },
                  ]}
                />
              </div>

              {tab === "timeline" && <HealthTimeline events={events} onChange={loadAll} />}
              {tab === "reports" && <HealthReportsTrends reports={reports} series={series} onChange={loadAll} />}
              {tab === "io" && (
                <HealthImportExport
                  getMarkdown={getMarkdown}
                  onCopySummary={() => void copyDoctorSummary()}
                  copying={copying}
                  onImported={loadAll}
                />
              )}
            </>
          )}
        </div>
      </div>
    </div>
  );
}
