package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type privacyHub struct {
	*fakeHub
	phoneCalls int
}

func (f *privacyHub) AppCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == assistantwire.AppPhone {
		f.phoneCalls++
		if p.Method == assistantwire.PhoneTools {
			return json.Marshal(map[string]any{"tools": []proto.Tool{{Name: "phone_contacts"}}})
		}
		return json.Marshal(proto.TextResult("phone result", false))
	}
	return f.fakeHub.AppCall(ctx, p)
}

type privacyExt struct {
	guestExt
	lark proto.AssistantLark
}

func (e *privacyExt) AgentTools(_ context.Context, assistant bool) ([]proto.Tool, []proto.Tool) {
	agents := []proto.Tool{{Name: "mail_search"}}
	if assistant {
		return agents, []proto.Tool{{Name: "lark_chats"}, {Name: "computer_run"}}
	}
	return agents, nil
}
func (e *privacyExt) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	if name == "mail_search" {
		e.called = append(e.called, name)
		return proto.TextResult("mail result", false), true
	}
	if !assistant {
		return proto.ToolResult{}, false
	}
	return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
}
func (e *privacyExt) AssistantLark(context.Context) (proto.AssistantLark, error) {
	e.called = append(e.called, "assistant.lark")
	return e.lark, nil
}

func privacyService(t *testing.T) (*Service, *fleetDevs, *privacyHub, *privacyExt) {
	t.Helper()
	f := &privacyHub{fakeHub: newFakeHub().withMachine()}
	f.hello.Assistant.Machines = []string{"server", "twin", "other", "work"}
	f.hello.Models.InboxAgentMachine = "twin"
	d := newFleetDevs()
	for _, id := range f.hello.Assistant.Machines {
		d.add(id, id)
	}
	d.machines["work"].trust = "work"
	s := New(Options{Hub: f, Devices: d, Logf: t.Logf})
	e := &privacyExt{}
	s.SetExtensions(e)
	return s, d, f, e
}
func privacyRequest(t *testing.T, s *Service, machine, method string, p any) any {
	t.Helper()
	raw, _ := json.Marshal(p)
	out, handled, err := s.NodeRequest(context.Background(), machine, method, raw)
	if err != nil || !handled {
		t.Fatalf("%s: %v handled=%v", method, err, handled)
	}
	return out
}
func privacyTools(t *testing.T, s *Service, machine, session string, assistant bool) []string {
	t.Helper()
	out := privacyRequest(t, s, machine, "mcp.tools", map[string]any{"session_id": session, "assistant": assistant})
	var names []string
	for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
		names = append(names, tool.Name)
	}
	return names
}
func privacyCall(t *testing.T, s *Service, machine, session, name string, assistant bool) proto.ToolResult {
	t.Helper()
	return privacyRequest(t, s, machine, "mcp.call", map[string]any{"session_id": session, "name": name, "assistant": assistant, "args": map[string]any{}}).(proto.ToolResult)
}

