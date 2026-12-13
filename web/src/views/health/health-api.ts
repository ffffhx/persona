// Typed client for Persona's private Health tab API (/api/v1/health/*).
import { api, enc } from "../../lib/api";

export interface OptometryEye {
  sph?: string;
  cyl?: string;
  axis?: string;
}

export interface Optometry {
  right_eye?: OptometryEye;
  left_eye?: OptometryEye;
  pd?: string;
  exam_date?: string;
  clinic?: string;
  notes?: string;
}

export interface HealthProfile {
  blood_type?: string;
  allergies?: string[];
  drug_contraindications?: string[];
  chronic_conditions?: string[];
  optometry?: Optometry;
  emergency_notes?: string;
  updated_at?: string;
}

export const EVENT_KINDS = ["symptom", "visit", "medication", "checkup", "vaccine", "note"] as const;
export type HealthEventKind = (typeof EVENT_KINDS)[number];

export const EVENT_SEVERITIES = ["mild", "moderate", "severe"] as const;
export type HealthSeverity = (typeof EVENT_SEVERITIES)[number];

export const EVENT_SOURCES = ["manual", "chat", "doubao", "1password"] as const;
export type HealthSource = (typeof EVENT_SOURCES)[number] | (string & {});

export interface HealthMedication {
  name: string;
  dose?: string;
  frequency?: string;
}

export interface HealthEvent {
  id: string;
  occurred_at: string;
  kind: HealthEventKind;
  title: string;
  severity?: HealthSeverity | "";
  temperature_c?: number | null;
  symptoms?: string[];
  medications?: HealthMedication[];
  hospital_or_doctor?: string;
  diagnosis?: string;
  follow_up_date?: string;
  source?: HealthSource;
  notes?: string;
  dedup_key?: string;
  created_at?: string;
  updated_at?: string;
}

export type HealthEventInput = Omit<HealthEvent, "id" | "created_at" | "updated_at">;

export type MetricStatus = "normal" | "high" | "low" | "abnormal";

export interface HealthMetric {
  id?: string;
  report_id?: string;
  name: string;
  category?: string;
  value: number | null;
  value_text?: string;
  unit?: string;
  ref_min?: number | null;
  ref_max?: number | null;
  ref_text?: string;
  status?: MetricStatus | "";
  measured_at?: string;
}

export interface CheckupReport {
  id: string;
  report_date: string;
  institution?: string;
  title: string;
  summary?: string;
  source?: HealthSource;
  dedup_key?: string;
  metrics?: HealthMetric[];
  created_at?: string;
  updated_at?: string;
}

export type CheckupReportInput = Omit<CheckupReport, "id" | "created_at" | "updated_at">;

export interface MetricPoint {
  date: string;
  value: number;
  unit?: string;
  ref_min?: number | null;
  ref_max?: number | null;
  ref_text?: string;
  status?: MetricStatus | "";
  institution?: string;
  report_id?: string;
  report_title?: string;
}

export interface MetricSeries {
  name: string;
  category?: string;
  unit?: string;
  ref_min?: number | null;
  ref_max?: number | null;
  ref_text?: string;
  latest_status?: MetricStatus | "";
  points: MetricPoint[];
}

export interface HealthExportBundle {
  schema_version?: number;
  exported_at?: string;
  profile?: HealthProfile;
  events?: HealthEvent[];
  reports?: CheckupReport[];
}

export interface HealthImportResult {
  dry_run: boolean;
  profile_updated: boolean;
  events_inserted: number;
  events_skipped: number;
  reports_inserted: number;
  reports_skipped: number;
  metrics_inserted: number;
}

function asArray<T>(v: unknown): T[] {
  return Array.isArray(v) ? (v as T[]) : [];
}

function normalizeProfile(raw: unknown): HealthProfile {
  const obj = raw && typeof raw === "object" ? (raw as Record<string, unknown>) : {};
  const p = (obj.profile && typeof obj.profile === "object" ? obj.profile : obj) as HealthProfile & {
    optometry?: Optometry & { od?: OptometryEye; os?: OptometryEye };
  };
  const rawOpt = p.optometry ?? {};
  return {
    blood_type: p.blood_type ?? "",
    allergies: asArray<string>(p.allergies),
    drug_contraindications: asArray<string>(p.drug_contraindications),
    chronic_conditions: asArray<string>(p.chronic_conditions),
    optometry: {
      right_eye: rawOpt.right_eye ?? rawOpt.od ?? {},
      left_eye: rawOpt.left_eye ?? rawOpt.os ?? {},
      pd: rawOpt.pd ?? "",
      exam_date: rawOpt.exam_date ?? "",
      clinic: rawOpt.clinic ?? "",
      notes: rawOpt.notes ?? "",
    },
    emergency_notes: p.emergency_notes ?? "",
    updated_at: p.updated_at,
  };
}

