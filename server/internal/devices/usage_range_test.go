package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type usageRangeMemStore struct {
	*memStore
	spanRows []db.UsageSpanModelRow
	hubRows  []db.ModelUsageModelRow
	hubErr   error
	gotBound []time.Time
	gotFrom  time.Time
	gotTo    time.Time
}

func (s *usageRangeMemStore) UsageSpansByMachineModel(_ context.Context, bounds []time.Time) ([]db.UsageSpanModelRow, error) {
	s.gotBound = append([]time.Time(nil), bounds...)
	return s.spanRows, nil
}

func (s *usageRangeMemStore) ModelUsageByModel(_ context.Context, fromDay, toDay time.Time) ([]db.ModelUsageModelRow, error) {
	s.gotFrom, s.gotTo = fromDay, toDay
	if s.hubErr != nil {
		return nil, s.hubErr
	}
	return s.hubRows, nil
}

func TestUsageRangeToday7d30dAndHubMerge(t *testing.T) {
	// User in Asia/Shanghai (+08:00), at 00:50 local time -> UTC date is the previous calendar day!
	loc := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 12, 14, 0, 50, 0, 0, loc) // 2026-12-13 16:50 UTC

	st := &usageRangeMemStore{
		memStore: newMemStore(),
		// For 7d: 2*7 = 14 spans. Spans 0..6 = prev 7d (Dec 01..Dec 07), Spans 7..13 = curr 7d (Dec 08..Dec 14).
		spanRows: []db.UsageSpanModelRow{
			// Previous period (span 2 = Dec 03, span 6 = Dec 07)
			{Span: 2, Machine: "mac", Model: "gemini-4-neon-high", Input: 100, CacheRead: 900, Output: 50, Requests: 5},
			{Span: 6, Machine: "mac", Model: "gpt-6.2-astra", Input: 50, CacheRead: 150, Output: 20, Requests: 2},
			// Current period: Dec 08 (span 7), Dec 13 (span 12), Dec 14 (span 13)
			{Span: 7, Machine: "mac", Model: "gemini-4-neon-high", Input: 200, CacheRead: 1800, Output: 100, Requests: 10},
			{Span: 12, Machine: "linux", Model: "gemini-4-carbon-medium", Input: 40, CacheRead: 360, Output: 20, Requests: 3},
			{Span: 13, Machine: "mac", Model: "gemini-4-neon-high", Input: 300, CacheRead: 2700, Output: 150, Requests: 15},
			{Span: 13, Machine: "mac", Model: "", Input: 10, CacheRead: 0, Output: 5, Requests: 1}, // normalized to "unknown"
		},
		// Hub background model_usage (UTC days: todayUTC = 2026-12-13).
		hubRows: []db.ModelUsageModelRow{
			// Today in UTC (2026-12-13) -> aligned to today slot (span 13 = Dec 14 local).
			{Day: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC), Model: "deepseek-flash", Calls: 4, InputTokens: 60, CacheReadInputTokens: 140, OutputTokens: 30},
			// 1 day earlier in UTC (2026-12-12) -> span 12 = Dec 13 local.
			{Day: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), Model: "deepseek-flash", Calls: 2, InputTokens: 20, CacheReadInputTokens: 80, OutputTokens: 10},
			// 8 days earlier in UTC (2026-12-05) -> span 5 (previous 7d period).
			{Day: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), Model: "deepseek-flash", Calls: 3, InputTokens: 50, CacheReadInputTokens: 50, OutputTokens: 20},
		},
	}

	d := newTestDevices(t)
	d.opts.Store = st
	d.opts.Location = func() *time.Location { return loc }
	mMac, _ := json.Marshal(MachineConfig{ID: "mac", Name: "HK22PR246R", Kind: kindLink})
	mLinux, _ := json.Marshal(MachineConfig{ID: "linux", Name: "BuildBox", Kind: kindLink})
	d.Configure(devicewire.Config{Machines: []json.RawMessage{mMac, mLinux}})

	got, err := d.usageRange(context.Background(), "7d", now)
	if err != nil {
		t.Fatalf("usageRange(7d): %v", err)
	}
	if got.Range != "7d" || got.Days != 7 || got.Zone != "Asia/Shanghai" || !got.Stored {
		t.Fatalf("meta = %+v", got)
	}
	// Verify natural-day boundaries in Asia/Shanghai: 15 bounds covering Dec 01..Dec 15 00:00 +08:00.
	if len(st.gotBound) != 15 {
		t.Fatalf("bounds len = %d, want 15", len(st.gotBound))
	}
	wantFirst := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	wantCurrStart := time.Date(2026, 12, 8, 0, 0, 0, 0, loc)
	wantEnd := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	if !st.gotBound[0].Equal(wantFirst) || !st.gotBound[7].Equal(wantCurrStart) || !st.gotBound[14].Equal(wantEnd) {
		t.Fatalf("bounds = [%v, %v, %v]", st.gotBound[0], st.gotBound[7], st.gotBound[14])
	}
	// Verify Hub query UTC range: 14 UTC days [2026-11-30, 2026-12-13].
	if wantFrom := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC); !st.gotFrom.Equal(wantFrom) {
		t.Fatalf("hub from = %v, want %v", st.gotFrom, wantFrom)
	}
	if wantTo := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC); !st.gotTo.Equal(wantTo) {
		t.Fatalf("hub to = %v, want %v", st.gotTo, wantTo)
	}

	// Verify totals:
	// Current 7d: mac(2100 + 3150 + 15 = 5265) + linux(420) + hub(230 + 110 = 340) = 6025.
	if got.Total.Total() != 6025 || got.Total.Requests != 35 {
		t.Fatalf("total = %+v (sum=%d), want sum=6025 req=35", got.Total, got.Total.Total())
	}
	// Previous 7d: mac(1050 + 220 = 1270) + hub(120) = 1390.
	if got.PreviousTotal == nil || got.PreviousTotal.Total() != 1390 || got.PreviousTotal.Requests != 10 {
		t.Fatalf("prevTotal = %+v, want sum=1390 req=10", got.PreviousTotal)
	}
	// Active days: Dec 08, Dec 13, Dec 14 -> 3 active days out of 7.
	if got.ActiveDays != 3 {
		t.Fatalf("activeDays = %d, want 3", got.ActiveDays)
	}
	if len(got.Daily) != 7 || got.Daily[0].Date != "2026-12-08" || got.Daily[6].Date != "2026-12-14" {
		t.Fatalf("daily dates = %+v", got.Daily)
	}
	// Today (Dec 14, daily[6]): mac neon (3150) + hub deepseek-flash (230) + mac unknown (15) = 3395.
	today := got.Daily[6]
	if today.Total() != 3395 || len(today.Models) != 3 {
		t.Fatalf("daily[6] = %+v", today)
	}
	if today.Models[0].Name != "gemini-4-neon-high" || today.Models[0].Total() != 3150 ||
		today.Models[1].Name != "deepseek-flash" || today.Models[1].Total() != 230 ||
		today.Models[2].Name != "unknown" || today.Models[2].Total() != 15 {
		t.Fatalf("daily[6].Models = %+v", today.Models)
	}
	// Machines sorted descending: mac (5265), linux (420), __hub__ (340).
	if len(got.Machines) != 3 ||
		got.Machines[0].ID != "mac" || got.Machines[0].Name != "HK22PR246R" || got.Machines[0].Total() != 5265 ||
		got.Machines[1].ID != "linux" || got.Machines[1].Name != "BuildBox" || got.Machines[1].Total() != 420 ||
		got.Machines[2].ID != HubUsageMachineID || !got.Machines[2].Hub || got.Machines[2].Total() != 340 {
		t.Fatalf("machines = %+v", got.Machines)
	}
	// Models sorted descending by current total, then previous total (gpt-6.2-astra is previous-only).
	if len(got.Models) != 5 {
		t.Fatalf("models len = %d: %+v", len(got.Models), got.Models)
	}
	if got.Models[0].Name != "gemini-4-neon-high" || got.Models[0].Total() != 5250 || got.Models[0].Previous.Total() != 1050 {
		t.Fatalf("models[0] = %+v", got.Models[0])
	}
	if got.Models[1].Name != "gemini-4-carbon-medium" || got.Models[1].Total() != 420 || got.Models[1].Previous.Total() != 0 {
		t.Fatalf("models[1] = %+v", got.Models[1])
	}
	if got.Models[2].Name != "deepseek-flash" || !got.Models[2].Hub || got.Models[2].Total() != 340 || got.Models[2].Previous.Total() != 120 {
		t.Fatalf("models[2] = %+v", got.Models[2])
	}
	if got.Models[3].Name != "unknown" || got.Models[3].Total() != 15 {
		t.Fatalf("models[3] = %+v", got.Models[3])
	}
	if got.Models[4].Name != "gpt-6.2-astra" || got.Models[4].Total() != 0 || got.Models[4].Previous.Total() != 220 {
		t.Fatalf("models[4] = %+v", got.Models[4])
	}
}

