package db

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
)

// TTFTKeepDays is how long passive TTFT samples are retained (covers the 30d window with margin).
const TTFTKeepDays = 35

// TTFTModelRow is one model's aggregated TTFT percentiles over a query window.
type TTFTModelRow struct {
	Model     string
	Precision string
	Count     int
	P50MS     int
	P95MS     int
	LastMS    int
	Hub       bool
}

// TTFTProxyRow is one proxy node / egress IP's aggregated TTFT percentiles over a query window.
type TTFTProxyRow struct {
	ProxyNode string
	EgressIP  string
	Region    string
	Routing   string
	Count     int
	P50MS     int
	P95MS     int
	LastMS    int
}

// TTFTPairRow is one (model, proxy_node, egress_ip, routing) cell's aggregated TTFT percentiles.
type TTFTPairRow struct {
	Model     string
	Precision string
	ProxyNode string
	EgressIP  string
	Region    string
	Routing   string
	Count     int
	P50MS     int
	P95MS     int
	LastMS    int
	Hub       bool
}

// TTFTStats is the full Postgres-aggregated TTFT snapshot for a time range.
type TTFTStats struct {
	SampleCount     int
	PrecisionCounts map[string]int
	Models          []TTFTModelRow
	Proxies         []TTFTProxyRow
	Pairs           []TTFTPairRow
}

// SanitizeTTFTSample validates and normalizes a sample before storage.
func SanitizeTTFTSample(s proto.TTFTSample) (proto.TTFTSample, bool) {
	if s.TTFTMS <= 0 || s.TTFTMS > proto.TTFTMaxMS {
		return proto.TTFTSample{}, false
	}
	s.MachineID = strings.TrimSpace(s.MachineID)
	s.Agent = strings.TrimSpace(s.Agent)
	s.Model = strings.TrimSpace(s.Model)
	s.SampleKey = strings.TrimSpace(s.SampleKey)
	s.EgressIP = strings.TrimSpace(s.EgressIP)
	s.ProxyNode = strings.TrimSpace(s.ProxyNode)
	s.Region = strings.TrimSpace(s.Region)
	s.Routing = strings.ToLower(strings.TrimSpace(s.Routing))
	if s.MachineID == "" || s.Agent == "" || s.Model == "" || s.SampleKey == "" || s.TS <= 0 {
		return proto.TTFTSample{}, false
	}
	if !proto.ValidTTFTPrecision(s.Precision) {
		return proto.TTFTSample{}, false
	}
	if s.TTFBMS < 0 || s.TTFBMS > proto.TTFTMaxMS {
		s.TTFBMS = 0
	}
	if s.Routing != proto.TTFTRoutingDirect {
		s.Routing = proto.TTFTRoutingProxy
	}
	if s.ProxyNode == "" {
		if s.Routing == proto.TTFTRoutingDirect {
			s.ProxyNode = "直连 (DIRECT)"
		} else {
			s.ProxyNode = "未知代理"
		}
	}
	if len(s.Model) > 256 {
		s.Model = s.Model[:256]
	}
	if len(s.ProxyNode) > 256 {
		s.ProxyNode = s.ProxyNode[:256]
	}
	if len(s.Region) > 128 {
		s.Region = s.Region[:128]
	}
	if len(s.SampleKey) > 512 {
		s.SampleKey = s.SampleKey[:512]
	}
	return s, true
}

const insertTTFTSampleSQL = `INSERT INTO model_ttft_samples (
	ts, machine_id, agent, model, ttft_ms, ttfb_ms, precision, egress_ip, proxy_node, region, routing, sample_key
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (machine_id, sample_key) DO UPDATE SET
	ts = EXCLUDED.ts,
	ttft_ms = EXCLUDED.ttft_ms,
	ttfb_ms = EXCLUDED.ttfb_ms,
	precision = EXCLUDED.precision,
	egress_ip = EXCLUDED.egress_ip,
	proxy_node = EXCLUDED.proxy_node,
	region = EXCLUDED.region,
	routing = EXCLUDED.routing
WHERE (
	CASE model_ttft_samples.precision
		WHEN 'stream_ttft' THEN 1
		WHEN 'first_item' THEN 2
		ELSE 3
	END
) > (
	CASE EXCLUDED.precision
		WHEN 'stream_ttft' THEN 1
		WHEN 'first_item' THEN 2
		ELSE 3
	END
)`

