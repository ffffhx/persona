package node

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestShadowrocketPlistAndSplitRouting(t *testing.T) {
	home := t.TempDir()
	plistPath, _ := shadowrocketPaths(home)
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		t.Fatal(err)
	}
	xmlPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>group.com.liguangming.SelectedServerName</key>
	<string>US-Home-05</string>
	<key>group.com.liguangming.SelectedServerUUID</key>
	<string>UUID-TEST-01</string>
	<key>group.com.liguangming.GlobalRoutingMethod</key>
	<string>Config</string>
	<key>SomeDate</key>
	<date>2026-12-17T00:00:00Z</date>
</dict>
</plist>`
	if err := os.WriteFile(plistPath, []byte(xmlPlist), 0o600); err != nil {
		t.Fatal(err)
	}

	probeCalls := 0
	r := newEgressResolver(home)
	r.clashBaseURLs = nil
	r.surgeBaseURL = ""
	r.probeProxyFn = func(context.Context) (string, string) {
		probeCalls++
		return "198.51.100.25", "US · Chicago"
	}
	r.probeDirectFn = func(context.Context) (string, string) {
		return "192.0.2.10", "CN · Beijing"
	}

	snap := r.Refresh(context.Background())
	if snap.Client != "shadowrocket" || snap.ProxyNode != "US-Home-05" || snap.RoutingMode != "config" || snap.EgressIP != "198.51.100.25" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if probeCalls != 1 {
		t.Fatalf("probeCalls = %d, want 1", probeCalls)
	}

	// Second refresh with unchanged plist mtime and within TTL must NOT re-probe.
	_ = r.Refresh(context.Background())
	if probeCalls != 1 {
		t.Fatalf("expected cached refresh without re-probe, got probeCalls=%d", probeCalls)
	}

	// Overseas models use Proxy channel; DeepSeek CN uses Direct channel (no cross-contamination!).
	agyCh := r.Resolve("agy", "gemini-4-neon-high", "")
	if agyCh.Routing != proto.TTFTRoutingProxy || agyCh.EgressIP != "198.51.100.25" || agyCh.ProxyNode != "US-Home-05" {
		t.Fatalf("AGY channel = %+v, want proxy", agyCh)
	}
	dsCh := r.Resolve("hub_ai", "deepseek-flash", "https://api.deepseek.com")
	if dsCh.Routing != proto.TTFTRoutingDirect || dsCh.EgressIP != "192.0.2.10" || dsCh.ProxyNode != "直连 (DIRECT)" {
		t.Fatalf("DeepSeek channel = %+v, want direct", dsCh)
	}

	// Updating plist to Global Proxy mode triggers immediate re-probe and routes DeepSeek via proxy.
	updatedPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
	<key>group.com.liguangming.SelectedServerName</key><string>JP-Tokyo-02</string>
	<key>group.com.liguangming.SelectedServerUUID</key><string>UUID-TEST-02</string>
	<key>group.com.liguangming.GlobalRoutingMethod</key><string>Proxy</string>
</dict></plist>`
	if err := os.WriteFile(plistPath, []byte(updatedPlist), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(plistPath, future, future)

	snap2 := r.Refresh(context.Background())
	if snap2.ProxyNode != "JP-Tokyo-02" || snap2.RoutingMode != "proxy" || probeCalls != 2 {
		t.Fatalf("updated snapshot = %+v, probeCalls=%d", snap2, probeCalls)
	}
	dsGlobal := r.Resolve("hub_ai", "deepseek-flash", "https://api.deepseek.com")
	if dsGlobal.Routing != proto.TTFTRoutingProxy || dsGlobal.ProxyNode != "JP-Tokyo-02" {
		t.Fatalf("expected global proxy mode to route DeepSeek via proxy, got %+v", dsGlobal)
	}
}

func TestClashPerDomainRoutingAndProbes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxies" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"proxies": map[string]any{
				"PROXY":  map[string]any{"type": "Selector", "now": "SG-01"},
				"OpenAI": map[string]any{"type": "Selector", "now": "US-GPT-01"},
				"Gemini": map[string]any{"type": "Selector", "now": "JP-AGY-02"},
			},
		})
	}))
	defer srv.Close()

	r := newEgressResolver(t.TempDir())
	r.clashBaseURLs = []string{srv.URL}
	r.surgeBaseURL = ""
	r.probeProxyFn = func(context.Context) (string, string) { return "203.0.113.10", "SG · Singapore" }
	r.probeDirectFn = func(context.Context) (string, string) { return "192.0.2.10", "CN · Beijing" }

	snap := r.Refresh(context.Background())
	if snap.Client != "clash" || snap.ProxyNode != "SG-01" {
		t.Fatalf("clash snapshot = %+v", snap)
	}
	if ch := r.Resolve("codex", "gpt-6.3-astra", ""); ch.ProxyNode != "US-GPT-01" {
		t.Fatalf("OpenAI Clash group = %+v, want US-GPT-01", ch)
	}
	if ch := r.Resolve("agy", "gemini-4-neon-high", ""); ch.ProxyNode != "JP-AGY-02" {
		t.Fatalf("Gemini Clash group = %+v, want JP-AGY-02", ch)
	}

	// Verify Cloudflare trace & ipip parsers.
	ip, reg := parseCloudflareTrace("fl=123\nip=203.0.113.42\nloc=JP\ncolo=NRT\n")
	if ip != "203.0.113.42" || reg != "JP · Tokyo" {
		t.Fatalf("parseCloudflareTrace = (%q, %q)", ip, reg)
	}
	dip, dreg := parseIPIPJSON([]byte(`{"ret":"ok","data":{"ip":"192.0.2.10","location":["中国","北京","北京","","移动"]}}`))
	if dip != "192.0.2.10" || dreg != "CN · 北京" {
		t.Fatalf("parseIPIPJSON = (%q, %q)", dip, dreg)
	}
}

