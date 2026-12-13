package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const healthSettingsKey = "health.settings"

type healthSettings struct {
	Enabled bool `json:"enabled"`
}

// healthRecordStore is the optional Postgres capability for the private Health archive.
type healthRecordStore interface {
	HealthProfile(ctx context.Context) (db.HealthProfile, error)
	SaveHealthProfile(ctx context.Context, p db.HealthProfile) (db.HealthProfile, error)
	ListHealthEvents(ctx context.Context, f db.HealthEventFilter) ([]db.HealthEvent, error)
	CreateHealthEvent(ctx context.Context, e db.HealthEvent) (db.HealthEvent, error)
	UpdateHealthEvent(ctx context.Context, e db.HealthEvent) (db.HealthEvent, error)
	DeleteHealthEvent(ctx context.Context, id string) error
	ListHealthReports(ctx context.Context, f db.HealthReportFilter) ([]db.HealthReport, error)
	CreateHealthReport(ctx context.Context, r db.HealthReport) (db.HealthReport, error)
	UpdateHealthReport(ctx context.Context, r db.HealthReport) (db.HealthReport, error)
	DeleteHealthReport(ctx context.Context, id string) error
	ImportHealthRecords(ctx context.Context, payload db.HealthImportPayload, dryRun bool) (db.HealthImportResult, error)
}

var _ healthRecordStore = (*db.DB)(nil)

var healthToolNames = []string{
	"health_profile_get",
	"health_profile_update",
	"health_event_add",
	"health_event_list",
	"health_report_add",
	"health_summary",
}

func isHealthRecordTool(name string) bool {
	return slices.Contains(healthToolNames, name)
}

var (
	validHealthEventKinds     = map[string]bool{"symptom": true, "visit": true, "medication": true, "checkup": true, "vaccine": true, "note": true}
	validHealthSeverities     = map[string]bool{"": true, "mild": true, "moderate": true, "severe": true}
	validHealthSources        = map[string]bool{"": true, "chat": true, "doubao": true, "1password": true, "manual": true}
	validHealthMetricStatuses = map[string]bool{"": true, "normal": true, "high": true, "low": true, "abnormal": true}
)

func (s *Service) healthRecordRoutes() {
	s.handle("GET /api/v1/health/settings", s.getHealthSettings)
	s.handle("PUT /api/v1/health/settings", s.putHealthSettings)
	s.handle("GET /api/v1/health/profile", s.getHealthProfile)
	s.handle("PUT /api/v1/health/profile", s.putHealthProfile)
	s.handle("GET /api/v1/health/events", s.listHealthEvents)
	s.handle("POST /api/v1/health/events", s.createHealthEvent)
	s.handle("PUT /api/v1/health/events/{id}", s.updateHealthEvent)
	s.handle("DELETE /api/v1/health/events/{id}", s.deleteHealthEvent)
	s.handle("GET /api/v1/health/reports", s.listHealthReports)
	s.handle("POST /api/v1/health/reports", s.createHealthReport)
	s.handle("PUT /api/v1/health/reports/{id}", s.updateHealthReport)
	s.handle("DELETE /api/v1/health/reports/{id}", s.deleteHealthReport)
	s.handle("GET /api/v1/health/metrics/series", s.getHealthMetricsSeries)
	s.handle("GET /api/v1/health/export", s.exportHealthRecords)
	s.handle("POST /api/v1/health/import", s.importHealthRecords)
}

func (s *Service) healthTabEnabledChecked(ctx context.Context) (bool, error) {
	if s == nil || s.store == nil {
		return true, nil
	}
	st := s.store()
	if st == nil {
		return true, nil
	}
	var set healthSettings
	found, err := st.Setting(ctx, healthSettingsKey, &set)
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	return set.Enabled, nil
}

func (s *Service) healthTabEnabled(ctx context.Context) bool {
	on, err := s.healthTabEnabledChecked(ctx)
	if err != nil {
		s.logf("assistant: health settings: %v", err)
		return false
	}
	return on
}

func (s *Service) healthRecordsEnabled(ctx context.Context) bool {
	if s == nil || s.store == nil {
		return false
	}
	if _, ok := s.store().(healthRecordStore); !ok {
		return false
	}
	return s.healthTabEnabled(ctx)
}

func (s *Service) healthRecordsTools(ctx context.Context) []proto.Tool {
	if !s.healthRecordsEnabled(ctx) {
		return nil
	}
	return toolsNamed(healthToolNames)
}

