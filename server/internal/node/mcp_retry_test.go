package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// hubPipeLink builds a real bidirectional rpc.Peer pair connecting a *Node to a simulated Hub handler.
type hubPipeLink struct {
	node  *Node
	cNode net.Conn
	cHub  net.Conn
	done  chan struct{}
}

func startSimulatedHubNode(t *testing.T, onReq rpc.Handler) *hubPipeLink {
	t.Helper()
	cNode, cHub := net.Pipe()
	n := &Node{
		logger: log.New(io.Discard, "", 0),
		peer:   rpc.New("n", cNode),
		state:  newState(),
	}
	hp := rpc.New("h", cHub)
	hp.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		// Runtime registration also causes background inventory requests.
		if method != "mcp.call" && method != "mcp.tools" {
			return map[string]any{}, nil
		}
		return onReq(ctx, method, raw)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = n.peer.Serve(context.Background(), cNode)
	}()
	go func() {
		defer wg.Done()
		_ = hp.Serve(context.Background(), cHub)
	}()
	go func() {
		wg.Wait()
		close(done)
	}()

	t.Cleanup(func() {
		_ = cNode.Close()
		_ = cHub.Close()
		<-done
	})
	return &hubPipeLink{node: n, cNode: cNode, cHub: cHub, done: done}
}

func (l *hubPipeLink) drop() {
	_ = l.cHub.Close()
	_ = l.cNode.Close()
	<-l.done
}

func newTestRuntime(rh *RuntimeHost, sessionID string) *runtimeConn {
	rt := rh.reg.add(rpc.New("r", io.Discard))
	_, _ = rh.reg.hello(rt, runtimeHello{Runtime: "agy", Instance: "test"}, nil)
	if sessionID != "" {
		rh.reg.setSessions(rt, []proto.Session{{SessionID: sessionID}})
	}
	return rt
}