// InsertTTFTSamples stores a batch of passive TTFT samples idempotently.
// If a higher-precision observation (e.g. L1 stream_ttft) arrives for an existing (machine_id, sample_key)
// recorded at lower precision (e.g. L3 first_block), the higher-precision measurement replaces it.
func (d *DB) InsertTTFTSamples(ctx context.Context, samples []proto.TTFTSample) error {
	var valid []proto.TTFTSample
	for _, s := range samples {
		if clean, ok := SanitizeTTFTSample(s); ok {
			valid = append(valid, clean)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	b := &pgx.Batch{}
	for _, s := range valid {
		var ttfb any
		if s.TTFBMS > 0 {
			ttfb = s.TTFBMS
		}
		b.Queue(insertTTFTSampleSQL,
			time.UnixMilli(s.TS).UTC(),
			s.MachineID,
			s.Agent,
			s.Model,
			s.TTFTMS,
			ttfb,
			s.Precision,
			s.EgressIP,
			s.ProxyNode,
			s.Region,
			s.Routing,
			s.SampleKey,
		)
	}
	br := tx.SendBatch(ctx, b)
	for range valid {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	if err := br.Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PruneTTFTSamples deletes TTFT samples older than before.
func (d *DB) PruneTTFTSamples(ctx context.Context, before time.Time) (int64, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM model_ttft_samples WHERE ts < $1`, before.UTC())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// QueryTTFTStats computes exact PERCENTILE_CONT(0.5 / 0.95) aggregates for [from, to) across models, proxies, and pairs.
func (d *DB) QueryTTFTStats(ctx context.Context, from, to time.Time) (TTFTStats, error) {
	fromUTC, toUTC := from.UTC(), to.UTC()
	out := TTFTStats{PrecisionCounts: map[string]int{}}

	// 1. Sample counts by precision tier.
	precRows, err := d.pool.Query(ctx, `SELECT precision, count(*)::int
		FROM model_ttft_samples
		WHERE ts >= $1 AND ts < $2
		GROUP BY precision`, fromUTC, toUTC)
	if err != nil {
		return out, err
	}
	for precRows.Next() {
		var prec string
		var cnt int
		if err := precRows.Scan(&prec, &cnt); err != nil {
			precRows.Close()
			return out, err
		}
		out.PrecisionCounts[prec] = cnt
		out.SampleCount += cnt
	}
	if err := precRows.Err(); err != nil {
		precRows.Close()
		return out, err
	}
	precRows.Close()
	if out.SampleCount == 0 {
		return out, nil
	}

	// 2. Per-model aggregates.
	modelRows, err := d.pool.Query(ctx, `SELECT
		model,
		(ARRAY_AGG(precision ORDER BY CASE precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END, ts DESC, id DESC))[1] AS best_precision,
		count(*)::int,
		PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		(ARRAY_AGG(ttft_ms ORDER BY ts DESC, id DESC))[1]::int,
		BOOL_OR(machine_id = '__hub__' OR agent = 'hub_ai')
		FROM model_ttft_samples
		WHERE ts >= $1 AND ts < $2
		GROUP BY model`, fromUTC, toUTC)
	if err != nil {
		return out, err
	}
	for modelRows.Next() {
		var r TTFTModelRow
		var p50, p95 float64
		if err := modelRows.Scan(&r.Model, &r.Precision, &r.Count, &p50, &p95, &r.LastMS, &r.Hub); err != nil {
			modelRows.Close()
			return out, err
		}
		r.P50MS = int(math.Round(p50))
		r.P95MS = int(math.Round(p95))
		out.Models = append(out.Models, r)
	}
	if err := modelRows.Err(); err != nil {
		modelRows.Close()
		return out, err
	}
	modelRows.Close()

	// 3. Per-proxy aggregates.
	proxyRows, err := d.pool.Query(ctx, `SELECT
		proxy_node,
		egress_ip,
		COALESCE((ARRAY_AGG(region ORDER BY ts DESC, id DESC) FILTER (WHERE region <> ''))[1], ''),
		routing,
		count(*)::int,
		PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		(ARRAY_AGG(ttft_ms ORDER BY ts DESC, id DESC))[1]::int
		FROM model_ttft_samples
		WHERE ts >= $1 AND ts < $2
		GROUP BY proxy_node, egress_ip, routing`, fromUTC, toUTC)
	if err != nil {
		return out, err
	}
	for proxyRows.Next() {
		var r TTFTProxyRow
		var p50, p95 float64
		if err := proxyRows.Scan(&r.ProxyNode, &r.EgressIP, &r.Region, &r.Routing, &r.Count, &p50, &p95, &r.LastMS); err != nil {
			proxyRows.Close()
			return out, err
		}
		r.P50MS = int(math.Round(p50))
		r.P95MS = int(math.Round(p95))
		out.Proxies = append(out.Proxies, r)
	}
	if err := proxyRows.Err(); err != nil {
		proxyRows.Close()
		return out, err
	}
	proxyRows.Close()

	// 4. Per-(model, proxy) pair aggregates.
	pairRows, err := d.pool.Query(ctx, `SELECT
		model,
		(ARRAY_AGG(precision ORDER BY CASE precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END, ts DESC, id DESC))[1] AS best_precision,
		proxy_node,
		egress_ip,
		COALESCE((ARRAY_AGG(region ORDER BY ts DESC, id DESC) FILTER (WHERE region <> ''))[1], ''),
		routing,
		count(*)::int,
		PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		(ARRAY_AGG(ttft_ms ORDER BY ts DESC, id DESC))[1]::int,
		BOOL_OR(machine_id = '__hub__' OR agent = 'hub_ai')
		FROM model_ttft_samples
		WHERE ts >= $1 AND ts < $2
		GROUP BY model, proxy_node, egress_ip, routing`, fromUTC, toUTC)
	if err != nil {
		return out, err
	}
	for pairRows.Next() {
		var r TTFTPairRow
		var p50, p95 float64
		if err := pairRows.Scan(&r.Model, &r.Precision, &r.ProxyNode, &r.EgressIP, &r.Region, &r.Routing, &r.Count, &p50, &p95, &r.LastMS, &r.Hub); err != nil {
			pairRows.Close()
			return out, err
		}
		r.P50MS = int(math.Round(p50))
		r.P95MS = int(math.Round(p95))
		out.Pairs = append(out.Pairs, r)
	}
	if err := pairRows.Err(); err != nil {
		pairRows.Close()
		return out, err
	}
	pairRows.Close()

	return out, nil
}