func (s *Service) requireHealthStore(w http.ResponseWriter, r *http.Request) healthRecordStore {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only a device with full access may access private health records"))
		return nil
	}
	if s == nil || s.store == nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "not_supported", errors.New("health archive requires a database"))
		return nil
	}
	st, ok := s.store().(healthRecordStore)
	if !ok || st == nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "not_supported", errors.New("health archive requires a database"))
		return nil
	}
	return st
}

func (s *Service) getHealthSettings(w http.ResponseWriter, r *http.Request) {
	on, err := s.healthTabEnabledChecked(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"enabled": on, "can_write": fullRole(r)})
}

func (s *Service) putHealthSettings(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only a device with full access may change health settings"))
		return
	}
	var st Store
	if s != nil && s.store != nil {
		st = s.store()
	}
	if st == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("health settings require a database"))
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeBody(w, r, &body, 4<<10); err != nil || body.Enabled == nil {
		writeBodyErr(w, err, errors.New("enabled is required"))
		return
	}
	if err := st.PutSetting(r.Context(), healthSettingsKey, healthSettings{Enabled: *body.Enabled}); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	s.event(r.Context(), map[string]any{"type": "health_settings", "enabled": *body.Enabled})
	s.mcpChanges.notify()
	apierr.WriteJSON(w, map[string]any{"enabled": *body.Enabled, "can_write": true})
}

func (s *Service) getHealthProfile(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	p, err := st.HealthProfile(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, p)
}

func (s *Service) putHealthProfile(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	var body db.HealthProfile
	if err := decodeBody(w, r, &body, 256<<10); err != nil {
		writeBodyErr(w, err, errors.New("invalid health profile payload"))
		return
	}
	saved, err := st.SaveHealthProfile(r.Context(), body)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, saved)
}

func parseHealthTime(raw string, endOfDay bool) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			u := t.UTC()
			return &u, nil
		}
	}
	if t, err := time.Parse(time.DateOnly, raw); err == nil {
		u := t.UTC()
		if endOfDay {
			u = u.Add(24*time.Hour - time.Nanosecond)
		}
		return &u, nil
	}
	return nil, fmt.Errorf("invalid timestamp %q: want RFC3339 or YYYY-MM-DD", raw)
}

func validateHealthEvent(e *db.HealthEvent, defaultSource string) error {
	e.Title = strings.TrimSpace(e.Title)
	if e.Title == "" {
		return errors.New("title is required")
	}
	e.Kind = strings.TrimSpace(e.Kind)
	if e.Kind == "" {
		e.Kind = "note"
	}
	if !validHealthEventKinds[e.Kind] {
		return fmt.Errorf("invalid kind %q", e.Kind)
	}
	e.Severity = strings.TrimSpace(e.Severity)
	if !validHealthSeverities[e.Severity] {
		return fmt.Errorf("invalid severity %q", e.Severity)
	}
	e.Source = strings.TrimSpace(e.Source)
	if e.Source == "" {
		e.Source = defaultSource
	}
	if !validHealthSources[e.Source] {
		return fmt.Errorf("invalid source %q", e.Source)
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now().UTC()
	} else {
		e.OccurredAt = e.OccurredAt.UTC()
	}
	if e.Symptoms == nil {
		e.Symptoms = []string{}
	}
	if e.Medications == nil {
		e.Medications = []db.HealthMedication{}
	}
	return nil
}

func validateHealthReport(r *db.HealthReport, defaultSource string) error {
	r.Title = strings.TrimSpace(r.Title)
	if r.Title == "" {
		return errors.New("title is required")
	}
	r.ReportDate = strings.TrimSpace(r.ReportDate)
	if r.ReportDate == "" {
		return errors.New("report_date is required")
	}
	r.Source = strings.TrimSpace(r.Source)
	if r.Source == "" {
		r.Source = defaultSource
	}
	if !validHealthSources[r.Source] {
		return fmt.Errorf("invalid source %q", r.Source)
	}
	if r.Metrics == nil {
		r.Metrics = []db.HealthMetric{}
	}
	for i := range r.Metrics {
		r.Metrics[i].Name = strings.TrimSpace(r.Metrics[i].Name)
		if r.Metrics[i].Name == "" {
			return fmt.Errorf("metrics[%d].name is required", i)
		}
		r.Metrics[i].Status = strings.ToLower(strings.TrimSpace(r.Metrics[i].Status))
		if !validHealthMetricStatuses[r.Metrics[i].Status] {
			return fmt.Errorf("metrics[%d].status %q must be normal, high, or low", i, r.Metrics[i].Status)
		}
		r.Metrics[i].Status = db.ComputeHealthMetricStatus(r.Metrics[i])
	}
	return nil
}

