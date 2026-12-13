// @vitest-environment jsdom
// Tests for the private /health records workspace using strictly fictional placeholder data.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { t } from "../../i18n";
import { HealthRecords } from "./HealthRecords";
import type { CheckupReport, HealthEvent, HealthProfile, MetricSeries } from "./health-api";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface MockState {
  profile: HealthProfile;
  events: HealthEvent[];
  reports: CheckupReport[];
  series: MetricSeries[];
  calls: { method: string; path: string; body?: unknown }[];
}

function initialMock(): MockState {
  return {
    profile: {
      blood_type: "O+",
      allergies: ["Cedar pollen"],
      drug_contraindications: ["SampleSulfa"],
      chronic_conditions: ["Seasonal rhinitis"],
      optometry: {
        right_eye: { sph: "-1.25", cyl: "-0.50", axis: "90" },
        left_eye: { sph: "-1.00", cyl: "-0.25", axis: "85" },
        pd: "62 mm",
        exam_date: "2026-01-12",
        clinic: "Example Eye Clinic",
      },
      emergency_notes: "Carry sample card",
      updated_at: "2026-02-01T00:00:00Z",
    },
    events: [
      {
        id: "ev-1",
        occurred_at: "2026-02-10T09:30:00Z",
        kind: "symptom",
        title: "Sample winter cold",
        severity: "moderate",
        temperature_c: 38.4,
        symptoms: ["Fatigue", "Cough"],
        medications: [{ name: "SampleRelief", dose: "200mg", frequency: "every 8h" }],
        hospital_or_doctor: "Example Community Clinic",
        diagnosis: "Mild viral upper respiratory infection",
        follow_up_date: "2026-02-17",
        source: "chat",
        notes: "Rest and hydrate",
      },
      {
        id: "ev-2",
        occurred_at: "2025-11-05T14:00:00Z",
        kind: "vaccine",
        title: "Seasonal flu shot",
        source: "manual",
        hospital_or_doctor: "Example Health Center",
      },
    ],
    reports: [
      {
        id: "rep-2026",
        report_date: "2026-01-20",
        institution: "Example General Hospital",
        title: "2026 Annual Checkup",
        summary: "LDL slightly elevated; recheck in 6 months.",
        metrics: [
          { id: "m1", name: "LDL Cholesterol", category: "Lipids", value: 3.9, unit: "mmol/L", ref_min: 0, ref_max: 3.4, status: "high" },
          { id: "m2", name: "Fasting Glucose", category: "Metabolic", value: 5.1, unit: "mmol/L", ref_min: 3.9, ref_max: 6.1, status: "normal" },
        ],
      },
      {
        id: "rep-2025",
        report_date: "2025-01-18",
        institution: "Example General Hospital",
        title: "2025 Annual Checkup",
        summary: "All values within reference range.",
        metrics: [
          { id: "m3", name: "LDL Cholesterol", category: "Lipids", value: 3.1, unit: "mmol/L", ref_min: 0, ref_max: 3.4, status: "normal" },
          { id: "m4", name: "Fasting Glucose", category: "Metabolic", value: 4.9, unit: "mmol/L", ref_min: 3.9, ref_max: 6.1, status: "normal" },
        ],
      },
    ],
    series: [
      {
        name: "LDL Cholesterol",
        unit: "mmol/L",
        ref_min: 0,
        ref_max: 3.4,
        latest_status: "high",
        points: [
          { date: "2025-01-18", value: 3.1, unit: "mmol/L", ref_min: 0, ref_max: 3.4, status: "normal", institution: "Example General Hospital" },
          { date: "2026-01-20", value: 3.9, unit: "mmol/L", ref_min: 0, ref_max: 3.4, status: "high", institution: "Example General Hospital" },
        ],
      },
    ],
    calls: [],
  };
}

let state: MockState;
let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const jsonRes = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

function setNativeValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")!.set!;
  setter.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(() => {
  state = initialMock();
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://x");
    const path = url.pathname + url.search;
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    state.calls.push({ method, path, body });

    if (url.pathname === "/api/v1/health/profile") {
      if (method === "PUT") state.profile = { ...state.profile, ...(body as HealthProfile) };
      return jsonRes({ profile: state.profile });
    }
    if (url.pathname === "/api/v1/health/events") {
      if (method === "POST") {
        const created: HealthEvent = { ...(body as HealthEvent), id: `ev-${state.events.length + 1}` };
        state.events = [created, ...state.events];
        return jsonRes({ event: created }, 201);
      }
      return jsonRes({ events: state.events });
    }
    if (url.pathname.startsWith("/api/v1/health/events/")) {
      const id = url.pathname.split("/").pop()!;
      if (method === "DELETE") {
        state.events = state.events.filter((e) => e.id !== id);
        return jsonRes({ ok: true });
      }
      return jsonRes({ event: state.events.find((e) => e.id === id) ?? {} });
    }
    if (url.pathname === "/api/v1/health/reports") {
      return jsonRes({ reports: state.reports });
    }
    if (url.pathname === "/api/v1/health/metrics/series") {
      return jsonRes({ series: state.series });
    }
    if (url.pathname === "/api/v1/health/export") {
      if (url.searchParams.get("format") === "markdown") {
        return jsonRes({ markdown: "# Personal Medical History Summary\n- Blood type: O+\n- Allergies: Cedar pollen" });
      }
      return jsonRes({ schema_version: 1, profile: state.profile, events: state.events, reports: state.reports });
    }
    if (url.pathname === "/api/v1/health/import") {
      const dry = url.searchParams.get("dry_run") === "1";
      return jsonRes({
        dry_run: dry,
        profile_updated: true,
        events_inserted: 2,
        events_skipped: 1,
        reports_inserted: 1,
        reports_skipped: 0,
        metrics_inserted: 4,
      });
    }
    return jsonRes({});
  }));

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("HealthRecords workspace", () => {
  it("renders profile card (blood type, allergies, optometry), edits profile, and copies doctor summary", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

    act(() => root.render(<HealthRecords onToggleSidebar={() => {}} />));
    await flush();

    const card = host.querySelector('[data-testid="health-profile-card"]')!;
    expect(card.textContent).toContain("O+");
    expect(card.textContent).toContain("Cedar pollen");
    expect(card.textContent).toContain("SampleSulfa");
    expect(card.textContent).toContain("-1.25");
    expect(card.textContent).toContain("-1.00");
    expect(card.textContent).toContain("62 mm");

    // Copy doctor summary
    const copyBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-copy-summary"]')!;
    await act(async () => copyBtn.click());
    await flush();
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("Blood type: O+"));

    // Edit profile
    const editBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-edit-profile"]')!;
    act(() => editBtn.click());
    await flush();
    const pdInput = document.querySelector<HTMLInputElement>(`input[aria-label="${t("health.opt_pd")}"]`)!;
    act(() => setNativeValue(pdInput, "64 mm"));
    const saveBtn = document.querySelector<HTMLButtonElement>('[data-testid="health-profile-save"]')!;
    await act(async () => saveBtn.click());
    await flush();
    expect(state.calls.some((c) => c.method === "PUT" && c.path === "/api/v1/health/profile")).toBe(true);
    expect(card.textContent).toContain("64 mm");
  });

  it("filters timeline by kind and keyword, renders fever/medication/source badges, and adds/deletes events", async () => {
    act(() => root.render(<HealthRecords onToggleSidebar={() => {}} />));
    await flush();

    const timeline = host.querySelector('[data-testid="health-timeline"]')!;
    expect(timeline.textContent).toContain("Sample winter cold");
    expect(timeline.textContent).toContain("38.4°C");
    expect(timeline.textContent).toContain("SampleRelief · 200mg · every 8h");
    expect(timeline.textContent).toContain(t("health.source_main_chat"));
    expect(timeline.textContent).toContain("Seasonal flu shot");

    // Filter by kind = vaccine
    const vaccineChip = [...timeline.querySelectorAll("button")].find((b) => b.textContent === t("health.kind_vaccine"))!;
    act(() => vaccineChip.click());
    await flush();
    expect(timeline.textContent).not.toContain("Sample winter cold");
    expect(timeline.textContent).toContain("Seasonal flu shot");

    // Reset filter to All & search by keyword
    const allChip = [...timeline.querySelectorAll("button")].find((b) => b.textContent === t("health.filter_all"))!;
    act(() => allChip.click());
    await flush();
    const search = timeline.querySelector<HTMLInputElement>(`input[aria-label="${t("health.search_events")}"]`)!;
    act(() => setNativeValue(search, "SampleRelief"));
    await flush();
    expect(timeline.textContent).toContain("Sample winter cold");
    expect(timeline.textContent).not.toContain("Seasonal flu shot");
    act(() => setNativeValue(search, ""));
    await flush();

    // Add an event
    const addBtn = timeline.querySelector<HTMLButtonElement>('[data-testid="health-add-event"]')!;
    act(() => addBtn.click());
    await flush();
    const titleInput = document.querySelector<HTMLInputElement>(`input[aria-label="${t("health.event_title")}"]`)!;
    act(() => setNativeValue(titleInput, "Dental cleaning"));
    const saveBtn = document.querySelector<HTMLButtonElement>('[data-testid="health-event-save"]')!;
    await act(async () => saveBtn.click());
    await flush();
    expect(state.calls.some((c) => c.method === "POST" && c.path === "/api/v1/health/events")).toBe(true);
    expect(timeline.textContent).toContain("Dental cleaning");

    // Delete ev-2
    const ev2Card = timeline.querySelector('[data-testid="health-event-ev-2"]')!;
    const delBtn = ev2Card.querySelector<HTMLButtonElement>(`button[aria-label="${t("health.delete")}"]`)!;
    act(() => delBtn.click());
    await flush();
    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="health-event-delete-confirm"]')!;
    await act(async () => confirmBtn.click());
    await flush();
    expect(state.calls.some((c) => c.method === "DELETE" && c.path === "/api/v1/health/events/ev-2")).toBe(true);
    expect(timeline.querySelector('[data-testid="health-event-ev-2"]')).toBeNull();
  });

  it("renders checkup reports, expands abnormal metrics, and plots multi-year SVG trend chart", async () => {
    act(() => root.render(<HealthRecords onToggleSidebar={() => {}} />));
    await flush();

    // Switch to Checkups & Trends tab
    const reportsTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("health.tab_reports")))!;
    act(() => reportsTab.click());
    await flush();

    const chart = host.querySelector('[data-testid="health-trend-chart"]')!;
    expect(chart).not.toBeNull();
    expect(chart.querySelector("svg polyline")).not.toBeNull();
    expect(chart.textContent).toContain("LDL Cholesterol");
    expect(chart.textContent).toContain("3.9");
    expect(chart.textContent).toContain("3.1");

    // Expand 2026 report
    const rep2026 = host.querySelector('[data-testid="health-report-rep-2026"]')!;
    expect(rep2026.textContent).toContain(t("health.abnormal_count", { count: 1 }));
    const toggleBtn = rep2026.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    act(() => toggleBtn.click());
    await flush();
    expect(toggleBtn.getAttribute("aria-expanded")).toBe("true");
    expect(rep2026.textContent).toContain("Fasting Glucose");
    expect(rep2026.textContent).toContain(t("health.status_high"));
  });

  it("supports JSON import dry-run preview, confirmed import, and JSON/Markdown exports", async () => {
    const createUrl = vi.fn(() => "blob:mock");
    const revokeUrl = vi.fn();
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: createUrl, revokeObjectURL: revokeUrl }));

    act(() => root.render(<HealthRecords onToggleSidebar={() => {}} />));
    await flush();

    // Switch to Import / Export tab
    const ioTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("health.tab_io")))!;
    act(() => ioTab.click());
    await flush();

    // Export JSON
    const exportJsonBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-export-json"]')!;
    await act(async () => exportJsonBtn.click());
    await flush();
    expect(state.calls.some((c) => c.path === "/api/v1/health/export?format=json")).toBe(true);

    // Toggle Markdown preview
    const previewToggle = host.querySelector<HTMLButtonElement>('[data-testid="health-toggle-md-preview"]')!;
    await act(async () => previewToggle.click());
    await flush();
    expect(host.querySelector('[data-testid="health-md-preview"]')?.textContent).toContain("Personal Medical History Summary");

    // Paste JSON and run dry-run preview
    const ta = host.querySelector<HTMLTextAreaElement>('[data-testid="health-import-textarea"]')!;
    act(() => setNativeValue(ta, JSON.stringify({ events: [{ dedup_key: "k1", occurred_at: "2026-03-01", kind: "note", title: "Sample note" }] })));
    await flush();

    const previewBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-import-preview-btn"]')!;
    await act(async () => previewBtn.click());
    await flush();
    expect(state.calls.some((c) => c.method === "POST" && c.path === "/api/v1/health/import?dry_run=1")).toBe(true);
    const previewBox = host.querySelector('[data-testid="health-import-preview-box"]')!;
    expect(previewBox).not.toBeNull();
    expect(previewBox.textContent).toContain("+2 /");

    // Confirm import
    const confirmBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-import-confirm-btn"]')!;
    await act(async () => confirmBtn.click());
    await flush();
    expect(state.calls.some((c) => c.method === "POST" && c.path === "/api/v1/health/import")).toBe(true);
  });
});
