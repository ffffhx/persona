package node

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAssistantRetryStream(t *testing.T) {
	n, _, pushes := liveNode(t, workingClaude(), "")
	p := &assistantProc{id: sidA, busy: true}
	n.readAssistant(p, strings.NewReader(`{"type":"system","subtype":"api_retry","parent_tool_use_id":"child","attempt":4}
{"type":"system","subtype":"api_retry","attempt":2,"max_retries":6,"error":"rate_limit_error"}
{"type":"system","subtype":"api_retry","attempt":3,"error":"sensitive provider details"}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta"}}}
`))
	a, b := nextLive(t, pushes), nextLive(t, pushes)
	if a == nil || !a.Retrying || a.RetryAttempt != 2 || a.RetryMax != 6 || a.RetryError != "rate_limit" || a.RetrySince == "" || b == nil || b.RetryAttempt != 3 || b.RetryMax != 0 || b.RetryError != "" || b.RetrySince != a.RetrySince || nextLive(t, pushes) != nil {
		t.Fatalf("Claude retry %+v %+v", a, b)
	}
	c := &codexConn{n: n, p: p, threadID: "main", turnID: "current"}
	for _, raw := range []string{`{"threadId":"child","willRetry":true}`, `{"turnId":"old","willRetry":true}`, `{"turnId":"current","willRetry":true,"error":{"message":"private"}}`} {
		c.notification("error", json.RawMessage(raw))
	}
	if l := nextLive(t, pushes); l == nil || !l.Retrying || l.RetryError != "" || l.RetryAttempt != 0 || l.RetryMax != 0 || l.TurnID != "current" {
		t.Fatalf("Codex retry %+v", l)
	}
	c.notification("item/reasoning/textDelta", json.RawMessage(`{"turnId":"current","delta":"x"}`))
	if nextLive(t, pushes) != nil {
		t.Fatal("reasoning did not clear retry")
	}
	noLive(t, pushes, 20*time.Millisecond)
}

func TestRuntimeRetryOwner(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-4"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-4"]; return ok })
	for _, id := range []string{"someone-else", "session-4"} {
		_ = host.peer.Notify("session.live", map[string]any{"session_id": id, "live": map[string]any{"retrying": true, "retry_attempt": 2, "retry_error": "private"}})
	}
	_ = host.peer.Notify("session.live", map[string]any{"session_id": "session-4", "live": nil})
	waitFor(t, "clear", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.live) >= 2 })
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.live) != 2 || !strings.Contains(string(hub.live[0]), `"retry_attempt":2`) || strings.Contains(string(hub.live[0]), "private") || !strings.Contains(string(hub.live[1]), `"live":null`) {
		t.Fatalf("pushes: %s", hub.live)
	}
}
