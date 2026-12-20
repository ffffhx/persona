package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type fakeHealthStore struct {
	*memStore
	hmu     sync.Mutex
	profile db.HealthProfile
	events  map[string]db.HealthEvent
	reports map[string]db.HealthReport
	seq     int
}

func newFakeHealthStore() *fakeHealthStore {
	return &fakeHealthStore{
		memStore: &memStore{},
		profile:  db.NormalizeHealthProfile(db.HealthProfile{}),
		events:   map[string]db.HealthEvent{},
		reports:  map[string]db.HealthReport{},
	}
}

func (f *fakeHealthStore) nextID(prefix string) string {
	f.seq++
	return prefix + string(rune('a'+(f.seq%26))) + "_" + randomHex(4)
}

func (f *fakeHealthStore) HealthProfile(ctx context.Context) (db.HealthProfile, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	return db.NormalizeHealthProfile(f.profile), nil
}

func (f *fakeHealthStore) SaveHealthProfile(ctx context.Context, p db.HealthProfile) (db.HealthProfile, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	p = db.NormalizeHealthProfile(p)
	p.UpdatedAt = time.Now().UTC()
	f.profile = p
	return p, nil
}

func (f *fakeHealthStore) hasEventDedupLocked(key, excludeID string) bool {
	if key == "" {
		return false
	}
	for id, ev := range f.events {
		if id != excludeID && ev.DedupKey == key {
			return true
		}
	}
	return false
}

func (f *fakeHealthStore) hasReportDedupLocked(key, excludeID string) bool {
	if key == "" {
		return false
	}
	for id, rep := range f.reports {
		if id != excludeID && rep.DedupKey == key {
			return true
		}
	}
	return false
}

