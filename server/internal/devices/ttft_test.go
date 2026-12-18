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
}
