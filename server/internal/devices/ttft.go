package devices

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// HubUsageMachineID identifies passive TTFT/TPS samples originating from Hub AI calls.
	HubUsageMachineID = "__hub__"

	ttftQueueSize    = 256
	ttftWriteTimeout = 15 * time.Second
	ttftPruneEvery   = 15 * time.Minute
	ttftMemLimit     = 20_000
	ttftEgressFresh  = 20 * time.Minute
)

type ttftStore interface {
	InsertTTFTSamples(ctx context.Context, samples []proto.TTFTSample) error
	PruneTTFTSamples(ctx context.Context, before time.Time) (int64, error)
	QueryTTFTStats(ctx context.Context, from, to time.Time) (db.TTFTStats, error)
}

type ttftHourStore interface {
	QueryTTFTHourStats(ctx context.Context, from, to time.Time, tzName, model, proxyNode string) ([]db.TTFTHourRow, error)
}

type ttftSettingReader interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
}

const defaultTTFTTimezone = "Asia/Shanghai"

// TTFTFastestProxy highlights the fastest overseas/proxy node over the queried window.
type TTFTFastestProxy struct {
	ProxyNode   string `json:"proxy_node"`
	EgressIP    string `json:"egress_ip"`
	Region      string `json:"region,omitempty"`
	P50MS       int    `json:"p50_ms"`
	VsAvgPct    int    `json:"vs_avg_pct,omitempty"`
	VsActivePct *int   `json:"vs_active_pct,omitempty"`
}

// TTFTActiveEgress reports the currently active proxy/routing snapshot of an online machine.
type TTFTActiveEgress struct {
	MachineID      string `json:"machine_id"`
	MachineName    string `json:"machine_name,omitempty"`
	Client         string `json:"client,omitempty"`
	RoutingMode    string `json:"routing_mode,omitempty"`
	ProxyNode      string `json:"proxy_node"`
	EgressIP       string `json:"egress_ip,omitempty"`
	Region         string `json:"region,omitempty"`
	Routing        string `json:"routing"`
	DirectEgressIP string `json:"direct_egress_ip,omitempty"`
	DirectRegion   string `json:"direct_region,omitempty"`
}

// TTFTModelSpread summarizes the fastest vs slowest model P50 in the window.
type TTFTModelSpread struct {
	FastestModel string  `json:"fastest_model"`
	FastestP50MS int     `json:"fastest_p50_ms"`
	SlowestModel string  `json:"slowest_model"`
	SlowestP50MS int     `json:"slowest_p50_ms"`
	Ratio        float64 `json:"ratio"`
}

// TTFTModelProxyRow is one proxy node's performance for a specific model.
type TTFTModelProxyRow struct {
	ProxyNode string  `json:"proxy_node"`
	EgressIP  string  `json:"egress_ip"`
	Region    string  `json:"region,omitempty"`
	Routing   string  `json:"routing"`
	Active    bool    `json:"active,omitempty"`
	Count     int     `json:"count"`
	P50MS     int     `json:"p50_ms"`
	P95MS     int     `json:"p95_ms"`
	LastMS    int     `json:"last_ms"`
	TPSCount  int     `json:"tps_count,omitempty"`
	TPSP50    float64 `json:"tps_p50,omitempty"`
	TPSP95    float64 `json:"tps_p95,omitempty"`
	TPSLast   float64 `json:"tps_last,omitempty"`
}

// TTFTModelSummary is one model's TTFT and TPS breakdown across proxy nodes.
type TTFTModelSummary struct {
	Model     string              `json:"model"`
	Precision string              `json:"precision"`
	Hub       bool                `json:"hub,omitempty"`
	Count     int                 `json:"count"`
	P50MS     int                 `json:"p50_ms"`
	P95MS     int                 `json:"p95_ms"`
	LastMS    int                 `json:"last_ms"`
	TPSCount  int                 `json:"tps_count,omitempty"`
	TPSP50    float64             `json:"tps_p50,omitempty"`
	TPSP95    float64             `json:"tps_p95,omitempty"`
	TPSLast   float64             `json:"tps_last,omitempty"`
	Proxies   []TTFTModelProxyRow `json:"proxies"`
}

