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
	ttftPendingMax       = 1024
	ttftDiskRecentWindow = 2 * time.Minute // avoid misattributing stale historical rollouts to today's active proxy
	ttftEgressHeartbeat  = 5 * time.Minute
	ttftMaxSeenKeys      = 4096
	ttftDiskMaxRead      = 16 << 20
)

type ttftSeenEntry struct {
	rank   int
	hasTPS bool
}

type ttftCollector struct {
	mu             sync.Mutex
	pending        []proto.TTFTSample
	seen           map[string]ttftSeenEntry // sample_key -> best precision rank & TPS status sent/queued
	lastEgressSent string
	lastEgressAt   time.Time
	files          map[string]*ttftDiskFile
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
	n.recordTTFTWithTPS(agent, model, precision, ttftMS, ttfbMS, 0, 0, ts, sampleKey, endpoint)
}

// recordTTFTWithTPS queues one passive TTFT sample with optional streaming TPS metrics.
// Invalid or sub-threshold TPS inputs are silently omitted while still recording valid TTFT.
func (n *Node) recordTTFTWithTPS(agent, model, precision string, ttftMS, ttfbMS, outputTokens, genDurationMS int, ts time.Time, sampleKey, endpoint string) {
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
	if tps, ok := proto.ComputeTPS(outputTokens, genDurationMS); ok {
		sample.OutputTokens = outputTokens
		sample.GenDurationMS = genDurationMS
		sample.TPS = tps
	}
	n.ttftMetrics.enqueue(sample)
}

func (c *ttftCollector) enqueue(s proto.TTFTSample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]ttftSeenEntry{}
	}
	rank := proto.TTFTPrecisionRank(s.Precision)
	hasTPS := s.TPS > 0
	if prev, ok := c.seen[s.SampleKey]; ok {
		if prev.rank < rank {
			return
		}
		if prev.rank == rank && (prev.hasTPS || !hasTPS) {
			return
		}
	}
	if len(c.seen) >= ttftMaxSeenKeys {
		clear(c.seen)
	}
	prev := c.seen[s.SampleKey]
	c.seen[s.SampleKey] = ttftSeenEntry{
		rank:   rank,
		hasTPS: hasTPS || (prev.rank == rank && prev.hasTPS),
	}
	// If the earlier observation is still queued locally, merge/upgrade it in-place to save wire traffic.
	for i := range c.pending {
		if c.pending[i].SampleKey != s.SampleKey {
			continue
		}
		existingRank := proto.TTFTPrecisionRank(c.pending[i].Precision)
		if existingRank == rank && hasTPS && c.pending[i].TPS <= 0 {
			c.pending[i].OutputTokens = s.OutputTokens
			c.pending[i].GenDurationMS = s.GenDurationMS
			c.pending[i].TPS = s.TPS
			if c.pending[i].TTFBMS == 0 && s.TTFBMS > 0 {
				c.pending[i].TTFBMS = s.TTFBMS
			}
			return
		}
		if existingRank > rank {
			if !hasTPS && c.pending[i].TPS > 0 {
				s.OutputTokens = c.pending[i].OutputTokens
				s.GenDurationMS = c.pending[i].GenDurationMS
				s.TPS = c.pending[i].TPS
			}
			c.pending[i] = s
			return
		}
		return
	}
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
	SessionID     string  `json:"session_id"`
	TS            int64   `json:"ts"`
	Agent         string  `json:"agent"`
	Model         string  `json:"model"`
	TTFTMS        int     `json:"ttft_ms"`
	TTFBMS        int     `json:"ttfb_ms"`
	OutputTokens  int     `json:"output_tokens"`
	GenDurationMS int     `json:"gen_duration_ms"`
	TPS           float64 `json:"tps"`
	Precision     string  `json:"precision"`
	SampleKey     string  `json:"sample_key"`
	Endpoint      string  `json:"endpoint"`
}

