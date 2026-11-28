package assistant

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyHubSaveDispatchAndManualCheck(t *testing.T) {
	for _, name := range []string{"agy", "agy-pro", "agy-ultra"} {
		t.Run(name, func(t *testing.T) {
			s, f, _ := modelService(t)
			f.launcherList = []proto.Launcher{{Name: name, Agent: "agy", Source: "agy", Assistant: true}}
			putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: name, Kind: "api", API: "responses"}, Share: shareSelected, ScopeMachines: []string{"other"}})
			if s.launcherEverywhere(t.Context(), name) {
				t.Fatal("canonical launcher inherited managed scope")
			}
			if !slices.Contains(pickerNames(t, s, "assistant"), name) {
				t.Fatal("missing from picker")
			}
			w := modelRequest(s, "PUT", "assistant", fmt.Sprintf(`{"revision":0,"provider":"launcher.%s"}`, name))
			if w.Code != 200 {
				t.Fatalf("save: %d %s", w.Code, w.Body)
			}
			b, err := s.resolveModel(t.Context(), "assistant")
			if err != nil || b.Provider != launcherProvider(name) {
				t.Fatalf("read back saved binding: %+v %v", b, err)
			}
			if err := s.call(t.Context(), "server", DeviceAssistantSend, map[string]any{"launcher": strings.TrimPrefix(b.Provider, "launcher."), "text": "fixture"}, nil); err != nil {
				t.Fatal(err)
			}
			w = request(s, "POST", "/api/v1/launchers/"+name+"/check?machine=server&purpose=assistant", "")
			var result struct {
				Machine string
				Check   proto.LauncherCheck
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Machine != "server" || len(f.checkParams) != 1 {
				t.Fatalf("manual check bypassed node: %s", w.Body)
			}
		})
	}
}

func TestAgyHealthFollowsProfileAcrossRebind(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := t.Context()
	method, route := "POST", "/api/v1/launchers"
	bind := func(profile string) {
		t.Helper()
		body := fmt.Sprintf(`{"name":"team","agent":"agy","base_url":"https://fixture.invalid","model":"fixture","env":"export HOME='~/.config/herdr-app/data/antigravity-profiles/%s/home'"}`, profile)
		if w := request(s, method, route, body); w.Code != 200 {
			t.Fatalf("bind %s: %d %s", profile, w.Code, w.Body)
		}
		method, route = "PUT", "/api/v1/launchers/team"
	}
	bind("pro")
	reset := time.Now().Add(time.Hour)
	s.recordHealth(ctx, "limited", "team", healthResult{err: "usage limit reached", source: healthSourceCheck, resetsAt: &reset})
	s.recordHealth(ctx, "failing", "team", healthResult{err: "Pro failure", source: healthSourceCheck})
	ok := s.recordHealth(ctx, "healthy", "team", healthResult{ok: true, source: healthSourceCheck})
	late, _ := s.launcherHealth(ctx, "new", "team")
	bind("ultra")
	f.checks = map[string]proto.LauncherCheck{"server/team": {OK: true, Profile: "pro"}}
	if _, got := s.probeLauncherHealth(ctx, "server", "team"); got || len(f.checkParams) != 1 {
		t.Fatal("accepted old node catalog's Pro response for Ultra")
	}
	s.recordHealth(ctx, "new", "team", healthResult{ok: true, source: healthSourceCheck, observed: &late})
	for _, machine := range []string{"healthy", "limited", "new"} {
		if r, found := s.launcherHealth(ctx, machine, "team"); found || r.Profile != "ultra" {
			t.Fatalf("wrong account: %+v", r)
		}
		list := s.withHealth(ctx, machine, []ConfiguredLauncher{{Launcher: proto.Launcher{Name: "team"}}}, "")
		if len(list) != 1 || list[0].Health != nil {
			t.Fatalf("stale picker evidence: %+v", list)
		}
	}
	if got := s.healthRecords(ctx, "", ""); len(got) != 0 {
		t.Fatalf("stale records: %+v", got)
	}
	s.recordHealth(ctx, "healthy", "team", healthResult{err: "ultra failed", source: healthSourceCheck})
	s.health.loaded = false // reload the serialized records as after a restart
	bind("pro")
	if r, _ := s.launcherHealth(ctx, "healthy", "team"); r.State != healthOK || r.Profile != ok.Profile {
		t.Fatalf("lost Pro result: %+v", r)
	}
	if r, ok := s.launcherHealth(ctx, "failing", "team"); !ok || r.Error != "Pro failure" {
		t.Fatalf("lost independent failure: %+v", r)
	}
	if _, bad := s.launcherUnusable(ctx, "limited", "team"); !bad {
		t.Fatal("lost Pro quota")
	}
}