// Both incoming paths use a real rpc.Peer transport. Wait until the old
// hub has seen every call before dropping it, so pre-send redial cannot
// make the test pass. Keep the replacement offline for two full seconds.
func TestMCPRetryTwoSecondHubOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	rh := NewRuntimeHost("test", "")
	rt := newTestRuntime(rh, "s1")
	received := make(chan struct{}, 3)
	first := startSimulatedHubNode(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		received <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	first.node.residentCtx = ctx
	first.node.hubMCPWait.Store(true)
	rh.attach(first.node)
	var recovered atomic.Int32
	next := startSimulatedHubNode(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		recovered.Add(1)
		if method == "mcp.tools" {
			return map[string]any{"tools": []proto.Tool{{Name: "todo_list"}}}, nil
		}
		return proto.TextResult("recovered", false), nil
	})
	next.node.hubMCPWait.Store(true)
	type result struct {
		val any
		err error
	}
	results := make(chan result, 2)
	for _, method := range []string{"mcp.call", "mcp.tools"} {
		go func() {
			v, err := rh.request(ctx, rt, method, json.RawMessage(`{"name":"todo_list","session_id":"s1","args":{}}`))
			results <- result{v, err}
		}()
	}
	connCtx, endConn := context.WithCancel(ctx)
	defer endConn()
	client, server := net.Pipe()
	defer client.Close()
	client.SetDeadline(time.Now().Add(8 * time.Second))
	go first.node.serveSock(connCtx, server)
	if err := json.NewEncoder(client).Encode(sockRequest{Kind: "mcp.call", Name: "agents_list", Args: json.RawMessage(`{}`), WaitUpdates: true}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		select {
		case <-received:
		case <-ctx.Done():
			t.Fatal("calls did not reach first hub")
		}
	}
	rh.detach(first.node)
	first.drop()
	endConn()
	select {
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	rh.attach(next.node)
	var res proto.ToolResult
	if err := json.NewDecoder(client).Decode(&res); err != nil || res.IsError || len(res.Content) != 1 || res.Content[0].Text != "recovered" {
		t.Fatalf("resident socket: %+v %v", res, err)
	}
	for range 2 {
		select {
		case r := <-results:
			raw, _ := json.Marshal(r.val)
			if r.err != nil || !(strings.Contains(string(raw), "recovered") || strings.Contains(string(raw), "todo_list")) {
				t.Fatalf("runtime: %s %v", raw, r.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if got := recovered.Load(); got != 3 {
		t.Fatalf("replacement received %d calls, want 3", got)
	}
}

func TestMCPRetryNonIdempotentWriteNotReplayedAfterSend(t *testing.T) {
	for _, name := range []string{"lark_send", "mail_send", "task_plan", "todo_create", "agent_send", "report_to_supervisor", "unknown_extension"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			rh := NewRuntimeHost("test", "")
			rt := newTestRuntime(rh, "s1")
			var executions atomic.Int32
			executed := make(chan struct{})
			old := startSimulatedHubNode(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
				executions.Add(1)
				close(executed)
				<-ctx.Done()
				return nil, ctx.Err()
			})
			rh.attach(old.node)
			next := startSimulatedHubNode(t, func(context.Context, string, json.RawMessage) (any, error) {
				executions.Add(1)
				return proto.TextResult("duplicate", false), nil
			})
			done := make(chan error, 1)
			go func() {
				raw, _ := json.Marshal(map[string]any{"name": name, "session_id": "s1", "args": map[string]any{}})
				_, err := rh.request(ctx, rt, "mcp.call", raw)
				done <- err
			}()
			select {
			case <-executed:
			case <-ctx.Done():
				t.Fatal("write never reached hub")
			}
			rh.attach(next.node) // replacement already available when the response is lost
			rh.detach(old.node)
			old.drop()
			if err := <-done; !errors.Is(err, rpc.ErrDropped) || executions.Load() != 1 {
				t.Fatalf("err=%v, executions=%d, want dropped and exactly one", err, executions.Load())
			}
		})
	}
}

func TestMCPRetryOnlyLocalPreSendProofPermitsWrites(t *testing.T) {
	rh := NewRuntimeHost("test", "")
	link := startSimulatedHubNode(t, func(context.Context, string, json.RawMessage) (any, error) { return nil, nil })
	rh.attach(link.node)
	for _, first := range []error{rpc.NotSent(rpc.ErrClosed), rpc.ErrSuspended, rpc.ErrDropped, io.EOF, &rpc.Error{Code: "node_restarting", Message: "restarting"}} {
		calls := 0
		err := rh.callHubMCP(t.Context(), false, func(*Node) error {
			calls++
			if calls == 1 {
				return first
			}
			return nil
		})
		if first == rpc.ErrSuspended || errors.Is(first, rpc.ErrNotSent) {
			if err != nil || calls != 2 {
				t.Fatalf("pre-send %v: err=%v attempts=%d", first, err, calls)
			}
		} else if err != first || calls != 1 {
			t.Fatalf("ambiguous %v: err=%v attempts=%d", first, err, calls)
		}
	}
	rh.detach(link.node)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := rh.callHubMCP(ctx, true, func(*Node) error { t.Fatal("called while offline"); return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestMCPRetrySocketWriteLostResponse(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	rh := NewRuntimeHost("test", "")
	started := make(chan struct{})
	var executions atomic.Int32
	old := startSimulatedHubNode(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		executions.Add(1)
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	old.node.residentCtx = ctx
	rh.attach(old.node)
	next := startSimulatedHubNode(t, func(context.Context, string, json.RawMessage) (any, error) {
		executions.Add(1)
		return proto.TextResult("duplicate", false), nil
	})
	client, server := net.Pipe()
	defer client.Close()
	client.SetDeadline(time.Now().Add(4 * time.Second))
	go old.node.serveSock(ctx, server)
	if err := json.NewEncoder(client).Encode(sockRequest{Kind: "mcp.call", Name: "mail_send", AwayOK: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	rh.attach(next.node)
	old.drop()
	var result proto.ToolResult
	if err := json.NewDecoder(client).Decode(&result); err != nil || !result.IsError || executions.Load() != 1 {
		t.Fatalf("expected ambiguous error, never away or replay: %+v, %v, writes=%d", result, err, executions.Load())
	}
}

func TestMCPRetryWriteWaitsForFirstSend(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	rh := NewRuntimeHost("test", "")
	rt := newTestRuntime(rh, "s1")
	var count atomic.Int32
	call := func(context.Context, string, json.RawMessage) (any, error) {
		count.Add(1)
		return proto.TextResult("sent", false), nil
	}
	old := startSimulatedHubNode(t, call)
	rh.attach(old.node)
	old.drop() // still published, but the local writer can prove ErrNotSent
	next := startSimulatedHubNode(t, call)
	done := make(chan error, 1)
	go func() {
		_, err := rh.request(ctx, rt, "mcp.call", json.RawMessage(`{"name":"mail_send","args":{},"session_id":"s1"}`))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("write failed before reconnect: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	rh.attach(next.node)
	if err := <-done; err != nil || count.Load() != 1 {
		t.Fatalf("expected one delivery, got %d, %v", count.Load(), err)
	}
}
