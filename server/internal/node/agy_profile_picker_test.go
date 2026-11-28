package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Connect the real Hub picker to the fixture node. All hub state and requests stay in memory.
type agyPickerHub struct {
	assistant.Hub
	node *Node
}

func (h agyPickerHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Assistant: assistant.Placement{MachineID: "fixture", Machines: []string{"fixture"}}}, nil
}

func (h agyPickerHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h agyPickerHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistant.DeviceDevicesList:
		return json.RawMessage(`{"devices":[{"id":"fixture","online":true,"reachable":true}]}`), nil
	case "launchers.list":
		result, err := h.node.handle(ctx, p.Method, p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	default:
		return nil, fmt.Errorf("unsupported fixture method %s", p.Method)
	}
}

func TestAgyAssistantPickerStartsSelectedProfile(t *testing.T) {
	withShellLaunchers(t, "agy", "agy-ultra", "agy-pro")
	n, hub := runtimeNode(t)
	assistantHub(hub)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	rt.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.start" {
			var p struct{ Launcher string }
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			return map[string]any{"session": map[string]string{"session_id": p.Launcher + "-fixture", "cwd": n.home, "status": "idle"}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	picker := assistant.New(assistant.Options{Hub: agyPickerHub{node: n}})
	response := httptest.NewRecorder()
	picker.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/machines/fixture/launchers?purpose=assistant", nil))
	var choices struct{ Launchers []proto.Launcher }
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &choices) != nil {
		t.Fatalf("picker: %d %s", response.Code, response.Body.String())
	}
	selected := map[string]bool{}
	for _, l := range choices.Launchers {
		if l.Name != "agy-pro" && l.Name != "agy-ultra" {
			continue
		}
		if !l.Assistant {
			t.Fatalf("not an assistant launcher: %+v", l)
		}
		before := len(rt.got("session.start"))
		if _, err := nodeCall(t, n, "assistant.send", map[string]string{"launcher": l.Name, "text": "fixture task", "cwd": filepath.Join(n.home, ".persona", "assistant", l.Name)}); err != nil {
			t.Fatal(err)
		}
		starts := rt.got("session.start")
		if len(starts) != before+1 {
			t.Fatalf("%s did not create one session", l.Name)
		}
		var p struct {
			Assistant bool
			Launcher  string
			Env       map[string]string
		}
		if json.Unmarshal(starts[before], &p) != nil || !p.Assistant || p.Launcher != l.Name || p.Env["HOME"] != filepath.Join(n.home, ".config", "herdr-app", "data", "antigravity-profiles", l.Name[4:], "home") {
			t.Fatalf("picker %s -> %s", l.Name, starts[before])
		}
		t.Logf("picker %s -> first session.start launcher=%s assistant=%t HOME=%s", l.Name, p.Launcher, p.Assistant, p.Env["HOME"])
		selected[l.Name] = true
	}
	if len(selected) != 2 {
		t.Fatalf("missing profile in picker: %s", response.Body.String())
	}
}
