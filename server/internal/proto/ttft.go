package proto

import "math"

// TTFTPrecision values classify how a passive TTFT sample was observed.
const (
	TTFTPrecisionStream     = "stream_ttft" // L1: request sent -> first non-empty streamed chunk
	TTFTPrecisionFirstItem  = "first_item"  // L2: Codex rollout started_at_ms delta (output generation excluded)
	TTFTPrecisionFirstBlock = "first_block" // L3: Claude disk transcript first-block completion latency
)

// TTFTMaxMS filters out implausible outliers (> 5 minutes).
const TTFTMaxMS = 300_000

// TPS bounds filter out sub-200ms single-chunk spikes and corrupted durations/peaks.
const (
	TPSMinGenDurationMS = 200
	TPSMaxGenDurationMS = 3_600_000
	TPSMaxValue         = 10_000.0
)

// TTFTRouting values distinguish proxied vs direct outbound channels.
const (
	TTFTRoutingProxy  = "proxy"
	TTFTRoutingDirect = "direct"
)

// TTFTSample is one passive time-to-first-token (and optional streaming TPS) observation from a node or Hub AI call.
type TTFTSample struct {
	TS            int64   `json:"ts"`                        // Unix milliseconds when the sample was observed
	MachineID     string  `json:"machine_id,omitempty"`      // filled by manager on ingest; "__hub__" for Hub AI
	Agent         string  `json:"agent"`                     // "agy" | "codex" | "claude" | "hub_ai"
	Model         string  `json:"model"`
	TTFTMS        int     `json:"ttft_ms"`
	TTFBMS        int     `json:"ttfb_ms,omitempty"`
	OutputTokens  int     `json:"output_tokens,omitempty"`   // real output tokens (including thinking/reasoning)
	GenDurationMS int     `json:"gen_duration_ms,omitempty"` // streaming output duration: last_output_at - first_output_at
	TPS           float64 `json:"tps,omitempty"`             // output_tokens / (gen_duration_ms / 1000)
	Precision     string  `json:"precision"`                 // stream_ttft | first_item | first_block
	EgressIP      string  `json:"egress_ip"`
	ProxyNode     string  `json:"proxy_node"`
	Region        string  `json:"region,omitempty"`
	Routing       string  `json:"routing"`    // "proxy" | "direct"
	SampleKey     string  `json:"sample_key"` // deduplication key within machine_id
}

// ComputeTPS calculates streaming output tokens per second, enforcing anti-noise guards:
// outputTokens must be positive, genDurationMS must be in [TPSMinGenDurationMS, TPSMaxGenDurationMS],
// and the resulting rate must be finite and <= TPSMaxValue.
func ComputeTPS(outputTokens, genDurationMS int) (float64, bool) {
	if outputTokens <= 0 || genDurationMS < TPSMinGenDurationMS || genDurationMS > TPSMaxGenDurationMS {
		return 0, false
	}
	tps := float64(outputTokens) / (float64(genDurationMS) / 1000.0)
	if math.IsNaN(tps) || math.IsInf(tps, 0) || tps <= 0 || tps > TPSMaxValue {
		return 0, false
	}
	return math.Round(tps*100) / 100, true
}

// EgressChannel describes one resolved outbound channel (proxy or direct) on a node.
type EgressChannel struct {
	EgressIP  string `json:"egress_ip,omitempty"`
	ProxyNode string `json:"proxy_node,omitempty"`
	Region    string `json:"region,omitempty"`
	Routing   string `json:"routing,omitempty"` // "proxy" | "direct"
}

// EgressSnapshot is a node's currently active proxy client, routing mode, and outbound channels.
type EgressSnapshot struct {
	MachineID   string         `json:"machine_id,omitempty"`
	MachineName string         `json:"machine_name,omitempty"`
	Client      string         `json:"client,omitempty"`       // "shadowrocket" | "clash" | "surge" | "system" | ""
	RoutingMode string         `json:"routing_mode,omitempty"` // "config" | "proxy" | "direct" | ""
	ProxyNode   string         `json:"proxy_node,omitempty"`
	EgressIP    string         `json:"egress_ip,omitempty"`
	Region      string         `json:"region,omitempty"`
	Routing     string         `json:"routing,omitempty"` // "proxy" | "direct"
	Direct      *EgressChannel `json:"direct,omitempty"`
	UpdatedAt   int64          `json:"updated_at,omitempty"` // Unix seconds
}

// ValidTTFTPrecision reports whether p is a known passive TTFT precision tier.
func ValidTTFTPrecision(p string) bool {
	switch p {
	case TTFTPrecisionStream, TTFTPrecisionFirstItem, TTFTPrecisionFirstBlock:
		return true
	}
	return false
}

// TTFTPrecisionRank orders precision tiers from highest (1) to lowest (3).
func TTFTPrecisionRank(p string) int {
	switch p {
	case TTFTPrecisionStream:
		return 1
	case TTFTPrecisionFirstItem:
		return 2
	default:
		return 3
	}
}
