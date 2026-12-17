package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

const (
	ttftPendingMax        = 1024
	ttftDiskRecentWindow  = 2 * time.Minute // avoid misattributing stale historical rollouts to today's active proxy
	ttftEgressHeartbeat   = 5 * time.Minute
	ttftMaxSeenKeys       = 4096
	ttftDiskMaxRead       = 16 << 20
)

type ttftCollector struct {
	mu              sync.Mutex
	pending         []proto.TTFTSample
	seen            map[string]int // sample_key -> best precision rank sent/queued
	lastEgressSent  string
	lastEgressAt    time.Time
	files           map[string]*ttftDiskFile
}

type ttftDiskFile struct {
	kind    string // "codex" | "claude"
	session string
	off     int64
	codex   codexRolloutTTFTParser
	claude  claudeDiskTTFTParser
}

func (n *Node) egressResolver() *egressResolver {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.egress == nil {
		n.egress = newEgressResolver(n.home)
	}
	return n.egress
}

// recordTTFT queues one passive TTFT sample after stamping it with the resolved egress channel.
func (n *Node) recordTTFT(agent, model, precision string, ttftMS, ttfbMS int, ts time.Time, sampleKey, endpoint string) {
	if ttftMS <= 0 || ttftMS > proto.TTFTMaxMS || strings.TrimSpace(model) == "" || strings.TrimSpace(sampleKey) == "" {
		return
	}
	if !proto.ValidTTFTPrecision(precision) {
		return
	}
	ch := n.egressResolver().Resolve(agent, model, endpoint)
	if ts.IsZero() {
		ts = time.Now()
	}
	sample := proto.TTFTSample{
		TS:        ts.UnixMilli(),
		Agent:     agent,
		Model:     strings.TrimSpace(model),
		TTFTMS:    ttftMS,
		TTFBMS:    ttfbMS,
		Precision: precision,
		EgressIP:  ch.EgressIP,
		ProxyNode: ch.ProxyNode,
		Region:    ch.Region,
		Routing:   ch.Routing,
		SampleKey: strings.TrimSpace(sampleKey),
	}
	n.ttft.enqueue(sample)
}

func (c *ttftCollector) enqueue(s proto.TTFTSample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]int{}
	}
	rank := proto.TTFTPrecisionRank(s.Precision)
	if prevRank, ok := c.seen[s.SampleKey]; ok && prevRank <= rank {
		return
	}
	if len(c.seen) >= ttftMaxSeenKeys {
		clear(c.seen)
	}
	c.seen[s.SampleKey] = rank
	if len(c.pending) >= ttftPendingMax {
		// Drop oldest when overflowing so memory remains strictly bounded.
		copy(c.pending, c.pending[1:])
		c.pending[len(c.pending)-1] = s
		return
	}
	c.pending = append(c.pending, s)
}

func (c *ttftCollector) drain() []proto.TTFTSample {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) == 0 {
		return nil
	}
	out := c.pending
	c.pending = nil
	return out
}

func (c *ttftCollector) requeue(samples []proto.TTFTSample) {
	if len(samples) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	combined := append(samples, c.pending...)
	if len(combined) > ttftPendingMax {
		combined = combined[len(combined)-ttftPendingMax:]
	}
	c.pending = combined
}

type runtimeTTFTPayload struct {
	SessionID string `json:"session_id"`
	TS        int64  `json:"ts"`
	Agent     string `json:"agent"`
	Model     string `json:"model"`
	TTFTMS    int    `json:"ttft_ms"`
	TTFBMS    int    `json:"ttfb_ms"`
	Precision string `json:"precision"`
	SampleKey string `json:"sample_key"`
	Endpoint  string `json:"endpoint"`
}

