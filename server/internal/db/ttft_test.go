package db

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSanitizeTTFTSample(t *testing.T) {
	base := proto.TTFTSample{
		TS:        time.Now().UnixMilli(),
		MachineID: "m1",
		Agent:     "agy",
		Model:     "gemini-4-neon-high",
		TTFTMS:    1250,
		TTFBMS:    220,
		Precision: proto.TTFTPrecisionStream,
		EgressIP:  "203.0.113.10",
		ProxyNode: "JP-Tokyo-01",
		Region:    "JP · Tokyo",
		Routing:   "proxy",
		SampleKey: "agy:s1:1:1",
	}

	clean, ok := SanitizeTTFTSample(base)
	if !ok {
		t.Fatal("expected valid sample")
	}
	if clean.TTFTMS != 1250 || clean.Routing != proto.TTFTRoutingProxy {
		t.Fatalf("unexpected clean sample: %+v", clean)
	}

	// Outlier > TTFTMaxMS or <= 0 must be rejected.
	for _, bad := range []int{0, -5, proto.TTFTMaxMS + 1} {
		s := base
		s.TTFTMS = bad
		if _, ok := SanitizeTTFTSample(s); ok {
			t.Fatalf("expected ttft_ms=%d to be rejected", bad)
		}
	}

	// Unknown precision must be rejected.
	badPrec := base
	badPrec.Precision = "bogus"
	if _, ok := SanitizeTTFTSample(badPrec); ok {
		t.Fatal("expected invalid precision to be rejected")
	}

	// Empty proxy_node gets a sensible default based on routing.
	direct := base
	direct.Routing = "direct"
	direct.ProxyNode = ""
	cleanDirect, ok := SanitizeTTFTSample(direct)
	if !ok || cleanDirect.ProxyNode != "直连 (DIRECT)" || cleanDirect.Routing != proto.TTFTRoutingDirect {
		t.Fatalf("direct default proxy_node: %+v", cleanDirect)
	}

	// Valid TPS inputs are recomputed and preserved.
	withTPS := base
	withTPS.OutputTokens = 450
	withTPS.GenDurationMS = 5000
	cleanTPS, ok := SanitizeTTFTSample(withTPS)
	if !ok || cleanTPS.OutputTokens != 450 || cleanTPS.GenDurationMS != 5000 || cleanTPS.TPS != 90 {
		t.Fatalf("expected valid TPS=90, got %+v", cleanTPS)
	}

	// Sub-200ms, zero/negative tokens, excessive duration, or implausible TPS spike (>10,000 tok/s)
	// must strip TPS fields to zero while keeping the valid TTFT sample (backward-compatible).
	for _, tc := range []struct {
		name  string
		out   int
		genMS int
	}{
		{"legacy_no_tps", 0, 0},
		{"short_gen_199ms", 100, 199},
		{"zero_tokens", 0, 2000},
		{"negative_tokens", -10, 2000},
		{"too_long_duration", 100, proto.TPSMaxGenDurationMS + 1},
		{"implausible_spike", 5_000_000, 200},
	} {
		s := base
		s.OutputTokens = tc.out
		s.GenDurationMS = tc.genMS
		s.TPS = 999.9 // spoofed client TPS must be ignored
		got, ok := SanitizeTTFTSample(s)
		if !ok {
			t.Fatalf("%s: expected TTFT sample to remain valid", tc.name)
		}
		if got.OutputTokens != 0 || got.GenDurationMS != 0 || got.TPS != 0 {
			t.Fatalf("%s: expected TPS fields stripped, got out=%d gen=%d tps=%v", tc.name, got.OutputTokens, got.GenDurationMS, got.TPS)
		}
	}
}

