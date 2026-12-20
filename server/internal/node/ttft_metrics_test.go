package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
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

func TestTTFTCollectorEnrichesTPSInPlaceAndAfterDrain(t *testing.T) {
	var c ttftCollector
	// Phase 1 + Phase 2 before drain: merges in-place into a single wire sample.
	c.enqueue(proto.TTFTSample{SampleKey: "k1", Precision: proto.TTFTPrecisionStream, TTFTMS: 800})
	c.enqueue(proto.TTFTSample{SampleKey: "k1", Precision: proto.TTFTPrecisionStream, TTFTMS: 800, OutputTokens: 200, GenDurationMS: 2000, TPS: 100})
	drained := c.drain()
	if len(drained) != 1 || drained[0].TPS != 100 || drained[0].OutputTokens != 200 {
		t.Fatalf("expected in-place TPS enrichment, got %+v", drained)
	}
	// Duplicate TPS or TTFT-only replay must be dropped.
	c.enqueue(proto.TTFTSample{SampleKey: "k1", Precision: proto.TTFTPrecisionStream, TTFTMS: 800, OutputTokens: 500, GenDurationMS: 2000, TPS: 250})
	if len(c.drain()) != 0 {
		t.Fatal("expected duplicate after TPS enrichment to be ignored")
	}

	// Phase 1 drained, then Phase 2 arrives later: must NOT be dropped by seen map.
	c.enqueue(proto.TTFTSample{SampleKey: "k2", Precision: proto.TTFTPrecisionStream, TTFTMS: 900})
	first := c.drain()
	if len(first) != 1 || first[0].TPS != 0 {
		t.Fatalf("expected initial TTFT-only sample, got %+v", first)
	}
	c.enqueue(proto.TTFTSample{SampleKey: "k2", Precision: proto.TTFTPrecisionStream, TTFTMS: 900, OutputTokens: 150, GenDurationMS: 1500, TPS: 100})
	second := c.drain()
	if len(second) != 1 || second[0].TPS != 100 || second[0].GenDurationMS != 1500 {
		t.Fatalf("expected post-drain TPS enrichment to enqueue, got %+v", second)
	}
}

func TestCodexRolloutTTFTParserTPSGuards(t *testing.T) {
	var p codexRolloutTTFTParser
	lines := []string{
		`{"timestamp":"2026-12-17T06:00:00.000Z","type":"turn_context","payload":{"model":"gpt-6.3-astra"}}`,
		// Turn 1: clean tool-free turn (started_at_ms=1797487211500 -> completed at 06:00:14.000Z = 2500ms gen, 250 out => 100 tok/s)
		`{"timestamp":"2026-12-17T06:00:10.000Z","type":"response_item","payload":{"type":"message","role":"user"}}`,
		`{"timestamp":"2026-12-17T06:00:14.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","started_at_ms":1797487211500}}}`,
		`{"timestamp":"2026-12-17T06:00:14.010Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":1000},"last_token_usage":{"output_tokens":250}}}}`,
		// Turn 2: reasoning + tool call -> must NOT emit TPS even though token_count arrives
		`{"timestamp":"2026-12-17T06:00:20.000Z","type":"response_item","payload":{"type":"message","role":"user"}}`,
		`{"timestamp":"2026-12-17T06:00:22.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","started_at_ms":1797487221000}}}`,
		`{"timestamp":"2026-12-17T06:00:24.000Z","type":"response_item","payload":{"type":"custom_tool_call"}}`,
		`{"timestamp":"2026-12-17T06:00:26.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":2000},"last_token_usage":{"output_tokens":300}}}}`,
	}
	var got []parsedTTFTSample
	for _, line := range lines {
		if ev, ok := p.Line([]byte(line), "t1"); ok {
			got = append(got, ev)
		}
	}
	if len(got) != 3 {
		t.Fatalf("got %d events (%+v), want 3 (turn1 TTFT + turn1 TPS + turn2 TTFT only)", len(got), got)
	}
	if got[0].ttftMS != 1500 || got[0].outputTokens != 0 {
		t.Fatalf("event 0 = %+v, want TTFT=1500 no TPS", got[0])
	}
	if got[1].sampleKey != got[0].sampleKey || got[1].outputTokens != 250 || got[1].genDurationMS != 2500 {
		t.Fatalf("event 1 = %+v, want TPS enrichment out=250 gen=2500", got[1])
	}
	if got[2].ttftMS != 1000 || got[2].outputTokens != 0 {
		t.Fatalf("event 2 = %+v, want turn2 TTFT=1000 without TPS", got[2])
	}
}

