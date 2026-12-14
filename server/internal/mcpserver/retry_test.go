package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func toolCallReq(name string) request {
	params, _ := json.Marshal(map[string]any{"name": name, "arguments": map[string]any{}})
	return request{JSONRPC: "2.0", ID: json.RawMessage(`99`), Method: "tools/call", Params: params}
}

// TestMCPServerRetriesReadOnlyOnTransientHubBlip verifies that read-only
// tools automatically recover when the local node returns socket EOF or "Persona hub error: rpc: connection closed"
// during a brief Hub restart.
func TestMCPServerRetriesReadOnlyOnTransientHubBlip(t *testing.T) {

	for _, tool := range []string{"agents_list", "todo_list", "todo_get", "kb_search"} {
		t.Run(tool+"/hub_rpc_closed", func(t *testing.T) {
			attempts := fakeNode(t, func(n int) ([]byte, error) {
				if n <= 2 {
					b, _ := json.Marshal(proto.TextResult("Persona hub error: rpc: connection closed", true))
					return b, nil
				}
				b, _ := json.Marshal(proto.TextResult("ok:"+tool, false))
				return b, nil
			})
			res, rerr := handle(context.Background(), "test", toolCallReq(tool))
			if rerr != nil {
				t.Fatalf("unexpected rpc error: %+v", rerr)
			}
			m := res.(map[string]any)
			if m["isError"] == true || !strings.Contains(fmt.Sprint(m["content"]), "ok:"+tool) {
				t.Fatalf("%s did not recover: %#v", tool, res)
			}
			if *attempts != 3 {
				t.Fatalf("%s attempts = %d, want 3", tool, *attempts)
			}
		})

		t.Run(tool+"/socket_eof", func(t *testing.T) {
			attempts := fakeNode(t, func(n int) ([]byte, error) {
				if n == 1 {
					return nil, errors.New("node closed connection: EOF")
				}
				b, _ := json.Marshal(proto.TextResult("eof-recovered:"+tool, false))
				return b, nil
			})
			res, rerr := handle(context.Background(), "test", toolCallReq(tool))
			if rerr != nil {
				t.Fatalf("unexpected rpc error: %+v", rerr)
			}
			m := res.(map[string]any)
			if m["isError"] == true || !strings.Contains(fmt.Sprint(m["content"]), "eof-recovered:"+tool) {
				t.Fatalf("%s did not recover after EOF: %#v", tool, res)
			}
			if *attempts != 2 {
				t.Fatalf("%s attempts = %d, want 2", tool, *attempts)
			}
		})
	}
}

// TestMCPServerDoesNotReplayNonIdempotentWriteAfterSend guarantees side-effecting write tools
// (Feishu send, mail send, task creation, agent send, unknown tools) are NEVER replayed on post-send
// transport errors or "Persona hub error: rpc: connection closed".
func TestMCPServerDoesNotReplayNonIdempotentWriteAfterSend(t *testing.T) {

	for _, tool := range []string{"lark_send", "mail_send", "task_plan", "todo_create", "agent_send", "notify_user", "report_to_supervisor", "unknown_write"} {
		t.Run(tool+"/hub_rpc_closed", func(t *testing.T) {
			attempts := fakeNode(t, func(n int) ([]byte, error) {
				b, _ := json.Marshal(proto.TextResult("Persona hub error: rpc: connection closed", true))
				return b, nil
			})
			res, rerr := handle(context.Background(), "test", toolCallReq(tool))
			if rerr != nil {
				t.Fatalf("unexpected rpc error: %+v", rerr)
			}
			m := res.(map[string]any)
			if m["isError"] != true {
				t.Fatalf("%s should return isError=true, got %#v", tool, res)
			}
			if *attempts != 1 {
				t.Fatalf("%s was replayed %d times after send; MUST be 1!", tool, *attempts)
			}
		})

		t.Run(tool+"/socket_eof", func(t *testing.T) {
			attempts := fakeNode(t, func(n int) ([]byte, error) {
				return nil, errors.New("node closed connection: EOF")
			})
			res, rerr := handle(context.Background(), "test", toolCallReq(tool))
			if rerr != nil {
				t.Fatalf("unexpected rpc error: %+v", rerr)
			}
			m := res.(map[string]any)
			if m["isError"] != true || !strings.Contains(fmt.Sprint(m["content"]), "may have run") {
				t.Fatalf("%s should report may-have-run error, got %#v", tool, res)
			}
			if *attempts != 1 {
				t.Fatalf("%s was replayed %d times after socket EOF; MUST be 1!", tool, *attempts)
			}
		})
	}
}

// TestMCPServerRetriesNonIdempotentWriteOnPreSendErrNoNode verifies that when nothing was sent
// (ErrNoNode / standby away), even non-idempotent write tools safely wait and succeed once.
func TestMCPServerRetriesNonIdempotentWriteOnPreSendErrNoNode(t *testing.T) {

	attempts := fakeNode(t, func(n int) ([]byte, error) {
		if n < 3 {
			return nil, fmt.Errorf("%w: the node's manager is away", nodeclient.ErrNoNode)
		}
		b, _ := json.Marshal(proto.TextResult("lark-sent-once", false))
		return b, nil
	})
	res, rerr := handle(context.Background(), "test", toolCallReq("lark_send"))
	if rerr != nil {
		t.Fatalf("unexpected rpc error: %+v", rerr)
	}
	m := res.(map[string]any)
	if m["isError"] == true || !strings.Contains(fmt.Sprint(m["content"]), "lark-sent-once") {
		t.Fatalf("pre-send lark_send did not recover: %#v", res)
	}
	if *attempts != 3 {
		t.Fatalf("attempts = %d, want 3", *attempts)
	}
}