func TestUsageRange30dAndHubErrorFallback(t *testing.T) {
	loc := time.FixedZone("UTC-5", -5*3600)
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, loc)
	st := &usageRangeMemStore{
		memStore: newMemStore(),
		// 30d: 60 spans (0..29 prev, 30..59 curr). Only 2 days have data -> partial history handled cleanly.
		spanRows: []db.UsageSpanModelRow{
			{Span: 58, Machine: "mac", Model: "gemini-4-neon-high", Input: 100, Output: 50, Requests: 1},
			{Span: 59, Machine: "mac", Model: "gemini-4-neon-high", Input: 200, Output: 50, Requests: 2},
		},
		hubErr: errors.New("db hiccup"),
	}
	d := New(Options{Hub: &fakeHost{}, Store: st, Location: func() *time.Location { return loc }})
	got, err := d.usageRange(context.Background(), "30d", now)
	if err != nil {
		t.Fatalf("usageRange(30d): %v", err)
	}
	if got.Range != "30d" || got.Days != 30 || len(got.Daily) != 30 || got.ActiveDays != 2 {
		t.Fatalf("got = %+v", got)
	}
	if got.Daily[0].Date != "2026-11-15" || got.Daily[29].Date != "2026-12-14" {
		t.Fatalf("date range = %s..%s", got.Daily[0].Date, got.Daily[29].Date)
	}
	if got.Total.Total() != 400 {
		t.Fatalf("total = %d, want 400", got.Total.Total())
	}
}

