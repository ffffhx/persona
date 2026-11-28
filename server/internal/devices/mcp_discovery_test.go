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
	list := func(session string) (string, error) {
		var out struct{ Caller string }
		err := n.current().Call(t.Context(), "mcp.tools", map[string]string{"session_id": session}, &out)
		return out.Caller, err
	}
	if _, err := list(""); err == nil {
		t.Fatal("premature anonymous tool list during reconnect")
	}
	if who, err := list("known"); err != nil || who != "known" {
		t.Fatalf("resolved caller during reconnect: %q %v", who, err)
	}
	unblock()
	eventually(t, 2*time.Second, "anonymous discovery after the initial list", func() bool { who, err := list(""); return err == nil && who == "" })
	if who, err := list("known"); err != nil || who != "known" {
		t.Fatalf("caller after reconnect: %q %v", who, err)
	}
}