func TestCodexRolloutTTFTParserSkipsPureToolCalls(t *testing.T) {
	var p codexRolloutTTFTParser
	lines := []string{
		`{"timestamp":"2026-12-17T06:00:00.000Z","type":"turn_context","payload":{"model":"gpt-6.3-astra"}}`,
		// Turn 1: user message -> Reasoning with started_at_ms (+1534ms), followed by AgentMessage (must not double count)
		`{"timestamp":"2026-12-17T06:00:10.000Z","type":"response_item","payload":{"type":"message","role":"user"}}`,
		`{"timestamp":"2026-12-17T06:00:14.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","started_at_ms":1797487211534}}}`,
		`{"timestamp":"2026-12-17T06:00:16.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","started_at_ms":1797487214200}}}`,
		// Turn 2: tool output -> pure custom_tool_call with NO started_at_ms (MUST BE SKIPPED!)
		`{"timestamp":"2026-12-17T06:00:20.000Z","type":"response_item","payload":{"type":"custom_tool_call_output"}}`,
		`{"timestamp":"2026-12-17T06:00:25.000Z","type":"response_item","payload":{"type":"custom_tool_call"}}`,
		`{"timestamp":"2026-12-17T06:00:25.100Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CustomToolCall"}}}`,
		// Turn 3: tool output -> AgentMessage with started_at_ms (+1877ms)
		`{"timestamp":"2026-12-17T06:00:30.000Z","type":"response_item","payload":{"type":"function_call_output"}}`,
		`{"timestamp":"2026-12-17T06:00:35.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","started_at_ms":1797487231877}}}`,
	}

	var got []parsedTTFTSample
	for _, line := range lines {
		if ev, ok := p.Line([]byte(line), "thread-1"); ok {
			got = append(got, ev)
		}
	}
	if len(got) != 2 {
		t.Fatalf("got %d samples (%+v), want 2 (pure tool call must be skipped)", len(got), got)
	}
	if got[0].model != "gpt-6.3-astra" || got[0].ttftMS != 1534 {
		t.Fatalf("sample 0 = %+v, want 1534ms", got[0])
	}
	if got[1].ttftMS != 1877 {
		t.Fatalf("sample 1 = %+v, want 1877ms", got[1])
	}
}

func TestClaudeDiskTTFTParserAndL1Dedup(t *testing.T) {
	var p claudeDiskTTFTParser
	lines := []string{
		`{"type":"user","timestamp":"2026-12-17T06:10:00.000Z","message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","timestamp":"2026-12-17T06:10:01.250Z","message":{"id":"msg_01","model":"claude-sonnet-4-6"}}`,
		// Second assistant block of same msg_01 must be ignored.
		`{"type":"assistant","timestamp":"2026-12-17T06:10:03.500Z","message":{"id":"msg_01","model":"claude-sonnet-4-6"}}`,
	}
	var got []parsedTTFTSample
	for _, l := range lines {
		if ev, ok := p.Line([]byte(l), "sess-1"); ok {
			got = append(got, ev)
		}
	}
	if len(got) != 1 || got[0].ttftMS != 1250 || got[0].sampleKey != "claude:sess-1:msg_01" {
		t.Fatalf("claude disk samples = %+v", got)
	}

	// Verify collector prioritizes L1 over L3 for the same sampleKey.
	var c ttftCollector
	c.enqueue(proto.TTFTSample{SampleKey: "claude:sess-1:msg_01", Precision: proto.TTFTPrecisionStream, TTFTMS: 900})
	c.enqueue(proto.TTFTSample{SampleKey: "claude:sess-1:msg_01", Precision: proto.TTFTPrecisionFirstBlock, TTFTMS: 1250})
	drained := c.drain()
	if len(drained) != 1 || drained[0].Precision != proto.TTFTPrecisionStream || drained[0].TTFTMS != 900 {
		t.Fatalf("expected L1 to suppress L3 duplicate, got %+v", drained)
	}
}