// TTFTProxyModelRow is one model's performance on a specific proxy node.
type TTFTProxyModelRow struct {
	Model     string  `json:"model"`
	Precision string  `json:"precision"`
	Hub       bool    `json:"hub,omitempty"`
	Count     int     `json:"count"`
	P50MS     int     `json:"p50_ms"`
	P95MS     int     `json:"p95_ms"`
	LastMS    int     `json:"last_ms"`
	TPSCount  int     `json:"tps_count,omitempty"`
	TPSP50    float64 `json:"tps_p50,omitempty"`
	TPSP95    float64 `json:"tps_p95,omitempty"`
	TPSLast   float64 `json:"tps_last,omitempty"`
}

// TTFTProxySummary is one proxy node / egress IP's TTFT and TPS breakdown across models.
type TTFTProxySummary struct {
	ProxyNode string              `json:"proxy_node"`
	EgressIP  string              `json:"egress_ip"`
	Region    string              `json:"region,omitempty"`
	Routing   string              `json:"routing"`
	Active    bool                `json:"active,omitempty"`
	Count     int                 `json:"count"`
	P50MS     int                 `json:"p50_ms"`
	P95MS     int                 `json:"p95_ms"`
	LastMS    int                 `json:"last_ms"`
	TPSCount  int                 `json:"tps_count,omitempty"`
	TPSP50    float64             `json:"tps_p50,omitempty"`
	TPSP95    float64             `json:"tps_p95,omitempty"`
	TPSLast   float64             `json:"tps_last,omitempty"`
	Models    []TTFTProxyModelRow `json:"models"`
}

// TTFTHourSummary is one local hour bucket (0..23) of aggregated TTFT and TPS percentiles.
type TTFTHourSummary struct {
	Hour     int     `json:"hour"`
	Count    int     `json:"count"`
	P50MS    int     `json:"p50_ms"`
	P95MS    int     `json:"p95_ms"`
	LastMS   int     `json:"last_ms"`
	TPSCount int     `json:"tps_count,omitempty"`
	TPSP50   float64 `json:"tps_p50,omitempty"`
	TPSP95   float64 `json:"tps_p95,omitempty"`
	TPSLast  float64 `json:"tps_last,omitempty"`
}

// TTFTSummary is the response payload of GET /api/v1/metrics/ttft?range=today|7d|30d[&model=...&proxy=...].
type TTFTSummary struct {
	Range           string             `json:"range"`
	Zone            string             `json:"zone"`
	SampleCount     int                `json:"sample_count"`
	TPSSampleCount  int                `json:"tps_sample_count,omitempty"`
	PrecisionCounts map[string]int     `json:"precision_counts,omitempty"`
	FastestProxy    *TTFTFastestProxy  `json:"fastest_proxy,omitempty"`
	ActiveEgress    *TTFTActiveEgress  `json:"active_egress,omitempty"`
	ModelSpread     *TTFTModelSpread   `json:"model_spread,omitempty"`
	ByModel         []TTFTModelSummary `json:"by_model"`
	ByProxy         []TTFTProxySummary `json:"by_proxy"`
	ByHour          []TTFTHourSummary  `json:"by_hour"`
}

type ttftEgressEntry struct {
	snap proto.EgressSnapshot
	at   time.Time
}

type ttftBook struct {
	mu      sync.Mutex
	egress  map[string]ttftEgressEntry
	samples map[string]proto.TTFTSample // fallback when no Postgres store is attached
}

func (b *ttftBook) setEgress(machine string, snap proto.EgressSnapshot, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.egress == nil {
		b.egress = map[string]ttftEgressEntry{}
	}
	snap.MachineID = machine
	b.egress[machine] = ttftEgressEntry{snap: snap, at: now}
}

func (b *ttftBook) forget(machine string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.egress, machine)
}

