package node

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const scopeGrantCommand = `lark-cli auth login --scope "im:chat:read drive:drive" --no-wait --json`

// A scope request goes to the manager whatever the permission mode, and the command itself is never let through.
func TestLarkScopeGrantAsksTheManager(t *testing.T) {
	needsLarkGate(t)
	for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
		for _, outcome := range []string{proto.LarkScopeGranted, proto.LarkScopeDeclined, proto.LarkScopeUnanswered} {
			t.Run(mode+"/"+outcome, func(t *testing.T) {
				n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, mode, false)
				reply := proto.LarkScopeGrantReply{Outcome: outcome, Scopes: []string{"im:chat:read"}, Note: "later"}
				fh.scopeGrant = &reply
				res := autoApproveCheck(t, n, work, scopeGrantCommand)
				if res.decision != "deny" || res.reason != larkgate.ScopeGrantResult(reply) {
					t.Fatalf("decision %q, reason %q", res.decision, res.reason)
				}
				if len(fh.scopeGrants) != 1 || fh.scopeGrants[0].SessionID != testThread ||
					!slices.Equal(fh.scopeGrants[0].Scopes, []string{"im:chat:read", "drive:drive"}) || len(fh.interactions()) != 0 {
					t.Fatalf("asked %+v, cards %d", fh.scopeGrants, len(fh.interactions()))
				}
			})
		}
	}
}

// Signing in, signing out and switching accounts never reach the manager.
func TestLarkScopeGrantKeepsAccountCommandsRefused(t *testing.T) {
	needsLarkGate(t)
	for _, command := range []string{
		"lark-cli auth login", "lark-cli auth login --domain all", "lark-cli auth login --device-code abc",
		"lark-cli auth logout", "lark-cli --profile other auth login --scope im:chat:read",
		"lark-cli profile use other", "lark-cli config init", scopeGrantCommand + "; lark-cli auth logout",
	} {
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
			n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, mode, false)
			if res := autoApproveCheck(t, n, work, command); res.decision != "deny" || len(fh.scopeGrants) != 0 || len(fh.interactions()) != 0 {
				t.Errorf("%s (%s): decision %q, requests %d, cards %d", command, mode, res.decision, len(fh.scopeGrants), len(fh.interactions()))
			}
		}
	}
}

func TestLarkScopeGrantConversationsThatMayNotAsk(t *testing.T) {
	needsLarkGate(t)
	for name, setup := range map[string]func(*Node){
		"inbox": func(n *Node) { n.processes.Session(testThread).origin = originInbox },
		"space": func(n *Node) { n.gates().markSpace(testThread) },
		"plan":  func(n *Node) { n.persistModes(testThread, proto.ModePlan, "") },
		"rule": func(n *Node) {
			n.editPolicy(func(c *proto.AssistantLark) {
				c.Rules = []proto.LarkRule{{Method: "CLI", Path: "/auth/login", Action: "deny"}}
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeDefault, false)
			setup(n)
			if res := autoApproveCheck(t, n, work, scopeGrantCommand); res.decision != "deny" || res.reason == "" || len(fh.scopeGrants) != 0 {
				t.Fatalf("decision %q (%s), requests %d", res.decision, res.reason, len(fh.scopeGrants))
			}
		})
	}
}

// A script's real lark-cli call takes the same way: asked by the manager, not executed.
func TestLarkScopeGrantFromTheRuntimeShim(t *testing.T) {
	needsLarkGate(t)
	n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	fh.scopeGrant = &proto.LarkScopeGrantReply{Outcome: proto.LarkScopeDeclined}
	for _, tc := range []struct {
		args string
		asks int
	}{{"auth login --scope im:chat:read", 1}, {"auth logout", 1}, {"auth login", 1}} {
		body, _ := json.Marshal(nodeproto.CLIInvocation{Args: strings.Fields(tc.args), Cwd: work})
		w := httptest.NewRecorder()
		n.serveLarkCLIApproval(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)), gateKey{command: "lark-cli", session: testThread}, "")
		var reply nodeproto.CLIApproval
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Allow || reply.Bin != "" || reply.Reason == "" || len(fh.scopeGrants) != tc.asks {
			t.Fatalf("%s: %+v %v, requests %d", tc.args, reply, err, len(fh.scopeGrants))
		}
	}
}