func TestCodexLiveStreamTPSAndToolExclusion(t *testing.T) {
	n := assistantNode(t)
	p := &assistantProc{id: "codex-sess-1"}
	c := &codexConn{n: n, p: p, threadID: "thr-1", speedModel: "gpt-6.3-astra", files: map[string][]string{}, pending: map[int64]chan codexReply{}, closed: true}

	notify := func(method string, payload map[string]any) {
		raw, _ := json.Marshal(payload)
		c.notification(method, raw)
	}

	// Step 1: pure text stream over 250ms, then tokenUsage.
	notify("turn/started", map[string]any{"threadId": "thr-1", "turn": map[string]any{"id": "turn-1"}})
	time.Sleep(40 * time.Millisecond)
	notify("item/agentMessage/delta", map[string]any{"threadId": "thr-1", "turnId": "turn-1", "delta": "Hello "})
	time.Sleep(240 * time.Millisecond)
	notify("item/agentMessage/delta", map[string]any{"threadId": "thr-1", "turnId": "turn-1", "delta": "world"})
	notify("thread/tokenUsage/updated", map[string]any{
		"threadId": "thr-1", "turnId": "turn-1",
		"tokenUsage": map[string]any{
			"total": map[string]any{"totalTokens": 1000},
			"last":  map[string]any{"inputTokens": 800, "outputTokens": 120},
		},
	})
	samples := n.ttftMetrics.drain()
	if len(samples) != 1 || samples[0].OutputTokens != 120 || samples[0].GenDurationMS < 200 || samples[0].TPS <= 0 {
		t.Fatalf("step 1 live codex TPS = %+v, want valid TPS with out=120 gen>=200", samples)
	}

	// Step 2: single tool call — 250ms generation, then 350ms tool execution, then delayed tokenUsage.
	notify("turn/started", map[string]any{"threadId": "thr-1", "turn": map[string]any{"id": "turn-2"}})
	time.Sleep(25 * time.Millisecond)
	notify("item/reasoning/textDelta", map[string]any{"threadId": "thr-1", "turnId": "turn-2", "delta": "Thinking"})
	time.Sleep(230 * time.Millisecond)
	notify("item/started", map[string]any{"threadId": "thr-1", "turnId": "turn-2", "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	time.Sleep(350 * time.Millisecond) // tool execution time must be excluded!
	notify("item/completed", map[string]any{"threadId": "thr-1", "turnId": "turn-2", "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	notify("thread/tokenUsage/updated", map[string]any{
		"threadId": "thr-1", "turnId": "turn-2",
		"tokenUsage": map[string]any{
			"total": map[string]any{"totalTokens": 2000},
			"last":  map[string]any{"inputTokens": 1700, "outputTokens": 100},
		},
	})
	samples2 := n.ttftMetrics.drain()
	if len(samples2) != 1 || samples2[0].OutputTokens != 100 || samples2[0].GenDurationMS < 200 || samples2[0].GenDurationMS >= 500 {
		t.Fatalf("step 2 single-tool codex TPS = %+v, want gen in [200, 500) excluding 350ms tool exec", samples2)
	}

	// Step 3: multi-tool step (2 tool item/started) must skip TPS to avoid distortion.
	notify("turn/started", map[string]any{"threadId": "thr-1", "turn": map[string]any{"id": "turn-3"}})
	time.Sleep(20 * time.Millisecond)
	notify("item/reasoning/textDelta", map[string]any{"threadId": "thr-1", "turnId": "turn-3", "delta": "Plan"})
	time.Sleep(220 * time.Millisecond)
	notify("item/started", map[string]any{"threadId": "thr-1", "turnId": "turn-3", "item": map[string]any{"id": "t1", "type": "commandExecution"}})
	notify("item/started", map[string]any{"threadId": "thr-1", "turnId": "turn-3", "item": map[string]any{"id": "t2", "type": "commandExecution"}})
	notify("thread/tokenUsage/updated", map[string]any{
		"threadId": "thr-1", "turnId": "turn-3",
		"tokenUsage": map[string]any{
			"total": map[string]any{"totalTokens": 3000},
			"last":  map[string]any{"inputTokens": 2500, "outputTokens": 200},
		},
	})
	samples3 := n.ttftMetrics.drain()
	if len(samples3) != 1 || samples3[0].TPS != 0 || samples3[0].OutputTokens != 0 {
		t.Fatalf("step 3 multi-tool codex = %+v, want TTFT-only without TPS", samples3)
	}
}

func TestClaudeLiveStreamTPSAndGuards(t *testing.T) {
	n := &Node{home: t.TempDir(), logger: log.New(io.Discard, "", 0)}
	p := &assistantProc{id: "claude-sess-1234", ready: make(chan struct{})}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.readAssistant(p, pr)
	}()

	writeLine := func(s string) {
		if _, err := pw.WriteString(s + "\n"); err != nil {
			t.Fatal(err)
		}
	}

	// Message 1: normal streaming over 240ms with real output_tokens=120.
	p.mu.Lock()
	p.ttftStart = time.Now().Add(-50 * time.Millisecond)
	p.mu.Unlock()
	writeLine(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_tps_1","model":"claude-sonnet-4-6","usage":{"input_tokens":10,"output_tokens":1}}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hello "}}}`)
	time.Sleep(240 * time.Millisecond)
	writeLine(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"world"}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":120}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"message_stop"}}`)

	// Message 2: sub-200ms short stream must record TTFT only (no TPS).
	writeLine(`{"type":"user"}`)
	time.Sleep(30 * time.Millisecond)
	writeLine(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_tps_short","model":"claude-sonnet-4-6","usage":{"input_tokens":10,"output_tokens":1}}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"ok"}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"message_stop"}}`)

	// Message 3: >=240ms stream with missing usage (output_tokens=0) must record TTFT only (no TPS).
	writeLine(`{"type":"user"}`)
	time.Sleep(30 * time.Millisecond)
	writeLine(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_tps_nousage","model":"claude-sonnet-4-6"}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Part 1 "}}}`)
	time.Sleep(240 * time.Millisecond)
	writeLine(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Part 2"}}}`)
	writeLine(`{"type":"stream_event","event":{"type":"message_stop"}}`)

	_ = pw.Close()
	<-done
	_ = pr.Close()

	samples := n.ttftMetrics.drain()
	if len(samples) != 3 {
		t.Fatalf("got %d claude samples (%+v), want 3", len(samples), samples)
	}
	if samples[0].SampleKey != "claude:claude-sess-1234:msg_tps_1" || samples[0].OutputTokens != 120 || samples[0].GenDurationMS < 200 || samples[0].TPS <= 0 {
		t.Fatalf("message 1 claude TPS = %+v, want valid TPS out=120 gen>=200", samples[0])
	}
	if samples[1].SampleKey != "claude:claude-sess-1234:msg_tps_short" || samples[1].TPS != 0 || samples[1].OutputTokens != 0 {
		t.Fatalf("message 2 short claude = %+v, want TTFT-only without TPS", samples[1])
	}
	if samples[2].SampleKey != "claude:claude-sess-1234:msg_tps_nousage" || samples[2].TPS != 0 || samples[2].OutputTokens != 0 {
		t.Fatalf("message 3 missing usage claude = %+v, want TTFT-only without TPS", samples[2])
	}
}