func (b *ttftBook) addSamples(samples []proto.TTFTSample, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.samples == nil {
		b.samples = map[string]proto.TTFTSample{}
	}
	cutoff := now.AddDate(0, 0, -db.TTFTKeepDays).UnixMilli()
	for _, s := range samples {
		if s.TS < cutoff {
			continue
		}
		k := s.MachineID + "\x00" + s.SampleKey
		if prev, ok := b.samples[k]; ok {
			prevRank := proto.TTFTPrecisionRank(prev.Precision)
			newRank := proto.TTFTPrecisionRank(s.Precision)
			if prevRank < newRank {
				continue
			}
			if prevRank == newRank {
				if prev.TPS > 0 || s.TPS <= 0 {
					continue
				}
				// Same-precision TPS enrichment preserves the initial TTFT/ts/egress observation.
				prev.OutputTokens = s.OutputTokens
				prev.GenDurationMS = s.GenDurationMS
				prev.TPS = s.TPS
				if prev.TTFBMS == 0 && s.TTFBMS > 0 {
					prev.TTFBMS = s.TTFBMS
				}
				b.samples[k] = prev
				continue
			}
			// Higher-precision upgrade preserves any previously captured TPS if the upgrade lacks it.
			if s.TPS <= 0 && prev.TPS > 0 {
				s.OutputTokens = prev.OutputTokens
				s.GenDurationMS = prev.GenDurationMS
				s.TPS = prev.TPS
			}
		}
		b.samples[k] = s
	}
	if len(b.samples) > ttftMemLimit {
		for k, s := range b.samples {
			if s.TS < cutoff {
				delete(b.samples, k)
			}
		}
		if len(b.samples) > ttftMemLimit {
			type kv struct {
				k  string
				ts int64
			}
			all := make([]kv, 0, len(b.samples))
			for k, s := range b.samples {
				all = append(all, kv{k: k, ts: s.TS})
			}
			sort.Slice(all, func(i, j int) bool { return all[i].ts < all[j].ts })
			for _, item := range all[:len(all)-ttftMemLimit] {
				delete(b.samples, item.k)
			}
		}
	}
}

func (b *ttftBook) activeEgressList(machines []*Machine, now time.Time) []TTFTActiveEgress {
	onlineNames := map[string]string{}
	for _, m := range machines {
		if m.snapshot().Online {
			onlineNames[m.cfg.ID] = m.cfg.Name
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	type item struct {
		out TTFTActiveEgress
		at  time.Time
	}
	var list []item
	for id, entry := range b.egress {
		name, ok := onlineNames[id]
		if !ok && len(onlineNames) > 0 {
			continue
		}
		if now.Sub(entry.at) > ttftEgressFresh {
			continue
		}
		if entry.snap.ProxyNode == "" && entry.snap.EgressIP == "" {
			continue
		}
		out := TTFTActiveEgress{
			MachineID:   id,
			MachineName: cmp.Or(name, entry.snap.MachineName, id),
			Client:      entry.snap.Client,
			RoutingMode: entry.snap.RoutingMode,
			ProxyNode:   entry.snap.ProxyNode,
			EgressIP:    entry.snap.EgressIP,
			Region:      entry.snap.Region,
			Routing:     cmp.Or(entry.snap.Routing, proto.TTFTRoutingProxy),
		}
		if entry.snap.Direct != nil {
			out.DirectEgressIP = entry.snap.Direct.EgressIP
			out.DirectRegion = entry.snap.Direct.Region
		}
		list = append(list, item{out: out, at: entry.at})
	}
	slices.SortFunc(list, func(a, b item) int {
		return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.out.MachineID, b.out.MachineID))
	})
	res := make([]TTFTActiveEgress, len(list))
	for i, it := range list {
		res[i] = it.out
	}
	return res
}

func (b *ttftBook) queryStats(from, to time.Time) db.TTFTStats {
	b.mu.Lock()
	raw := make([]proto.TTFTSample, 0, len(b.samples))
	fromMS, toMS := from.UnixMilli(), to.UnixMilli()
	for _, s := range b.samples {
		if s.TS >= fromMS && s.TS < toMS {
			raw = append(raw, s)
		}
	}
	b.mu.Unlock()
	return computeTTFTStats(raw)
}

func (b *ttftBook) queryHourStats(from, to time.Time, loc *time.Location, model, proxyNode string) []db.TTFTHourRow {
	b.mu.Lock()
	raw := make([]proto.TTFTSample, 0, len(b.samples))
	fromMS, toMS := from.UnixMilli(), to.UnixMilli()
	model = strings.TrimSpace(model)
	proxyNode = strings.TrimSpace(proxyNode)
	for _, s := range b.samples {
		if s.TS < fromMS || s.TS >= toMS {
			continue
		}
		if model != "" && s.Model != model {
			continue
		}
		if proxyNode != "" && s.ProxyNode != proxyNode {
			continue
		}
		raw = append(raw, s)
	}
	b.mu.Unlock()
	return computeTTFTHourStats(raw, loc)
}

