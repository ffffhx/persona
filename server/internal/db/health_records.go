package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

var (
	ErrHealthEventNotFound  = errors.New("health event not found")
	ErrHealthReportNotFound = errors.New("health report not found")
	ErrHealthDuplicateKey   = errors.New("health record dedup_key already exists")
)

type HealthEyeRx struct {
	SPH  string `json:"sph"`
	CYL  string `json:"cyl"`
	Axis string `json:"axis"`
}

type HealthOptometry struct {
	RightEye HealthEyeRx `json:"right_eye"`
	LeftEye  HealthEyeRx `json:"left_eye"`
	PD       string      `json:"pd"`
	ExamDate string      `json:"exam_date"`
	Clinic   string      `json:"clinic"`
	Notes    string      `json:"notes"`
}

type HealthProfile struct {
	BloodType             string          `json:"blood_type"`
	Allergies             []string        `json:"allergies"`
	DrugContraindications []string        `json:"drug_contraindications"`
	ChronicConditions     []string        `json:"chronic_conditions"`
	Optometry             HealthOptometry `json:"optometry"`
	EmergencyNotes        string          `json:"emergency_notes"`
	UpdatedAt             time.Time       `json:"updated_at"`
}

type HealthMedication struct {
	Name      string `json:"name"`
	Dose      string `json:"dose"`
	Frequency string `json:"frequency"`
}

type HealthEvent struct {
	ID               string             `json:"id"`
	DedupKey         string             `json:"dedup_key,omitempty"`
	OccurredAt       time.Time          `json:"occurred_at"`
	Kind             string             `json:"kind"`
	Title            string             `json:"title"`
	Symptoms         []string           `json:"symptoms"`
	Severity         string             `json:"severity"`
	TemperatureC     *float64           `json:"temperature_c,omitempty"`
	Medications      []HealthMedication `json:"medications"`
	HospitalOrDoctor string             `json:"hospital_or_doctor"`
	Diagnosis        string             `json:"diagnosis"`
	Notes            string             `json:"notes"`
	Source           string             `json:"source"`
	ConversationID   string             `json:"conversation_id"`
	FollowUpDate     string             `json:"follow_up_date"`
	CreatedAt        time.Time          `json:"created_at"`
	UpdatedAt        time.Time          `json:"updated_at"`
}

type HealthMetric struct {
	ID        string   `json:"id,omitempty"`
	ReportID  string   `json:"report_id,omitempty"`
	SortOrder int      `json:"sort_order,omitempty"`
	Name      string   `json:"name"`
	Category  string   `json:"category"`
	Value     *float64 `json:"value,omitempty"`
	ValueText string   `json:"value_text"`
	Unit      string   `json:"unit"`
	RefMin    *float64 `json:"ref_min,omitempty"`
	RefMax    *float64 `json:"ref_max,omitempty"`
	RefText   string   `json:"ref_text"`
	Status    string   `json:"status"`
}