func TestTTFTSamplesPostgresRoundTrip(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	// Insert L3 sample, then upgrade the same sample_key to L1 stream_ttft.
	samples := []proto.TTFTSample{
		{
			TS: now.Add(-2 * time.Minute).UnixMilli(), MachineID: "m1", Agent: "claude",
			Model: "claude-sonnet-4-6", TTFTMS: 2200, Precision: proto.TTFTPrecisionFirstBlock,
			EgressIP: "203.0.113.10", ProxyNode: "JP-01", Region: "JP · Tokyo", Routing: "proxy",
			SampleKey: "claude:s1:msg1",
		},
		{
			TS: now.Add(-time.Minute).UnixMilli(), MachineID: "m1", Agent: "claude",
			Model: "claude-sonnet-4-6", TTFTMS: 1400, TTFBMS: 200, Precision: proto.TTFTPrecisionStream,
			EgressIP: "203.0.113.10", ProxyNode: "JP-01", Region: "JP · Tokyo", Routing: "proxy",
			SampleKey: "claude:s1:msg1",
		},
		// Lower precision replay of the same sample_key must NOT downgrade L1.
		{
			TS: now.UnixMilli(), MachineID: "m1", Agent: "claude",
			Model: "claude-sonnet-4-6", TTFTMS: 9999, Precision: proto.TTFTPrecisionFirstBlock,
			EgressIP: "203.0.113.10", ProxyNode: "JP-01", Region: "JP · Tokyo", Routing: "proxy",
			SampleKey: "claude:s1:msg1",
		},
		// Same-precision L1 TPS enrichment for claude:s1:msg1 should fill TPS without altering TTFT.
		{
			TS: now.UnixMilli(), MachineID: "m1", Agent: "claude",
			Model: "claude-sonnet-4-6", TTFTMS: 1400, TTFBMS: 200, OutputTokens: 320, GenDurationMS: 4000,
			Precision: proto.TTFTPrecisionStream,
			EgressIP:  "203.0.113.10", ProxyNode: "JP-01", Region: "JP · Tokyo", Routing: "proxy",
			SampleKey: "claude:s1:msg1",
		},
		// Legacy TTFT-only sample without TPS on the same model (must not pollute TPS count).
		{
			TS: now.Add(-30 * time.Second).UnixMilli(), MachineID: "m1", Agent: "claude",
			Model: "claude-sonnet-4-6", TTFTMS: 1600, Precision: proto.TTFTPrecisionStream,
			EgressIP: "203.0.113.10", ProxyNode: "JP-01", Region: "JP · Tokyo", Routing: "proxy",
			SampleKey: "claude:s1:msg2-legacy",
		},
		// Old sample beyond 35d retention for pruning check.
		{
			TS: now.AddDate(0, 0, -40).UnixMilli(), MachineID: "m1", Agent: "codex",
			Model: "gpt-6.3-astra", TTFTMS: 1800, Precision: proto.TTFTPrecisionFirstItem,
			EgressIP: "198.51.100.5", ProxyNode: "US-01", Region: "US · Chicago", Routing: "proxy",
			SampleKey: "codex:old",
		},
	}
	if err := d.InsertTTFTSamples(ctx, samples); err != nil {
		t.Fatalf("InsertTTFTSamples: %v", err)
	}

	stats, err := d.QueryTTFTStats(ctx, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("QueryTTFTStats: %v", err)
	}
	if stats.SampleCount != 2 || stats.TPSSampleCount != 1 {
		t.Fatalf("SampleCount=%d TPSSampleCount=%d, want 2 / 1", stats.SampleCount, stats.TPSSampleCount)
	}
	if len(stats.Models) != 1 || stats.Models[0].P50MS != 1500 || stats.Models[0].Precision != proto.TTFTPrecisionStream ||
		stats.Models[0].TPSCount != 1 || stats.Models[0].TPSP50 != 80 || stats.Models[0].TPSP95 != 80 {
		t.Fatalf("Models = %+v, want P50=1500ms TPSCount=1 TPSP50=80", stats.Models)
	}

	hours, err := d.QueryTTFTHourStats(ctx, now.Add(-time.Hour), now.Add(time.Hour), "Asia/Shanghai", "claude-sonnet-4-6", "JP-01")
	if err != nil {
		t.Fatalf("QueryTTFTHourStats: %v", err)
	}
	if len(hours) == 0 || hours[0].Count != 2 || hours[0].TPSCount != 1 || hours[0].TPSP50 != 80 {
		t.Fatalf("QueryTTFTHourStats = %+v, want count=2 tps_count=1 tps_p50=80", hours)
	}

	pruned, err := d.PruneTTFTSamples(ctx, now.AddDate(0, 0, -TTFTKeepDays))
	if err != nil {
		t.Fatalf("PruneTTFTSamples: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
}
