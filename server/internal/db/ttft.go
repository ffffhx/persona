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

// TTFTModelRow is one model's aggregated TTFT and TPS percentiles over a query window.
type TTFTModelRow struct {
	Model     string
	Precision string
	Count     int
	P50MS     int
	P95MS     int
	LastMS    int
	TPSCount  int
	TPSP50    float64
	TPSP95    float64
	TPSLast   float64
	Hub       bool
}

// TTFTProxyRow is one proxy node / egress IP's aggregated TTFT and TPS percentiles over a query window.
type TTFTProxyRow struct {
	ProxyNode string
	EgressIP  string
	Region    string
	Routing   string
	Count     int
	P50MS     int
	P95MS     int
	LastMS    int
	TPSCount  int
	TPSP50    float64
	TPSP95    float64
	TPSLast   float64
}

// TTFTPairRow is one (model, proxy_node, egress_ip, routing) cell's aggregated TTFT and TPS percentiles.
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
	TPSCount  int
	TPSP50    float64
	TPSP95    float64
	TPSLast   float64
	Hub       bool
}

// TTFTHourRow is one local hour bucket (0..23) of aggregated TTFT and TPS percentiles.
type TTFTHourRow struct {
	Hour     int
	Count    int
	P50MS    int
	P95MS    int
	LastMS   int
	TPSCount int
	TPSP50   float64
	TPSP95   float64
	TPSLast  float64
}