type HealthReport struct {
	ID          string         `json:"id"`
	DedupKey    string         `json:"dedup_key,omitempty"`
	ReportDate  string         `json:"report_date"`
	Institution string         `json:"institution"`
	Title       string         `json:"title"`
	Summary     string         `json:"summary"`
	Source      string         `json:"source"`
	Metrics     []HealthMetric `json:"metrics"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

type HealthEventFilter struct {
	Kind  string
	Query string
	From  *time.Time
	To    *time.Time
	Limit int
}

type HealthReportFilter struct {
	Query string
	Limit int
}

type HealthImportPayload struct {
	SchemaVersion int            `json:"schema_version"`
	Profile       *HealthProfile `json:"profile,omitempty"`
	Events        []HealthEvent  `json:"events"`
	Reports       []HealthReport `json:"reports"`
}

type HealthImportResult struct {
	DryRun          bool `json:"dry_run"`
	ProfileUpdated  bool `json:"profile_updated"`
	EventsInserted  int  `json:"events_inserted"`
	EventsSkipped   int  `json:"events_skipped"`
	ReportsInserted int  `json:"reports_inserted"`
	ReportsSkipped  int  `json:"reports_skipped"`
	MetricsInserted int  `json:"metrics_inserted"`
}

// NormalizeHealthProfile ensures non-nil slices and trims scalar/list entries.
func NormalizeHealthProfile(p HealthProfile) HealthProfile {
	p.BloodType = strings.TrimSpace(p.BloodType)
	p.Allergies = uniqueTrimmedStrings(p.Allergies)
	p.DrugContraindications = uniqueTrimmedStrings(p.DrugContraindications)
	p.ChronicConditions = uniqueTrimmedStrings(p.ChronicConditions)
	p.Optometry = normalizeHealthOptometry(p.Optometry)
	p.EmergencyNotes = strings.TrimSpace(p.EmergencyNotes)
	return p
}

func normalizeHealthOptometry(o HealthOptometry) HealthOptometry {
	o.RightEye.SPH = strings.TrimSpace(o.RightEye.SPH)
	o.RightEye.CYL = strings.TrimSpace(o.RightEye.CYL)
	o.RightEye.Axis = strings.TrimSpace(o.RightEye.Axis)
	o.LeftEye.SPH = strings.TrimSpace(o.LeftEye.SPH)
	o.LeftEye.CYL = strings.TrimSpace(o.LeftEye.CYL)
	o.LeftEye.Axis = strings.TrimSpace(o.LeftEye.Axis)
	o.PD = strings.TrimSpace(o.PD)
	o.ExamDate = strings.TrimSpace(o.ExamDate)
	o.Clinic = strings.TrimSpace(o.Clinic)
	o.Notes = strings.TrimSpace(o.Notes)
	return o
}

// MergeHealthProfile merges non-empty scalar fields and appends unique trimmed list items into cur.
// It reports whether any field actually changed.
func MergeHealthProfile(cur, patch HealthProfile) (HealthProfile, bool) {
	cur = NormalizeHealthProfile(cur)
	patch = NormalizeHealthProfile(patch)
	out := cur
	changed := false

	mergeStr := func(dst *string, src string) {
		if src != "" && *dst != src {
			*dst = src
			changed = true
		}
	}
	mergeList := func(dst *[]string, src []string) {
		if len(src) == 0 {
			return
		}
		combined := slices.Clone(*dst)
		for _, item := range src {
			if item != "" && !slices.Contains(combined, item) {
				combined = append(combined, item)
				changed = true
			}
		}
		*dst = combined
	}

	mergeStr(&out.BloodType, patch.BloodType)
	mergeList(&out.Allergies, patch.Allergies)
	mergeList(&out.DrugContraindications, patch.DrugContraindications)
	mergeList(&out.ChronicConditions, patch.ChronicConditions)
	mergeStr(&out.Optometry.RightEye.SPH, patch.Optometry.RightEye.SPH)
	mergeStr(&out.Optometry.RightEye.CYL, patch.Optometry.RightEye.CYL)
	mergeStr(&out.Optometry.RightEye.Axis, patch.Optometry.RightEye.Axis)
	mergeStr(&out.Optometry.LeftEye.SPH, patch.Optometry.LeftEye.SPH)
	mergeStr(&out.Optometry.LeftEye.CYL, patch.Optometry.LeftEye.CYL)
	mergeStr(&out.Optometry.LeftEye.Axis, patch.Optometry.LeftEye.Axis)
	mergeStr(&out.Optometry.PD, patch.Optometry.PD)
	mergeStr(&out.Optometry.ExamDate, patch.Optometry.ExamDate)
	mergeStr(&out.Optometry.Clinic, patch.Optometry.Clinic)
	mergeStr(&out.Optometry.Notes, patch.Optometry.Notes)
	mergeStr(&out.EmergencyNotes, patch.EmergencyNotes)
	return out, changed
}

// ComputeHealthMetricStatus computes "high", "low", or "normal" when status is empty.
func ComputeHealthMetricStatus(m HealthMetric) string {
	s := strings.ToLower(strings.TrimSpace(m.Status))
	if s != "" {
		return s
	}
	if m.Value != nil {
		if m.RefMax != nil && *m.Value > *m.RefMax {
			return "high"
		}
		if m.RefMin != nil && *m.Value < *m.RefMin {
			return "low"
		}
	}
	return "normal"
}

func normalizeHealthEvent(e HealthEvent) HealthEvent {
	e.ID = strings.TrimSpace(e.ID)
	e.DedupKey = strings.TrimSpace(e.DedupKey)
	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now().UTC()
	} else {
		e.OccurredAt = e.OccurredAt.UTC()
	}
	e.Kind = strings.TrimSpace(e.Kind)
	if e.Kind == "" {
		e.Kind = "note"
	}
	e.Title = strings.TrimSpace(e.Title)
	e.Symptoms = uniqueTrimmedStrings(e.Symptoms)
	e.Severity = strings.TrimSpace(e.Severity)
	if e.Medications == nil {
		e.Medications = []HealthMedication{}
	} else {
		meds := make([]HealthMedication, 0, len(e.Medications))
		for _, m := range e.Medications {
			m.Name = strings.TrimSpace(m.Name)
			m.Dose = strings.TrimSpace(m.Dose)
			m.Frequency = strings.TrimSpace(m.Frequency)
			if m.Name != "" {
				meds = append(meds, m)
			}
		}
		e.Medications = meds
	}
	e.HospitalOrDoctor = strings.TrimSpace(e.HospitalOrDoctor)
	e.Diagnosis = strings.TrimSpace(e.Diagnosis)
	e.Notes = strings.TrimSpace(e.Notes)
	e.Source = strings.TrimSpace(e.Source)
	if e.Source == "" {
		e.Source = "manual"
	}
	e.ConversationID = strings.TrimSpace(e.ConversationID)
	e.FollowUpDate = strings.TrimSpace(e.FollowUpDate)
	return e
}

func normalizeHealthMetric(m HealthMetric, reportID string, idx int) HealthMetric {
	m.ID = strings.TrimSpace(m.ID)
	if m.ID == "" {
		m.ID = newHealthID("hrm_")
	}
	m.ReportID = reportID
	m.SortOrder = idx
	m.Name = strings.TrimSpace(m.Name)
	m.Category = strings.TrimSpace(m.Category)
	m.ValueText = strings.TrimSpace(m.ValueText)
	m.Unit = strings.TrimSpace(m.Unit)
	m.RefText = strings.TrimSpace(m.RefText)
	m.Status = ComputeHealthMetricStatus(m)
	return m
}

func normalizeHealthReport(r HealthReport) HealthReport {
	r.ID = strings.TrimSpace(r.ID)
	r.DedupKey = strings.TrimSpace(r.DedupKey)
	r.ReportDate = strings.TrimSpace(r.ReportDate)
	r.Institution = strings.TrimSpace(r.Institution)
	r.Title = strings.TrimSpace(r.Title)
	r.Summary = strings.TrimSpace(r.Summary)
	r.Source = strings.TrimSpace(r.Source)
	if r.Source == "" {
		r.Source = "manual"
	}
	if r.Metrics == nil {
		r.Metrics = []HealthMetric{}
	}
	return r
}

func uniqueTrimmedStrings(in []string) []string {
	out := []string{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func newHealthID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func healthNullText(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

func isUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

type healthQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (d *DB) HealthProfile(ctx context.Context) (HealthProfile, error) {
	return readHealthProfile(ctx, d.pool)
}

func readHealthProfile(ctx context.Context, q healthQuerier) (HealthProfile, error) {
	var p HealthProfile
	var allergiesRaw, contraRaw, chronicRaw, optoRaw []byte
	err := q.QueryRow(ctx, `SELECT blood_type, allergies, drug_contraindications, chronic_conditions, optometry, emergency_notes, updated_at
		FROM health_profiles WHERE id = 'default'`).Scan(
		&p.BloodType, &allergiesRaw, &contraRaw, &chronicRaw, &optoRaw, &p.EmergencyNotes, &p.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return NormalizeHealthProfile(HealthProfile{}), nil
	}
	if err != nil {
		return HealthProfile{}, err
	}
	if err := json.Unmarshal(allergiesRaw, &p.Allergies); err != nil {
		return HealthProfile{}, fmt.Errorf("decode health_profiles.allergies: %w", err)
	}
	if err := json.Unmarshal(contraRaw, &p.DrugContraindications); err != nil {
		return HealthProfile{}, fmt.Errorf("decode health_profiles.drug_contraindications: %w", err)
	}
	if err := json.Unmarshal(chronicRaw, &p.ChronicConditions); err != nil {
		return HealthProfile{}, fmt.Errorf("decode health_profiles.chronic_conditions: %w", err)
	}
	if err := json.Unmarshal(optoRaw, &p.Optometry); err != nil {
		return HealthProfile{}, fmt.Errorf("decode health_profiles.optometry: %w", err)
	}
	p.UpdatedAt = p.UpdatedAt.UTC()
	return NormalizeHealthProfile(p), nil
}

func (d *DB) SaveHealthProfile(ctx context.Context, p HealthProfile) (HealthProfile, error) {
	return saveHealthProfile(ctx, d.pool, p)
}

func saveHealthProfile(ctx context.Context, q healthQuerier, p HealthProfile) (HealthProfile, error) {
	p = NormalizeHealthProfile(p)
	allergiesRaw, err := json.Marshal(p.Allergies)
	if err != nil {
		return HealthProfile{}, err
	}
	contraRaw, err := json.Marshal(p.DrugContraindications)
	if err != nil {
		return HealthProfile{}, err
	}
	chronicRaw, err := json.Marshal(p.ChronicConditions)
	if err != nil {
		return HealthProfile{}, err
	}
	optoRaw, err := json.Marshal(p.Optometry)
	if err != nil {
		return HealthProfile{}, err
	}
	err = q.QueryRow(ctx, `INSERT INTO health_profiles
		(id, blood_type, allergies, drug_contraindications, chronic_conditions, optometry, emergency_notes, updated_at)
		VALUES ('default', $1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (id) DO UPDATE SET
			blood_type = EXCLUDED.blood_type,
			allergies = EXCLUDED.allergies,
			drug_contraindications = EXCLUDED.drug_contraindications,
			chronic_conditions = EXCLUDED.chronic_conditions,
			optometry = EXCLUDED.optometry,
			emergency_notes = EXCLUDED.emergency_notes,
			updated_at = now()
		RETURNING updated_at`,
		p.BloodType, allergiesRaw, contraRaw, chronicRaw, optoRaw, p.EmergencyNotes,
	).Scan(&p.UpdatedAt)
	if err != nil {
		return HealthProfile{}, err
	}
	p.UpdatedAt = p.UpdatedAt.UTC()
	return p, nil
}

func scanHealthEvent(row pgx.Row) (HealthEvent, error) {
	var e HealthEvent
	var dedup pgtype.Text
	var symptomsRaw, medsRaw []byte
	err := row.Scan(
		&e.ID, &dedup, &e.OccurredAt, &e.Kind, &e.Title, &symptomsRaw, &e.Severity,
		&e.TemperatureC, &medsRaw, &e.HospitalOrDoctor, &e.Diagnosis, &e.Notes,
		&e.Source, &e.ConversationID, &e.FollowUpDate, &e.CreatedAt, &e.UpdatedAt,
	)
	if err != nil {
		return HealthEvent{}, err
	}
	if dedup.Valid {
		e.DedupKey = dedup.String
	}
	if err := json.Unmarshal(symptomsRaw, &e.Symptoms); err != nil {
		return HealthEvent{}, fmt.Errorf("decode health_events.symptoms: %w", err)
	}
	if err := json.Unmarshal(medsRaw, &e.Medications); err != nil {
		return HealthEvent{}, fmt.Errorf("decode health_events.medications: %w", err)
	}
	if e.Symptoms == nil {
		e.Symptoms = []string{}
	}
	if e.Medications == nil {
		e.Medications = []HealthMedication{}
	}
	e.OccurredAt = e.OccurredAt.UTC()
	e.CreatedAt = e.CreatedAt.UTC()
	e.UpdatedAt = e.UpdatedAt.UTC()
	return e, nil
}

func (d *DB) ListHealthEvents(ctx context.Context, f HealthEventFilter) ([]HealthEvent, error) {
	var conds []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if k := strings.TrimSpace(f.Kind); k != "" {
		conds = append(conds, "kind = "+addArg(k))
	}
	if f.From != nil {
		conds = append(conds, "occurred_at >= "+addArg(f.From.UTC()))
	}
	if f.To != nil {
		conds = append(conds, "occurred_at <= "+addArg(f.To.UTC()))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		p := addArg("%" + q + "%")
		conds = append(conds, fmt.Sprintf("(title ILIKE %s OR diagnosis ILIKE %s OR hospital_or_doctor ILIKE %s OR notes ILIKE %s OR symptoms::text ILIKE %s OR medications::text ILIKE %s)", p, p, p, p, p, p))
	}
	sql := `SELECT id, dedup_key, occurred_at, kind, title, symptoms, severity, temperature_c, medications,
		hospital_or_doctor, diagnosis, notes, source, conversation_id, follow_up_date, created_at, updated_at
		FROM health_events`
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY occurred_at DESC, created_at DESC"
	if f.Limit > 0 {
		sql += " LIMIT " + addArg(f.Limit)
	}
	rows, err := d.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HealthEvent{}
	for rows.Next() {
		ev, err := scanHealthEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (d *DB) CreateHealthEvent(ctx context.Context, e HealthEvent) (HealthEvent, error) {
	e = normalizeHealthEvent(e)
	if e.ID == "" {
		e.ID = newHealthID("hev_")
	}
	symptomsRaw, err := json.Marshal(e.Symptoms)
	if err != nil {
		return HealthEvent{}, err
	}
	medsRaw, err := json.Marshal(e.Medications)
	if err != nil {
		return HealthEvent{}, err
	}
	saved, err := scanHealthEvent(d.pool.QueryRow(ctx, `INSERT INTO health_events
		(id, dedup_key, occurred_at, kind, title, symptoms, severity, temperature_c, medications,
		 hospital_or_doctor, diagnosis, notes, source, conversation_id, follow_up_date)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING id, dedup_key, occurred_at, kind, title, symptoms, severity, temperature_c, medications,
		 hospital_or_doctor, diagnosis, notes, source, conversation_id, follow_up_date, created_at, updated_at`,
		e.ID, healthNullText(e.DedupKey), e.OccurredAt, e.Kind, e.Title, symptomsRaw, e.Severity,
		e.TemperatureC, medsRaw, e.HospitalOrDoctor, e.Diagnosis, e.Notes, e.Source, e.ConversationID, e.FollowUpDate,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return HealthEvent{}, ErrHealthDuplicateKey
		}
		return HealthEvent{}, err
	}
	return saved, nil
}

func (d *DB) UpdateHealthEvent(ctx context.Context, e HealthEvent) (HealthEvent, error) {
	e = normalizeHealthEvent(e)
	symptomsRaw, err := json.Marshal(e.Symptoms)
	if err != nil {
		return HealthEvent{}, err
	}
	medsRaw, err := json.Marshal(e.Medications)
	if err != nil {
		return HealthEvent{}, err
	}
	saved, err := scanHealthEvent(d.pool.QueryRow(ctx, `UPDATE health_events SET
		dedup_key = $2,
		occurred_at = $3,
		kind = $4,
		title = $5,
		symptoms = $6,
		severity = $7,
		temperature_c = $8,
		medications = $9,
		hospital_or_doctor = $10,
		diagnosis = $11,
		notes = $12,
		source = $13,
		conversation_id = $14,
		follow_up_date = $15,
		updated_at = now()
		WHERE id = $1
		RETURNING id, dedup_key, occurred_at, kind, title, symptoms, severity, temperature_c, medications,
		 hospital_or_doctor, diagnosis, notes, source, conversation_id, follow_up_date, created_at, updated_at`,
		e.ID, healthNullText(e.DedupKey), e.OccurredAt, e.Kind, e.Title, symptomsRaw, e.Severity,
		e.TemperatureC, medsRaw, e.HospitalOrDoctor, e.Diagnosis, e.Notes, e.Source, e.ConversationID, e.FollowUpDate,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return HealthEvent{}, ErrHealthEventNotFound
		}
		if isUniqueViolation(err) {
			return HealthEvent{}, ErrHealthDuplicateKey
		}
		return HealthEvent{}, err
	}
	return saved, nil
}

func (d *DB) DeleteHealthEvent(ctx context.Context, id string) error {
	tag, err := d.pool.Exec(ctx, `DELETE FROM health_events WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrHealthEventNotFound
	}
	return nil
}

