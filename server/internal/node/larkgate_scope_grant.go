package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// larkScopeGrant hands an assistant conversation's `lark-cli auth login --scope …` to the manager, which asks the user
// on the phone and runs the authorization itself (extmgr/connector_scope_grant.go), and answers what to tell the model. The
// command is never let through, whatever the permission mode. local is false for a space, a remote runtime, a guest
// and an Inbox conversation, which may not ask.
func (n *Node) larkScopeGrant(ctx context.Context, cfg proto.AssistantLark, session string, scopes []string, local bool) string {
	mode, _ := n.modesOf(session)
	if !local || mode == proto.ModePlan || !n.isAssistantSession(session) || n.peer == nil {
		return "This conversation may not ask for more Lark permission scopes. Nothing was run. Tell the user which scopes are missing."
	}
	if larkgate.LarkDecision(cfg, larkgate.LarkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/auth/login"}) == "deny" {
		return "Adding Lark permission scopes is not allowed by the user's configuration. Nothing was run."
	}
	var reply proto.LarkScopeGrantReply
	err := n.peer.Call(ctx, proto.MethodLarkScopeGrant, proto.LarkScopeGrantRequest{SessionID: wireids.SessionID(session), Scopes: scopes}, &reply)
	if err != nil {
		n.logf("lark scope grant: %v", err)
		reply = proto.LarkScopeGrantReply{Outcome: proto.LarkScopeFailed}
	}
	return larkgate.ScopeGrantResult(reply)
}