func computeTTFTHourStats(samples []proto.TTFTSample, loc *time.Location) []db.TTFTHourRow {
	if len(samples) == 0 {
		return nil
	}
	type hgroup struct {
		values    []int
		tpsValues []float64
		lastTS    int64
		lastMS    int
		lastTPSTS int64
		lastTPS   float64
	}
	var buckets [24]*hgroup
	for _, s := range samples {
		h := time.UnixMilli(s.TS).In(loc).Hour()
		if h < 0 || h > 23 {
			continue
		}
		g := buckets[h]
		if g == nil {
			g = &hgroup{}
			buckets[h] = g
		}
		g.values = append(g.values, s.TTFTMS)
		if s.TS >= g.lastTS {
			g.lastTS = s.TS
			g.lastMS = s.TTFTMS
		}
		if s.TPS > 0 {
			g.tpsValues = append(g.tpsValues, s.TPS)
			if s.TS >= g.lastTPSTS {
				g.lastTPSTS = s.TS
				g.lastTPS = s.TPS
			}
		}
	}
	var out []db.TTFTHourRow
	for h := 0; h < 24; h++ {
		g := buckets[h]
		if g == nil {
			continue
		}
		p50, p95 := percentilesCont(g.values)
		tpsP50, tpsP95 := percentilesContFloat(g.tpsValues)
		out = append(out, db.TTFTHourRow{
			Hour:     h,
			Count:    len(g.values),
			P50MS:    p50,
			P95MS:    p95,
			LastMS:   g.lastMS,
			TPSCount: len(g.tpsValues),
			TPSP50:   tpsP50,
			TPSP95:   tpsP95,
			TPSLast:  g.lastTPS,
		})
	}
	return out
}

// computeTTFTStats aggregates raw samples with linear-interpolated PERCENTILE_CONT(0.5 / 0.95).
func computeTTFTStats(samples []proto.TTFTSample) db.TTFTStats {
	out := db.TTFTStats{PrecisionCounts: map[string]int{}}
	if len(samples) == 0 {
		return out
	}
	type proxyKey struct{ node, ip, routing string }
	type pairKey struct{ model, node, ip, routing string }
	type group struct {
		values    []int
		tpsValues []float64
		bestPrec  string
		lastTS    int64
		lastMS    int
		lastTPSTS int64
		lastTPS   float64
		region    string
		regionTS  int64
		hub       bool
	}
	addTo := func(g *group, s proto.TTFTSample) {
		g.values = append(g.values, s.TTFTMS)
		if s.TPS > 0 {
			g.tpsValues = append(g.tpsValues, s.TPS)
			if s.TS >= g.lastTPSTS {
				g.lastTPSTS = s.TS
				g.lastTPS = s.TPS
			}
		}
		if g.bestPrec == "" || proto.TTFTPrecisionRank(s.Precision) < proto.TTFTPrecisionRank(g.bestPrec) {
			g.bestPrec = s.Precision
		}
		if s.TS >= g.lastTS {
			g.lastTS = s.TS
			g.lastMS = s.TTFTMS
		}
		if s.Region != "" && s.TS >= g.regionTS {
			g.region = s.Region
			g.regionTS = s.TS
		}
		if s.MachineID == HubUsageMachineID || s.Agent == "hub_ai" {
			g.hub = true
		}
	}

	byModel := map[string]*group{}
	byProxy := map[proxyKey]*group{}
	byPair := map[pairKey]*group{}

	for _, s := range samples {
		out.SampleCount++
		if s.TPS > 0 {
			out.TPSSampleCount++
		}
		out.PrecisionCounts[s.Precision]++

		mg := byModel[s.Model]
		if mg == nil {
			mg = &group{}
			byModel[s.Model] = mg
		}
		addTo(mg, s)

		pk := proxyKey{s.ProxyNode, s.EgressIP, s.Routing}
		pg := byProxy[pk]
		if pg == nil {
			pg = &group{}
			byProxy[pk] = pg
		}
		addTo(pg, s)

		pairK := pairKey{s.Model, s.ProxyNode, s.EgressIP, s.Routing}
		pairG := byPair[pairK]
		if pairG == nil {
			pairG = &group{}
			byPair[pairK] = pairG
		}
		addTo(pairG, s)
	}

	for model, g := range byModel {
		p50, p95 := percentilesCont(g.values)
		tpsP50, tpsP95 := percentilesContFloat(g.tpsValues)
		out.Models = append(out.Models, db.TTFTModelRow{
			Model:     model,
			Precision: g.bestPrec,
			Count:     len(g.values),
			P50MS:     p50,
			P95MS:     p95,
			LastMS:    g.lastMS,
			TPSCount:  len(g.tpsValues),
			TPSP50:    tpsP50,
			TPSP95:    tpsP95,
			TPSLast:   g.lastTPS,
			Hub:       g.hub,
		})
	}
	for pk, g := range byProxy {
		p50, p95 := percentilesCont(g.values)
		tpsP50, tpsP95 := percentilesContFloat(g.tpsValues)
		out.Proxies = append(out.Proxies, db.TTFTProxyRow{
			ProxyNode: pk.node,
			EgressIP:  pk.ip,
			Region:    g.region,
			Routing:   pk.routing,
			Count:     len(g.values),
			P50MS:     p50,
			P95MS:     p95,
			LastMS:    g.lastMS,
			TPSCount:  len(g.tpsValues),
			TPSP50:    tpsP50,
			TPSP95:    tpsP95,
			TPSLast:   g.lastTPS,
		})
	}
	for pk, g := range byPair {
		p50, p95 := percentilesCont(g.values)
		tpsP50, tpsP95 := percentilesContFloat(g.tpsValues)
		out.Pairs = append(out.Pairs, db.TTFTPairRow{
			Model:     pk.model,
			Precision: g.bestPrec,
			ProxyNode: pk.node,
			EgressIP:  pk.ip,
			Region:    g.region,
			Routing:   pk.routing,
			Count:     len(g.values),
			P50MS:     p50,
			P95MS:     p95,
			LastMS:    g.lastMS,
			TPSCount:  len(g.tpsValues),
			TPSP50:    tpsP50,
			TPSP95:    tpsP95,
			TPSLast:   g.lastTPS,
			Hub:       g.hub,
		})
	}
	return out
}

