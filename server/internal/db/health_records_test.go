package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestHealthProfileMergeAndMetricStatus(t *testing.T) {
	base := HealthProfile{
		BloodType:         "A+",
		Allergies:         []string{"Peanuts"},
		ChronicConditions: []string{"Seasonal allergy"},
		Optometry: HealthOptometry{
			RightEye: HealthEyeRx{SPH: "-1.50"},
			PD:       "62mm",
		},
	}
	merged, changed := MergeHealthProfile(base, HealthProfile{
		Allergies:             []string{"Peanuts", "Dust"},
		DrugContraindications: []string{"ExampleDrug"},
		Optometry: HealthOptometry{
			LeftEye: HealthEyeRx{SPH: "-1.25", CYL: "-0.25", Axis: "180"},
			Clinic:  "Example Vision Clinic",
		},
		EmergencyNotes: "Carry inhaler",
	})
	if !changed {
		t.Fatal("expected profile merge to report changed")
	}
	if merged.BloodType != "A+" || !slices.Equal(merged.Allergies, []string{"Peanuts", "Dust"}) ||
		!slices.Equal(merged.DrugContraindications, []string{"ExampleDrug"}) ||
		merged.Optometry.RightEye.SPH != "-1.50" || merged.Optometry.LeftEye.SPH != "-1.25" ||
		merged.Optometry.PD != "62mm" || merged.Optometry.Clinic != "Example Vision Clinic" ||
		merged.EmergencyNotes != "Carry inhaler" {
		t.Fatalf("unexpected merged profile: %+v", merged)
	}
	if _, again := MergeHealthProfile(merged, HealthProfile{Allergies: []string{"Dust"}, BloodType: "A+"}); again {
		t.Fatal("idempotent merge should report changed=false")
	}

	vHigh, vLow, vNorm := 6.5, 3.1, 5.0
	rMin, rMax := 3.9, 6.1
	if got := ComputeHealthMetricStatus(HealthMetric{Value: &vHigh, RefMin: &rMin, RefMax: &rMax}); got != "high" {
		t.Fatalf("high status = %q", got)
	}
	if got := ComputeHealthMetricStatus(HealthMetric{Value: &vLow, RefMin: &rMin, RefMax: &rMax}); got != "low" {
		t.Fatalf("low status = %q", got)
	}
	if got := ComputeHealthMetricStatus(HealthMetric{Value: &vNorm, RefMin: &rMin, RefMax: &rMax}); got != "normal" {
		t.Fatalf("normal status = %q", got)
	}
	if got := ComputeHealthMetricStatus(HealthMetric{Value: &vNorm, RefMin: &rMin, RefMax: &rMax, Status: "high"}); got != "high" {
		t.Fatalf("explicit status = %q", got)
	}
}

