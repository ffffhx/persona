package node

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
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
	// Omit session_id for anonymous discovery. A pane lookup that yielded ""
	// must be retried even if the manager has since received its first list.
	if session != "" || pane != "" {
		params.SessionID = &session
	}
	if cursor.Session == session {
		params.Revision = cursor.Revision
	}
	return params
}
