package extmgr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/lark"
	"github.com/nwverse/persona/server/internal/proto"
)

// With only lark-cli in hub.json (docs/plans/plan-lark-cli.md), the assistant's machine learns how to run it, and there is
// no gateway token to hand out (asking the Lark gateway would fail: it is not configured). A node's assistant.lark is the
// assistant's (its fleet_tools.go gives it to its own machine only); what it hands over is the extensions' answer.
func TestAssistantLarkWithLarkCLIOnly(t *testing.T) {
	needsLarkCLI(t)
	h := newTestManager(t)
	h.cfg.Lark = lark.Config{CLI: &lark.CLIConfig{Bin: "/opt/lark/bin/lark-cli", Profile: "work"}, Prefer: "cli"}
	h.cfg.ConnectorGate = []connector.Rule{{Connector: "lark", Action: "CLI /im/+messages-send", Decision: "allow"}}
	h.cfg.LarkGate = []proto.LarkRule{{Method: "CLI", Path: "/docs/**", Action: "deny"}}
	got, err := h.AssistantLark(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.CLI == nil || got.CLI.Bin != "/opt/lark/bin/lark-cli" || got.CLI.Profile != "work" || got.Prefer != "cli" {
		t.Fatalf("lark-cli config not passed on: %+v", got)
	}
	// connector_gate's lark rules first, then the older lark_gate ones.
	if want := []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "allow"}, h.cfg.LarkGate[0]}; !reflect.DeepEqual(got.Rules, want) {
		t.Fatalf("rules: %+v, want %+v", got.Rules, want)
	}
	if len(got.Gates) != 0 {
		t.Fatalf("no plugin, no gated command: %+v", got.Gates)
	}
}

type larkxInboxStub struct {
	stateConnector
}

func (larkxInboxStub) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapInbox}}
}
func (larkxInboxStub) Collect(context.Context) ([]connector.InboxThing, error) { return nil, nil }
func (larkxInboxStub) Reply(context.Context, connector.InboxReply) error       { return nil }

// P1-01 regression: when larkx is registered in the real connector registry as the active Lark
// gateway, larkcli suppresses IM chat collection (avoiding duplicate DMs) while keeping watched
// document comment polling active, preserves explicit lark.prefer="cli", and falls back to larkcli
// IM collection whenever larkx is offline, disabled, or has FeedInbox turned off.
func TestLarkCLISuppressesIMChatWhenLarkXGatewayIsActiveAndKeepsDocComments(t *testing.T) {
	needsLarkCLI(t)
	realBin, err := filepath.Abs(filepath.Join("..", "modules", "lark", "larkcli", "testdata", "fake-lark-cli.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "fake-lark-cli-wrapper.sh")
	script := "#!/bin/sh\nset -eu\ncase \" $* \" in\n" +
		"  *\" +list-comments \"*) exec env LARKCLI_FAKE_SCENARIO=comments " + realBin + " \"$@\" ;;\n" +
		"  *) exec env LARKCLI_FAKE_SCENARIO=inbox " + realBin + " \"$@\" ;;\n" +
		"esac\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	type poller interface {
		Poll(context.Context) (bool, error)
	}
	collectKinds := func(t *testing.T, prefer string, gwState string, gwEnabled, gwFeedInbox bool) map[string]int {
		t.Helper()
		h := newTestManager(t)
		h.cfg.Lark = lark.Config{
			CLI:    &lark.CLIConfig{Bin: fakeBin, Profile: "example"},
			Prefer: prefer,
		}
		h.connectors = connector.NewRegistry(nil)
		if err := h.addConnector(larkxInboxStub{stateConnector{id: "larkx", state: gwState}}); err != nil {
			t.Fatal(err)
		}
		if !gwEnabled {
			if err := h.connectors.SetEnabled("larkx", false); err != nil {
				t.Fatal(err)
			}
		}
		if !gwFeedInbox {
			if err := h.connectors.SetFeed("larkx", connector.FeedInbox, false); err != nil {
				t.Fatal(err)
			}
		}
		lc := h.newLarkCLIConnector("example")
		if err := h.addConnector(lc); err != nil {
			t.Fatal(err)
		}
		if err := lc.SetOptions(json.RawMessage(`{"documents":["https://example.feishu.cn/docx/doc_example"]}`)); err != nil {
			t.Fatal(err)
		}
		p, ok := lc.(poller)
		if !ok {
			t.Fatal("larkcli connector does not expose Poll")
		}
		moved, err := p.Poll(context.Background())
		if err != nil || !moved {
			t.Fatalf("Poll(prefer=%q state=%q enabled=%v feed=%v) = moved=%v err=%v", prefer, gwState, gwEnabled, gwFeedInbox, moved, err)
		}
		in, ok := connector.As[connector.Inbox](lc)
		if !ok {
			t.Fatal("larkcli connector does not implement connector.Inbox")
		}
		things, err := in.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for _, thing := range things {
			counts[thing.Kind]++
		}
		return counts
	}

	// Case 1: larkx active & healthy with default prefer ("") -> suppress IM DMs/mentions, keep doc comments.
	counts := collectKinds(t, "", connector.StateOK, true, true)
	if counts["dm"] != 0 || counts["mention"] != 0 || counts["doc"] != 1 {
		t.Fatalf("active larkx should suppress IM chat and keep doc comments, got kinds=%v", counts)
	}

	// Case 2: explicit prefer="cli" -> larkcli keeps collecting IM DMs alongside doc comments.
	counts = collectKinds(t, "cli", connector.StateOK, true, true)
	if counts["dm"] == 0 || counts["doc"] != 1 {
		t.Fatalf("prefer=cli should allow IM DMs and doc comments, got kinds=%v", counts)
	}

	// Case 3: larkx unauthenticated/offline -> fallback allows larkcli IM DMs alongside doc comments.
	counts = collectKinds(t, "", connector.StateNotSignedIn, true, true)
	if counts["dm"] == 0 || counts["doc"] != 1 {
		t.Fatalf("offline larkx should fall back to larkcli IM DMs, got kinds=%v", counts)
	}

	// Case 4: larkx healthy but FeedInbox turned off -> fallback allows larkcli IM DMs.
	counts = collectKinds(t, "", connector.StateOK, true, false)
	if counts["dm"] == 0 || counts["doc"] != 1 {
		t.Fatalf("larkx with FeedInbox=false should fall back to larkcli IM DMs, got kinds=%v", counts)
	}
}