func percentilesContFloat(values []float64) (p50, p95 float64) {
	if len(values) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	calc := func(q float64) float64 {
		if len(sorted) == 1 {
			return sorted[0]
		}
		pos := q * float64(len(sorted)-1)
		lo := int(math.Floor(pos))
		hi := int(math.Ceil(pos))
		if lo == hi {
			return sorted[lo]
		}
		frac := pos - float64(lo)
		return sorted[lo]*(1-frac) + sorted[hi]*frac
	}
	return calc(0.50), calc(0.95)
}

func round1(v float64) float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10) / 10
}

func percentilesCont(values []int) (p50, p95 int) {
	if len(values) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	calc := func(q float64) int {
		if len(sorted) == 1 {
			return sorted[0]
		}
		pos := q * float64(len(sorted)-1)
		lo := int(math.Floor(pos))
		hi := int(math.Ceil(pos))
		if lo == hi {
			return sorted[lo]
		}
		frac := pos - float64(lo)
		return int(math.Round(float64(sorted[lo])*(1-frac) + float64(sorted[hi])*frac))
	}
	return calc(0.50), calc(0.95)
}

func (d *Devices) ttftStore() ttftStore {
	if s, ok := d.opts.Store.(ttftStore); ok {
		return s
	}
	return nil
}