export async function getHealthProfile(): Promise<HealthProfile> {
  const res = await api<unknown>("/health/profile");
  return normalizeProfile(res);
}

export async function updateHealthProfile(profile: HealthProfile): Promise<HealthProfile> {
  const res = await api<unknown>("/health/profile", { method: "PUT", json: profile });
  return normalizeProfile(res);
}

export async function listHealthEvents(params?: { kind?: string; q?: string }): Promise<HealthEvent[]> {
  const qs = new URLSearchParams();
  if (params?.kind) qs.set("kind", params.kind);
  if (params?.q) qs.set("q", params.q);
  const query = qs.toString() ? `?${qs.toString()}` : "";
  const res = await api<HealthEvent[] | { events?: HealthEvent[] }>(`/health/events${query}`);
  const list = Array.isArray(res) ? res : asArray<HealthEvent>(res?.events);
  return [...list].sort((a, b) => (b.occurred_at || "").localeCompare(a.occurred_at || ""));
}

export async function createHealthEvent(input: HealthEventInput): Promise<HealthEvent> {
  const res = await api<HealthEvent | { event?: HealthEvent }>("/health/events", { method: "POST", json: input });
  return (res && typeof res === "object" && "event" in res && res.event ? res.event : res) as HealthEvent;
}

export async function updateHealthEvent(id: string, input: Partial<HealthEventInput>): Promise<HealthEvent> {
  const res = await api<HealthEvent | { event?: HealthEvent }>(`/health/events/${enc(id)}`, { method: "PUT", json: input });
  return (res && typeof res === "object" && "event" in res && res.event ? res.event : res) as HealthEvent;
}

export async function deleteHealthEvent(id: string): Promise<void> {
  await api(`/health/events/${enc(id)}`, { method: "DELETE" });
}

export async function listCheckupReports(): Promise<CheckupReport[]> {
  const res = await api<CheckupReport[] | { reports?: CheckupReport[] }>("/health/reports");
  const list = Array.isArray(res) ? res : asArray<CheckupReport>(res?.reports);
  return [...list].sort((a, b) => (b.report_date || "").localeCompare(a.report_date || ""));
}

export async function createCheckupReport(input: CheckupReportInput): Promise<CheckupReport> {
  const res = await api<CheckupReport | { report?: CheckupReport }>("/health/reports", { method: "POST", json: input });
  return (res && typeof res === "object" && "report" in res && res.report ? res.report : res) as CheckupReport;
}

export async function updateCheckupReport(id: string, input: Partial<CheckupReportInput>): Promise<CheckupReport> {
  const res = await api<CheckupReport | { report?: CheckupReport }>(`/health/reports/${enc(id)}`, { method: "PUT", json: input });
  return (res && typeof res === "object" && "report" in res && res.report ? res.report : res) as CheckupReport;
}

export async function deleteCheckupReport(id: string): Promise<void> {
  await api(`/health/reports/${enc(id)}`, { method: "DELETE" });
}

export function metricStatusOf(m: Pick<HealthMetric, "value" | "ref_min" | "ref_max" | "status">): MetricStatus {
  if (m.status === "high" || m.status === "low" || m.status === "abnormal" || m.status === "normal") return m.status;
  if (typeof m.value === "number" && Number.isFinite(m.value)) {
    if (typeof m.ref_max === "number" && Number.isFinite(m.ref_max) && m.value > m.ref_max) return "high";
    if (typeof m.ref_min === "number" && Number.isFinite(m.ref_min) && m.value < m.ref_min) return "low";
  }
  return "normal";
}

export function formatRefRange(m: Pick<HealthMetric, "ref_min" | "ref_max" | "ref_text">): string {
  if (m.ref_text?.trim()) return m.ref_text.trim();
  const hasMin = typeof m.ref_min === "number" && Number.isFinite(m.ref_min);
  const hasMax = typeof m.ref_max === "number" && Number.isFinite(m.ref_max);
  if (hasMin && hasMax) return `${m.ref_min} - ${m.ref_max}`;
  if (hasMin) return `>= ${m.ref_min}`;
  if (hasMax) return `<= ${m.ref_max}`;
  return "—";
}

