package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
)

func TestCountedClientWritesGenericTimingSpool(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "telemetry", "hub-ai-ttft.jsonl")
	prev := timingSpoolPathOverride
	timingSpoolPathOverride = spool
	t.Cleanup(func() { timingSpoolPathOverride = prev })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		time.Sleep(15 * time.Millisecond)
		fmt.Fprint(w, "data: {\"model\":\"demo-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello \"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(220 * time.Millisecond)
		fmt.Fprint(w, "data: {\"model\":\"demo-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"world\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":45}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	comp := newStorelessService(t, newFakeHub())
	client := comp.CountedClient("triage", "classify", "demo-provider", ai.Config{
		API:     "chat",
		BaseURL: srv.URL,
		APIKey:  "test-secret-key",
		Model:   "demo-flash",
	})
	reply, err := client.Chat(context.Background(), ai.Request{
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
	})
	if err != nil || reply.Text != "hello world" {
		t.Fatalf("CountedClient Chat failed: reply=%+v err=%v", reply, err)
	}

	// Wait briefly for StartEventWrite goroutine to flush the JSONL line.
	deadline := time.Now().Add(2 * time.Second)
	var raw []byte
	for time.Now().Before(deadline) {
		raw, err = os.ReadFile(spool)
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		t.Fatalf("expected timing spool record in %s", spool)
	}
	if strings.Contains(string(raw), "test-secret-key") {
		t.Fatalf("timing spool must never contain credentials: %s", string(raw))
	}

	var rec timingSpoolRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &rec); err != nil {
		t.Fatalf("decode spool record: %v (raw=%q)", err, string(raw))
	}
	if rec.MachineID != hubTimingMachineID || rec.Agent != "hub_ai" || rec.Model != "demo-flash" ||
		rec.Provider != "demo-provider" || rec.Precision != "stream_ttft" ||
		rec.TTFTMS <= 0 || rec.TTFBMS <= 0 || rec.OutputTokens != 45 || rec.GenDurationMS < 200 ||
		!strings.HasPrefix(rec.SampleKey, "hub:triage:") {
		t.Fatalf("unexpected timing spool record: %+v", rec)
	}
}