// onTTFT takes a node's "ttft" notification carrying passive TTFT samples and/or its active egress snapshot.
func (d *Devices) onTTFT(machine string, params json.RawMessage, now time.Time) {
	var p struct {
		Samples []proto.TTFTSample    `json:"samples"`
		Egress  *proto.EgressSnapshot `json:"egress"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	if p.Egress != nil {
		d.ttft.setEgress(machine, *p.Egress, now)
	}
	if len(p.Samples) == 0 {
		return
	}
	clean := make([]proto.TTFTSample, 0, len(p.Samples))
	for _, s := range p.Samples {
		if s.MachineID == "" || s.MachineID != HubUsageMachineID {
			s.MachineID = machine
		}
		if c, ok := db.SanitizeTTFTSample(s); ok {
			clean = append(clean, c)
		}
	}
	if len(clean) == 0 {
		return
	}
	if d.ttftStore() == nil {
		d.ttft.addSamples(clean, now)
		return
	}
	select {
	case d.ttftWrites <- clean:
	default:
		d.logf("[%s] ttft: %d samples dropped, write queue is full", machine, len(clean))
	}
}

// ttftLoop persists queued TTFT sample batches to Postgres and prunes rows older than 35 days.
func (d *Devices) ttftLoop(ctx context.Context) {
	st := d.ttftStore()
	if st == nil {
		return
	}
	prune := time.NewTicker(ttftPruneEvery)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case batch := <-d.ttftWrites:
			// Coalesce any immediately queued batches up to 512 samples.
			for len(batch) < 512 {
				select {
				case more := <-d.ttftWrites:
					batch = append(batch, more...)
				default:
					goto write
				}
			}
		write:
			wctx, cancel := context.WithTimeout(ctx, ttftWriteTimeout)
			if err := st.InsertTTFTSamples(wctx, batch); err != nil && ctx.Err() == nil {
				d.logf("ttft insert (%d): %v", len(batch), err)
			}
			cancel()
		case <-prune.C:
			pctx, cancel := context.WithTimeout(ctx, ttftWriteTimeout)
			if _, err := st.PruneTTFTSamples(pctx, time.Now().AddDate(0, 0, -db.TTFTKeepDays)); err != nil && ctx.Err() == nil {
				d.logf("ttft prune: %v", err)
			}
			cancel()
		}
	}
}

func matchesActiveEgress(active []TTFTActiveEgress, proxyNode, egressIP, routing string) bool {
	for _, a := range active {
		if routing == proto.TTFTRoutingProxy && a.Routing == proto.TTFTRoutingProxy {
			if a.ProxyNode != "" && proxyNode != "" && a.ProxyNode == proxyNode {
				if a.EgressIP == "" || egressIP == "" || a.EgressIP == egressIP {
					return true
				}
			}
			if a.ProxyNode == "" && a.EgressIP != "" && a.EgressIP == egressIP {
				return true
			}
		}
		if routing == proto.TTFTRoutingDirect && strings.EqualFold(a.RoutingMode, "direct") {
			if a.EgressIP != "" && a.EgressIP == egressIP {
				return true
			}
		}
	}
	return false
}

func (d *Devices) ttftLocation(ctx context.Context) (*time.Location, string) {
	if sr, ok := d.opts.Store.(ttftSettingReader); ok && sr != nil {
		var cfg struct {
			Timezone string `json:"timezone"`
		}
		if found, err := sr.Setting(ctx, "assistant", &cfg); err == nil && found {
			if tz := strings.TrimSpace(cfg.Timezone); tz != "" {
				if loc, err := time.LoadLocation(tz); err == nil {
					return loc, tz
				}
			}
		}
	}
	if d.opts.Location != nil {
		if loc := d.opts.Location(); loc != nil {
			name := strings.TrimSpace(loc.String())
			if name != "" && name != "Local" {
				return loc, name
			}
		}
	}
	if loc, err := time.LoadLocation(defaultTTFTTimezone); err == nil {
		return loc, defaultTTFTTimezone
	}
	return time.FixedZone(defaultTTFTTimezone, 8*3600), defaultTTFTTimezone
}

func fullHourBuckets(rows []db.TTFTHourRow) []TTFTHourSummary {
	out := make([]TTFTHourSummary, 24)
	for h := 0; h < 24; h++ {
		out[h].Hour = h
	}
	for _, r := range rows {
		if r.Hour < 0 || r.Hour > 23 {
			continue
		}
		out[r.Hour] = TTFTHourSummary{
			Hour:     r.Hour,
			Count:    r.Count,
			P50MS:    r.P50MS,
			P95MS:    r.P95MS,
			LastMS:   r.LastMS,
			TPSCount: r.TPSCount,
			TPSP50:   round1(r.TPSP50),
			TPSP95:   round1(r.TPSP95),
			TPSLast:  round1(r.TPSLast),
		}
	}
	return out
}

// ttftSummary builds the GET /api/v1/metrics/ttft?range=today|7d|30d payload.
func (d *Devices) ttftSummary(ctx context.Context, rangeName string, now time.Time) (TTFTSummary, error) {
	return d.ttftSummaryFiltered(ctx, rangeName, "", "", now)
}

func ttftRangeSpec(name string) (canonical string, days int, ok bool) {
	switch name {
	case "", "today":
		return "today", 1, true
	case "7d":
		return "7d", 7, true
	case "30d":
		return "30d", 30, true
	default:
		return "", 0, false
	}
}

// ttftSummaryFiltered builds the TTFT/TPS summary with optional model/proxy filters applied to by_hour.
func (d *Devices) ttftSummaryFiltered(ctx context.Context, rangeName, hourModel, hourProxy string, now time.Time) (TTFTSummary, error) {
	canonical, days, ok := ttftRangeSpec(rangeName)
	if !ok {
		return TTFTSummary{}, errors.New("range is today, 7d or 30d")
	}
	loc, zoneName := d.ttftLocation(ctx)
	bounds := usageDayBounds(now, loc, days)
	from, to := bounds[0], bounds[len(bounds)-1]

	var stats db.TTFTStats
	var hourRows []db.TTFTHourRow
	if st := d.ttftStore(); st != nil {
		var err error
		stats, err = st.QueryTTFTStats(ctx, from, to)
		if err != nil {
			return TTFTSummary{}, err
		}
		if hst, ok := d.opts.Store.(ttftHourStore); ok && hst != nil && stats.SampleCount > 0 {
			hourRows, err = hst.QueryTTFTHourStats(ctx, from, to, zoneName, hourModel, hourProxy)
			if err != nil {
				return TTFTSummary{}, err
			}
		}
	} else {
		stats = d.ttft.queryStats(from, to)
		if stats.SampleCount > 0 {
			hourRows = d.ttft.queryHourStats(from, to, loc, hourModel, hourProxy)
		}
	}

	activeList := d.ttft.activeEgressList(d.machinesNow(), now)
	var activePrimary *TTFTActiveEgress
	if len(activeList) > 0 {
		cp := activeList[0]
		activePrimary = &cp
	}

	out := TTFTSummary{
		Range:           canonical,
		Zone:            zoneName,
		SampleCount:     stats.SampleCount,
		TPSSampleCount:  stats.TPSSampleCount,
		PrecisionCounts: stats.PrecisionCounts,
		ActiveEgress:    activePrimary,
		ByModel:         []TTFTModelSummary{},
		ByProxy:         []TTFTProxySummary{},
		ByHour:          fullHourBuckets(hourRows),
	}
	if len(out.PrecisionCounts) == 0 {
		out.PrecisionCounts = nil
	}

	type proxyKey struct{ node, ip, routing string }
	pairsByModel := map[string][]TTFTModelProxyRow{}
	pairsByProxy := map[proxyKey][]TTFTProxyModelRow{}

	for _, p := range stats.Pairs {
		active := matchesActiveEgress(activeList, p.ProxyNode, p.EgressIP, p.Routing)
		pairsByModel[p.Model] = append(pairsByModel[p.Model], TTFTModelProxyRow{
			ProxyNode: p.ProxyNode,
			EgressIP:  p.EgressIP,
			Region:    p.Region,
			Routing:   p.Routing,
			Active:    active,
			Count:     p.Count,
			P50MS:     p.P50MS,
			P95MS:     p.P95MS,
			LastMS:    p.LastMS,
			TPSCount:  p.TPSCount,
			TPSP50:    round1(p.TPSP50),
			TPSP95:    round1(p.TPSP95),
			TPSLast:   round1(p.TPSLast),
		})
		pk := proxyKey{p.ProxyNode, p.EgressIP, p.Routing}
		pairsByProxy[pk] = append(pairsByProxy[pk], TTFTProxyModelRow{
			Model:     p.Model,
			Precision: p.Precision,
			Hub:       p.Hub,
			Count:     p.Count,
			P50MS:     p.P50MS,
			P95MS:     p.P95MS,
			LastMS:    p.LastMS,
			TPSCount:  p.TPSCount,
			TPSP50:    round1(p.TPSP50),
			TPSP95:    round1(p.TPSP95),
			TPSLast:   round1(p.TPSLast),
		})
	}

	for _, m := range stats.Models {
		proxies := pairsByModel[m.Model]
		slices.SortFunc(proxies, func(a, b TTFTModelProxyRow) int {
			return cmp.Or(cmp.Compare(a.P50MS, b.P50MS), cmp.Compare(b.Count, a.Count), cmp.Compare(a.ProxyNode, b.ProxyNode), cmp.Compare(a.EgressIP, b.EgressIP))
		})
		if proxies == nil {
			proxies = []TTFTModelProxyRow{}
		}
		out.ByModel = append(out.ByModel, TTFTModelSummary{
			Model:     m.Model,
			Precision: m.Precision,
			Hub:       m.Hub,
			Count:     m.Count,
			P50MS:     m.P50MS,
			P95MS:     m.P95MS,
			LastMS:    m.LastMS,
			TPSCount:  m.TPSCount,
			TPSP50:    round1(m.TPSP50),
			TPSP95:    round1(m.TPSP95),
			TPSLast:   round1(m.TPSLast),
			Proxies:   proxies,
		})
	}
	slices.SortFunc(out.ByModel, func(a, b TTFTModelSummary) int {
		return cmp.Or(cmp.Compare(a.P50MS, b.P50MS), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Model, b.Model))
	})

	for _, p := range stats.Proxies {
		pk := proxyKey{p.ProxyNode, p.EgressIP, p.Routing}
		models := pairsByProxy[pk]
		slices.SortFunc(models, func(a, b TTFTProxyModelRow) int {
			return cmp.Or(cmp.Compare(a.P50MS, b.P50MS), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Model, b.Model))
		})
		if models == nil {
			models = []TTFTProxyModelRow{}
		}
		out.ByProxy = append(out.ByProxy, TTFTProxySummary{
			ProxyNode: p.ProxyNode,
			EgressIP:  p.EgressIP,
			Region:    p.Region,
			Routing:   p.Routing,
			Active:    matchesActiveEgress(activeList, p.ProxyNode, p.EgressIP, p.Routing),
			Count:     p.Count,
			P50MS:     p.P50MS,
			P95MS:     p.P95MS,
			LastMS:    p.LastMS,
			TPSCount:  p.TPSCount,
			TPSP50:    round1(p.TPSP50),
			TPSP95:    round1(p.TPSP95),
			TPSLast:   round1(p.TPSLast),
			Models:    models,
		})
	}
	slices.SortFunc(out.ByProxy, func(a, b TTFTProxySummary) int {
		return cmp.Or(cmp.Compare(a.P50MS, b.P50MS), cmp.Compare(b.Count, a.Count), cmp.Compare(a.ProxyNode, b.ProxyNode), cmp.Compare(a.EgressIP, b.EgressIP))
	})

	// Fastest overseas proxy (routing == "proxy").
	var overseas []TTFTProxySummary
	var activeOverseas *TTFTProxySummary
	for i := range out.ByProxy {
		if out.ByProxy[i].Routing == proto.TTFTRoutingProxy {
			overseas = append(overseas, out.ByProxy[i])
			if out.ByProxy[i].Active && activeOverseas == nil {
				activeOverseas = &out.ByProxy[i]
			}
		}
	}
	if len(overseas) > 0 {
		best := overseas[0]
		fp := &TTFTFastestProxy{
			ProxyNode: best.ProxyNode,
			EgressIP:  best.EgressIP,
			Region:    best.Region,
			P50MS:     best.P50MS,
		}
		if len(overseas) > 1 {
			var sum float64
			for _, o := range overseas {
				sum += float64(o.P50MS)
			}
			avg := sum / float64(len(overseas))
			if avg > 0 {
				fp.VsAvgPct = int(math.Round((float64(best.P50MS) - avg) / avg * 100))
			}
		}
		if activeOverseas != nil && activeOverseas.P50MS > 0 &&
			(activeOverseas.ProxyNode != best.ProxyNode || activeOverseas.EgressIP != best.EgressIP) {
			pct := int(math.Round((float64(best.P50MS) - float64(activeOverseas.P50MS)) / float64(activeOverseas.P50MS) * 100))
			fp.VsActivePct = &pct
		}
		out.FastestProxy = fp
	}

	// Model P50 spread (fastest vs slowest model).
	if len(out.ByModel) > 0 {
		fast := out.ByModel[0]
		slow := out.ByModel[len(out.ByModel)-1]
		ratio := 1.0
		if fast.P50MS > 0 {
			ratio = math.Round(float64(slow.P50MS)/float64(fast.P50MS)*10) / 10
		}
		out.ModelSpread = &TTFTModelSpread{
			FastestModel: fast.Model,
			FastestP50MS: fast.P50MS,
			SlowestModel: slow.Model,
			SlowestP50MS: slow.P50MS,
			Ratio:        ratio,
		}
	}

	return out, nil
}

// handleMetricsTTFT serves GET /api/v1/metrics/ttft?range=today|7d|30d[&model=...&proxy=...].
func (d *Devices) handleMetricsTTFT(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rangeName := q.Get("range")
	if _, _, ok := ttftRangeSpec(rangeName); !ok {
		writeErr(w, http.StatusBadRequest, errors.New("range is today, 7d or 30d"))
		return
	}
	out, err := d.ttftSummaryFiltered(r.Context(), rangeName, q.Get("model"), q.Get("proxy"), time.Now())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, map[string]any{"ttft": out})
}
