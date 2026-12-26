package models

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
)

const (
	timingSpoolMaxBytes = 4 << 20 // 4 MiB per active log, rotated once to .1
	timingSpoolMaxTTFT  = 300_000
	hubTimingMachineID  = "__hub__"
)

type timingSpoolRecord struct {
	TS            int64  `json:"ts"`
	MachineID     string `json:"machine_id"`
	Agent         string `json:"agent"`
	Launcher      string `json:"launcher,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Endpoint      string `json:"endpoint,omitempty"`
	Model         string `json:"model"`
	TTFTMS        int    `json:"ttft_ms"`
	TTFBMS        int    `json:"ttfb_ms,omitempty"`
	OutputTokens  int    `json:"output_tokens,omitempty"`
	GenDurationMS int    `json:"gen_duration_ms,omitempty"`
	Precision     string `json:"precision"`
	SampleKey     string `json:"sample_key"`
}

var (
	timingSpoolMu           sync.Mutex
	timingSpoolSeq          atomic.Uint64
	timingSpoolPathOverride string
	timingSpoolOnWrite      func()
)

func resolveTimingSpoolPath() string {
	if timingSpoolPathOverride != "" {
		return timingSpoolPathOverride
	}
	if testing.Testing() {
		return ""
	}
	if env := strings.TrimSpace(os.Getenv("PERSONA_TTFT_LOG")); env != "" {
		if env == "0" || strings.EqualFold(env, "false") || strings.EqualFold(env, "off") {
			return ""
		}
		return env
	}
	base := strings.TrimSpace(os.Getenv("PERSONA_HOME"))
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		base = filepath.Join(home, ".persona")
	}
	return filepath.Join(base, "telemetry", "hub-ai-ttft.jsonl")
}

func timingEndpointHost(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.Hostname()))
}

func appendTimingSpool(path string, rec timingSpoolRecord) error {
	if path == "" {
		return nil
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	timingSpoolMu.Lock()
	defer timingSpoolMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if st, err := os.Stat(path); err == nil && st.Size() >= timingSpoolMaxBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// recordModelTiming appends a generic, non-blocking passive L1 streaming latency observation
// to the local telemetry spool so external observability extensions/reporters can tail it
// without coupling Core to any specific extension.
func (s *Component) recordModelTiming(purpose, route, provider string, c ai.Config, reply ai.Reply, timing ai.Timing, err error) {
	if err != nil || route == "cli" || timing.TTFTMS() <= 0 || timing.TTFTMS() > timingSpoolMaxTTFT {
		return
	}
	model := strings.TrimSpace(cmp.Or(reply.Model, c.Model))
	if model == "" {
		return
	}
	path := resolveTimingSpoolPath()
	if path == "" {
		return
	}
	now := time.Now()
	machineID := hubTimingMachineID
	if via := strings.TrimSpace(c.ViaMachine); via != "" {
		machineID = via
	}
	rec := timingSpoolRecord{
		TS:        now.UnixMilli(),
		MachineID: machineID,
		Agent:     "hub_ai",
		Launcher:  "hub_ai",
		Provider:  strings.TrimSpace(provider),
		Endpoint:  timingEndpointHost(c.BaseURL),
		Model:     model,
		TTFTMS:    timing.TTFTMS(),
		TTFBMS:    timing.TTFBMS(),
		Precision: "stream_ttft",
		SampleKey: fmt.Sprintf("hub:%s:%d:%d", cmp.Or(strings.TrimSpace(purpose), "default"), now.UnixNano(), timingSpoolSeq.Add(1)),
	}
	// Exclude provider-billed hidden reasoning tokens that were not streamed in the
	// measured chunk window, so hidden thinking phases never inflate visible-stream TPS.
	visibleOutputTokens := reply.Usage.OutputTokens - timing.HiddenThinkingTokens()
	if visibleOutputTokens > 0 && timing.GenDurationMS() >= 200 && timing.GenDurationMS() <= 3_600_000 {
		rec.OutputTokens = visibleOutputTokens
		rec.GenDurationMS = timing.GenDurationMS()
	}
	s.host.StartEventWrite(func() {
		_ = appendTimingSpool(path, rec)
		if fn := timingSpoolOnWrite; fn != nil {
			fn()
		}
	})
}