// runtimeTTFTReport ingests L1 TTFT/TPS events sent by companion runtimes (e.g., AGY runtime.js) over runtime.sock.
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
	n.recordTTFTWithTPS(agent, p.Model, prec, p.TTFTMS, p.TTFBMS, p.OutputTokens, p.GenDurationMS, ts, p.SampleKey, p.Endpoint)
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

	samples := n.ttftMetrics.drain()
	egressKey := fmt.Sprintf("%s|%s|%s|%s|%s|%s", egress.Client, egress.RoutingMode, egress.ProxyNode, egress.EgressIP, egress.Region, egress.Routing)
	if egress.Direct != nil {
		egressKey += "|" + egress.Direct.EgressIP + "|" + egress.Direct.Region
	}

	n.ttftMetrics.mu.Lock()
	sendEgress := egressKey != n.ttftMetrics.lastEgressSent || now.Sub(n.ttftMetrics.lastEgressAt) >= ttftEgressHeartbeat
	n.ttftMetrics.mu.Unlock()

	if len(samples) == 0 && !sendEgress {
		return
	}
	if n.peer == nil {
		n.ttftMetrics.requeue(samples)
		return
	}
	payload := map[string]any{"egress": egress}
	if len(samples) > 0 {
		payload["samples"] = samples
	}
	if err := n.peer.Notify("ttft", payload); err != nil {
		n.ttftMetrics.requeue(samples)
		return
	}
	n.ttftMetrics.mu.Lock()
	n.ttftMetrics.lastEgressSent = egressKey
	n.ttftMetrics.lastEgressAt = now
	n.ttftMetrics.mu.Unlock()
}

// scanDiskTTFT incrementally tails recently-modified Codex rollout (L2) and Claude transcript (L3) files.
func (n *Node) scanDiskTTFT(now time.Time) {
	cutoff := now.Add(-ttftDiskRecentWindow)
	files := n.usageFiles(cutoff)

	n.ttftMetrics.mu.Lock()
	if n.ttftMetrics.files == nil {
		n.ttftMetrics.files = map[string]*ttftDiskFile{}
	}
	n.ttftMetrics.mu.Unlock()

	seenPaths := map[string]bool{}
	for _, f := range files {
		agent := f.Source.Agent()
		if agent != tokenuse.Codex && agent != tokenuse.Claude {
			continue
		}
		seenPaths[f.Path] = true
		n.scanOneTTFTFile(f, agent, cutoff, now)
	}

	n.ttftMetrics.mu.Lock()
	for p := range n.ttftMetrics.files {
		if !seenPaths[p] {
			delete(n.ttftMetrics.files, p)
		}
	}
	n.ttftMetrics.mu.Unlock()
}