func (d *DB) ListHealthReports(ctx context.Context, f HealthReportFilter) ([]HealthReport, error) {
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	sql := `SELECT id, dedup_key, report_date, institution, title, summary, source, created_at, updated_at
		FROM health_reports`
	if q := strings.TrimSpace(f.Query); q != "" {
		p := addArg("%" + q + "%")
		sql += fmt.Sprintf(` WHERE title ILIKE %s OR institution ILIKE %s OR summary ILIKE %s OR report_date ILIKE %s
			OR EXISTS (SELECT 1 FROM health_report_metrics m WHERE m.report_id = health_reports.id
				AND (m.name ILIKE %s OR m.category ILIKE %s OR m.value_text ILIKE %s))`, p, p, p, p, p, p, p)
	}
	sql += " ORDER BY report_date DESC, created_at DESC"
	if f.Limit > 0 {
		sql += " LIMIT " + addArg(f.Limit)
	}
	rows, err := d.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HealthReport{}
	ids := []string{}
	byID := map[string]int{}
	for rows.Next() {
		var r HealthReport
		var dedup pgtype.Text
		if err := rows.Scan(&r.ID, &dedup, &r.ReportDate, &r.Institution, &r.Title, &r.Summary, &r.Source, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		if dedup.Valid {
			r.DedupKey = dedup.String
		}
		r.Metrics = []HealthMetric{}
		r.CreatedAt = r.CreatedAt.UTC()
		r.UpdatedAt = r.UpdatedAt.UTC()
		byID[r.ID] = len(out)
		ids = append(ids, r.ID)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return out, nil
	}
	mrows, err := d.pool.Query(ctx, `SELECT id, report_id, sort_order, name, category, value, value_text, unit, ref_min, ref_max, ref_text, status
		FROM health_report_metrics WHERE report_id = ANY($1) ORDER BY report_id, sort_order, id`, ids)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var m HealthMetric
		if err := mrows.Scan(&m.ID, &m.ReportID, &m.SortOrder, &m.Name, &m.Category, &m.Value, &m.ValueText, &m.Unit, &m.RefMin, &m.RefMax, &m.RefText, &m.Status); err != nil {
			return nil, err
		}
		if idx, ok := byID[m.ReportID]; ok {
			out[idx].Metrics = append(out[idx].Metrics, m)
		}
	}
	return out, mrows.Err()
}

