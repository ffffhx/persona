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
	if stats.SampleCount != 1 {
		t.Fatalf("SampleCount = %d, want 1", stats.SampleCount)
	}
	if len(stats.Models) != 1 || stats.Models[0].P50MS != 1400 || stats.Models[0].Precision != proto.TTFTPrecisionStream {
		t.Fatalf("Models = %+v, want L1 upgraded 1400ms", stats.Models)
	}

	pruned, err := d.PruneTTFTSamples(ctx, now.AddDate(0, 0, -TTFTKeepDays))
	if err != nil {
		t.Fatalf("PruneTTFTSamples: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
}