func TestAssistantMachineAuthorization(t *testing.T) {
	s, d, _, ext := privacyService(t)
	ctx := context.Background()
	d.setSessions("server", []proto.Session{
		{SessionID: "main", Cwd: "/home/u/.persona/assistant"},
		{SessionID: "health", Cwd: "/home/u/.persona/health"},
		{SessionID: "pane", Cwd: "/home/u/.persona/assistant", PaneID: "pane-1"},
		{SessionID: "ordinary", Cwd: "/code/example"},
	})
	for _, test := range []struct {
		machine, session string
		allowed          bool
	}{
		{"server", "main", true}, {"server", "health", true}, {"server", "", true},
		{"server", "proc-starting", true}, {"twin", "starting-twin", true},
		{"server", "pane", false}, {"server", "ordinary", false},
		{"other", "", false}, {"other", "main", false}, {"work", "main", false},
	} {
		t.Run(test.machine+"/"+test.session, func(t *testing.T) {
			names := privacyTools(t, s, test.machine, test.session, true)
			if got := slices.Contains(names, "kb_search"); got != test.allowed {
				t.Fatalf("assistant tools=%v: %v", got, names)
			}
			res := privacyCall(t, s, test.machine, test.session, "lark_chats", true)
			if res.IsError == test.allowed {
				t.Fatalf("call=%+v", res)
			}
			raw, _ := json.Marshal(map[string]any{"session_id": test.session})
			for _, method := range []string{"assistant.context", "assistant.model"} {
				out, handled, err := s.NodeAnswer(ctx, test.machine, method, raw)
				if err != nil || !handled {
					t.Fatalf("%s: %v", method, err)
				}
				data, _ := json.Marshal(out)
				if !test.allowed && string(data) != "{}" && string(data) != `{"text":""}` {
					t.Fatalf("%s leaked %s", method, data)
				}
				if test.allowed && method == "assistant.context" && out.(ContextResult).Text == "" {
					t.Fatal("missing assistant context")
				}
			}
		})
	}
	ext.lark = proto.AssistantLark{
		Rules:      []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "confirm"}},
		CLI:        &proto.LarkCLI{Bin: "/opt/lark/bin/lark-cli", Profile: "manager-profile"},
		Prefer:     "cli",
		Gates:      []proto.CommandGate{{Command: "gated", Secret: []string{"GATED_TOKEN"}}},
		MCPServers: []proto.AssistantMCPServer{{ID: "ext", Command: "ext-mcp"}},
	}
	if got, err := s.assistantLark(ctx, "server"); err != nil || !reflect.DeepEqual(got, ext.lark) {
		t.Fatalf("assistant's machine: %+v %v", got, err)
	}
	// Another personal machine: the rules and lark-cli's name for its gate (#5479); never the command gates, the
	// extensions' MCP servers or the manager computer's profile.
	want := proto.AssistantLark{Rules: ext.lark.Rules, CLI: &proto.LarkCLI{Bin: "lark-cli"}}
	if got, err := s.assistantLark(ctx, "other"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("other machine: %+v %v", got, err)
	}
	ext.lark.CLI = &proto.LarkCLI{} // the default name stays the default, not filepath.Base's "."
	if got, _ := s.assistantLark(ctx, "other"); got.CLI == nil || got.CLI.Bin != "" {
		t.Fatalf("other machine, default bin: %+v", got.CLI)
	}
	before := len(ext.called)
	if got, err := s.assistantLark(ctx, "work"); err != nil || !reflect.DeepEqual(got, proto.AssistantLark{}) || len(ext.called) != before {
		t.Fatalf("work machine: %+v %v", got, err)
	}
}

func TestWorkMachineToolsDeniedAtExecution(t *testing.T) {
	s, _, f, e := privacyService(t)
	for _, hint := range []bool{false, true} {
		names := privacyTools(t, s, "work", "ordinary", hint)
		if !slices.Contains(names, "report_to_supervisor") {
			t.Fatal("work agent lost its supervisor tool")
		}
		for _, name := range []string{"phone_contacts", "mail_search", "lark_chats", "computer_run", "kb_search", "agents_list"} {
			if slices.Contains(names, name) {
				t.Fatalf("work machine lists %s", name)
			}
			if res := privacyCall(t, s, "work", "ordinary", name, hint); !res.IsError {
				t.Fatalf("work machine called %s", name)
			}
		}
	}
	if f.phoneCalls != 0 || len(e.called) != 0 {
		t.Fatalf("denied request reached phone/extension: %d %v", f.phoneCalls, e.called)
	}
	for _, trust := range []string{"", "personal"} {
		t.Run("personal="+trust, func(t *testing.T) {
			s, d, _, _ := privacyService(t)
			d.machines["other"].trust = trust
			for _, name := range []string{"phone_contacts", "mail_search"} {
				if !slices.Contains(privacyTools(t, s, "other", "ordinary", false), name) {
					t.Fatalf("missing %s", name)
				}
				if res := privacyCall(t, s, "other", "ordinary", name, false); res.IsError {
					t.Fatalf("%s: %+v", name, res)
				}
			}
		})
	}
}

