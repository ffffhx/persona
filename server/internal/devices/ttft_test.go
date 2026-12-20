package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTTFTSummaryAggregationDedupAndAPI(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, shanghai)
	d := New(Options{Location: func() *time.Location { return shanghai }})

	// Active egress snapshot from online machine m1.
	egress := proto.EgressSnapshot{
		Client:      "shadowrocket",
		RoutingMode: "config",
		ProxyNode:   "US-Home-05",
		EgressIP:    "198.51.100.25",
		Region:      "US · Chicago",
		Routing:     proto.TTFTRoutingProxy,
		Direct: &proto.EgressChannel{
			EgressIP:  "192.0.2.10",
			ProxyNode: "直连 (DIRECT)",
			Region:    "CN · Beijing",
			Routing:   proto.TTFTRoutingDirect,
		},
	}

	samples := []proto.TTFTSample{
		// Direct DeepSeek (fastest model overall, routing=direct so excluded from overseas fastest_proxy)
		{TS: now.Add(-10 * time.Minute).UnixMilli(), MachineID: HubUsageMachineID, Agent: "hub_ai", Model: "deepseek-flash", TTFTMS: 580, OutputTokens: 200, GenDurationMS: 2000, Precision: proto.TTFTPrecisionStream, EgressIP: "192.0.2.10", ProxyNode: "直连 (DIRECT)", Region: "CN · Beijing", Routing: "direct", SampleKey: "hub:1"},
		{TS: now.Add(-5 * time.Minute).UnixMilli(), MachineID: HubUsageMachineID, Agent: "hub_ai", Model: "deepseek-flash", TTFTMS: 660, OutputTokens: 300, GenDurationMS: 2000, Precision: proto.TTFTPrecisionStream, EgressIP: "192.0.2.10", ProxyNode: "直连 (DIRECT)", Region: "CN · Beijing", Routing: "direct", SampleKey: "hub:2"},
		// AGY Neon on JP-02 (faster overseas proxy; one valid TPS, one sub-200ms noise sample stripped)
		{TS: now.Add(-20 * time.Minute).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 1200, OutputTokens: 240, GenDurationMS: 3000, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-Tokyo-02", Region: "JP · Tokyo", Routing: "proxy", SampleKey: "agy:1"},
		{TS: now.Add(-15 * time.Minute).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 1400, OutputTokens: 50, GenDurationMS: 120, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-Tokyo-02", Region: "JP · Tokyo", Routing: "proxy", SampleKey: "agy:2"},
		// AGY Neon on US-Home-05 (active proxy, slower; legacy TTFT-only samples without TPS)
		{TS: now.Add(-8 * time.Minute).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 1700, Precision: proto.TTFTPrecisionStream, EgressIP: "198.51.100.25", ProxyNode: "US-Home-05", Region: "US · Chicago", Routing: "proxy", SampleKey: "agy:3"},
		{TS: now.Add(-3 * time.Minute).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 1900, Precision: proto.TTFTPrecisionStream, EgressIP: "198.51.100.25", ProxyNode: "US-Home-05", Region: "US · Chicago", Routing: "proxy", SampleKey: "agy:4"},
		// Claude L3 first_block then upgraded by L1 stream_ttft, then enriched with TPS on the same sample_key
		{TS: now.Add(-4 * time.Minute).UnixMilli(), Agent: "claude", Model: "claude-sonnet-4-6", TTFTMS: 3100, Precision: proto.TTFTPrecisionFirstBlock, EgressIP: "203.0.113.42", ProxyNode: "JP-Tokyo-02", Region: "JP · Tokyo", Routing: "proxy", SampleKey: "claude:s1:m1"},
		{TS: now.Add(-4 * time.Minute).UnixMilli(), Agent: "claude", Model: "claude-sonnet-4-6", TTFTMS: 1500, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-Tokyo-02", Region: "JP · Tokyo", Routing: "proxy", SampleKey: "claude:s1:m1"},
		{TS: now.Add(-3 * time.Minute).UnixMilli(), Agent: "claude", Model: "claude-sonnet-4-6", TTFTMS: 9999, OutputTokens: 210, GenDurationMS: 3000, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-Tokyo-02", Region: "JP · Tokyo", Routing: "proxy", SampleKey: "claude:s1:m1"},
		// Codex L2 yesterday (should only show in 7d/30d, not today)
		{TS: now.Add(-30 * time.Hour).UnixMilli(), Agent: "codex", Model: "gpt-6.3-astra", TTFTMS: 2100, Precision: proto.TTFTPrecisionFirstItem, EgressIP: "198.51.100.25", ProxyNode: "US-Home-05", Region: "US · Chicago", Routing: "proxy", SampleKey: "codex:yest"},
	}

	raw, _ := json.Marshal(map[string]any{"samples": samples, "egress": egress})
	d.onTTFT("m1", raw, now)

	today, err := d.ttftSummary(context.Background(), "today", now)
	if err != nil {
		t.Fatalf("ttftSummary(today): %v", err)
	}
	if today.SampleCount != 7 {
		t.Fatalf("today.SampleCount = %d, want 7 (deduped L1+L3, excluding yesterday)", today.SampleCount)
	}
	if len(today.ByHour) != 24 || today.ByHour[14].Count != 7 || today.ByHour[14].TPSCount != 4 {
		t.Fatalf("today.ByHour[14] = %+v (len=%d), want count=7 tps_count=4", today.ByHour[14], len(today.ByHour))
	}
	if today.TPSSampleCount != 4 {
		t.Fatalf("today.TPSSampleCount = %d, want 4 (2 deepseek + 1 agy + 1 enriched claude; sub-200ms stripped)", today.TPSSampleCount)
	}
	if today.PrecisionCounts[proto.TTFTPrecisionStream] != 7 {
		t.Fatalf("today.PrecisionCounts = %+v, want 7 stream_ttft", today.PrecisionCounts)
	}
	if today.FastestProxy == nil || today.FastestProxy.ProxyNode != "JP-Tokyo-02" {
		t.Fatalf("FastestProxy = %+v, want JP-Tokyo-02 (overseas)", today.FastestProxy)
	}
	if today.FastestProxy.VsActivePct == nil || *today.FastestProxy.VsActivePct >= 0 {
		t.Fatalf("expected negative VsActivePct comparing JP-Tokyo-02 vs active US-Home-05, got %+v", today.FastestProxy)
	}
	if today.ActiveEgress == nil || today.ActiveEgress.ProxyNode != "US-Home-05" || today.ActiveEgress.Client != "shadowrocket" {
		t.Fatalf("ActiveEgress = %+v", today.ActiveEgress)
	}
	if today.ModelSpread == nil || today.ModelSpread.FastestModel != "deepseek-flash" || today.ModelSpread.SlowestModel != "gemini-4-neon-high" {
		t.Fatalf("ModelSpread = %+v", today.ModelSpread)
	}
	if len(today.ByModel) != 3 {
		t.Fatalf("len(ByModel) = %d, want 3", len(today.ByModel))
	}
	// Sorted fastest P50 -> slowest P50.
	if today.ByModel[0].Model != "deepseek-flash" || today.ByModel[1].Model != "claude-sonnet-4-6" || today.ByModel[2].Model != "gemini-4-neon-high" {
		t.Fatalf("unexpected model sort order: %+v", today.ByModel)
	}
	// Verify TPS percentiles and enrichment preservation (Claude TTFT stays 1500ms while TPS=70.0 is enriched).
	if today.ByModel[0].TPSCount != 2 || today.ByModel[0].TPSP50 != 125 || today.ByModel[0].TPSP95 != 147.5 || today.ByModel[0].TPSLast != 150 {
		t.Fatalf("deepseek TPS = %+v, want count=2 p50=125 p95=147.5 last=150", today.ByModel[0])
	}
	if today.ByModel[1].P50MS != 1500 || today.ByModel[1].TPSCount != 1 || today.ByModel[1].TPSP50 != 70 {
		t.Fatalf("claude enriched TPS = %+v, want TTFT P50=1500 TPSCount=1 TPSP50=70", today.ByModel[1])
	}
	if today.ByModel[2].TPSCount != 1 || today.ByModel[2].TPSP50 != 80 {
		t.Fatalf("agy TPS = %+v, want TPSCount=1 TPSP50=80 (sub-200ms & legacy excluded)", today.ByModel[2])
	}
	// US-Home-05 had only legacy TTFT-only samples so its TPSCount must be 0.
	for _, p := range today.ByProxy {
		if p.ProxyNode == "US-Home-05" && (p.TPSCount != 0 || p.TPSP50 != 0) {
			t.Fatalf("expected US-Home-05 to have zero TPS for legacy samples, got %+v", p)
		}
		if p.ProxyNode == "JP-Tokyo-02" && (p.TPSCount != 2 || p.TPSP50 != 75) {
			t.Fatalf("JP-Tokyo-02 TPS = %+v, want count=2 p50=75", p)
		}
	}
	// Active proxy flag should be true on US-Home-05 and false on JP-Tokyo-02.
	foundUSActive := false
	for _, p := range today.ByProxy {
		if p.ProxyNode == "US-Home-05" && p.Active {
			foundUSActive = true
		}
		if p.ProxyNode == "JP-Tokyo-02" && p.Active {
			t.Fatalf("JP-Tokyo-02 should not be marked active")
		}
	}
	if !foundUSActive {
		t.Fatalf("expected US-Home-05 to be marked active in ByProxy: %+v", today.ByProxy)
	}

	// 7d includes yesterday's Codex L2 sample.
	week, err := d.ttftSummary(context.Background(), "7d", now)
	if err != nil {
		t.Fatalf("ttftSummary(7d): %v", err)
	}
	if week.SampleCount != 8 || week.PrecisionCounts[proto.TTFTPrecisionFirstItem] != 1 {
		t.Fatalf("7d summary = %+v, want 8 samples including 1 first_item", week)
	}

	// Verify HTTP route registration & validation.
	mux := http.NewServeMux()
	d.metricsRoutes(mux)

	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/ttft?range=99d", nil)
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid range status = %d, want 400", badRec.Code)
	}

	okReq := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/ttft?range=today", nil)
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid range status = %d, want 200", okRec.Code)
	}
	var body struct {
		TTFT TTFTSummary `json:"ttft"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.TTFT.Range != "today" || body.TTFT.Zone != "Asia/Shanghai" {
		t.Fatalf("unexpected response body: %+v", body.TTFT)
	}
	if len(body.TTFT.ByHour) != 24 {
		t.Fatalf("len(ByHour) = %d, want 24", len(body.TTFT.ByHour))
	}
}

type fakeSettingStore struct {
	Store
	tz string
}

func (f fakeSettingStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	if key != "assistant" || f.tz == "" {
		return false, nil
	}
	raw, _ := json.Marshal(map[string]string{"timezone": f.tz})
	return true, json.Unmarshal(raw, dst)
}

func TestTTFTHourlyBucketingTimezoneAndFilters(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	// Default timezone falls back to Asia/Shanghai even when Options.Location returns time.Local.
	dDefault := New(Options{Location: func() *time.Location { return time.Local }})
	nowSH := time.Date(2026, 12, 18, 22, 30, 0, 0, shanghai)
	samples := []proto.TTFTSample{
		// Midnight crossing in Asia/Shanghai: 2026-12-17 15:50 UTC == 2026-12-17 23:50 Asia/Shanghai (yesterday -> excluded from today, bucket 23 in 7d)
		{TS: time.Date(2026, 12, 17, 15, 50, 0, 0, time.UTC).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 1800, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-02", Routing: "proxy", SampleKey: "h:prev23"},
		// Midnight crossing in Asia/Shanghai: 2026-12-17 16:15 UTC == 2026-12-18 00:15 Asia/Shanghai (today -> bucket 00, NOT UTC hour 16)
		{TS: time.Date(2026, 12, 17, 16, 15, 0, 0, time.UTC).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 1100, OutputTokens: 160, GenDurationMS: 2000, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-02", Routing: "proxy", SampleKey: "h:midnight00"},
		// 09:15 Shanghai (daytime, fast)
		{TS: time.Date(2026, 12, 18, 9, 15, 0, 0, shanghai).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 900, OutputTokens: 200, GenDurationMS: 2000, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-02", Routing: "proxy", SampleKey: "h:1"},
		// 21:10 Shanghai (evening peak, slow, JP-02)
		{TS: time.Date(2026, 12, 18, 21, 10, 0, 0, shanghai).UnixMilli(), Agent: "agy", Model: "gemini-4-neon-high", TTFTMS: 2400, OutputTokens: 150, GenDurationMS: 3000, Precision: proto.TTFTPrecisionStream, EgressIP: "203.0.113.42", ProxyNode: "JP-02", Routing: "proxy", SampleKey: "h:2"},
		// 21:20 Shanghai (evening peak, US-05, different model)
		{TS: time.Date(2026, 12, 18, 21, 20, 0, 0, shanghai).UnixMilli(), Agent: "claude", Model: "claude-sonnet-4-6", TTFTMS: 1600, Precision: proto.TTFTPrecisionStream, EgressIP: "198.51.100.25", ProxyNode: "US-05", Routing: "proxy", SampleKey: "h:3"},
	}
	raw, _ := json.Marshal(map[string]any{"samples": samples})
	dDefault.onTTFT("m1", raw, nowSH)

	all, err := dDefault.ttftSummaryFiltered(context.Background(), "today", "", "", nowSH)
	if err != nil {
		t.Fatalf("ttftSummaryFiltered(all): %v", err)
	}
	if all.Zone != "Asia/Shanghai" {
		t.Fatalf("default Zone = %q, want Asia/Shanghai", all.Zone)
	}
	if len(all.ByHour) != 24 {
		t.Fatalf("len(ByHour) = %d, want 24", len(all.ByHour))
	}
	if all.ByHour[0].Count != 1 || all.ByHour[0].P50MS != 1100 || all.ByHour[0].TPSP50 != 80 {
		t.Fatalf("midnight hour 00 = %+v, want count=1 p50=1100 tps=80 (UTC 16:15 prev day -> CST 00:15)", all.ByHour[0])
	}
	if all.ByHour[16].Count != 0 || all.ByHour[23].Count != 0 {
		t.Fatalf("expected hour 16 (UTC) and hour 23 (yesterday CST) to be empty in today, got h16=%+v h23=%+v", all.ByHour[16], all.ByHour[23])
	}
	if all.ByHour[9].Count != 1 || all.ByHour[9].P50MS != 900 || all.ByHour[9].TPSP50 != 100 {
		t.Fatalf("hour 09 = %+v, want count=1 p50=900 tps=100", all.ByHour[9])
	}
	if all.ByHour[21].Count != 2 || all.ByHour[21].P50MS != 2000 || all.ByHour[21].TPSCount != 1 || all.ByHour[21].TPSP50 != 50 {
		t.Fatalf("hour 21 = %+v, want count=2 p50=2000 tps_count=1 tps_p50=50", all.ByHour[21])
	}
	if all.ByHour[1].Count != 0 {
		t.Fatalf("empty hour 01 = %+v, want count=0", all.ByHour[1])
	}

	// 7d includes yesterday's 23:50 Asia/Shanghai sample in bucket 23 (not UTC hour 15).
	weekAll, err := dDefault.ttftSummaryFiltered(context.Background(), "7d", "", "", nowSH)
	if err != nil {
		t.Fatalf("ttftSummaryFiltered(7d): %v", err)
	}
	if weekAll.ByHour[23].Count != 1 || weekAll.ByHour[23].P50MS != 1800 || weekAll.ByHour[15].Count != 0 {
		t.Fatalf("7d midnight-crossing hour 23 = %+v (hour 15 = %+v), want h23 count=1 p50=1800", weekAll.ByHour[23], weekAll.ByHour[15])
	}

	// Filter by model + proxy via HTTP query params; by_model/by_proxy remain full while by_hour is filtered.
	mux := http.NewServeMux()
	dDefault.metricsRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/ttft?range=30d&model=gemini-4-neon-high&proxy=JP-02", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered request status = %d", rec.Code)
	}
	var resp struct {
		TTFT TTFTSummary `json:"ttft"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.TTFT.ByModel) != 2 || len(resp.TTFT.ByProxy) != 2 {
		t.Fatalf("expected full by_model/by_proxy alongside filtered by_hour, got models=%d proxies=%d", len(resp.TTFT.ByModel), len(resp.TTFT.ByProxy))
	}
	if resp.TTFT.ByHour[21].Count != 1 || resp.TTFT.ByHour[21].P50MS != 2400 {
		t.Fatalf("filtered hour 21 = %+v, want count=1 p50=2400 (claude/US-05 excluded)", resp.TTFT.ByHour[21])
	}

	// Verify settings['assistant'].timezone overrides default Asia/Shanghai.
	// 2026-12-18 09:15 Asia/Shanghai == 2026-12-17 20:15 America/New_York (EST, UTC-5).
	dNY := New(Options{Store: fakeSettingStore{tz: "America/New_York"}})
	dNY.onTTFT("m1", raw, nowSH)
	ny, err := dNY.ttftSummaryFiltered(context.Background(), "7d", "", "", nowSH)
	if err != nil {
		t.Fatalf("ttftSummaryFiltered(NY): %v", err)
	}
	if ny.Zone != "America/New_York" {
		t.Fatalf("NY Zone = %q, want America/New_York", ny.Zone)
	}
	if ny.ByHour[20].Count != 1 || ny.ByHour[20].P50MS != 900 {
		t.Fatalf("NY hour 20 = %+v, want 09:15 Shanghai sample shifted to 20:15 NY", ny.ByHour[20])
	}
	if ny.ByHour[8].Count != 2 {
		t.Fatalf("NY hour 08 = %+v, want 21:xx Shanghai samples shifted to 08:xx NY", ny.ByHour[8])
	}
}