func TestAgyLateStartFailureRetainsOriginalProfile(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := t.Context()
	bind := func(method, route, profile string) {
		body := fmt.Sprintf(`{"name":"team","agent":"agy","base_url":"https://fixture.invalid","model":"fixture","env":"HOME=~/.config/herdr-app/data/antigravity-profiles/%s/home"}`, profile)
		if w := request(s, method, route, body); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	bind("POST", "/api/v1/launchers", "ultra")
	bind("PUT", "/api/v1/launchers/team", "pro")
	s.StartEnded(ctx, StartEnded{MachineID: "server", Launcher: "team", Code: proto.CodeLauncherMissing, Error: "fixture", Data: json.RawMessage(`{"where":"terminal","agy_profile":"ultra"}`)})
	if r, ok := s.launcherHealth(ctx, "server", "team"); ok {
		t.Fatalf("late Ultra failure charged to %s", r.Profile)
	}
	s.StartEnded(ctx, StartEnded{MachineID: "other", Launcher: "team", Error: "Ultra quota exhausted", Data: json.RawMessage(`{"agy_profile":"ultra"}`)})
	s.health.mu.Lock()
	rc := s.health.recheck[profileHealthKey("other", "team", "ultra")]
	s.health.mu.Unlock()
	if rc != nil {
		select {
		case <-rc.done:
		case <-time.After(3 * time.Second):
			t.Fatal("follow-up check did not finish")
		}
	}
	if r, found := s.launcherHealth(ctx, "other", "team"); found || len(f.checkParams) != 0 {
		t.Fatalf("stale failure probed new account: %+v, checks=%d", r, len(f.checkParams))
	}
	bind("PUT", "/api/v1/launchers/team", "ultra")
	if r, ok := s.launcherHealth(ctx, "server", "team"); !ok || r.Profile != "ultra" || r.Error != "fixture" {
		t.Fatalf("missing original failure: %+v", r)
	}
	if r, ok := s.launcherHealth(ctx, "other", "team"); !ok || r.Profile != "ultra" || r.Error != "Ultra quota exhausted" {
		t.Fatalf("lost Ultra failure: %+v", r)
	}

}

func TestAgyProtectionOnDefaultTaskStart(t *testing.T) {
	const message = "Ultra 正在保护期，暂时不接任务"
	ctx := t.Context()
	s, f := launcherFitHub(t)
	f.zshrc["box"] = []proto.Launcher{
		{Name: "agy-ultra", Agent: "agy", Source: "agy"}, {Name: "agy-pro", Agent: "agy", Source: "agy"},
	}
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.agy-ultra"})
	// The fixture node refuses just the protected account. Exercise the Hub's real
	// default resolution, failure bookkeeping and alternative launcher paths.
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MachineID = "server" })
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	data, _ := json.Marshal(map[string]string{"agy_profile": "ultra", "protected_until": until})
	f.onStart = func(f *fakeHub, params map[string]any) {
		f.failStart = nil
		if params["launcher"] == "agy-ultra" {
			f.failStart = &rpc.Error{Code: proto.CodeAgyProfileProtected, Message: message, Data: data}
		}
	}
	task := defaultsTask()
	task.MachinePolicy = machineFlexible
	id := "plan_protected"
	todo, err := s.createTodo(ctx, task.Title, task.Prompt, "conv1", id)
	if err != nil {
		t.Fatal(err)
	}
	task.TodoID = todo.ID
	plan := &TaskPlan{ID: id, Conversation: "conv1", State: planStarted, Tasks: []PlanTask{task}}
	if err := s.savePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	s.startPlanTask(id, plan.Conversation, 0, task, false)
	stored, err := s.loadPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	got := stored.Tasks[0]
	if got.Error != message || got.ErrorCode != "agy_profile_protected" || got.ErrorArgs["agy_profile"] != "ultra" || got.Reroute != nil {
		t.Fatalf("default Ultra failure: %+v", got)
	}
	for _, launcher := range []string{"", "agy-pro"} {
		args, _ := json.Marshal(map[string]string{"todo_id": todo.ID, "reason": "retry the failed start", "launcher": launcher})
		if _, err := s.toolTaskRetry(ctx, "conv1", args); !refusedWith(err, proto.CodeAgyProfileProtected) || err.Error() != message {
			t.Fatalf("assistant retry with launcher %q: %v", launcher, err)
		}
	}
	if starts := startsOf(f); len(starts) != 1 || starts[0]["launcher"] != "agy-ultra" {
		t.Fatalf("expected one default Ultra start, got %v", starts)
	}
	if _, found := s.launcherHealth(ctx, "box", "agy-ultra"); found || len(f.checkParams) != 0 {
		t.Fatal("profile protection triggered a launcher health failure or check")
	}
	// A failure from an older companion has no deadline. Even if the default
	// changes, rechecking that refusal must still go to the original launcher.
	if err := s.patchPlanTask(ctx, id, 0, func(pt *PlanTask) { delete(pt.ErrorArgs, "protected_until") }); err != nil {
		t.Fatal(err)
	}
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.agy-pro"})
	args, _ := json.Marshal(map[string]string{"todo_id": todo.ID, "reason": "recheck original profile"})
	if _, err := s.toolTaskRetry(ctx, "conv1", args); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "legacy refusal to be rechecked", func() bool { return s.taskStarting.Load() == 0 })
	if starts := startsOf(f); len(starts) != 2 || starts[1]["launcher"] != "agy-ultra" {
		t.Fatalf("legacy retry: %v", starts)
	}

	// Once the reported deadline is past, the supervisor can try the original
	// default again. The companion decides whether protection was extended.
	if err := s.patchPlanTask(ctx, id, 0, func(pt *PlanTask) {
		pt.ErrorArgs["protected_until"] = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.onStart, f.failStart = nil, nil
	f.mu.Unlock()
	args, _ = json.Marshal(map[string]string{"todo_id": todo.ID, "reason": "hold expired"})
	if _, err := s.toolTaskRetry(ctx, "conv1", args); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "original task to restart after expiry", func() bool {
		return s.taskStarting.Load() == 0 && len(todoNow(s, todo.ID).Agents) == 1
	})
	if starts := startsOf(f); len(starts) != 3 || starts[2]["launcher"] != "agy-ultra" {
		t.Fatalf("restart after expiry: %v", starts)
	}
	for _, launcher := range []string{"agy-pro", "claude"} {
		other := defaultsTask()
		other.Launcher = launcher
		if _, sid, err := s.startTaskAgent(ctx, &other, false); err != nil || sid == "" || other.Launcher != launcher {
			t.Fatalf("start with %s: session %q, launcher %q, error %v", launcher, sid, other.Launcher, err)
		}
	}
}

