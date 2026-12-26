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
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCountedClientWritesGenericTimingSpool(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "telemetry", "hub-ai-ttft.jsonl")
	prevPath := timingSpoolPathOverride
	prevHook := timingSpoolOnWrite
	written := make(chan struct{}, 1)
	timingSpoolPathOverride = spool
	timingSpoolOnWrite = func() {
		select {
		case written <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() {
		timingSpoolPathOverride = prevPath
		timingSpoolOnWrite = prevHook
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"model\":\"demo-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello \"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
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

	select {
	case <-written:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for timing spool write to %s", spool)
	}

	raw, err := os.ReadFile(spool)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		t.Fatalf("expected timing spool record in %s: err=%v", spool, err)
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
		rec.TTFTMS <= 0 || rec.TTFBMS <= 0 || !strings.HasPrefix(rec.SampleKey, "hub:triage:") {
		t.Fatalf("unexpected timing spool record: %+v", rec)
	}
}

type viaNodeTestDevs struct {
	DeviceLayer
	body []byte
}

func (d *viaNodeTestDevs) CallNode(_ context.Context, _, _ string, _ json.RawMessage) (json.RawMessage, error) {
	return json.Marshal(proto.ModelHTTPAnswer{
		Status: http.StatusOK,
		Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body:   d.body,
	})
}

func TestCountedClientSkipsBufferedViaNodeTimingSpool(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "telemetry", "hub-ai-ttft.jsonl")
	prevPath := timingSpoolPathOverride
	prevHook := timingSpoolOnWrite
	written := make(chan struct{}, 2)
	timingSpoolPathOverride = spool
	timingSpoolOnWrite = func() {
		select {
		case written <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() {
		timingSpoolPathOverride = prevPath
		timingSpoolOnWrite = prevHook
	})

	f := newFakeHub().withMachine()
	comp := newStorelessService(t, f)
	body := "data: {\"model\":\"demo-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello \"}}]}\n\n" +
		"data: {\"model\":\"demo-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"world\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":45}}\n\n" +
		"data: [DONE]\n\n"
	setDevsL1(comp, &viaNodeTestDevs{body: []byte(body)})
	client := comp.CountedClient("via_node_purpose", "classify", "demo-provider", ai.Config{
		API:        "chat",
		BaseURL:    "https://api.example.com/v1",
		APIKey:     "test-secret-key",
		Model:      "demo-flash",
		ViaMachine: "server",
	})
	reply, err := client.Chat(context.Background(), ai.Request{
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
	})
	if err != nil || reply.Text != "hello world" {
		t.Fatalf("CountedClient ViaMachine Chat failed: reply=%+v err=%v", reply, err)
	}

	// Follow with a direct API call on the same spool so any queued async write from above would be visible.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"demo-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":12}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	direct := comp.CountedClient("direct_purpose", "classify", "demo-provider", ai.Config{
		API:     "chat",
		BaseURL: srv.URL,
		APIKey:  "test-secret-key",
		Model:   "demo-flash",
	})
	if _, err := direct.Chat(context.Background(), ai.Request{
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
	}); err != nil {
		t.Fatalf("direct CountedClient Chat failed: %v", err)
	}
	select {
	case <-written:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for direct timing spool write")
	}

	raw, err := os.ReadFile(spool)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"hub:direct_purpose:`) || strings.Contains(string(raw), "via_node_purpose") {
		t.Fatalf("expected only direct_purpose record (no api_via_node), got %d lines: %s", len(lines), string(raw))
	}
}