// runtimeTTFTReport ingests L1 TTFT events sent by companion runtimes (e.g., AGY runtime.js) over runtime.sock.
func (n *Node) runtimeTTFTReport(h *runtimeConn, params json.RawMessage, now time.Time) {
	var p runtimeTTFTPayload
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" || p.Model == "" || len(p.Model) > 256 {
		return
	}
	if p.TTFTMS <= 0 || p.TTFTMS > proto.TTFTMaxMS || p.SampleKey == "" || len(p.SampleKey) > 512 {
		return
	}
	if n.runtimes != nil && !n.runtimes.owns(h, p.SessionID) {
		return
	}
	agent := strings.TrimSpace(p.Agent)
	if agent == "" {
		agent = h.id()
	}
	prec := p.Precision
	if !proto.ValidTTFTPrecision(prec) {
		prec = proto.TTFTPrecisionStream
	}
	ts := now
	if p.TS > 0 {
		ts = time.UnixMilli(p.TS)
	}
	n.recordTTFT(agent, p.Model, prec, p.TTFTMS, p.TTFBMS, ts, p.SampleKey, p.Endpoint)
}

// meterTTFT runs on the same 10-second cadence as meterUsage in its own goroutine so egress probes never block usage reports.
func (n *Node) meterTTFT(ctx context.Context) {
	t := time.NewTicker(usageEvery)
	defer t.Stop()
	for {
		n.tickTTFT(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tickTTFT runs every 10s: refreshes proxy/egress state, scans active
// Codex L2 and Claude L3 disk logs incrementally, and flushes new samples + egress snapshot to Hub.
func (n *Node) tickTTFT(ctx context.Context, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	egress := n.egressResolver().Refresh(ctx)
	n.scanDiskTTFT(now)

	samples := n.ttft.drain()
	egressKey := fmt.Sprintf("%s|%s|%s|%s|%s|%s", egress.Client, egress.RoutingMode, egress.ProxyNode, egress.EgressIP, egress.Region, egress.Routing)
	if egress.Direct != nil {
		egressKey += "|" + egress.Direct.EgressIP + "|" + egress.Direct.Region
	}

	n.ttft.mu.Lock()
	sendEgress := egressKey != n.ttft.lastEgressSent || now.Sub(n.ttft.lastEgressAt) >= ttftEgressHeartbeat
	n.ttft.mu.Unlock()

	if len(samples) == 0 && !sendEgress {
		return
	}
	if n.peer == nil {
		n.ttft.requeue(samples)
		return
	}
	payload := map[string]any{"egress": egress}
	if len(samples) > 0 {
		payload["samples"] = samples
	}
	if err := n.peer.Notify("ttft", payload); err != nil {
		n.ttft.requeue(samples)
		return
	}
	n.ttft.mu.Lock()
	n.ttft.lastEgressSent = egressKey
	n.ttft.lastEgressAt = now
	n.ttft.mu.Unlock()
}

// scanDiskTTFT incrementally tails recently-modified Codex rollout (L2) and Claude transcript (L3) files.
func (n *Node) scanDiskTTFT(now time.Time) {
	cutoff := now.Add(-ttftDiskRecentWindow)
	files := n.usageFiles(cutoff)

	n.ttft.mu.Lock()
	if n.ttft.files == nil {
		n.ttft.files = map[string]*ttftDiskFile{}
	}
	n.ttft.mu.Unlock()

	seenPaths := map[string]bool{}
	for _, f := range files {
		agent := f.ad.agent()
		if agent != tokenuse.Codex && agent != tokenuse.Claude {
			continue
		}
		seenPaths[f.path] = true
		n.scanOneTTFTFile(f, agent, cutoff, now)
	}

	n.ttft.mu.Lock()
	for p := range n.ttft.files {
		if !seenPaths[p] {
			delete(n.ttft.files, p)
		}
	}
	n.ttft.mu.Unlock()
}

func (n *Node) scanOneTTFTFile(f usagePath, agent string, cutoff, now time.Time) {
	n.ttft.mu.Lock()
	df := n.ttft.files[f.path]
	if df == nil {
		off := startOffset(f.path, f.st.Size(), cutoff)
		df = &ttftDiskFile{kind: agent, session: f.ad.session(f.path), off: off}
		n.ttft.files[f.path] = df
	}
	n.ttft.mu.Unlock()

	if f.st.Size() < df.off {
		df.off = 0
		df.codex = codexRolloutTTFTParser{}
		df.claude = claudeDiskTTFTParser{}
	}
	if f.st.Size() == df.off {
		return
	}
	fh, err := os.Open(f.path)
	if err != nil {
		return
	}
	defer fh.Close()

	end := min(f.st.Size(), df.off+ttftDiskMaxRead)
	readBytes := eachLine(io.NewSectionReader(fh, df.off, end-df.off), func(line []byte) {
		switch df.kind {
		case tokenuse.Codex:
			if ev, ok := df.codex.Line(line, df.session); ok {
				if !ev.ts.Before(cutoff) && !ev.ts.After(now.Add(time.Minute)) {
					n.recordTTFT(tokenuse.Codex, ev.model, proto.TTFTPrecisionFirstItem, ev.ttftMS, 0, ev.ts, ev.sampleKey, "")
				}
			}
		case tokenuse.Claude:
			if ev, ok := df.claude.Line(line, df.session); ok {
				if !ev.ts.Before(cutoff) && !ev.ts.After(now.Add(time.Minute)) {
					n.recordTTFT(tokenuse.Claude, ev.model, proto.TTFTPrecisionFirstBlock, ev.ttftMS, 0, ev.ts, ev.sampleKey, "")
				}
			}
		}
	})
	df.off += readBytes
}

type parsedTTFTSample struct {
	model     string
	ttftMS    int
	ts        time.Time
	sampleKey string
}

// codexRolloutTTFTParser parses Codex rollout JSONL lines for L2 TTFT:
// trigger timestamp (user message or tool output) -> first item_completed(Reasoning | AgentMessage).started_at_ms.
// Turns where the model emits a direct tool call with no started_at_ms are explicitly skipped.
type codexRolloutTTFTParser struct {
	model         string
	lastTriggerMS int64
}

func (p *codexRolloutTTFTParser) Line(line []byte, sessionID string) (parsedTTFTSample, bool) {
	if len(line) == 0 || line[0] != '{' {
		return parsedTTFTSample{}, false
	}
	var rec struct {
		Timestamp string          `json:"timestamp"`
		Type      string          `json:"type"`
		Payload   json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return parsedTTFTSample{}, false
	}
	switch rec.Type {
	case "turn_context", "session_meta":
		var meta struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(rec.Payload, &meta) == nil && strings.TrimSpace(meta.Model) != "" {
			p.model = strings.TrimSpace(meta.Model)
		}
		return parsedTTFTSample{}, false

	case "response_item":
		var item struct {
			Type string `json:"type"`
			Role string `json:"role"`
		}
		if json.Unmarshal(rec.Payload, &item) != nil {
			return parsedTTFTSample{}, false
		}
		switch item.Type {
		case "message":
			if item.Role == "user" {
				if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
					p.lastTriggerMS = ts.UnixMilli()
				}
			}
		case "custom_tool_call_output", "function_call_output":
			if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
				p.lastTriggerMS = ts.UnixMilli()
			}
		case "custom_tool_call", "function_call":
			// Pure tool-call turns without preceding Reasoning/AgentMessage have no started_at_ms:
			// clear lastTriggerMS so we never misattribute a completion time or pair with a later turn.
			p.lastTriggerMS = 0
		}
		return parsedTTFTSample{}, false

	case "event_msg":
		var ev struct {
			Type string `json:"type"`
			Item struct {
				Type        string `json:"type"`
				ID          string `json:"id"`
				StartedAtMS int64  `json:"started_at_ms"`
			} `json:"item"`
		}
		if json.Unmarshal(rec.Payload, &ev) != nil {
			return parsedTTFTSample{}, false
		}
		if ev.Type != "item_completed" && ev.Type != "item/completed" {
			return parsedTTFTSample{}, false
		}
		itemType := strings.ToLower(strings.TrimSpace(ev.Item.Type))
		if itemType != "reasoning" && itemType != "agentmessage" && itemType != "agent_message" {
			// Non-model-text items (e.g. tool calls) without started_at_ms must not masquerade as TTFT.
			if ev.Item.StartedAtMS <= 0 {
				p.lastTriggerMS = 0
			}
			return parsedTTFTSample{}, false
		}
		if ev.Item.StartedAtMS <= 0 || p.lastTriggerMS <= 0 {
			p.lastTriggerMS = 0
			return parsedTTFTSample{}, false
		}
		deltaMS := int(ev.Item.StartedAtMS - p.lastTriggerMS)
		p.lastTriggerMS = 0 // consume trigger so subsequent items in the same turn are not double-counted
		if deltaMS <= 0 || deltaMS > proto.TTFTMaxMS {
			return parsedTTFTSample{}, false
		}
		model := p.model
		if model == "" {
			model = "codex"
		}
		key := fmt.Sprintf("codex-rollout:%s:%d", sessionID, ev.Item.StartedAtMS)
		return parsedTTFTSample{
			model:     model,
			ttftMS:    deltaMS,
			ts:        time.UnixMilli(ev.Item.StartedAtMS),
			sampleKey: key,
		}, true
	}
	return parsedTTFTSample{}, false
}

// claudeDiskTTFTParser parses Claude Code disk transcript JSONL lines for L3 first-block latency.
// Uses sample_key "claude:<sessionID>:<messageID>" so L1 stream_ttft automatically overrides L3.
type claudeDiskTTFTParser struct {
	lastUserMS int64
	seenMsgs   map[string]bool
}

func (p *claudeDiskTTFTParser) Line(line []byte, sessionID string) (parsedTTFTSample, bool) {
	if len(line) == 0 || line[0] != '{' {
		return parsedTTFTSample{}, false
	}
	var rec struct {
		Type        string `json:"type"`
		Timestamp   string `json:"timestamp"`
		IsSidechain bool   `json:"isSidechain"`
		Message     struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Role  string `json:"role"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Timestamp == "" {
		return parsedTTFTSample{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if err != nil {
		return parsedTTFTSample{}, false
	}
	switch rec.Type {
	case "user":
		p.lastUserMS = ts.UnixMilli()
		return parsedTTFTSample{}, false
	case "assistant":
		if p.lastUserMS <= 0 {
			return parsedTTFTSample{}, false
		}
		model := strings.TrimSpace(rec.Message.Model)
		if model == "" || strings.HasPrefix(model, "<") {
			return parsedTTFTSample{}, false
		}
		msgID := strings.TrimSpace(rec.Message.ID)
		if msgID != "" {
			if p.seenMsgs == nil {
				p.seenMsgs = map[string]bool{}
			}
			if p.seenMsgs[msgID] {
				return parsedTTFTSample{}, false
			}
			if len(p.seenMsgs) > 1024 {
				clear(p.seenMsgs)
			}
			p.seenMsgs[msgID] = true
		}
		deltaMS := int(ts.UnixMilli() - p.lastUserMS)
		p.lastUserMS = 0
		if deltaMS <= 0 || deltaMS > proto.TTFTMaxMS {
			return parsedTTFTSample{}, false
		}
		key := fmt.Sprintf("claude:%s:%s", sessionID, msgID)
		if msgID == "" {
			key = fmt.Sprintf("claude:%s:%d", sessionID, ts.UnixMilli())
		}
		return parsedTTFTSample{
			model:     model,
			ttftMS:    deltaMS,
			ts:        ts,
			sampleKey: key,
		}, true
	}
	return parsedTTFTSample{}, false
}
