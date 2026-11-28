package devices

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// A node can already forward tools/list while its first sessions.list is in flight.
// The MCP client re-resolves its pane when discovery reports a transient error.
func TestUnresolvedMCPDiscoveryDuringReconnect(t *testing.T) {
	d := newTestDevices(t)
	d.opts.Answer = func(_ context.Context, _, method string, params json.RawMessage) (any, bool, error) {
		var caller struct {
			Session string `json:"session_id"`
		}
		if method != "mcp.tools" {
			return nil, false, nil
		}
		if err := json.Unmarshal(params, &caller); err != nil {
			return nil, true, err
		}
		return map[string]string{"caller": caller.Session}, true, nil
	}
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	n := &testNode{sessionsListHook: func() error { close(started); <-release; return nil }}
	m := newMachine(d, MachineConfig{ID: "box", Kind: "ssh"})
	m.dialNode = n.dial
	d.addEntry(m)
	runMachine(t, m)
	defer unblock()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no initial session list")
	}
	list := func(params map[string]any) (string, error) {
		var out struct{ Caller string }
		err := n.current().Call(t.Context(), "mcp.tools", params, &out)
		return out.Caller, err
	}
	unresolved := map[string]any{"session_id": "", "recheck_pane": true}
	known := map[string]any{"session_id": "known"}
	anonymous := map[string]any{}
	if who, err := list(anonymous); err != nil || who != "" {
		t.Fatalf("anonymous caller during reconnect: %q %v", who, err)
	}
	if _, err := list(unresolved); err == nil {
		t.Fatal("unresolved pane accepted during reconnect")
	}
	if who, err := list(known); err != nil || who != "known" {
		t.Fatalf("resolved caller during reconnect: %q %v", who, err)
	}
	unblock()
	m.mu.Lock()
	ready := m.sessionsReady
	m.mu.Unlock()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("initial session list not handled")
	}
	if _, err := list(unresolved); err == nil {
		t.Fatal("an unresolved pane was accepted after the initial list")
	}
	if _, err := list(map[string]any{"session_id": "", "guest": "invalid"}); err == nil {
		t.Fatal("malformed discovery was accepted as anonymous")
	}
	if who, err := list(anonymous); err != nil || who != "" {
		t.Fatalf("anonymous caller after reconnect: %q %v", who, err)
	}
	if who, err := list(known); err != nil || who != "known" {
		t.Fatalf("caller after reconnect: %q %v", who, err)
	}
}