func (n *Node) scanOneTTFTFile(f usagePath, agent string, cutoff, now time.Time) {
	n.ttftMetrics.mu.Lock()
	df := n.ttftMetrics.files[f.Path]
	if df == nil {
		off := startOffset(f.Path, f.Stat.Size(), cutoff)
		df = &ttftDiskFile{kind: agent, session: f.Source.Session(f.Path), off: off}
		n.ttftMetrics.files[f.Path] = df
	}
	n.ttftMetrics.mu.Unlock()

	if f.Stat.Size() < df.off {
		df.off = 0
		df.codex = codexRolloutTTFTParser{}
		df.claude = claudeDiskTTFTParser{}
	}
	if f.Stat.Size() == df.off {
		return
	}
	fh, err := os.Open(f.Path)
	if err != nil {
		return
	}
	defer fh.Close()

	end := min(f.Stat.Size(), df.off+ttftDiskMaxRead)
	readBytes := eachLine(io.NewSectionReader(fh, df.off, end-df.off), func(line []byte) {
		switch df.kind {
		case tokenuse.Codex:
			if ev, ok := df.codex.Line(line, df.session); ok {
				if !ev.ts.Before(cutoff) && !ev.ts.After(now.Add(time.Minute)) {
					n.recordTTFTWithTPS(tokenuse.Codex, ev.model, proto.TTFTPrecisionFirstItem, ev.ttftMS, 0, ev.outputTokens, ev.genDurationMS, ev.ts, ev.sampleKey, "")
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
	model         string
	ttftMS        int
	outputTokens  int
	genDurationMS int
	ts            time.Time
	sampleKey     string
}

type codexRolloutPendingTPS struct {
	valid            bool
	model            string
	ttftMS           int
	ts               time.Time
	sampleKey        string
	firstStartedAtMS int64
	lastTextEndMS    int64
	hasTool          bool
}

// codexRolloutTTFTParser parses Codex rollout JSONL lines for L2 TTFT:
// trigger timestamp (user message or tool output) -> first item_completed(Reasoning | AgentMessage).started_at_ms.
// Turns where the model emits a direct tool call with no started_at_ms are explicitly skipped.
// On tool-free turns with started_at_ms, a following token_count with grown total_tokens enriches the sample with TPS.
type codexRolloutTTFTParser struct {
	model           string
	lastTriggerMS   int64
	lastTotalTokens int64
	pendingTPS      codexRolloutPendingTPS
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
				p.pendingTPS = codexRolloutPendingTPS{}
			}
		case "custom_tool_call_output", "function_call_output":
			if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
				p.lastTriggerMS = ts.UnixMilli()
			}
			p.pendingTPS = codexRolloutPendingTPS{}
		case "custom_tool_call", "function_call":
			// Pure tool-call turns without preceding Reasoning/AgentMessage have no started_at_ms:
			// clear lastTriggerMS so we never misattribute a completion time or pair with a later turn.
			p.lastTriggerMS = 0
			p.pendingTPS.hasTool = true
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
			Info *struct {
				Total struct {
					Total int64 `json:"total_tokens"`
				} `json:"total_token_usage"`
				Last struct {
					Output int64 `json:"output_tokens"`
				} `json:"last_token_usage"`
			} `json:"info"`
		}
		if json.Unmarshal(rec.Payload, &ev) != nil {
			return parsedTTFTSample{}, false
		}
		if ev.Type == "token_count" {
			if ev.Info == nil || ev.Info.Total.Total <= p.lastTotalTokens {
				return parsedTTFTSample{}, false
			}
			p.lastTotalTokens = ev.Info.Total.Total
			pend := p.pendingTPS
			p.pendingTPS = codexRolloutPendingTPS{}
			if !pend.valid || pend.hasTool || ev.Info.Last.Output <= 0 {
				return parsedTTFTSample{}, false
			}
			genMS := int(pend.lastTextEndMS - pend.firstStartedAtMS)
			if _, ok := proto.ComputeTPS(int(ev.Info.Last.Output), genMS); !ok {
				return parsedTTFTSample{}, false
			}
			return parsedTTFTSample{
				model:         pend.model,
				ttftMS:        pend.ttftMS,
				outputTokens:  int(ev.Info.Last.Output),
				genDurationMS: genMS,
				ts:            pend.ts,
				sampleKey:     pend.sampleKey,
			}, true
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
			if itemType != "usermessage" && itemType != "user_message" {
				p.pendingTPS.hasTool = true
			}
			return parsedTTFTSample{}, false
		}
		recTS, tsErr := time.Parse(time.RFC3339Nano, rec.Timestamp)
		if p.lastTriggerMS <= 0 {
			// Subsequent Reasoning/AgentMessage in the same turn: advance generation end time if no tool intervened.
			if p.pendingTPS.valid && !p.pendingTPS.hasTool && tsErr == nil && recTS.UnixMilli() > p.pendingTPS.lastTextEndMS {
				p.pendingTPS.lastTextEndMS = recTS.UnixMilli()
			}
			return parsedTTFTSample{}, false
		}
		if ev.Item.StartedAtMS <= 0 {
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
		ts := time.UnixMilli(ev.Item.StartedAtMS)
		endMS := ev.Item.StartedAtMS
		if tsErr == nil && recTS.UnixMilli() > endMS {
			endMS = recTS.UnixMilli()
		}
		p.pendingTPS = codexRolloutPendingTPS{
			valid:            true,
			model:            model,
			ttftMS:           deltaMS,
			ts:               ts,
			sampleKey:        key,
			firstStartedAtMS: ev.Item.StartedAtMS,
			lastTextEndMS:    endMS,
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
