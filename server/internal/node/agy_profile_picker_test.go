package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Connect the real Hub picker to the fixture node. All hub state and requests stay in memory.
type agyPickerHub struct {
	assistant.Hub
	node *Node
}

// Use the Hub's real model-settings save path with a test-only settings store.
type agyPickerSettings struct {
	assistant.Store
	entries sync.Map
}

func (s *agyPickerSettings) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := s.entries.Load(key)
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw.([]byte), out)
}
func (s *agyPickerSettings) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err == nil {
		s.entries.Store(key, raw)
	}
	return err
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
	store := &agyPickerSettings{}
	// A fixture-only managed entry on another machine must not shadow either saved profile.
	var collisions []map[string]any
	for _, name := range []string{"agy-pro", "agy-ultra"} {
		collisions = append(collisions, map[string]any{"name": name, "kind": "api", "api": "responses", "share": "selected", "scope_machines": []string{"other"}})
	}
	if err := store.PutSetting(t.Context(), "launchers.managed", collisions); err != nil {
		t.Fatal(err)
	}
	picker := assistant.New(assistant.Options{Hub: agyPickerHub{node: n}, Store: func() assistant.Store { return store }})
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
		saved := httptest.NewRecorder()
		body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.%s"}`, len(selected), l.Name)
		picker.ServeHTTP(saved, httptest.NewRequest("PUT", "/api/v1/model-config/purposes/assistant", strings.NewReader(body)))
		var result struct{ Purpose assistant.ModelPurpose }
		if saved.Code != 200 || json.Unmarshal(saved.Body.Bytes(), &result) != nil || result.Purpose.Effective.Provider != "launcher."+l.Name {
			t.Fatalf("save %s: %d %s", l.Name, saved.Code, saved.Body)
		}
		chosen := strings.TrimPrefix(result.Purpose.Effective.Provider, "launcher.")
		before := len(rt.got("session.start"))
		if _, err := nodeCall(t, n, "assistant.send", map[string]string{"launcher": chosen, "text": "fixture task", "cwd": filepath.Join(n.home, ".persona", "assistant", l.Name)}); err != nil {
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
		t.Logf("picker -> Hub save %s -> first session.start launcher=%s assistant=%t HOME=%s", l.Name, p.Launcher, p.Assistant, p.Env["HOME"])
		selected[l.Name] = true
	}
	if len(selected) != 2 {
		t.Fatalf("missing profile in picker: %s", response.Body.String())
	}
}