function normalizeSeriesItem(raw: Record<string, unknown>): MetricSeries | null {
  const name = typeof raw.name === "string" ? raw.name.trim() : "";
  if (!name) return null;
  const rawPoints = asArray<Record<string, unknown>>(raw.points);
  const points: MetricPoint[] = rawPoints
    .map((p): MetricPoint | null => {
      const value = typeof p.value === "number" ? p.value : typeof p.value === "string" && p.value.trim() ? Number(p.value) : NaN;
      if (!Number.isFinite(value)) return null;
      const date = String(p.date ?? p.measured_at ?? p.report_date ?? "").slice(0, 10);
      return {
        date,
        value,
        unit: typeof p.unit === "string" ? p.unit : typeof raw.unit === "string" ? raw.unit : undefined,
        ref_min: typeof p.ref_min === "number" ? p.ref_min : typeof raw.ref_min === "number" ? raw.ref_min : null,
        ref_max: typeof p.ref_max === "number" ? p.ref_max : typeof raw.ref_max === "number" ? raw.ref_max : null,
        ref_text: typeof p.ref_text === "string" ? p.ref_text : typeof raw.ref_text === "string" ? raw.ref_text : undefined,
        status: (typeof p.status === "string" ? p.status : "") as MetricStatus | "",
        institution: typeof p.institution === "string" ? p.institution : undefined,
        report_id: typeof p.report_id === "string" ? p.report_id : undefined,
        report_title: typeof p.report_title === "string" ? p.report_title : undefined,
      };
    })
    .filter((p): p is MetricPoint => p !== null)
    .sort((a, b) => a.date.localeCompare(b.date));
  if (!points.length) return null;
  const latest = points[points.length - 1];
  const latestStatus = (typeof raw.latest_status === "string" && raw.latest_status ? raw.latest_status : metricStatusOf(latest)) as MetricStatus;
  return {
    name,
    category: typeof raw.category === "string" ? raw.category : undefined,
    unit: typeof raw.unit === "string" ? raw.unit : latest.unit,
    ref_min: typeof raw.ref_min === "number" ? raw.ref_min : latest.ref_min ?? null,
    ref_max: typeof raw.ref_max === "number" ? raw.ref_max : latest.ref_max ?? null,
    ref_text: typeof raw.ref_text === "string" ? raw.ref_text : latest.ref_text,
    latest_status: latestStatus,
    points,
  };
}

export async function getMetricSeries(name?: string): Promise<MetricSeries[]> {
  const query = name ? `?name=${enc(name)}` : "";
  const res = await api<unknown>(`/health/metrics/series${query}`);
  const list = Array.isArray(res)
    ? res
    : res && typeof res === "object" && "series" in res
      ? asArray<unknown>((res as { series?: unknown }).series)
      : [];
  return list
    .filter((x): x is Record<string, unknown> => Boolean(x && typeof x === "object"))
    .map(normalizeSeriesItem)
    .filter((x): x is MetricSeries => x !== null);
}

/** Client-side fallback: build chronological series from loaded checkup reports if the series endpoint returns none. */
export function deriveSeriesFromReports(reports: readonly CheckupReport[]): MetricSeries[] {
  const byName = new Map<string, MetricSeries>();
  const chronological = [...reports].sort((a, b) => (a.report_date || "").localeCompare(b.report_date || ""));
  for (const r of chronological) {
    for (const m of r.metrics ?? []) {
      if (typeof m.value !== "number" || !Number.isFinite(m.value) || !m.name?.trim()) continue;
      const key = m.name.trim();
      const point: MetricPoint = {
        date: (m.measured_at || r.report_date || "").slice(0, 10),
        value: m.value,
        unit: m.unit,
        ref_min: m.ref_min ?? null,
        ref_max: m.ref_max ?? null,
        ref_text: m.ref_text,
        status: metricStatusOf(m),
        institution: r.institution,
        report_id: r.id,
        report_title: r.title,
      };
      const existing = byName.get(key);
      if (existing) {
        existing.points.push(point);
        if (m.unit) existing.unit = m.unit;
        if (typeof m.ref_min === "number") existing.ref_min = m.ref_min;
        if (typeof m.ref_max === "number") existing.ref_max = m.ref_max;
        if (m.ref_text) existing.ref_text = m.ref_text;
        existing.latest_status = metricStatusOf(point);
      } else {
        byName.set(key, {
          name: key,
          category: m.category,
          unit: m.unit,
          ref_min: m.ref_min ?? null,
          ref_max: m.ref_max ?? null,
          ref_text: m.ref_text,
          latest_status: metricStatusOf(point),
          points: [point],
        });
      }
    }
  }
  return [...byName.values()];
}