func parseLimitParam(raw string, def, max int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, errors.New("limit must be a positive integer")
	}
	if n > max {
		n = max
	}
	return n, nil
}

func (s *Service) listHealthEvents(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	q := r.URL.Query()
	kind := strings.TrimSpace(q.Get("kind"))
	if kind != "" && !validHealthEventKinds[kind] {
		apierr.Write(w, http.StatusBadRequest, fmt.Errorf("invalid kind %q", kind))
		return
	}
	from, err := parseHealthTime(q.Get("from"), false)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	to, err := parseHealthTime(q.Get("to"), true)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	limit, err := parseLimitParam(q.Get("limit"), 200, 500)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	query := strings.TrimSpace(q.Get("q"))
	if query == "" {
		query = strings.TrimSpace(q.Get("query"))
	}
	events, err := st.ListHealthEvents(r.Context(), db.HealthEventFilter{
		Kind:  kind,
		Query: query,
		From:  from,
		To:    to,
		Limit: limit,
	})
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if events == nil {
		events = []db.HealthEvent{}
	}
	apierr.WriteJSON(w, map[string]any{"events": events})
}

func (s *Service) createHealthEvent(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	var body db.HealthEvent
	if err := decodeBody(w, r, &body, 256<<10); err != nil {
		writeBodyErr(w, err, errors.New("invalid health event payload"))
		return
	}
	if err := validateHealthEvent(&body, "manual"); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	saved, err := st.CreateHealthEvent(r.Context(), body)
	if errors.Is(err, db.ErrHealthDuplicateKey) {
		apierr.WriteCode(w, http.StatusConflict, "conflict", err)
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, saved)
}

func (s *Service) updateHealthEvent(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("id is required"))
		return
	}
	var body db.HealthEvent
	if err := decodeBody(w, r, &body, 256<<10); err != nil {
		writeBodyErr(w, err, errors.New("invalid health event payload"))
		return
	}
	body.ID = id
	if err := validateHealthEvent(&body, "manual"); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	saved, err := st.UpdateHealthEvent(r.Context(), body)
	if errors.Is(err, db.ErrHealthEventNotFound) {
		apierr.Write(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, db.ErrHealthDuplicateKey) {
		apierr.WriteCode(w, http.StatusConflict, "conflict", err)
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, saved)
}

func (s *Service) deleteHealthEvent(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("id is required"))
		return
	}
	err := st.DeleteHealthEvent(r.Context(), id)
	if errors.Is(err, db.ErrHealthEventNotFound) {
		apierr.Write(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"ok": true})
}

func (s *Service) listHealthReports(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	q := r.URL.Query()
	limit, err := parseLimitParam(q.Get("limit"), 200, 500)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	query := strings.TrimSpace(q.Get("q"))
	if query == "" {
		query = strings.TrimSpace(q.Get("query"))
	}
	reports, err := st.ListHealthReports(r.Context(), db.HealthReportFilter{Query: query, Limit: limit})
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if reports == nil {
		reports = []db.HealthReport{}
	}
	apierr.WriteJSON(w, map[string]any{"reports": reports})
}

func (s *Service) createHealthReport(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	var body db.HealthReport
	if err := decodeBody(w, r, &body, 1<<20); err != nil {
		writeBodyErr(w, err, errors.New("invalid health report payload"))
		return
	}
	if err := validateHealthReport(&body, "manual"); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	saved, err := st.CreateHealthReport(r.Context(), body)
	if errors.Is(err, db.ErrHealthDuplicateKey) {
		apierr.WriteCode(w, http.StatusConflict, "conflict", err)
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, saved)
}

func (s *Service) updateHealthReport(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("id is required"))
		return
	}
	var body db.HealthReport
	if err := decodeBody(w, r, &body, 1<<20); err != nil {
		writeBodyErr(w, err, errors.New("invalid health report payload"))
		return
	}
	body.ID = id
	if err := validateHealthReport(&body, "manual"); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	saved, err := st.UpdateHealthReport(r.Context(), body)
	if errors.Is(err, db.ErrHealthReportNotFound) {
		apierr.Write(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, db.ErrHealthDuplicateKey) {
		apierr.WriteCode(w, http.StatusConflict, "conflict", err)
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, saved)
}