func TestExplicitAssistantStartAuthority(t *testing.T) {
	s, _, _, _ := privacyService(t)
	ctx := context.Background()
	if s.assistantCaller(ctx, "other", "") {
		t.Fatal("unconfigured machine authorized")
	}
	finish := s.beginAssistantStart("other")
	if !s.assistantCaller(ctx, "other", "") {
		t.Fatal("explicit start cannot bootstrap")
	}
	s.originSet(ctx, "other", "started", OriginUser, "", "")
	finish()
	if s.assistantCaller(ctx, "other", "") || !s.assistantCaller(ctx, "other", "started") {
		t.Fatal("start authority not scoped to the recorded session")
	}
	s.origins.m["backfilled"] = &convOrigin{MachineID: "other", By: originByBackfill}
	if s.assistantCaller(ctx, "other", "backfilled") {
		t.Fatal("node-derived backfill grants authority")
	}
}

func TestAssistantSettingsRejectWorkMachine(t *testing.T) {
	s, _, f, _ := privacyService(t)
	f.sessions["work"] = nil
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"machine_id":"work"}`))
		r.Header.Set(RoleHeader, "full")
		r.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "assistant-start.work_machine") {
			t.Fatalf("%s: %d %s", lang, w.Code, w.Body)
		}
	}
	if got := s.effective(context.Background(), Settings{MachineID: "work"}).MachineID; got != "server" {
		t.Fatalf("persisted work placement: %s", got)
	}
	// During propagation either trusted configuration can tighten access.
	f.hello.Assistant.WorkMachines = []string{"other"}
	if !s.isWorkMachine("other") {
		t.Fatal("new hub restriction lost to stale devices")
	}
}

func TestAssistantToolsBeforeMachineHomeReported(t *testing.T) {
	s, d, _, _ := privacyService(t)
	ctx := context.Background()
	d.machines["server"].home = ""
	d.setSessions("server", []proto.Session{
		{SessionID: "main", Cwd: "/Users/alice/.persona/assistant"},
		{SessionID: "custom", Cwd: "/opt/custom-state/assistant"},
		{SessionID: "ordinary", Cwd: "/code/example"},
	})

	// Standard .persona/assistant path must still be recognized as an assistant session even before
	// node.info populates Home, so mcp.tools never downgrades running chats to agent tools.
	names := privacyTools(t, s, "server", "main", true)
	if !slices.Contains(names, "task_plan") || !slices.Contains(names, "persona_settings") {
		t.Fatalf("standard assistant lost tools before Home was reported: %v", names)
	}
	if slices.Contains(names, "report_to_supervisor") {
		t.Fatalf("standard assistant got downgraded to agent tools: %v", names)
	}

	// For a custom PERSONA_HOME whose path cannot be matched without Home/DataDir, tool discovery must
	// return a retryable error rather than caching a downgraded agent tool list under the new cursor.
	cursor, _ := s.mcpChanges.snapshot()
	s.mcpChanges.notify()
	pending := s.sessionMCPToolsSince(ctx, "server", "custom", true, false, cursor)
	if pending["error"] == nil || pending["revision"] != nil || pending["tools"] != nil {
		t.Fatalf("custom assistant before Home was reported got cached instead of erroring: %+v", pending)
	}
	d.machines["server"].home = "/Users/alice"
	d.machines["server"].dataDir = "/opt/custom-state"
	recovered := s.sessionMCPToolsSince(ctx, "server", "custom", true, false, cursor)
	if recovered["error"] != nil || recovered["revision"] == nil {
		t.Fatalf("custom assistant did not recover after Home/DataDir arrived: %+v", recovered)
	}
	var got []string
	for _, tool := range recovered["tools"].([]proto.Tool) {
		got = append(got, tool.Name)
	}
	if !slices.Contains(got, "task_plan") || slices.Contains(got, "report_to_supervisor") {
		t.Fatalf("custom assistant tools after recovery: %v", got)
	}

	// Once Home is known, ordinary coding agents remain strictly denied assistant tools.
	ord := privacyTools(t, s, "server", "ordinary", true)
	if slices.Contains(ord, "task_plan") || !slices.Contains(ord, "report_to_supervisor") {
		t.Fatalf("ordinary agent tools = %v", ord)
	}
}