func (f *fakeHealthStore) ListHealthEvents(ctx context.Context, flt db.HealthEventFilter) ([]db.HealthEvent, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	out := []db.HealthEvent{}
	q := strings.ToLower(strings.TrimSpace(flt.Query))
	for _, ev := range f.events {
		if flt.Kind != "" && ev.Kind != flt.Kind {
			continue
		}
		if flt.From != nil && ev.OccurredAt.Before(flt.From.UTC()) {
			continue
		}
		if flt.To != nil && ev.OccurredAt.After(flt.To.UTC()) {
			continue
		}
		if q != "" {
			raw, _ := json.Marshal(ev)
			if !strings.Contains(strings.ToLower(string(raw)), q) {
				continue
			}
		}
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].OccurredAt.Equal(out[j].OccurredAt) {
			return out[i].OccurredAt.After(out[j].OccurredAt)
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if flt.Limit > 0 && len(out) > flt.Limit {
		out = out[:flt.Limit]
	}
	return out, nil
}

func (f *fakeHealthStore) CreateHealthEvent(ctx context.Context, e db.HealthEvent) (db.HealthEvent, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	if f.hasEventDedupLocked(e.DedupKey, "") {
		return db.HealthEvent{}, db.ErrHealthDuplicateKey
	}
	if e.ID == "" {
		e.ID = f.nextID("hev_")
	}
	now := time.Now().UTC()
	e.CreatedAt, e.UpdatedAt = now, now
	if e.Symptoms == nil {
		e.Symptoms = []string{}
	}
	if e.Medications == nil {
		e.Medications = []db.HealthMedication{}
	}
	f.events[e.ID] = e
	return e, nil
}

func (f *fakeHealthStore) UpdateHealthEvent(ctx context.Context, e db.HealthEvent) (db.HealthEvent, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	old, ok := f.events[e.ID]
	if !ok {
		return db.HealthEvent{}, db.ErrHealthEventNotFound
	}
	if f.hasEventDedupLocked(e.DedupKey, e.ID) {
		return db.HealthEvent{}, db.ErrHealthDuplicateKey
	}
	e.CreatedAt = old.CreatedAt
	e.UpdatedAt = time.Now().UTC()
	if e.Symptoms == nil {
		e.Symptoms = []string{}
	}
	if e.Medications == nil {
		e.Medications = []db.HealthMedication{}
	}
	f.events[e.ID] = e
	return e, nil
}

func (f *fakeHealthStore) DeleteHealthEvent(ctx context.Context, id string) error {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	if _, ok := f.events[id]; !ok {
		return db.ErrHealthEventNotFound
	}
	delete(f.events, id)
	return nil
}

func (f *fakeHealthStore) ListHealthReports(ctx context.Context, flt db.HealthReportFilter) ([]db.HealthReport, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	out := []db.HealthReport{}
	q := strings.ToLower(strings.TrimSpace(flt.Query))
	for _, rep := range f.reports {
		if q != "" {
			raw, _ := json.Marshal(rep)
			if !strings.Contains(strings.ToLower(string(raw)), q) {
				continue
			}
		}
		out = append(out, rep)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ReportDate != out[j].ReportDate {
			return out[i].ReportDate > out[j].ReportDate
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if flt.Limit > 0 && len(out) > flt.Limit {
		out = out[:flt.Limit]
	}
	return out, nil
}

func (f *fakeHealthStore) CreateHealthReport(ctx context.Context, r db.HealthReport) (db.HealthReport, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	if f.hasReportDedupLocked(r.DedupKey, "") {
		return db.HealthReport{}, db.ErrHealthDuplicateKey
	}
	if r.ID == "" {
		r.ID = f.nextID("hrp_")
	}
	now := time.Now().UTC()
	r.CreatedAt, r.UpdatedAt = now, now
	metrics := make([]db.HealthMetric, 0, len(r.Metrics))
	for i, m := range r.Metrics {
		if m.ID == "" {
			m.ID = f.nextID("hrm_")
		}
		m.ReportID = r.ID
		m.SortOrder = i
		m.Status = db.ComputeHealthMetricStatus(m)
		metrics = append(metrics, m)
	}
	r.Metrics = metrics
	f.reports[r.ID] = r
	return r, nil
}

func (f *fakeHealthStore) UpdateHealthReport(ctx context.Context, r db.HealthReport) (db.HealthReport, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	old, ok := f.reports[r.ID]
	if !ok {
		return db.HealthReport{}, db.ErrHealthReportNotFound
	}
	if f.hasReportDedupLocked(r.DedupKey, r.ID) {
		return db.HealthReport{}, db.ErrHealthDuplicateKey
	}
	r.CreatedAt = old.CreatedAt
	r.UpdatedAt = time.Now().UTC()
	metrics := make([]db.HealthMetric, 0, len(r.Metrics))
	for i, m := range r.Metrics {
		if m.ID == "" {
			m.ID = f.nextID("hrm_")
		}
		m.ReportID = r.ID
		m.SortOrder = i
		m.Status = db.ComputeHealthMetricStatus(m)
		metrics = append(metrics, m)
	}
	r.Metrics = metrics
	f.reports[r.ID] = r
	return r, nil
}

func (f *fakeHealthStore) DeleteHealthReport(ctx context.Context, id string) error {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	if _, ok := f.reports[id]; !ok {
		return db.ErrHealthReportNotFound
	}
	delete(f.reports, id)
	return nil
}

func (f *fakeHealthStore) ImportHealthRecords(ctx context.Context, payload db.HealthImportPayload, dryRun bool) (db.HealthImportResult, error) {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	res := db.HealthImportResult{DryRun: dryRun}
	if payload.Profile != nil {
		merged, changed := db.MergeHealthProfile(f.profile, *payload.Profile)
		res.ProfileUpdated = changed
		if changed && !dryRun {
			merged.UpdatedAt = time.Now().UTC()
			f.profile = merged
		}
	}
	seenEv := map[string]bool{}
	for _, ev := range payload.Events {
		dk := strings.TrimSpace(ev.DedupKey)
		if dk != "" && (f.hasEventDedupLocked(dk, "") || seenEv[dk]) {
			res.EventsSkipped++
			continue
		}
		if dk != "" {
			seenEv[dk] = true
		}
		res.EventsInserted++
		if !dryRun {
			if ev.ID == "" {
				ev.ID = f.nextID("hev_")
			}
			now := time.Now().UTC()
			ev.CreatedAt, ev.UpdatedAt = now, now
			if ev.Symptoms == nil {
				ev.Symptoms = []string{}
			}
			if ev.Medications == nil {
				ev.Medications = []db.HealthMedication{}
			}
			f.events[ev.ID] = ev
		}
	}
	seenRep := map[string]bool{}
	for _, rep := range payload.Reports {
		dk := strings.TrimSpace(rep.DedupKey)
		if dk != "" && (f.hasReportDedupLocked(dk, "") || seenRep[dk]) {
			res.ReportsSkipped++
			continue
		}
		if dk != "" {
			seenRep[dk] = true
		}
		res.ReportsInserted++
		res.MetricsInserted += len(rep.Metrics)
		if !dryRun {
			if rep.ID == "" {
				rep.ID = f.nextID("hrp_")
			}
			now := time.Now().UTC()
			rep.CreatedAt, rep.UpdatedAt = now, now
			metrics := make([]db.HealthMetric, 0, len(rep.Metrics))
			for i, m := range rep.Metrics {
				if m.ID == "" {
					m.ID = f.nextID("hrm_")
				}
				m.ReportID = rep.ID
				m.SortOrder = i
				m.Status = db.ComputeHealthMetricStatus(m)
				metrics = append(metrics, m)
			}
			rep.Metrics = metrics
			f.reports[rep.ID] = rep
		}
	}
	return res, nil
}

func newHealthRecordsTestService(t *testing.T) (*Service, *fakeHub, *fakeHealthStore) {
	t.Helper()
	f := healthHub()
	st := newFakeHealthStore()
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	return s, f, st
}

func healthHTTP(t *testing.T, s *Service, method, path string, body any, role string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if role != "" {
		req.Header.Set(RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestHealthSettingsToggleAndRoleGuard(t *testing.T) {
	s, f, _ := newHealthRecordsTestService(t)

	// Default enabled=true.
	rec := healthHTTP(t, s, "GET", "/api/v1/health/settings", nil, roleFull)
	if rec.Code != 200 {
		t.Fatalf("GET settings = %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Enabled  bool `json:"enabled"`
		CanWrite bool `json:"can_write"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.Enabled || !got.CanWrite {
		t.Fatalf("default settings = %+v, %v", got, err)
	}

	// Non-full role can read settings (can_write=false) but cannot write settings or access data.
	rec = healthHTTP(t, s, "GET", "/api/v1/health/settings", nil, roleExtension)
	if rec.Code != 200 {
		t.Fatalf("GET settings (extension) = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.Enabled || got.CanWrite {
		t.Fatalf("extension settings = %+v", got)
	}
	for _, c := range []struct{ method, path string }{
		{"PUT", "/api/v1/health/settings"},
		{"GET", "/api/v1/health/profile"},
		{"PUT", "/api/v1/health/profile"},
		{"GET", "/api/v1/health/events"},
		{"POST", "/api/v1/health/events"},
		{"PUT", "/api/v1/health/events/hev_1"},
		{"DELETE", "/api/v1/health/events/hev_1"},
		{"GET", "/api/v1/health/reports"},
		{"POST", "/api/v1/health/reports"},
		{"PUT", "/api/v1/health/reports/hrp_1"},
		{"DELETE", "/api/v1/health/reports/hrp_1"},
		{"GET", "/api/v1/health/metrics/series"},
		{"GET", "/api/v1/health/export"},
		{"POST", "/api/v1/health/import"},
	} {
		rec = healthHTTP(t, s, c.method, c.path, map[string]any{"enabled": false}, roleExtension)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with non-full role = %d, want 403", c.method, c.path, rec.Code)
		}
	}

	// Toggle off -> broadcasts health_settings WS event and hides MCP health tools.
	rec = healthHTTP(t, s, "PUT", "/api/v1/health/settings", map[string]any{"enabled": false}, roleFull)
	if rec.Code != 200 {
		t.Fatalf("PUT settings false = %d %s", rec.Code, rec.Body.String())
	}
	f.mu.Lock()
	foundEvent := slices.Contains(f.events, "health_settings")
	f.mu.Unlock()
	if !foundEvent {
		t.Fatalf("expected health_settings WS broadcast, got %v", f.events)
	}
	if s.isOwnTool(context.Background(), "health_profile_get") {
		t.Fatal("health_profile_get should not be listed when health tab is disabled")
	}
	if strings.Contains(s.claudeMD(context.Background(), "server", false), "health_event_add") {
		t.Fatal("claudeMD should omit health guidance when health tab is disabled")
	}

	// Toggle back on.
	rec = healthHTTP(t, s, "PUT", "/api/v1/health/settings", map[string]any{"enabled": true}, roleFull)
	if rec.Code != 200 {
		t.Fatalf("PUT settings true = %d", rec.Code)
	}
	if !s.isOwnTool(context.Background(), "health_profile_get") {
		t.Fatal("health_profile_get should be listed when health tab is re-enabled")
	}
}

func TestHealthRecordsHTTPCRUDSeriesExportImport(t *testing.T) {
	s, _, _ := newHealthRecordsTestService(t)

	// Profile GET (empty) & PUT.
	rec := healthHTTP(t, s, "GET", "/api/v1/health/profile", nil, roleFull)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"allergies":[]`) {
		t.Fatalf("GET empty profile = %d %s", rec.Code, rec.Body.String())
	}
	rec = healthHTTP(t, s, "PUT", "/api/v1/health/profile", db.HealthProfile{
		BloodType:             "B+",
		Allergies:             []string{"Pollen"},
		DrugContraindications: []string{"ExampleDrugA"},
		ChronicConditions:     []string{"Mild rhinitis"},
		Optometry: db.HealthOptometry{
			RightEye: db.HealthEyeRx{SPH: "-1.50", CYL: "-0.25", Axis: "180"},
			LeftEye:  db.HealthEyeRx{SPH: "-1.25"},
			PD:       "62mm",
			ExamDate: "2026-02-01",
			Clinic:   "Example Vision",
		},
		EmergencyNotes: "Synthetic test note",
	}, roleFull)
	if rec.Code != 200 {
		t.Fatalf("PUT profile = %d %s", rec.Code, rec.Body.String())
	}

	// Events CRUD + filters.
	now := time.Now().UTC()
	recentAt := now.AddDate(0, -1, 0)
	oldAt := now.AddDate(-1, -2, 0)
	temp := 37.9
	rec = healthHTTP(t, s, "POST", "/api/v1/health/events", db.HealthEvent{
		DedupKey:     "ev-recent",
		OccurredAt:   recentAt,
		Kind:         "symptom",
		Title:        "Evening low fever",
		Symptoms:     []string{"fever", "headache"},
		Severity:     "mild",
		TemperatureC: &temp,
		Medications:  []db.HealthMedication{{Name: "Acetaminophen", Dose: "500mg", Frequency: "PRN"}},
		Notes:        "Recovered next day",
	}, roleFull)
	if rec.Code != 200 {
		t.Fatalf("POST event recent = %d %s", rec.Code, rec.Body.String())
	}
	var ev1 db.HealthEvent
	_ = json.Unmarshal(rec.Body.Bytes(), &ev1)

	// Duplicate dedup_key returns 409.
	rec = healthHTTP(t, s, "POST", "/api/v1/health/events", db.HealthEvent{
		DedupKey: "ev-recent",
		Kind:     "symptom",
		Title:    "Dup",
	}, roleFull)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate event dedup_key = %d, want 409", rec.Code)
	}

	rec = healthHTTP(t, s, "POST", "/api/v1/health/events", db.HealthEvent{
		OccurredAt: oldAt,
		Kind:       "vaccine",
		Title:      "Annual flu vaccine",
	}, roleFull)
	if rec.Code != 200 {
		t.Fatalf("POST event old = %d %s", rec.Code, rec.Body.String())
	}
	var ev2 db.HealthEvent
	_ = json.Unmarshal(rec.Body.Bytes(), &ev2)

	rec = healthHTTP(t, s, "GET", "/api/v1/health/events?kind=symptom&q=headache", nil, roleFull)
	if rec.Code != 200 {
		t.Fatalf("GET events filtered = %d", rec.Code)
	}
	var evList struct {
		Events []db.HealthEvent `json:"events"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &evList)
	if len(evList.Events) != 1 || evList.Events[0].ID != ev1.ID {
		t.Fatalf("filtered events = %+v", evList.Events)
	}

	ev1.Diagnosis = "Mild viral URI"
	rec = healthHTTP(t, s, "PUT", "/api/v1/health/events/"+ev1.ID, ev1, roleFull)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Mild viral URI") {
		t.Fatalf("PUT event = %d %s", rec.Code, rec.Body.String())
	}

	// Reports CRUD + auto metric status + multi-year series.
	g2024, g2025, g2026 := 5.1, 6.4, 5.5
	rMin, rMax := 3.9, 6.1
	tg2026, tgMax := 2.3, 1.7
	for _, rep := range []db.HealthReport{
		{
			ReportDate:  "2024-06-15",
			Institution: "Example Clinic",
			Title:       "Checkup 2024",
			Metrics:     []db.HealthMetric{{Name: "Fasting Glucose", Category: "Metabolic", Value: &g2024, Unit: "mmol/L", RefMin: &rMin, RefMax: &rMax}},
		},
		{
			ReportDate:  "2026-06-15",
			Institution: "Example Hospital",
			Title:       "Checkup 2026",
			Summary:     "Watch triglycerides",
			Metrics: []db.HealthMetric{
				{Name: "Fasting Glucose", Category: "Metabolic", Value: &g2026, Unit: "mmol/L", RefMin: &rMin, RefMax: &rMax},
				{Name: "Triglycerides", Category: "Lipid", Value: &tg2026, Unit: "mmol/L", RefMax: &tgMax},
			},
		},
		{
			ReportDate:  "2025-06-15",
			Institution: "Example Hospital",
			Title:       "Checkup 2025",
			Metrics:     []db.HealthMetric{{Name: "Fasting Glucose", Category: "Metabolic", Value: &g2025, Unit: "mmol/L", RefMin: &rMin, RefMax: &rMax}},
		},
	} {
		rec = healthHTTP(t, s, "POST", "/api/v1/health/reports", rep, roleFull)
		if rec.Code != 200 {
			t.Fatalf("POST report %s = %d %s", rep.Title, rec.Code, rec.Body.String())
		}
	}

	rec = healthHTTP(t, s, "GET", "/api/v1/health/metrics/series?name=fasting+glucose", nil, roleFull)
	if rec.Code != 200 {
		t.Fatalf("GET series = %d %s", rec.Code, rec.Body.String())
	}
	var seriesResp struct {
		Series []HealthMetricSeries `json:"series"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &seriesResp)
	if len(seriesResp.Series) != 1 || len(seriesResp.Series[0].Points) != 3 {
		t.Fatalf("series = %+v", seriesResp.Series)
	}
	pts := seriesResp.Series[0].Points
	if pts[0].ReportDate != "2024-06-15" || pts[1].ReportDate != "2025-06-15" || pts[2].ReportDate != "2026-06-15" {
		t.Fatalf("series dates not ascending: %+v", pts)
	}
	if pts[1].Status != "high" || seriesResp.Series[0].LatestStatus != "normal" {
		t.Fatalf("auto metric statuses unexpected: %+v", seriesResp.Series[0])
	}

	// Export JSON.
	rec = healthHTTP(t, s, "GET", "/api/v1/health/export?format=json", nil, roleFull)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"schema_version":1`) {
		t.Fatalf("GET export json = %d %s", rec.Code, rec.Body.String())
	}

	// Export Markdown (raw & wrap=json) with 6-month filter.
	rec = healthHTTP(t, s, "GET", "/api/v1/health/export?format=markdown&months=6", nil, roleFull)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/markdown") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "health-summary.md") {
		t.Fatalf("GET export markdown headers = %d %v", rec.Code, rec.Header())
	}
	md := rec.Body.String()
	for _, want := range []string{"# Health Summary", "B+", "Pollen", "Evening low fever", "Triglycerides", "**high**", "Example Vision"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown export missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Annual flu vaccine") {
		t.Errorf("markdown export (6 months) should exclude 14-month-old event:\n%s", md)
	}

	rec = healthHTTP(t, s, "GET", "/api/v1/health/export?format=markdown&wrap=json", nil, roleFull)
	var wrapped struct {
		Markdown string `json:"markdown"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &wrapped) != nil || !strings.Contains(wrapped.Markdown, "# Health Summary") {
		t.Fatalf("GET export markdown wrap=json = %d %s", rec.Code, rec.Body.String())
	}

	// Import dry-run & idempotent apply.
	imp := db.HealthImportPayload{
		SchemaVersion: 1,
		Profile:       &db.HealthProfile{Allergies: []string{"Pollen", "Dust"}},
		Events: []db.HealthEvent{
			{DedupKey: "ev-recent", OccurredAt: recentAt, Kind: "symptom", Title: "Already exists"},
			{DedupKey: "ev-new-1", OccurredAt: recentAt, Kind: "note", Title: "Imported note"},
			{DedupKey: "ev-new-1", OccurredAt: recentAt, Kind: "note", Title: "Dup inside payload"},
		},
		Reports: []db.HealthReport{
			{
				DedupKey:   "rep-imp-1",
				ReportDate: "2023-06-15",
				Title:      "Checkup 2023",
				Metrics:    []db.HealthMetric{{Name: "Fasting Glucose", Value: &g2024, Unit: "mmol/L", RefMin: &rMin, RefMax: &rMax}},
			},
		},
	}
	rec = healthHTTP(t, s, "POST", "/api/v1/health/import?dry_run=1", imp, roleFull)
	var dry db.HealthImportResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &dry) != nil ||
		!dry.DryRun || !dry.ProfileUpdated || dry.EventsInserted != 1 || dry.EventsSkipped != 2 || dry.ReportsInserted != 1 || dry.MetricsInserted != 1 {
		t.Fatalf("import dry_run = %d %+v %s", rec.Code, dry, rec.Body.String())
	}
	rec = healthHTTP(t, s, "POST", "/api/v1/health/import", imp, roleFull)
	var applied db.HealthImportResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &applied) != nil ||
		applied.DryRun || !applied.ProfileUpdated || applied.EventsInserted != 1 || applied.EventsSkipped != 2 || applied.ReportsInserted != 1 || applied.MetricsInserted != 1 {
		t.Fatalf("import apply = %d %+v", rec.Code, applied)
	}
	// Repeat import is fully idempotent.
	rec = healthHTTP(t, s, "POST", "/api/v1/health/import", imp, roleFull)
	var again db.HealthImportResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &again) != nil ||
		again.ProfileUpdated || again.EventsInserted != 0 || again.EventsSkipped != 3 || again.ReportsInserted != 0 || again.ReportsSkipped != 1 {
		t.Fatalf("import second run = %d %+v", rec.Code, again)
	}

	// Delete event & check 404.
	if rec := healthHTTP(t, s, "DELETE", "/api/v1/health/events/"+ev2.ID, nil, roleFull); rec.Code != 200 {
		t.Fatalf("DELETE event = %d", rec.Code)
	}
	if rec := healthHTTP(t, s, "DELETE", "/api/v1/health/events/"+ev2.ID, nil, roleFull); rec.Code != 404 {
		t.Fatalf("DELETE missing event = %d, want 404", rec.Code)
	}
}

func TestHealthMCPToolsPrivacyAndPrompt(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newHealthRecordsTestService(t)

	// All 6 tools present when healthRecordStore + enabled, absent on plain storeless service.
	tools := s.Tools(ctx)
	names := make([]string, 0, len(tools))
	for _, tl := range tools {
		names = append(names, tl.Name)
		if isHealthRecordTool(tl.Name) {
			if !strings.HasPrefix(string(tl.InputSchema), `{"type":"object"`) {
				t.Errorf("tool %s bad schema: %s", tl.Name, tl.InputSchema)
			}
			if strings.Contains(string(tl.InputSchema), `"enum":[]`) || strings.Contains(string(tl.InputSchema), `""`) {
				t.Errorf("tool %s schema contains empty enum or empty string: %s", tl.Name, tl.InputSchema)
			}
		}
	}
	for _, want := range healthRecordToolNames {
		if !slices.Contains(names, want) || !s.isOwnTool(ctx, want) {
			t.Errorf("expected tool %s to be exposed and own", want)
		}
	}
	plain := newTestService(t, healthHub())
	for _, want := range healthRecordToolNames {
		if plain.isOwnTool(ctx, want) {
			t.Errorf("plain service without healthRecordStore should not expose %s", want)
		}
	}

	// Prompt rendering includes HealthRecords guidance when enabled.
	if md := s.claudeMD(ctx, "server", false); !strings.Contains(md, "health_event_add") || !strings.Contains(md, "Private Health archive") {
		t.Fatalf("claudeMD missing HealthRecords section:\n%s", md)
	}
	if md := plain.claudeMD(ctx, "server", false); strings.Contains(md, "health_event_add") {
		t.Fatalf("plain claudeMD should not include HealthRecords section")
	}
	if hmd := s.healthPrompt(ctx, "server").Render(); !strings.Contains(hmd, "health_profile_get") || !strings.Contains(hmd, "Private Health archive") {
		t.Fatalf("healthPrompt missing HealthRecords section:\n%s", hmd)
	}
	if hmd := plain.healthPrompt(ctx, "server").Render(); strings.Contains(hmd, "health_profile_get") {
		t.Fatalf("plain healthPrompt should not include HealthRecords section")
	}

	// Tool calls in private main session.
	res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "main-0000-0000", Name: "health_profile_update",
		Arguments: json.RawMessage(`{"blood_type":"A+","allergies":["Penicillin"]}`)})
	if res.IsError || !strings.Contains(res.Content[0].Text, `"blood_type":"A+"`) {
		t.Fatalf("health_profile_update: %+v", res)
	}
	res = s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "main-0000-0000", Name: "health_profile_get"})
	if res.IsError || !strings.Contains(res.Content[0].Text, "Penicillin") {
		t.Fatalf("health_profile_get: %+v", res)
	}

	res = s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "main-0000-0000", Name: "health_event_add",
		Arguments: json.RawMessage(`{"kind":"symptom","title":"Mild cough","symptoms":["cough"],"severity":"mild"}`)})
	if res.IsError {
		t.Fatalf("health_event_add: %+v", res)
	}
	var addedEv db.HealthEvent
	if err := json.Unmarshal([]byte(res.Content[0].Text), &addedEv); err != nil || addedEv.Source != "chat" || addedEv.ConversationID != "main-0000-0000" {
		t.Fatalf("health_event_add defaults = %+v, %v", addedEv, err)
	}

	res = s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "main-0000-0000", Name: "health_event_list",
		Arguments: json.RawMessage(`{"kind":"symptom"}`)})
	if res.IsError || !strings.Contains(res.Content[0].Text, "Mild cough") {
		t.Fatalf("health_event_list: %+v", res)
	}

	res = s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "main-0000-0000", Name: "health_report_add",
		Arguments: json.RawMessage(`{"report_date":"2026-05-10","title":"Lab Panel","metrics":[{"name":"LDL","value":3.8,"unit":"mmol/L","ref_max":3.4}]}`)})
	if res.IsError {
		t.Fatalf("health_report_add: %+v", res)
	}
	var addedRep db.HealthReport
	if err := json.Unmarshal([]byte(res.Content[0].Text), &addedRep); err != nil || addedRep.Source != "chat" || len(addedRep.Metrics) != 1 || addedRep.Metrics[0].Status != "high" {
		t.Fatalf("health_report_add result = %+v, %v", addedRep, err)
	}

	res = s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "main-0000-0000", Name: "health_summary",
		Arguments: json.RawMessage(`{"months":6}`)})
	if res.IsError || !strings.Contains(res.Content[0].Text, "Mild cough") || !strings.Contains(res.Content[0].Text, "LDL") {
		t.Fatalf("health_summary: %+v", res)
	}

	// Outward-facing conversations (OriginLarkAgent & OriginInbox) must be refused on all 6 tools.
	s.originSet(ctx, "server", "lark-agent-sess-1", OriginLarkAgent, "chat-1", "")
	for _, name := range healthRecordToolNames {
		res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "lark-agent-sess-1", Name: name, Arguments: json.RawMessage(`{}`)})
		if !res.IsError || !strings.Contains(res.Content[0].Text, "private sessions") {
			t.Errorf("outward lark_agent session %s should be refused, got %+v", name, res)
		}
	}
	s.originSet(ctx, "server", "inbox-sess-1", OriginInbox, "item-1", "")
	for _, name := range healthRecordToolNames {
		res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "inbox-sess-1", Name: name, Arguments: json.RawMessage(`{}`)})
		if !res.IsError {
			t.Errorf("outward inbox session %s should be refused, got %+v", name, res)
		}
	}

	// Meeting turn: read-only health tools allowed; write health tools refused.
	_, _ = s.meetingTurnSent("server", "main-0000-0000", "rec-1", true)
	for _, name := range []string{"health_profile_get", "health_event_list", "health_summary"} {
		if _, refused := s.meetingRefuses(ctx, "server", "main-0000-0000", name, true); refused {
			t.Errorf("read-only health tool %s refused during meeting turn", name)
		}
	}
	for _, name := range []string{"health_profile_update", "health_event_add", "health_report_add"} {
		if _, refused := s.meetingRefuses(ctx, "server", "main-0000-0000", name, true); !refused {
			t.Errorf("write health tool %s allowed during meeting turn", name)
		}
	}
}