// TTFTStats is the full Postgres-aggregated TTFT/TPS snapshot for a time range.
type TTFTStats struct {
	SampleCount     int
	TPSSampleCount  int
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
	if tps, ok := proto.ComputeTPS(s.OutputTokens, s.GenDurationMS); ok {
		s.TPS = tps
	} else {
		s.OutputTokens = 0
		s.GenDurationMS = 0
		s.TPS = 0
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
	ts, machine_id, agent, model, ttft_ms, ttfb_ms, output_tokens, gen_duration_ms, tps,
	precision, egress_ip, proxy_node, region, routing, sample_key
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
ON CONFLICT (machine_id, sample_key) DO UPDATE SET
	ts = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.ts ELSE model_ttft_samples.ts END,
	ttft_ms = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.ttft_ms ELSE model_ttft_samples.ttft_ms END,
	ttfb_ms = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.ttfb_ms ELSE COALESCE(model_ttft_samples.ttfb_ms, EXCLUDED.ttfb_ms) END,
	output_tokens = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN COALESCE(EXCLUDED.output_tokens, model_ttft_samples.output_tokens) ELSE COALESCE(model_ttft_samples.output_tokens, EXCLUDED.output_tokens) END,
	gen_duration_ms = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN COALESCE(EXCLUDED.gen_duration_ms, model_ttft_samples.gen_duration_ms) ELSE COALESCE(model_ttft_samples.gen_duration_ms, EXCLUDED.gen_duration_ms) END,
	tps = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN COALESCE(EXCLUDED.tps, model_ttft_samples.tps) ELSE COALESCE(model_ttft_samples.tps, EXCLUDED.tps) END,
	precision = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.precision ELSE model_ttft_samples.precision END,
	egress_ip = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.egress_ip ELSE model_ttft_samples.egress_ip END,
	proxy_node = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.proxy_node ELSE model_ttft_samples.proxy_node END,
	region = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.region ELSE model_ttft_samples.region END,
	routing = CASE WHEN (
		CASE model_ttft_samples.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) > (
		CASE EXCLUDED.precision WHEN 'stream_ttft' THEN 1 WHEN 'first_item' THEN 2 ELSE 3 END
	) THEN EXCLUDED.routing ELSE model_ttft_samples.routing END
WHERE (
	(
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
	)
) OR (
	(
		CASE model_ttft_samples.precision
			WHEN 'stream_ttft' THEN 1
			WHEN 'first_item' THEN 2
			ELSE 3
		END
	) = (
		CASE EXCLUDED.precision
			WHEN 'stream_ttft' THEN 1
			WHEN 'first_item' THEN 2
			ELSE 3
		END
	)
	AND model_ttft_samples.tps IS NULL
	AND EXCLUDED.tps IS NOT NULL
)`

// InsertTTFTSamples stores a batch of passive TTFT/TPS samples idempotently.
// A higher-precision observation replaces a lower-precision one for the same (machine_id, sample_key),
// and a same-precision follow-up carrying TPS enriches a previously stored TTFT-only row.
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
		var ttfb, outTok, genMS, tps any
		if s.TTFBMS > 0 {
			ttfb = s.TTFBMS
		}
		if s.TPS > 0 && s.OutputTokens > 0 && s.GenDurationMS >= proto.TPSMinGenDurationMS {
			outTok = s.OutputTokens
			genMS = s.GenDurationMS
			tps = s.TPS
		}
		b.Queue(insertTTFTSampleSQL,
			time.UnixMilli(s.TS).UTC(),
			s.MachineID,
			s.Agent,
			s.Model,
			s.TTFTMS,
			ttfb,
			outTok,
			genMS,
			tps,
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

	// 1. Sample counts by precision tier (plus total rows carrying valid TPS).
	precRows, err := d.pool.Query(ctx, `SELECT precision, count(*)::int, count(tps)::int
		FROM model_ttft_samples
		WHERE ts >= $1 AND ts < $2
		GROUP BY precision`, fromUTC, toUTC)
	if err != nil {
		return out, err
	}
	for precRows.Next() {
		var prec string
		var cnt, tpsCnt int
		if err := precRows.Scan(&prec, &cnt, &tpsCnt); err != nil {
			precRows.Close()
			return out, err
		}
		out.PrecisionCounts[prec] = cnt
		out.SampleCount += cnt
		out.TPSSampleCount += tpsCnt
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
		count(tps)::int,
		COALESCE(PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE(PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE((ARRAY_AGG(tps ORDER BY ts DESC, id DESC) FILTER (WHERE tps IS NOT NULL))[1], 0)::double precision,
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
		if err := modelRows.Scan(&r.Model, &r.Precision, &r.Count, &p50, &p95, &r.LastMS, &r.TPSCount, &r.TPSP50, &r.TPSP95, &r.TPSLast, &r.Hub); err != nil {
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
		(ARRAY_AGG(ttft_ms ORDER BY ts DESC, id DESC))[1]::int,
		count(tps)::int,
		COALESCE(PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE(PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE((ARRAY_AGG(tps ORDER BY ts DESC, id DESC) FILTER (WHERE tps IS NOT NULL))[1], 0)::double precision
		FROM model_ttft_samples
		WHERE ts >= $1 AND ts < $2
		GROUP BY proxy_node, egress_ip, routing`, fromUTC, toUTC)
	if err != nil {
		return out, err
	}
	for proxyRows.Next() {
		var r TTFTProxyRow
		var p50, p95 float64
		if err := proxyRows.Scan(&r.ProxyNode, &r.EgressIP, &r.Region, &r.Routing, &r.Count, &p50, &p95, &r.LastMS, &r.TPSCount, &r.TPSP50, &r.TPSP95, &r.TPSLast); err != nil {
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
		count(tps)::int,
		COALESCE(PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE(PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE((ARRAY_AGG(tps ORDER BY ts DESC, id DESC) FILTER (WHERE tps IS NOT NULL))[1], 0)::double precision,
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
		if err := pairRows.Scan(&r.Model, &r.Precision, &r.ProxyNode, &r.EgressIP, &r.Region, &r.Routing, &r.Count, &p50, &p95, &r.LastMS, &r.TPSCount, &r.TPSP50, &r.TPSP95, &r.TPSLast, &r.Hub); err != nil {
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

// QueryTTFTHourStats aggregates TTFT and TPS percentiles bucketed by local hour (0..23)
// in tzName (IANA timezone name, defaulting to Asia/Shanghai) over [from, to),
// optionally filtered by model and/or proxy_node.
func (d *DB) QueryTTFTHourStats(ctx context.Context, from, to time.Time, tzName, model, proxyNode string) ([]TTFTHourRow, error) {
	tz := strings.TrimSpace(tzName)
	if tz == "" || tz == "Local" {
		tz = "Asia/Shanghai"
	} else if _, err := time.LoadLocation(tz); err != nil {
		tz = "Asia/Shanghai"
	}
	rows, err := d.pool.Query(ctx, `SELECT
		EXTRACT(HOUR FROM ts AT TIME ZONE $3)::int AS hour,
		count(*)::int,
		PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY ttft_ms)::double precision,
		(ARRAY_AGG(ttft_ms ORDER BY ts DESC, id DESC))[1]::int,
		count(tps)::int,
		COALESCE(PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE(PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY tps) FILTER (WHERE tps IS NOT NULL), 0)::double precision,
		COALESCE((ARRAY_AGG(tps ORDER BY ts DESC, id DESC) FILTER (WHERE tps IS NOT NULL))[1], 0)::double precision
		FROM model_ttft_samples
		WHERE ts >= $1 AND ts < $2
			AND ($4 = '' OR model = $4)
			AND ($5 = '' OR proxy_node = $5)
		GROUP BY 1
		ORDER BY 1`, from.UTC(), to.UTC(), tz, strings.TrimSpace(model), strings.TrimSpace(proxyNode))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TTFTHourRow
	for rows.Next() {
		var r TTFTHourRow
		var p50, p95 float64
		if err := rows.Scan(&r.Hour, &r.Count, &p50, &p95, &r.LastMS, &r.TPSCount, &r.TPSP50, &r.TPSP95, &r.TPSLast); err != nil {
			return nil, err
		}
		r.P50MS = int(math.Round(p50))
		r.P95MS = int(math.Round(p95))
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