export async function exportHealthJson(): Promise<HealthExportBundle> {
  return api<HealthExportBundle>("/health/export?format=json");
}

export async function exportHealthMarkdown(): Promise<string> {
  const res = await api<{ markdown?: string; content?: string }>("/health/export?format=markdown&wrap=json");
  return res?.markdown ?? res?.content ?? "";
}

export async function importHealthData(bundle: HealthExportBundle, dryRun: boolean): Promise<HealthImportResult> {
  const path = dryRun ? "/health/import?dry_run=1" : "/health/import";
  const r = await api<Record<string, unknown>>(path, { method: "POST", json: bundle });
  const num = (a: unknown, b?: unknown) => (typeof a === "number" ? a : typeof b === "number" ? b : 0);
  return {
    dry_run: Boolean(r?.dry_run ?? dryRun),
    profile_updated: Boolean(r?.profile_updated),
    events_inserted: num(r?.events_inserted, r?.events_added),
    events_skipped: num(r?.events_skipped),
    reports_inserted: num(r?.reports_inserted, r?.reports_added),
    reports_skipped: num(r?.reports_skipped),
    metrics_inserted: num(r?.metrics_inserted, r?.metrics_added),
  };
}

/** Local fallback doctor-ready summary when the markdown export endpoint is unavailable. */
export function buildLocalDoctorSummary(
  profile: HealthProfile,
  events: readonly HealthEvent[],
  reports: readonly CheckupReport[],
  labels: {
    heading: string;
    basic: string;
    blood: string;
    allergies: string;
    contraindications: string;
    chronic: string;
    optometry: string;
    events: string;
    reports: string;
    none: string;
  },
): string {
  const lines: string[] = [`# ${labels.heading}`, "", `## ${labels.basic}`];
  lines.push(`- ${labels.blood}: ${profile.blood_type || labels.none}`);
  lines.push(`- ${labels.allergies}: ${profile.allergies?.length ? profile.allergies.join(", ") : labels.none}`);
  lines.push(`- ${labels.contraindications}: ${profile.drug_contraindications?.length ? profile.drug_contraindications.join(", ") : labels.none}`);
  lines.push(`- ${labels.chronic}: ${profile.chronic_conditions?.length ? profile.chronic_conditions.join(", ") : labels.none}`);
  const opt = profile.optometry;
  if (opt && (opt.right_eye?.sph || opt.left_eye?.sph || opt.pd)) {
    lines.push("", `## ${labels.optometry}`);
    if (opt.right_eye) lines.push(`- OD: SPH ${opt.right_eye.sph || "—"} / CYL ${opt.right_eye.cyl || "—"} / AXIS ${opt.right_eye.axis || "—"}`);
    if (opt.left_eye) lines.push(`- OS: SPH ${opt.left_eye.sph || "—"} / CYL ${opt.left_eye.cyl || "—"} / AXIS ${opt.left_eye.axis || "—"}`);
    if (opt.pd) lines.push(`- PD: ${opt.pd}`);
  }
  if (events.length) {
    lines.push("", `## ${labels.events}`);
    for (const ev of events.slice(0, 15)) {
      const bits = [ev.occurred_at.slice(0, 10), ev.title, ev.diagnosis].filter(Boolean);
      lines.push(`- ${bits.join(" — ")}`);
    }
  }
  if (reports.length) {
    lines.push("", `## ${labels.reports}`);
    for (const rep of reports.slice(0, 10)) {
      const abnormal = (rep.metrics ?? []).filter((m) => metricStatusOf(m) !== "normal");
      const tail = abnormal.length ? ` (${abnormal.map((m) => `${m.name}: ${m.value ?? m.value_text ?? ""}${m.unit ?? ""}`).join("; ")})` : "";
      lines.push(`- ${rep.report_date} ${rep.title}${tail}`);
    }
  }
  return lines.join("\n");
}