func TestHealthRecordsStore(t *testing.T) {
	d, ctx := open(t), context.Background()

	// Empty profile marshals slices as [] rather than null.
	p, err := d.HealthProfile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p)
	if string(raw) == "" || p.Allergies == nil || p.DrugContraindications == nil || p.ChronicConditions == nil {
		t.Fatalf("empty profile slices should be non-nil: %+v", p)
	}

	savedP, err := d.SaveHealthProfile(ctx, HealthProfile{
		BloodType:             "O+",
		Allergies:             []string{"Pollen"},
		DrugContraindications: []string{"DrugX"},
		ChronicConditions:     []string{"ConditionA"},
		Optometry: HealthOptometry{
			RightEye: HealthEyeRx{SPH: "-2.00", CYL: "-0.50", Axis: "175"},
			LeftEye:  HealthEyeRx{SPH: "-1.75", CYL: "-0.25", Axis: "10"},
			PD:       "63mm",
			ExamDate: "2026-01-10",
			Clinic:   "Example Optics",
		},
		EmergencyNotes: "Example note",
	})
	if err != nil || savedP.UpdatedAt.IsZero() || savedP.BloodType != "O+" {
		t.Fatalf("SaveHealthProfile = %+v, %v", savedP, err)
	}

	// Events: multiple keyless events must not collide on dedup_key.
	t1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	temp := 38.2
	e1, err := d.CreateHealthEvent(ctx, HealthEvent{
		OccurredAt:   t1,
		Kind:         "symptom",
		Title:        "Mild fever",
		Symptoms:     []string{"fever", "fatigue"},
		Severity:     "mild",
		TemperatureC: &temp,
		Medications:  []HealthMedication{{Name: "MedA", Dose: "500mg", Frequency: "BID"}},
		Source:       "chat",
	})
	if err != nil || e1.ID == "" {
		t.Fatalf("CreateHealthEvent e1: %+v %v", e1, err)
	}
	e2, err := d.CreateHealthEvent(ctx, HealthEvent{
		OccurredAt: t2,
		Kind:       "visit",
		Title:      "Clinic follow-up",
		Source:     "manual",
	})
	if err != nil || e2.ID == "" {
		t.Fatalf("CreateHealthEvent e2 (keyless): %+v %v", e2, err)
	}

	evs, err := d.ListHealthEvents(ctx, HealthEventFilter{Kind: "symptom"})
	if err != nil || len(evs) != 1 || evs[0].ID != e1.ID {
		t.Fatalf("ListHealthEvents(symptom) = %+v, %v", evs, err)
	}
	e1.Title = "Updated fever"
	e1.Diagnosis = "Viral cold"
	updatedE1, err := d.UpdateHealthEvent(ctx, e1)
	if err != nil || updatedE1.Title != "Updated fever" || updatedE1.Diagnosis != "Viral cold" {
		t.Fatalf("UpdateHealthEvent = %+v, %v", updatedE1, err)
	}
	if err := d.DeleteHealthEvent(ctx, e2.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteHealthEvent(ctx, "hev_missing"); !errors.Is(err, ErrHealthEventNotFound) {
		t.Fatalf("expected ErrHealthEventNotFound, got %v", err)
	}

	// Reports & cascading metrics.
	v1, min1, max1 := 5.8, 3.9, 6.1
	v2, min2, max2 := 2.4, 0.0, 1.7
	rep, err := d.CreateHealthReport(ctx, HealthReport{
		ReportDate:  "2026-05-01",
		Institution: "Example Hospital",
		Title:       "Annual Checkup 2026",
		Summary:     "Generally stable",
		Metrics: []HealthMetric{
			{Name: "Fasting Glucose", Category: "Metabolic", Value: &v1, Unit: "mmol/L", RefMin: &min1, RefMax: &max1},
			{Name: "Triglycerides", Category: "Lipid", Value: &v2, Unit: "mmol/L", RefMin: &min2, RefMax: &max2},
		},
	})
	if err != nil || len(rep.Metrics) != 2 || rep.Metrics[0].Status != "normal" || rep.Metrics[1].Status != "high" {
		t.Fatalf("CreateHealthReport = %+v, %v", rep, err)
	}
	reps, err := d.ListHealthReports(ctx, HealthReportFilter{Query: "Triglycerides"})
	if err != nil || len(reps) != 1 || len(reps[0].Metrics) != 2 {
		t.Fatalf("ListHealthReports = %+v, %v", reps, err)
	}
	rep.Summary = "Updated summary"
	rep.Metrics = rep.Metrics[:1]
	updatedRep, err := d.UpdateHealthReport(ctx, rep)
	if err != nil || len(updatedRep.Metrics) != 1 || updatedRep.Summary != "Updated summary" {
		t.Fatalf("UpdateHealthReport = %+v, %v", updatedRep, err)
	}

	// Import dry-run & idempotent dedup_key import.
	payload := HealthImportPayload{
		SchemaVersion: 1,
		Profile:       &HealthProfile{Allergies: []string{"Shellfish"}},
		Events: []HealthEvent{
			{DedupKey: "ev-dup-1", OccurredAt: t1, Kind: "note", Title: "Imported note 1"},
			{DedupKey: "ev-dup-1", OccurredAt: t1, Kind: "note", Title: "Duplicate in same payload"},
			{OccurredAt: t2, Kind: "note", Title: "Keyless imported note"},
		},
		Reports: []HealthReport{
			{
				DedupKey:   "rep-dup-1",
				ReportDate: "2025-05-01",
				Title:      "Annual Checkup 2025",
				Metrics:    []HealthMetric{{Name: "Fasting Glucose", Value: &v1, Unit: "mmol/L", RefMin: &min1, RefMax: &max1}},
			},
			{
				DedupKey:   "rep-dup-1",
				ReportDate: "2025-05-01",
				Title:      "Duplicate report in same payload",
				Metrics:    []HealthMetric{{Name: "Fasting Glucose", Value: &v1}},
			},
		},
	}
	dry, err := d.ImportHealthRecords(ctx, payload, true)
	if err != nil || !dry.DryRun || !dry.ProfileUpdated || dry.EventsInserted != 2 || dry.EventsSkipped != 1 || dry.ReportsInserted != 1 || dry.ReportsSkipped != 1 || dry.MetricsInserted != 1 {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	applied, err := d.ImportHealthRecords(ctx, payload, false)
	if err != nil || applied.DryRun || !applied.ProfileUpdated || applied.EventsInserted != 2 || applied.EventsSkipped != 1 || applied.ReportsInserted != 1 || applied.ReportsSkipped != 1 || applied.MetricsInserted != 1 {
		t.Fatalf("apply = %+v, %v", applied, err)
	}
	// Re-importing with same dedup_keys skips keyed items and keeps profile unchanged.
	again, err := d.ImportHealthRecords(ctx, HealthImportPayload{
		SchemaVersion: 1,
		Profile:       &HealthProfile{Allergies: []string{"Shellfish"}},
		Events:        []HealthEvent{{DedupKey: "ev-dup-1", OccurredAt: t1, Kind: "note", Title: "Already there"}},
		Reports:       []HealthReport{{DedupKey: "rep-dup-1", ReportDate: "2025-05-01", Title: "Already there"}},
	}, false)
	if err != nil || again.ProfileUpdated || again.EventsInserted != 0 || again.EventsSkipped != 1 || again.ReportsInserted != 0 || again.ReportsSkipped != 1 {
		t.Fatalf("second import = %+v, %v", again, err)
	}

	if err := d.DeleteHealthReport(ctx, rep.ID); err != nil {
		t.Fatal(err)
	}
}