func TestUsageRangeMemoryFallbackAcrossTimezone(t *testing.T) {
	// Without a usageRangeStore, falls back to in-memory usageBook buckets split by user timezone midnight.
	loc := time.FixedZone("Tokyo", 9*3600)
	now := time.Date(2026, 12, 14, 2, 0, 0, 0, loc)
	todayMinute := time.Date(2026, 12, 14, 0, 30, 0, 0, loc).Unix()
	yesterdayMinute := time.Date(2026, 12, 13, 23, 30, 0, 0, loc).Unix()

	d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Location: func() *time.Location { return loc }})
	raw, _ := json.Marshal(map[string]any{
		"full": true,
		"buckets": []proto.UsageBucket{
			{Minute: todayMinute, Model: "gemini-4-neon-high", Input: 100, CacheRead: 400, Output: 50, Requests: 3},
			{Minute: yesterdayMinute, Model: "gemini-4-neon-high", Input: 80, CacheRead: 200, Output: 20, Requests: 2},
		},
	})
	d.usage.apply("mac", raw, now)

	got, err := d.usageRange(context.Background(), "today", now)
	if err != nil {
		t.Fatalf("usageRange(today): %v", err)
	}
	if got.Stored || got.Range != "today" || got.Days != 1 || len(got.Daily) != 1 || got.Daily[0].Date != "2026-12-14" {
		t.Fatalf("got = %+v", got)
	}
	if got.Total.Total() != 550 || got.PreviousTotal == nil || got.PreviousTotal.Total() != 300 {
		t.Fatalf("today=%d prev=%+v", got.Total.Total(), got.PreviousTotal)
	}
	if len(got.Daily[0].Models) != 1 || got.Daily[0].Models[0].Name != "gemini-4-neon-high" || got.Daily[0].Models[0].Total() != 550 {
		t.Fatalf("daily[0].Models = %+v", got.Daily[0].Models)
	}
}

func TestUsageRangeHTTPValidationAndMetricsCompat(t *testing.T) {
	st := &usageRangeMemStore{memStore: newMemStore()}
	d := New(Options{Hub: &fakeHost{}, Store: st})
	mux := http.NewServeMux()
	d.metricsRoutes(mux)

	for _, tc := range []struct {
		url       string
		wantCode  int
		wantRange string
		wantDays  int
	}{
		{"/api/v1/metrics/usage", 200, "today", 1},
		{"/api/v1/metrics/usage?range=today", 200, "today", 1},
		{"/api/v1/metrics/usage?range=7d", 200, "7d", 7},
		{"/api/v1/metrics/usage?range=30d", 200, "30d", 30},
		{"/api/v1/metrics/usage?range=90d", 400, "", 0},
		{"/api/v1/metrics/usage?range=invalid", 400, "", 0},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if rec.Code != tc.wantCode {
			t.Fatalf("GET %s -> %d, want %d (%s)", tc.url, rec.Code, tc.wantCode, rec.Body.String())
		}
		if tc.wantCode == 200 {
			var body struct {
				Usage UsageRangeSummary `json:"usage"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %s: %v", tc.url, err)
			}
			if body.Usage.Range != tc.wantRange || body.Usage.Days != tc.wantDays || len(body.Usage.Daily) != tc.wantDays {
				t.Fatalf("GET %s -> %+v", tc.url, body.Usage)
			}
		}
	}

	// Backward compatibility: GET /api/v1/metrics keeps its exact response shape.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/metrics", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/v1/metrics -> %d", rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || m["machines"] == nil || m["step"] == nil {
		t.Fatalf("GET /api/v1/metrics unexpected body: %s", rec.Body.String())
	}
}
