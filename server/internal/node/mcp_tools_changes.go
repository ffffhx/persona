package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A watch cursor is not caller identity. Always use the node's current resolution
// and discard the cursor when an initially unknown pane becomes identifiable.
func mcpToolsParams(input json.RawMessage, session, pane string, assistant, guest bool) proto.MCPToolsRequest {
	var cursor struct {
		Revision string `json:"revision"`
		Session  string `json:"session"`
	}
	_ = json.Unmarshal(input, &cursor)
	params := proto.MCPToolsRequest{Assistant: assistant, Guest: guest}
	if session != "" || pane != "" {
		params.SessionID = &session
	}
	if cursor.Session == session {
		params.Revision = cursor.Revision
	}
	return params
}

// A host snapshot can identify an ordinary shell even when no session is bound.
// Hosts without a matching pane entry get one chance to resolve it on reconnect.
func (n *Node) listedShellPane(pane string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.layouts[host.ParsePane(pane).Kind].panes {
		if p.PaneID == pane {
			return p.Agent == ""
		}
	}
	return false
}

func (n *Node) discoverMCPTools(ctx context.Context, req sockRequest, session string, assistant bool) any {
	for first := true; ; first = false {
		if session == "" && !assistant {
			session = n.paneCaller(req.Pane)
		}
		guest := req.Guest || n.guestOf(session) != nil
		params := mcpToolsParams(req.Input, session, req.Pane, assistant, guest)
		if params.EmptyCallerSession() {
			params.RecheckPane = first && !n.listedShellPane(req.Pane)
			if !params.RecheckPane {
				params.SessionID = nil // a known shell, or the pane still has no identity
			}
		}
		params.ToolSet = req.ToolSet
		var res map[string]any
		err := n.peer.Call(ctx, "mcp.tools", params, &res)
		if err == nil {
			if res == nil {
				res = map[string]any{}
			}
			res["session"] = session
			return res
		}
		var remote *rpc.Error
		if params.RecheckPane && errors.As(err, &remote) && remote.Code == proto.CodeRecheckMCPPane {
			// Give an in-flight inventory one discovery retry interval. A still
			// unknown caller then gets the ordinary anonymous list.
			select {
			case <-time.After(500 * time.Millisecond):
				continue
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		return map[string]any{"tools": []proto.Tool{}, "error": err.Error()}
	}
}