func (s *Service) deleteHealthReport(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("id is required"))
		return
	}
	err := st.DeleteHealthReport(r.Context(), id)
	if errors.Is(err, db.ErrHealthReportNotFound) {
		apierr.Write(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"ok": true})
}

type HealthMetricPoint struct {
	ReportID    string   `json:"report_id"`
	ReportDate  string   `json:"report_date"`
	ReportTitle string   `json:"report_title"`
	Institution string   `json:"institution"`
	Value       *float64 `json:"value,omitempty"`
	ValueText   string   `json:"value_text"`
	Unit        string   `json:"unit"`
	RefMin      *float64 `json:"ref_min,omitempty"`
	RefMax      *float64 `json:"ref_max,omitempty"`
	RefText     string   `json:"ref_text"`
	Status      string   `json:"status"`
}

type HealthMetricSeries struct {
	Name         string              `json:"name"`
	Category     string              `json:"category"`
	Unit         string              `json:"unit"`
	RefMin       *float64            `json:"ref_min,omitempty"`
	RefMax       *float64            `json:"ref_max,omitempty"`
	LatestStatus string              `json:"latest_status"`
	Points       []HealthMetricPoint `json:"points"`
}

func buildHealthMetricSeries(reports []db.HealthReport, filterName string) []HealthMetricSeries {
	sortedReports := slices.Clone(reports)
	sort.Slice(sortedReports, func(i, j int) bool {
		if sortedReports[i].ReportDate != sortedReports[j].ReportDate {
			return sortedReports[i].ReportDate < sortedReports[j].ReportDate
		}
		if !sortedReports[i].CreatedAt.Equal(sortedReports[j].CreatedAt) {
			return sortedReports[i].CreatedAt.Before(sortedReports[j].CreatedAt)
		}
		return sortedReports[i].ID < sortedReports[j].ID
	})
	filterNorm := strings.ToLower(strings.TrimSpace(filterName))
	byKey := map[string]*HealthMetricSeries{}
	for _, rep := range sortedReports {
		for _, m := range rep.Metrics {
			name := strings.TrimSpace(m.Name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if filterNorm != "" && key != filterNorm {
				continue
			}
			status := db.ComputeHealthMetricStatus(m)
			sr := byKey[key]
			if sr == nil {
				sr = &HealthMetricSeries{Points: []HealthMetricPoint{}}
				byKey[key] = sr
			}
			sr.Name = name
			if m.Category != "" {
				sr.Category = m.Category
			}
			if m.Unit != "" {
				sr.Unit = m.Unit
			}
			if m.RefMin != nil {
				sr.RefMin = m.RefMin
			}
			if m.RefMax != nil {
				sr.RefMax = m.RefMax
			}
			sr.LatestStatus = status
			sr.Points = append(sr.Points, HealthMetricPoint{
				ReportID:    rep.ID,
				ReportDate:  rep.ReportDate,
				ReportTitle: rep.Title,
				Institution: rep.Institution,
				Value:       m.Value,
				ValueText:   m.ValueText,
				Unit:        m.Unit,
				RefMin:      m.RefMin,
				RefMax:      m.RefMax,
				RefText:     m.RefText,
				Status:      status,
			})
		}
	}
	out := make([]HealthMetricSeries, 0, len(byKey))
	for _, sr := range byKey {
		out = append(out, *sr)
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *Service) getHealthMetricsSeries(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	reports, err := st.ListHealthReports(r.Context(), db.HealthReportFilter{})
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	series := buildHealthMetricSeries(reports, r.URL.Query().Get("name"))
	apierr.WriteJSON(w, map[string]any{"series": series})
}

func formatMetricValue(m db.HealthMetric) string {
	val := strings.TrimSpace(m.ValueText)
	if val == "" && m.Value != nil {
		val = strconv.FormatFloat(*m.Value, 'f', -1, 64)
	}
	if val == "" {
		val = "-"
	}
	if m.Unit != "" {
		return val + " " + m.Unit
	}
	return val
}

func formatMetricRef(m db.HealthMetric) string {
	if strings.TrimSpace(m.RefText) != "" {
		return strings.TrimSpace(m.RefText)
	}
	if m.RefMin != nil && m.RefMax != nil {
		return strconv.FormatFloat(*m.RefMin, 'f', -1, 64) + "–" + strconv.FormatFloat(*m.RefMax, 'f', -1, 64)
	}
	if m.RefMax != nil {
		return "≤ " + strconv.FormatFloat(*m.RefMax, 'f', -1, 64)
	}
	if m.RefMin != nil {
		return "≥ " + strconv.FormatFloat(*m.RefMin, 'f', -1, 64)
	}
	return "-"
}

func hasOptometry(o db.HealthOptometry) bool {
	return o.RightEye.SPH != "" || o.RightEye.CYL != "" || o.RightEye.Axis != "" ||
		o.LeftEye.SPH != "" || o.LeftEye.CYL != "" || o.LeftEye.Axis != "" ||
		o.PD != "" || o.ExamDate != "" || o.Clinic != "" || o.Notes != ""
}

func formatEyeRx(rx db.HealthEyeRx) string {
	var parts []string
	if rx.SPH != "" {
		parts = append(parts, "SPH "+rx.SPH)
	}
	if rx.CYL != "" {
		parts = append(parts, "CYL "+rx.CYL)
	}
	if rx.Axis != "" {
		parts = append(parts, "Axis "+rx.Axis)
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

func buildHealthMarkdownSummary(profile db.HealthProfile, events []db.HealthEvent, reports []db.HealthReport, months int) string {
	return buildHealthMarkdownSummaryAt(profile, events, reports, months, time.Now().UTC())
}

func buildHealthMarkdownSummaryAt(profile db.HealthProfile, events []db.HealthEvent, reports []db.HealthReport, months int, now time.Time) string {
	if months <= 0 {
		months = 6
	}
	profile = db.NormalizeHealthProfile(profile)
	var b strings.Builder
	fmt.Fprintf(&b, "# Health Summary\n\n")
	fmt.Fprintf(&b, "- Generated: %s\n", now.UTC().Format(time.DateOnly))
	fmt.Fprintf(&b, "- Recent history window: last %d months\n\n", months)

	fmt.Fprintf(&b, "## Basic Profile\n\n")
	if profile.BloodType != "" {
		fmt.Fprintf(&b, "- **Blood Type**: %s\n", profile.BloodType)
	} else {
		fmt.Fprintf(&b, "- **Blood Type**: Not recorded\n")
	}
	if len(profile.Allergies) > 0 {
		fmt.Fprintf(&b, "- **Allergies**: %s\n", strings.Join(profile.Allergies, ", "))
	} else {
		fmt.Fprintf(&b, "- **Allergies**: None recorded\n")
	}
	if len(profile.DrugContraindications) > 0 {
		fmt.Fprintf(&b, "- **Drug Contraindications**: %s\n", strings.Join(profile.DrugContraindications, ", "))
	} else {
		fmt.Fprintf(&b, "- **Drug Contraindications**: None recorded\n")
	}
	if len(profile.ChronicConditions) > 0 {
		fmt.Fprintf(&b, "- **Chronic Conditions**: %s\n", strings.Join(profile.ChronicConditions, ", "))
	} else {
		fmt.Fprintf(&b, "- **Chronic Conditions**: None recorded\n")
	}
	if profile.EmergencyNotes != "" {
		fmt.Fprintf(&b, "- **Emergency Notes**: %s\n", profile.EmergencyNotes)
	}
	b.WriteString("\n")

	if hasOptometry(profile.Optometry) {
		o := profile.Optometry
		fmt.Fprintf(&b, "## Optometry\n\n")
		fmt.Fprintf(&b, "- **Right Eye (OD)**: %s\n", formatEyeRx(o.RightEye))
		fmt.Fprintf(&b, "- **Left Eye (OS)**: %s\n", formatEyeRx(o.LeftEye))
		if o.PD != "" {
			fmt.Fprintf(&b, "- **PD**: %s\n", o.PD)
		}
		if o.ExamDate != "" {
			fmt.Fprintf(&b, "- **Exam Date**: %s\n", o.ExamDate)
		}
		if o.Clinic != "" {
			fmt.Fprintf(&b, "- **Clinic**: %s\n", o.Clinic)
		}
		if o.Notes != "" {
			fmt.Fprintf(&b, "- **Notes**: %s\n", o.Notes)
		}
		b.WriteString("\n")
	}

	cutoff := now.UTC().AddDate(0, -months, 0)
	var recent []db.HealthEvent
	for _, ev := range events {
		if !ev.OccurredAt.Before(cutoff) {
			recent = append(recent, ev)
		}
	}
	sort.Slice(recent, func(i, j int) bool {
		return recent[i].OccurredAt.After(recent[j].OccurredAt)
	})
	fmt.Fprintf(&b, "## Recent Health History (Last %d Months)\n\n", months)
	if len(recent) == 0 {
		fmt.Fprintf(&b, "No events recorded in the last %d months.\n\n", months)
	} else {
		for _, ev := range recent {
			fmt.Fprintf(&b, "- **%s** [%s] %s", ev.OccurredAt.UTC().Format(time.DateOnly), ev.Kind, ev.Title)
			var details []string
			if ev.Severity != "" {
				details = append(details, "severity: "+ev.Severity)
			}
			if ev.TemperatureC != nil {
				details = append(details, fmt.Sprintf("temp: %.1f°C", *ev.TemperatureC))
			}
			if len(ev.Symptoms) > 0 {
				details = append(details, "symptoms: "+strings.Join(ev.Symptoms, ", "))
			}
			if ev.Diagnosis != "" {
				details = append(details, "diagnosis: "+ev.Diagnosis)
			}
			if len(ev.Medications) > 0 {
				var meds []string
				for _, m := range ev.Medications {
					part := m.Name
					if m.Dose != "" {
						part += " " + m.Dose
					}
					if m.Frequency != "" {
						part += " (" + m.Frequency + ")"
					}
					meds = append(meds, part)
				}
				details = append(details, "medications: "+strings.Join(meds, "; "))
			}
			if ev.HospitalOrDoctor != "" {
				details = append(details, "provider: "+ev.HospitalOrDoctor)
			}
			if ev.FollowUpDate != "" {
				details = append(details, "follow-up: "+ev.FollowUpDate)
			}
			if ev.Notes != "" {
				details = append(details, "notes: "+ev.Notes)
			}
			if len(details) > 0 {
				fmt.Fprintf(&b, " — %s", strings.Join(details, "; "))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	sortedReports := slices.Clone(reports)
	sort.Slice(sortedReports, func(i, j int) bool {
		if sortedReports[i].ReportDate != sortedReports[j].ReportDate {
			return sortedReports[i].ReportDate > sortedReports[j].ReportDate
		}
		return sortedReports[i].CreatedAt.After(sortedReports[j].CreatedAt)
	})
	fmt.Fprintf(&b, "## Checkup & Lab Reports\n\n")
	if len(sortedReports) == 0 {
		fmt.Fprintf(&b, "No checkup or lab reports recorded.\n")
	} else {
		for _, rep := range sortedReports {
			heading := fmt.Sprintf("### %s — %s", rep.ReportDate, rep.Title)
			if rep.Institution != "" {
				heading += " (" + rep.Institution + ")"
			}
			b.WriteString(heading + "\n\n")
			if rep.Summary != "" {
				fmt.Fprintf(&b, "%s\n\n", rep.Summary)
			}
			var abnormal, normal []db.HealthMetric
			for _, m := range rep.Metrics {
				m.Status = db.ComputeHealthMetricStatus(m)
				if m.Status == "high" || m.Status == "low" || m.Status == "abnormal" {
					abnormal = append(abnormal, m)
				} else {
					normal = append(normal, m)
				}
			}
			if len(abnormal) > 0 {
				b.WriteString("**Out-of-range metrics:**\n")
				for _, m := range abnormal {
					fmt.Fprintf(&b, "- **%s**: %s (ref: %s, status: **%s**)\n", m.Name, formatMetricValue(m), formatMetricRef(m), m.Status)
				}
				b.WriteString("\n")
			}
			if len(normal) > 0 {
				b.WriteString("**Normal metrics:**\n")
				for _, m := range normal {
					fmt.Fprintf(&b, "- %s: %s (ref: %s)\n", m.Name, formatMetricValue(m), formatMetricRef(m))
				}
				b.WriteString("\n")
			}
		}
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func (s *Service) exportHealthRecords(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	q := r.URL.Query()
	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "markdown" {
		apierr.Write(w, http.StatusBadRequest, fmt.Errorf("unsupported format %q: want json or markdown", format))
		return
	}
	profile, err := st.HealthProfile(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	events, err := st.ListHealthEvents(r.Context(), db.HealthEventFilter{})
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if events == nil {
		events = []db.HealthEvent{}
	}
	reports, err := st.ListHealthReports(r.Context(), db.HealthReportFilter{})
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if reports == nil {
		reports = []db.HealthReport{}
	}

	if format == "json" {
		apierr.WriteJSON(w, map[string]any{
			"schema_version": 1,
			"exported_at":    time.Now().UTC(),
			"profile":        profile,
			"events":         events,
			"reports":        reports,
		})
		return
	}

	months := 6
	if raw := strings.TrimSpace(q.Get("months")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 120 {
			apierr.Write(w, http.StatusBadRequest, errors.New("months must be an integer between 1 and 120"))
			return
		}
		months = n
	}
	md := buildHealthMarkdownSummary(profile, events, reports, months)
	if strings.EqualFold(strings.TrimSpace(q.Get("wrap")), "json") {
		apierr.WriteJSON(w, map[string]any{"markdown": md})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="health-summary.md"`)
	_, _ = w.Write([]byte(md))
}

func (s *Service) importHealthRecords(w http.ResponseWriter, r *http.Request) {
	st := s.requireHealthStore(w, r)
	if st == nil {
		return
	}
	var payload db.HealthImportPayload
	if err := decodeLargeBody(w, r, &payload, 4<<20); err != nil {
		writeBodyErr(w, err, errors.New("invalid health import payload"))
		return
	}
	if payload.SchemaVersion != 0 && payload.SchemaVersion != 1 {
		apierr.Write(w, http.StatusBadRequest, fmt.Errorf("unsupported schema_version %d", payload.SchemaVersion))
		return
	}
	for i := range payload.Events {
		if err := validateHealthEvent(&payload.Events[i], "manual"); err != nil {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("events[%d]: %w", i, err))
			return
		}
	}
	for i := range payload.Reports {
		if err := validateHealthReport(&payload.Reports[i], "manual"); err != nil {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("reports[%d]: %w", i, err))
			return
		}
	}
	dryRunRaw := strings.TrimSpace(r.URL.Query().Get("dry_run"))
	dryRun := dryRunRaw == "1" || strings.EqualFold(dryRunRaw, "true")
	res, err := st.ImportHealthRecords(r.Context(), payload, dryRun)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, res)
}

func (s *Service) toolHealth(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	_, guest, err := s.guestOf(ctx, machine, self)
	if err != nil || guest || s.isWorkMachine(machine) || isOutwardReader(ctx) {
		return "", errors.New("private health records are only available in private sessions")
	}
	if !s.healthTabEnabled(ctx) {
		return "", errors.New("health archive is disabled")
	}
	if s == nil || s.store == nil {
		return "", errors.New("health archive requires a database")
	}
	st, ok := s.store().(healthRecordStore)
	if !ok || st == nil {
		return "", errors.New("health archive requires a database")
	}

	switch name {
	case "health_profile_get":
		p, err := st.HealthProfile(ctx)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(p)
		return string(b), err

	case "health_profile_update":
		var a struct {
			Replace               bool               `json:"replace"`
			BloodType             string             `json:"blood_type"`
			Allergies             []string           `json:"allergies"`
			DrugContraindications []string           `json:"drug_contraindications"`
			ChronicConditions     []string           `json:"chronic_conditions"`
			Optometry             db.HealthOptometry `json:"optometry"`
			EmergencyNotes        string             `json:"emergency_notes"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		patch := db.HealthProfile{
			BloodType:             a.BloodType,
			Allergies:             a.Allergies,
			DrugContraindications: a.DrugContraindications,
			ChronicConditions:     a.ChronicConditions,
			Optometry:             a.Optometry,
			EmergencyNotes:        a.EmergencyNotes,
		}
		var next db.HealthProfile
		if a.Replace {
			next = db.NormalizeHealthProfile(patch)
		} else {
			cur, err := st.HealthProfile(ctx)
			if err != nil {
				return "", err
			}
			next, _ = db.MergeHealthProfile(cur, patch)
		}
		saved, err := st.SaveHealthProfile(ctx, next)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(saved)
		return string(b), err

	case "health_event_add":
		var a struct {
			Title            string                `json:"title"`
			Kind             string                `json:"kind"`
			OccurredAt       string                `json:"occurred_at"`
			Symptoms         []string              `json:"symptoms"`
			Severity         string                `json:"severity"`
			TemperatureC     *float64              `json:"temperature_c"`
			Medications      []db.HealthMedication `json:"medications"`
			HospitalOrDoctor string                `json:"hospital_or_doctor"`
			Diagnosis        string                `json:"diagnosis"`
			Notes            string                `json:"notes"`
			FollowUpDate     string                `json:"follow_up_date"`
			Source           string                `json:"source"`
			ConversationID   string                `json:"conversation_id"`
			DedupKey         string                `json:"dedup_key"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		var occurred time.Time
		if ts, err := parseHealthTime(a.OccurredAt, false); err != nil {
			return "", err
		} else if ts != nil {
			occurred = *ts
		}
		convID := strings.TrimSpace(a.ConversationID)
		if convID == "" {
			convID = self
		}
		ev := db.HealthEvent{
			DedupKey:         a.DedupKey,
			OccurredAt:       occurred,
			Kind:             a.Kind,
			Title:            a.Title,
			Symptoms:         a.Symptoms,
			Severity:         a.Severity,
			TemperatureC:     a.TemperatureC,
			Medications:      a.Medications,
			HospitalOrDoctor: a.HospitalOrDoctor,
			Diagnosis:        a.Diagnosis,
			Notes:            a.Notes,
			Source:           a.Source,
			ConversationID:   convID,
			FollowUpDate:     a.FollowUpDate,
		}
		if err := validateHealthEvent(&ev, "chat"); err != nil {
			return "", err
		}
		saved, err := st.CreateHealthEvent(ctx, ev)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(saved)
		return string(b), err

	case "health_event_list":
		var a struct {
			Kind  string `json:"kind"`
			Query string `json:"query"`
			From  string `json:"from"`
			To    string `json:"to"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		a.Kind = strings.TrimSpace(a.Kind)
		if a.Kind != "" && !validHealthEventKinds[a.Kind] {
			return "", fmt.Errorf("invalid kind %q", a.Kind)
		}
		from, err := parseHealthTime(a.From, false)
		if err != nil {
			return "", err
		}
		to, err := parseHealthTime(a.To, true)
		if err != nil {
			return "", err
		}
		limit := a.Limit
		if limit <= 0 {
			limit = 50
		} else if limit > 200 {
			limit = 200
		}
		events, err := st.ListHealthEvents(ctx, db.HealthEventFilter{
			Kind:  a.Kind,
			Query: strings.TrimSpace(a.Query),
			From:  from,
			To:    to,
			Limit: limit,
		})
		if err != nil {
			return "", err
		}
		if events == nil {
			events = []db.HealthEvent{}
		}
		b, err := json.Marshal(map[string]any{"events": events})
		return string(b), err

	case "health_report_add":
		var a struct {
			ReportDate  string            `json:"report_date"`
			Title       string            `json:"title"`
			Institution string            `json:"institution"`
			Summary     string            `json:"summary"`
			Source      string            `json:"source"`
			DedupKey    string            `json:"dedup_key"`
			Metrics     []db.HealthMetric `json:"metrics"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		rep := db.HealthReport{
			DedupKey:    a.DedupKey,
			ReportDate:  a.ReportDate,
			Institution: a.Institution,
			Title:       a.Title,
			Summary:     a.Summary,
			Source:      a.Source,
			Metrics:     a.Metrics,
		}
		if err := validateHealthReport(&rep, "chat"); err != nil {
			return "", err
		}
		saved, err := st.CreateHealthReport(ctx, rep)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(saved)
		return string(b), err

	case "health_summary":
		var a struct {
			Months int `json:"months"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		months := a.Months
		if months <= 0 {
			months = 6
		} else if months > 120 {
			months = 120
		}
		profile, err := st.HealthProfile(ctx)
		if err != nil {
			return "", err
		}
		events, err := st.ListHealthEvents(ctx, db.HealthEventFilter{})
		if err != nil {
			return "", err
		}
		reports, err := st.ListHealthReports(ctx, db.HealthReportFilter{})
		if err != nil {
			return "", err
		}
		return buildHealthMarkdownSummary(profile, events, reports, months), nil
	}

	return "", fmt.Errorf("unknown tool %s", name)
}
