package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// modelUsageDays: Settings › Models shows each purpose's calls of the last 7 UTC days, today's included
// (docs/assistant/model-config.md "Counting").
const modelUsageDays = 7

// modelUsageStore keeps the purposes' model calls added up by day (db.DB); without it they are only logged.
type modelUsageStore interface {
	AddModelCall(ctx context.Context, at time.Time, c db.ModelCall) error
	ModelUsageByPurpose(ctx context.Context, now time.Time, days int) (map[string]db.ModelUsage, error)
}

func (s *Service) modelUsageStore() modelUsageStore {
	if s.store == nil {
		return nil
	}
	st, _ := s.store().(modelUsageStore)
	return st
}

type ttftSampleStore interface {
	InsertTTFTSamples(ctx context.Context, samples []proto.TTFTSample) error
}

var hubTTFTSeq atomic.Uint64

func hubTTFTProxyMeta(baseURL, viaMachine string) (machineID, proxyNode, routing string) {
	machineID = "__hub__"
	if viaMachine != "" {
		machineID = viaMachine
	}
	host := ""
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	if isDirectHost(host) {
		return machineID, "直连 (DIRECT)", proto.TTFTRoutingDirect
	}
	return machineID, "Hub 直连", proto.TTFTRoutingDirect
}

func isDirectHost(host string) bool {
	if host == "" {
		return true
	}
	for _, suffix := range []string{
		"deepseek.com",
		"bytedance.net",
		"byted.org",
		"volces.com",
		"volcengine.com",
		"aliyuncs.com",
		"bigmodel.cn",
		"moonshot.cn",
		"siliconflow.cn",
		".cn",
		"localhost",
		"127.0.0.1",
	} {
		if host == strings.TrimPrefix(suffix, ".") || strings.HasSuffix(host, "."+strings.TrimPrefix(suffix, ".")) || strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func (s *Service) recordHubTTFT(purpose, route string, c ai.Config, model string, timing ai.Timing, outputTokens int) {
	if route == "cli" || timing.TTFTMS <= 0 || timing.TTFTMS > proto.TTFTMaxMS || model == "" {
		return
	}
	if s.store == nil {
		return
	}
	st, ok := s.store().(ttftSampleStore)
	if !ok || st == nil {
		return
	}
	now := time.Now()
	machineID, proxyNode, routing := hubTTFTProxyMeta(c.BaseURL, c.ViaMachine)
	sample := proto.TTFTSample{
		TS:        now.UnixMilli(),
		MachineID: machineID,
		Agent:     "hub_ai",
		Model:     model,
		TTFTMS:    timing.TTFTMS,
		TTFBMS:    timing.TTFBMS,
		Precision: proto.TTFTPrecisionStream,
		EgressIP:  "",
		ProxyNode: proxyNode,
		Region:    "",
		Routing:   routing,
		SampleKey: fmt.Sprintf("hub:%s:%d:%d", purpose, now.UnixNano(), hubTTFTSeq.Add(1)),
	}
	if tps, ok := proto.ComputeTPS(outputTokens, timing.GenDurationMS); ok {
		sample.OutputTokens = outputTokens
		sample.GenDurationMS = timing.GenDurationMS
		sample.TPS = tps
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := st.InsertTTFTSamples(ctx, []proto.TTFTSample{sample}); err != nil {
			s.logf("model_ttft: save: %v", err)
		}
	}()
}

// countedClient is c's client, reporting each finished call of purpose on provider: a model_usage log line, and the
// call added to the day's counts. A call that never ran (paused, nothing configured) or was stopped by its caller
// (shutdown, an abandoned request; as kbCountedModel does) is neither.
func (s *Service) countedClient(purpose, operation, provider string, c ai.Config) *ai.Client {
	route := "api"
	if c.RunLauncher != "" {
		route = "cli"
	} else if c.ViaMachine != "" {
		route = "api_via_node"
	}
	return s.aiClient(c).WithTiming(func(reply ai.Reply, timing ai.Timing, err error) {
		if err == nil {
			s.recordHubTTFT(purpose, route, c, cmp.Or(reply.Model, c.Model), timing, reply.Usage.OutputTokens)
		}
	}).WithResult(func(reply ai.Reply, err error) {
		u := reply.Usage
		paused, _ := modelPaused(err)
		if u == (ai.Usage{}) && (paused || ai.IsNotConfigured(err) || errors.Is(err, context.Canceled)) {
			return
		}
		result := "ok"
		if err != nil {
			result = "error"
		}
		model := cmp.Or(reply.Model, c.Model)
		s.logf("model_usage purpose=%q operation=%q route=%s provider=%q model=%q result=%s usage_reported=%t input_tokens=%d output_tokens=%d cache_read_input_tokens=%d cache_creation_input_tokens=%d",
			purpose, operation, route, provider, model, result, u != (ai.Usage{}),
			u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens)
		st := s.modelUsageStore()
		if st == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if werr := st.AddModelCall(ctx, time.Now(), db.ModelCall{Purpose: purpose, Route: route, Provider: provider, Model: model,
			Failed: err != nil, InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens),
			CacheReadInputTokens: int64(u.CacheReadInputTokens), CacheCreationInputTokens: int64(u.CacheCreationInputTokens)}); werr != nil {
			s.logf("model_usage: count: %v", werr)
		}
	})
}

// addModelUsage gives each listed purpose what its calls of the last modelUsageDays added up to: its own, and those of
// the uses under it that are not listed themselves (Information processing's titles, translation…). A purpose without
// calls gets none.
func (s *Service) addModelUsage(ctx context.Context, purposes []ModelPurpose) {
	st := s.modelUsageStore()
	if st == nil {
		return
	}
	byPurpose, err := st.ModelUsageByPurpose(ctx, time.Now(), modelUsageDays)
	if err != nil {
		s.logf("model_usage: read: %v", err)
		return
	}
	at := map[string]int{}
	for i, p := range purposes {
		at[p.ID] = i
	}
	for id, u := range byPurpose {
		i, ok := at[id]
		if !ok {
			i, ok = at[modelCategoryID(id)]
		}
		if !ok || u.Calls == 0 {
			continue
		}
		sum := purposes[i].Usage
		if sum == nil {
			sum = &db.ModelUsage{}
			purposes[i].Usage = sum
		}
		sum.Calls += u.Calls
		sum.Failures += u.Failures
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.CacheReadInputTokens += u.CacheReadInputTokens
		sum.CacheCreationInputTokens += u.CacheCreationInputTokens
	}
}
