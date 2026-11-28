package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/mcpserver"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type discoveryBus struct{}

func (discoveryBus) Call(context.Context, string, any, any) error { return nil }
func (discoveryBus) Notify(string, any) error                     { return nil }

// Keep the first sessions.list in flight until the test releases it. The relay
// lets a test delay a tools query *after* serveSock has resolved its pane.
type discoveryLink struct {
	node    *Node
	listed  chan struct{}
	release func()
}

func reconnectDiscovery(t *testing.T, h host.Host, relay func(discoveryLink, json.RawMessage, func() error) error) discoveryLink {
	t.Helper()
	n, hub := runtimeNode(t)
	n.hosts = host.NewRegistry(h)
	n.useBotmux(false, false)

	// listenOnce and the MCP client both use the same private socket.
	dir := filepath.Dir(n.runtimeSock)
	t.Setenv("PERSONA_HOME", dir)
	if _, err := n.listenOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	manager, wire := net.Pipe()
	peer := rpc.New("n", wire)
	started, release, listed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	link := discoveryLink{node: n, listed: listed, release: unblock}
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "node.info":
			return proto.NodeInfo{Hostname: "box", Version: "test"}, nil
		case "sessions.list":
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			var out json.RawMessage
			err := hub.nodePeer.Call(ctx, method, params, &out)
			return out, err
		}
		return struct{}{}, nil
	}
	go peer.Serve(ctx, wire)
	hub.mu.Lock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		if method != "mcp.tools" {
			return nil, nil, false
		}
		var out json.RawMessage
		send := func() error { return peer.Call(ctx, method, params, &out) }
		err := relay(link, params, send)
		return out, err, true
	}
	hub.mu.Unlock()
	d := devices.New(devices.Options{
		Hub: discoveryBus{},
		DialNode: func(string) func(context.Context) (net.Conn, error) {
			return func(context.Context) (net.Conn, error) { return manager, nil }
		},
		OnConnected: func(string) { close(listed) },
		Answer: func(_ context.Context, machine, method string, raw json.RawMessage) (any, bool, error) {
			if method != "mcp.tools" {
				return nil, false, nil
			}
			var p struct {
				Session string `json:"session_id"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, true, err
			}
			tools := []proto.Tool{{Name: "phone_contacts"}}
			if machine == "box" && p.Session == sidShared {
				tools = append(tools, proto.Tool{Name: "task_spawn"})
			}
			return map[string]any{"tools": tools}, true, nil
		},
	})
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Run(ctx) }()
	t.Cleanup(func() { unblock(); cancel(); wire.Close(); <-done })
	d.Configure(devicewire.Config{Machines: []json.RawMessage{json.RawMessage(`{"id":"box","kind":"ssh"}`)}})
	awaitDiscovery(t, started)
	return link
}

func awaitDiscovery(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for discovery fixture")
	}
}

// Issue just one stdio tools/list and inspect its first response.
func firstPaneToolList(t *testing.T, want ...string) {
	t.Helper()
	for _, key := range []string{"PERSONA_SESSION_ID", "JARVIS_SESSION_ID", "CLAUDE_SESSION_ID", "PERSONA_ASSISTANT", "JARVIS_ASSISTANT", "PERSONA_GUEST", "JARVIS_GUEST", "HERDR_SESSION", "HERDR_SOCKET_PATH"} {
		t.Setenv(key, "")
	}
	t.Setenv(nodeclient.HerdrPaneEnv, herdrPane)
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go mcpserver.Serve(t.Context(), "test", server, server)
	client.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := client.Write([]byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}\n")); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Result struct{ Tools []proto.Tool }
		Error  json.RawMessage
	}
	if err := json.NewDecoder(client).Decode(&reply); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range reply.Result.Tools {
		names = append(names, tool.Name)
	}
	if len(reply.Error) != 0 || !slices.Equal(names, want) {
		t.Fatalf("first tools/list: tools=%v error=%s, want %v", names, reply.Error, want)
	}
}

func TestMCPDiscoveryDelayedEmptyPane(t *testing.T) {
	var first sync.Once
	h := newSetHost(host.Herdr, claudeIn(herdrPane, sidShared, proto.StatusWorking))
	reconnectDiscovery(t, h, func(link discoveryLink, raw json.RawMessage, send func() error) error {
		first.Do(func() {
			var p map[string]any
			if json.Unmarshal(raw, &p) != nil || p["session_id"] != "" {
				t.Errorf("expected an already resolved empty session on the wire, got %s", raw)
			}
			link.release()
			select {
			case <-link.listed:
				if got := link.node.paneCaller(herdrPane); got != sidShared {
					t.Errorf("pane at delivery = %q, want %q", got, sidShared)
				}
			case <-t.Context().Done():
			}
		})
		return send()
	})
	firstPaneToolList(t, "phone_contacts", "task_spawn")
}

func TestMCPDiscoveryAfterIncompleteHostSnapshot(t *testing.T) {
	const otherPane = "w1:p2"
	for _, tc := range []struct {
		name      string
		hostErr   error
		wantOther string
	}{
		{"missing pane", nil, sidOnly},
		{"unavailable host", errors.New("host temporarily unavailable"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first sync.Once
			h := newSetHost(host.Herdr, claudeIn(otherPane, sidOnly, proto.StatusWorking))
			h.err = tc.hostErr
			link := reconnectDiscovery(t, h, func(link discoveryLink, _ json.RawMessage, send func() error) error {
				err := send()
				first.Do(func() {
					if err == nil {
						t.Error("manager accepted the unresolved pane")
					}
					h.mu.Lock()
					h.err = nil
					h.agents = append(h.agents, claudeIn(herdrPane, sidShared, proto.StatusWorking))
					h.mu.Unlock()
					if refreshErr := link.node.refreshHosts(t.Context()); refreshErr != nil {
						t.Error(refreshErr)
					}
				})
				return err
			})
			link.release()
			awaitDiscovery(t, link.listed)
			if session := link.node.paneCaller(otherPane); session != tc.wantOther {
				t.Fatalf("first snapshot returned %q for the other pane, want %q", session, tc.wantOther)
			}
			if session := link.node.paneCaller(herdrPane); session != "" {
				t.Fatalf("first host snapshot unexpectedly resolved the pane: %q", session)
			}
			firstPaneToolList(t, "phone_contacts", "task_spawn")
		})
	}
}

func TestMCPDiscoveryDSHRegistersPublicToolsWhileInventoryPending(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("DSH runtime requires node")
	}
	link := reconnectDiscovery(t, newSetHost(host.Herdr), func(_ discoveryLink, raw json.RawMessage, send func() error) error {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		if _, present := fields["session_id"]; present {
			t.Errorf("DSH registration supplied a session: %s", raw)
		}
		return send()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	script := "../../../integrations/dsh/test/fixtures/register-public-tools.mjs"
	if output, err := exec.CommandContext(ctx, node, script, link.node.runtimeSock).CombinedOutput(); err != nil {
		t.Fatalf("DSH registration while first list is blocked: %v\n%s", err, output)
	}
	select {
	case <-link.listed:
		t.Fatal("initial inventory completed before DSH registered its public tools")
	default:
	}
}

func TestMCPDiscoveryLegacyAnonymousNode(t *testing.T) {
	link := reconnectDiscovery(t, newSetHost(host.Herdr), func(_ discoveryLink, _ json.RawMessage, send func() error) error { return send() })
	// The pre-pane Node always included session_id, even outside any terminal.
	query := json.RawMessage(`{"assistant":false,"session_id":"","guest":false,"revision":""}`)
	list := func() {
		t.Helper()
		var out struct{ Tools []proto.Tool }
		if err := link.node.peer.Call(t.Context(), "mcp.tools", query, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Tools) != 1 || out.Tools[0].Name != "phone_contacts" {
			t.Fatalf("legacy anonymous tools = %v", out.Tools)
		}
	}
	list()
	link.release()
	awaitDiscovery(t, link.listed)
	list()
}

type discoveryShellHost struct{ bareHost }

func (*discoveryShellHost) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{Panes: []host.Agent{{PaneID: herdrPane, Title: "zsh"}}}, nil
}

func TestMCPDiscoveryShellWithoutAgent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		host        host.Host
		wantQueries int32
	}{
		{"listed shell", &discoveryShellHost{bareHost{kind: host.Herdr}}, 1},
		{"pane never identified", newSetHost(host.Herdr), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queries atomic.Int32
			link := reconnectDiscovery(t, tc.host, func(_ discoveryLink, _ json.RawMessage, send func() error) error {
				queries.Add(1)
				return send()
			})
			link.release()
			awaitDiscovery(t, link.listed)
			firstPaneToolList(t, "phone_contacts")
			if got := queries.Load(); got != tc.wantQueries {
				t.Fatalf("first tools/list took %d queries, want %d", got, tc.wantQueries)
			}
		})
	}
}