func insertHealthMetrics(ctx context.Context, tx pgx.Tx, reportID string, metrics []HealthMetric) ([]HealthMetric, error) {
	out := make([]HealthMetric, 0, len(metrics))
	for i, m := range metrics {
		m = normalizeHealthMetric(m, reportID, i)
		if _, err := tx.Exec(ctx, `INSERT INTO health_report_metrics
			(id, report_id, sort_order, name, category, value, value_text, unit, ref_min, ref_max, ref_text, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			m.ID, m.ReportID, m.SortOrder, m.Name, m.Category, m.Value, m.ValueText, m.Unit, m.RefMin, m.RefMax, m.RefText, m.Status,
		); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (d *DB) CreateHealthReport(ctx context.Context, r HealthReport) (HealthReport, error) {
	r = normalizeHealthReport(r)
	if r.ID == "" {
		r.ID = newHealthID("hrp_")
	}
	var out HealthReport
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var dedup pgtype.Text
		err := tx.QueryRow(ctx, `INSERT INTO health_reports (id, dedup_key, report_date, institution, title, summary, source)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING id, dedup_key, report_date, institution, title, summary, source, created_at, updated_at`,
			r.ID, healthNullText(r.DedupKey), r.ReportDate, r.Institution, r.Title, r.Summary, r.Source,
		).Scan(&out.ID, &dedup, &out.ReportDate, &out.Institution, &out.Title, &out.Summary, &out.Source, &out.CreatedAt, &out.UpdatedAt)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrHealthDuplicateKey
			}
			return err
		}
		if dedup.Valid {
			out.DedupKey = dedup.String
		}
		out.CreatedAt = out.CreatedAt.UTC()
		out.UpdatedAt = out.UpdatedAt.UTC()
		metrics, err := insertHealthMetrics(ctx, tx, out.ID, r.Metrics)
		if err != nil {
			return err
		}
		out.Metrics = metrics
		return nil
	})
	return out, err
}

func (d *DB) UpdateHealthReport(ctx context.Context, r HealthReport) (HealthReport, error) {
	r = normalizeHealthReport(r)
	var out HealthReport
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var dedup pgtype.Text
		err := tx.QueryRow(ctx, `UPDATE health_reports SET
			dedup_key = $2,
			report_date = $3,
			institution = $4,
			title = $5,
			summary = $6,
			source = $7,
			updated_at = now()
			WHERE id = $1
			RETURNING id, dedup_key, report_date, institution, title, summary, source, created_at, updated_at`,
			r.ID, healthNullText(r.DedupKey), r.ReportDate, r.Institution, r.Title, r.Summary, r.Source,
		).Scan(&out.ID, &dedup, &out.ReportDate, &out.Institution, &out.Title, &out.Summary, &out.Source, &out.CreatedAt, &out.UpdatedAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrHealthReportNotFound
			}
			if isUniqueViolation(err) {
				return ErrHealthDuplicateKey
			}
			return err
		}
		if dedup.Valid {
			out.DedupKey = dedup.String
		}
		out.CreatedAt = out.CreatedAt.UTC()
		out.UpdatedAt = out.UpdatedAt.UTC()
		if _, err := tx.Exec(ctx, `DELETE FROM health_report_metrics WHERE report_id = $1`, out.ID); err != nil {
			return err
		}
		metrics, err := insertHealthMetrics(ctx, tx, out.ID, r.Metrics)
		if err != nil {
			return err
		}
		out.Metrics = metrics
		return nil
	})
	return out, err
}

func (d *DB) DeleteHealthReport(ctx context.Context, id string) error {
	tag, err := d.pool.Exec(ctx, `DELETE FROM health_reports WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrHealthReportNotFound
	}
	return nil
}

func (d *DB) existingDedupKeys(ctx context.Context, table string, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT dedup_key FROM `+table+` WHERE dedup_key = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

func (d *DB) ImportHealthRecords(ctx context.Context, payload HealthImportPayload, dryRun bool) (HealthImportResult, error) {
	res := HealthImportResult{DryRun: dryRun}
	if dryRun {
		if payload.Profile != nil {
			cur, err := readHealthProfile(ctx, d.pool)
			if err != nil {
				return res, err
			}
			_, changed := MergeHealthProfile(cur, *payload.Profile)
			res.ProfileUpdated = changed
		}
		var evKeys []string
		for _, e := range payload.Events {
			if k := strings.TrimSpace(e.DedupKey); k != "" {
				evKeys = append(evKeys, k)
			}
		}
		existingEv, err := d.existingDedupKeys(ctx, "health_events", evKeys)
		if err != nil {
			return res, err
		}
		seenEv := map[string]bool{}
		for _, e := range payload.Events {
			k := strings.TrimSpace(e.DedupKey)
			if k != "" && (existingEv[k] || seenEv[k]) {
				res.EventsSkipped++
				continue
			}
			if k != "" {
				seenEv[k] = true
			}
			res.EventsInserted++
		}

		var repKeys []string
		for _, r := range payload.Reports {
			if k := strings.TrimSpace(r.DedupKey); k != "" {
				repKeys = append(repKeys, k)
			}
		}
		existingRep, err := d.existingDedupKeys(ctx, "health_reports", repKeys)
		if err != nil {
			return res, err
		}
		seenRep := map[string]bool{}
		for _, r := range payload.Reports {
			k := strings.TrimSpace(r.DedupKey)
			if k != "" && (existingRep[k] || seenRep[k]) {
				res.ReportsSkipped++
				continue
			}
			if k != "" {
				seenRep[k] = true
			}
			res.ReportsInserted++
			res.MetricsInserted += len(r.Metrics)
		}
		return res, nil
	}

	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if payload.Profile != nil {
			cur, err := readHealthProfile(ctx, tx)
			if err != nil {
				return err
			}
			merged, changed := MergeHealthProfile(cur, *payload.Profile)
			if changed {
				if _, err := saveHealthProfile(ctx, tx, merged); err != nil {
					return err
				}
				res.ProfileUpdated = true
			}
		}

		seenEv := map[string]bool{}
		for _, rawEv := range payload.Events {
			ev := normalizeHealthEvent(rawEv)
			if ev.ID == "" {
				ev.ID = newHealthID("hev_")
			}
			if ev.DedupKey != "" && seenEv[ev.DedupKey] {
				res.EventsSkipped++
				continue
			}
			symptomsRaw, err := json.Marshal(ev.Symptoms)
			if err != nil {
				return err
			}
			medsRaw, err := json.Marshal(ev.Medications)
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `INSERT INTO health_events
				(id, dedup_key, occurred_at, kind, title, symptoms, severity, temperature_c, medications,
				 hospital_or_doctor, diagnosis, notes, source, conversation_id, follow_up_date)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
				ON CONFLICT (dedup_key) DO NOTHING`,
				ev.ID, healthNullText(ev.DedupKey), ev.OccurredAt, ev.Kind, ev.Title, symptomsRaw, ev.Severity,
				ev.TemperatureC, medsRaw, ev.HospitalOrDoctor, ev.Diagnosis, ev.Notes, ev.Source, ev.ConversationID, ev.FollowUpDate,
			)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				res.EventsSkipped++
				continue
			}
			if ev.DedupKey != "" {
				seenEv[ev.DedupKey] = true
			}
			res.EventsInserted++
		}

		seenRep := map[string]bool{}
		for _, rawRep := range payload.Reports {
			rep := normalizeHealthReport(rawRep)
			if rep.ID == "" {
				rep.ID = newHealthID("hrp_")
			}
			if rep.DedupKey != "" && seenRep[rep.DedupKey] {
				res.ReportsSkipped++
				continue
			}
			tag, err := tx.Exec(ctx, `INSERT INTO health_reports (id, dedup_key, report_date, institution, title, summary, source)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				ON CONFLICT (dedup_key) DO NOTHING`,
				rep.ID, healthNullText(rep.DedupKey), rep.ReportDate, rep.Institution, rep.Title, rep.Summary, rep.Source,
			)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				res.ReportsSkipped++
				continue
			}
			if rep.DedupKey != "" {
				seenRep[rep.DedupKey] = true
			}
			metrics, err := insertHealthMetrics(ctx, tx, rep.ID, rep.Metrics)
			if err != nil {
				return err
			}
			res.ReportsInserted++
			res.MetricsInserted += len(metrics)
		}
		return nil
	})
	return res, err
}