func TestAgyProtectionOnTaskCardFollowup(t *testing.T) {
	const sid = "agy-ultra-11111111-2222-3333-4444-555555555555"
	const message = "Ultra 正在保护期，暂时不接任务"
	ctx := t.Context()
	s, f := launcherFitHub(t)
	todo, err := s.createTodo(ctx, "existing Ultra task", "fixture", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "box", sid, todo.Title, "/work", "agy"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Agent: "agy", Launcher: "agy-ultra", Cwd: "/work", Status: proto.StatusIdle, TurnError: "interrupted turn"})
	f.failSend = &rpc.Error{Code: proto.CodeAgyProfileProtected, Message: message}
	for _, route := range []struct{ path, body string }{
		{"/api/v1/todos/" + todo.ID + "/retry", ""},
		{"/api/v1/assistant/conversations/conv1/route", fmt.Sprintf(`{"todo_id":%q,"text":"follow-up"}`, todo.ID)},
	} {
		status, body := serveJSON(t, s, "POST", route.path, "zh-Hans", route.body)
		if status != 409 || body["code"] != proto.CodeAgyProfileProtected || body["error"] != message {
			t.Fatalf("%s: %d %+v", route.path, status, body)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var sends []string
	for _, call := range f.calls {
		switch call.Method {
		case DeviceSessionStart, DeviceAssistantSend:
			t.Fatalf("unexpected fallback: %s %s", call.Method, call.Params)
		case DeviceSessionSend:
			var p struct {
				SessionID string `json:"session_id"`
				Text      string
			}
			if err := json.Unmarshal(call.Params, &p); err != nil {
				t.Fatal(err)
			}
			if p.SessionID != sid {
				t.Fatalf("wrong session: %s", call.Params)
			}
			sends = append(sends, p.Text)
		}
	}
	if !slices.Equal(sends, []string{continueText, "follow-up"}) {
		t.Fatalf("sent: %v", sends)
	}
}

func TestAgyProtectionOnLauncherCheck(t *testing.T) {
	const message = "Ultra 正在保护期，暂时不接任务"
	s, f, _ := modelService(t)
	f.checks = map[string]proto.LauncherCheck{"server/agy-ultra": {Profile: "ultra", Error: message, ErrorCode: proto.CodeAgyProfileProtected}}
	w := request(s, "POST", "/api/v1/launchers/agy-ultra/check?machine=server&purpose=assistant", "")
	var result struct{ Check proto.LauncherCheck }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Check.OK || result.Check.ErrorCode != proto.CodeAgyProfileProtected || result.Check.Error != message {
		t.Fatalf("manual check: %d %s", w.Code, w.Body)
	}
	if _, record := s.probeLauncherWithRetry(t.Context(), "server", "agy-ultra"); record || len(f.checkParams) != 2 {
		t.Fatal("automatic probe retried or treated the protection refusal as a health result")
	}
	ctx := t.Context()
	s.recordHealth(ctx, "server", "agy-ultra", healthResult{err: "earlier CLI failure", source: healthSourceCheck})
	for range 2 {
		if _, bad := s.launcherUnusableNow(ctx, "server", "agy-ultra"); bad {
			t.Fatal("stale health failure could reroute a start after a protected check")
		}
	}
	if len(f.checkParams) != 4 {
		t.Fatalf("policy checks: got %d total checks", len(f.checkParams))
	}
}

func TestAgyProtectionStopsScheduledFollowup(t *testing.T) {
	const sid = "agy-ultra-11111111-2222-3333-4444-555555555555"
	for _, source := range []string{"origin", "own", "new"} {
		t.Run(source, func(t *testing.T) {
			s, f, _ := modelService(t)
			s.runRetry = 5 * time.Millisecond
			f.launcherList = []proto.Launcher{{Name: "agy-ultra", Agent: "agy", Source: "agy", Assistant: true}}
			setModel(t, s, "assistant", ModelBinding{Provider: "launcher.agy-ultra"})
			f.setSessions("server", proto.Session{SessionID: sid, Status: proto.StatusIdle, Launcher: "agy-ultra", Agent: "agy", Assistant: true})
			task := Task{ID: "fu", Title: "follow-up", Prompt: "fixture", Repeat: repeatOnce, MachineID: "server"}
			switch source {
			case "origin":
				task.SessionID = sid
			case "own":
				task.RunSessionID, task.RunLauncher, task.RunMachineID = sid, "agy-ultra", "server"
			}
			setTasks(s, task)
			refusal := &rpc.Error{Code: proto.CodeAgyProfileProtected, Message: "Ultra 正在保护期，暂时不接任务"}
			attempts := make(chan string, 8)
			f.onAssistantSend = func(_ *fakeHub, params map[string]any) {
				id, _ := params["session_id"].(string)
				attempts <- id
			}
			f.failAssistant = refusal
			if _, err := runNow(t, s, task.ID); !refusedWith(err, refusal.Code) || err.Error() != refusal.Message {
				t.Fatalf("run refusal: %v", err)
			}
			want := sid
			if source == "new" {
				want = ""
			}
			select {
			case id := <-attempts:
				if id != want {
					t.Fatalf("sent to %q, want %q", id, want)
				}
			default:
				t.Fatal("no dispatch")
			}
			select {
			case id := <-attempts:
				t.Fatalf("unexpected retry into %q", id)
			case <-time.After(100 * time.Millisecond):
			}
			runs := waitRuns(t, s, 1)
			if len(runs) != 1 || runs[0].Retried || runs[0].Status != runFailed || runs[0].Error != refusal.Message {
				t.Fatalf("runs: %+v", runs)
			}
		})
	}
}
