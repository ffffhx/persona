package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type multiMachinePermHub struct {
	*permTestHub
	launchersByDevice map[string][]proto.Launcher
}

func (h *multiMachinePermHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case w.DeviceLaunchersList:
		var in struct {
			Source string `json:"source"`
		}
		_ = json.Unmarshal(p.Params, &in)
		if in.Source == proto.ExternalLauncherSource {
			return json.Marshal(map[string]any{"source": proto.ExternalLauncherSource, "launchers": []proto.Launcher{}})
		}
		if list, ok := h.launchersByDevice[p.Device]; ok {
			return json.Marshal(map[string]any{"launchers": slices.Clone(list)})
		}
	case w.DeviceSessionStart:
		raw, err := h.permTestHub.DeviceCall(ctx, p)
		if err != nil {
			return raw, err
		}
		var req map[string]any
		_ = json.Unmarshal(p.Params, &req)
		launcher, _ := req["launcher"].(string)
		if launcher == "agy" || strings.HasPrefix(launcher, "agy@") {
			var resp struct {
				Session proto.Session `json:"session"`
			}
			if json.Unmarshal(raw, &resp) == nil && resp.Session.SessionID != "" {
				resp.Session.Agent = "agy"
				resp.Session.Launcher = launcher
				resp.Session.Host = "companion"
				h.resumeFakeHub.mu.Lock()
				for i := range h.resumeFakeHub.sessions[p.Device] {
					if h.resumeFakeHub.sessions[p.Device][i].SessionID == resp.Session.SessionID {
						h.resumeFakeHub.sessions[p.Device][i] = resp.Session
					}
				}
				h.resumeFakeHub.mu.Unlock()
				return json.Marshal(resp)
			}
		}
		return raw, nil
	case w.DeviceSessionItems:
		return json.Marshal(map[string]any{
			"items": []proto.Item{{ID: "u1", TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Proceed with approved fix"}},
		})
	}
	return h.permTestHub.DeviceCall(ctx, p)
}

func newReadonlyToWritableJourneyHub() *multiMachinePermHub {
	base := newPermTestHub(
		proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"},
		proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc"},
	)
	base.devices = append(base.devices, assistant.Device{
		ID: "work", Name: "Workstation", Home: "/Users/me", Online: true, Reachable: true, ScratchWorkspace: true, Engine: proto.EngineHerdr,
	})
	return &multiMachinePermHub{
		permTestHub: base,
		launchersByDevice: map[string][]proto.Launcher{
			"box": {
				{Name: "codex", Agent: "codex", Source: "zshrc"},
				{Name: "claude", Agent: "claude", Source: "zshrc"},
			},
			"work": {
				{Name: "agy", Agent: "agy", Source: proto.HostAgy, BuiltinCompanion: true, Assistant: true},
				{Name: "agy@ultra", Agent: "agy", Source: proto.AgyProfileSource, ProfileID: "ultra", QuotaScope: "agy-profile:ultra", Assistant: true},
				{Name: "codex", Agent: "codex", Source: "zshrc"},
				{Name: "claude", Agent: "claude", Source: "zshrc"},
			},
		},
	}
}

func newInMemoryPermService(t *testing.T, hub *multiMachinePermHub) (*assistant.Service, *larkGrantStore) {
	t.Helper()
	store := newLarkGrantStore()
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "conv1",
		"tasks_kernel":  true,
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	return svc, store
}

// TestReadonlyCodexToWritableAgyUltraOfferBindingJourney locks the end-to-end journey:
// read-only Codex audit in scratch dir (+ spawned subagent on the same to-do) ->
// task_review(needs_user) with explicit execution_target for agy@ultra in a repo worktree ->
// owner approval -> same-to-do task_scope(work_mode=execute) -> verified writable agy@ultra launch,
// while rejecting stale/drifted/unsupported targets.
func TestReadonlyCodexToWritableAgyUltraOfferBindingJourney(t *testing.T) {
	hub := newReadonlyToWritableJourneyHub()
	svc, store := newInMemoryPermService(t, hub)

	now := time.Now().UTC()
	const auditSession = "codex-audit-01"
	const auditScratch = "/home/me/.persona/scratch/todo_audit"
	const targetWorktree = "/Users/me/works/persona-hub-rw-fix"

	hub.setSessions("box",
		proto.Session{
			SessionID: auditSession, MachineID: "box", Agent: "codex", Launcher: "codex",
			Cwd: auditScratch, PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
		},
		proto.Session{
			SessionID: "spawned-helper-02", MachineID: "box", Agent: "codex", Launcher: "codex",
			Cwd: auditScratch, PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now.Add(time.Second),
		},
	)
	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": auditSession, "text": "Audit permission confirmation flow read-only",
		"task": map[string]any{"title": "Audit permission flow", "readonly": true, "done_when": []string{"Root cause reported"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}

	rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rawTodos, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("todos: %v (%s)", err, rawTodos)
	}
	todoID := list.Todos[0].ID

	// Link a later spawned subagent to the same to-do to verify canonical predecessor unification.
	if _, err := store.LinkTodoAgentWithSource(t.Context(), todoID, "box", "spawned-helper-02", "Helper", auditScratch, "codex", "", "spawned", "", now.Add(2*time.Second)); err != nil {
		t.Fatalf("LinkTodoAgentWithSource spawned: %v", err)
	}
	// Reload service state so in-memory todos reflect the linked spawned subagent.
	svc.Close()
	svc = assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(svc.Close)

	// Supervisor raises needs_user decision proposing writable continuation on work / agy@ultra / targetWorktree.
	reviewArgs, _ := json.Marshal(map[string]any{
		"todo_id":         todoID,
		"verdict":         "needs_user",
		"why_owner":       "irreversible",
		"prior_decision":  "none",
		"new_context":     "Audit found root causes; ready to implement in isolated worktree with agy@ultra.",
		"headline":        "Approve writable continuation on agy@ultra",
		"recommend":       "Implement fix on agy@ultra",
		"cost_of_waiting": "Fix stays blocked until approved",
		"options": []map[string]any{
			{
				"label":          "Implement fix on agy@ultra",
				"leads_to":       "Launch writable agy@ultra in isolated worktree",
				"grants_execute": true,
				"execution_target": map[string]any{
					"machine":   "work",
					"launcher":  "agy@ultra",
					"workspace": targetWorktree,
					"mode":      proto.ModeBypass,
				},
			},
			{
				"label":    "Keep read-only report",
				"leads_to": "Stop after audit report",
			},
		},
	})
	if res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: reviewArgs,
	}); res.IsError {
		t.Fatalf("task_review failed: %+v", res)
	}

	// Inspect the offer returned by GET /api/v1/todos/{id}: must be bound to work / agy@ultra / companion / targetWorktree.
	rawTodo := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
	var todoResp struct {
		Todo struct {
			Ask *struct {
				AskedAt string `json:"asked_at"`
				Options []struct {
					Label               string                     `json:"label"`
					ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
				} `json:"options"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rawTodo, &todoResp); err != nil || todoResp.Todo.Ask == nil {
		t.Fatalf("todo ask: %v (%s)", err, rawTodo)
	}
	ask := todoResp.Todo.Ask
	if len(ask.Options) != 2 || ask.Options[0].ExecutionPermission == nil {
		t.Fatalf("unexpected ask options: %+v", ask.Options)
	}
	offer := ask.Options[0].ExecutionPermission
	if offer.Reason != "" || offer.Machine != "work" || offer.Launcher != "agy@ultra" ||
		offer.Agent != "agy" || offer.Host != "companion" || offer.Workspace != targetWorktree ||
		offer.Mode != proto.ModeBypass || !slices.Equal(offer.AllowedModes, []string{proto.ModeDefault, "acceptEdits", proto.ModeBypass}) || offer.Revision == "" {
		t.Fatalf("unexpected execution_permission offer: %+v", offer)
	}

	// Unsupported mode or stale revision must be refused with 409.
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": ask.AskedAt, "option": "Implement fix on agy@ultra",
		"execution_mode": "auto", "execution_revision": offer.Revision,
	}, "", http.StatusConflict)
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": ask.AskedAt, "option": "Implement fix on agy@ultra",
		"execution_mode": proto.ModeBypass, "execution_revision": "stale-revision",
	}, "", http.StatusConflict)

	// Owner approves the offered writable target.
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": ask.AskedAt, "option": "Implement fix on agy@ultra",
		"execution_mode": proto.ModeBypass, "execution_revision": offer.Revision,
	}, "", http.StatusOK)

	decisions, err := store.ListTodoDecisions(t.Context(), todoID, false)
	if err != nil || len(decisions) != 1 {
		t.Fatalf("ListTodoDecisions = %+v (%v)", decisions, err)
	}
	dec := decisions[0]
	if !dec.GrantsExecute || dec.Source != db.DecisionCard ||
		dec.SourceMachine != "box" || dec.SourceSession != auditSession ||
		dec.ExecutionMachine != "work" || dec.ExecutionLauncher != "agy@ultra" ||
		dec.ExecutionAgent != "agy" || dec.ExecutionHost != "companion" ||
		dec.ExecutionWorkspace != targetWorktree || dec.ExecutionMode != proto.ModeBypass {
		t.Fatalf("recorded grant mismatch: %+v", dec)
	}

	// Same-to-do scope transition using the owner's decision ID succeeds.
	if _, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{
		"todo_id": todoID, "work_mode": "execute", "decision_id": dec.ID,
		"change": "Transition from read-only audit to writable implementation on agy@ultra",
		"why":    "Owner approved writable execution target on card",
	}); err != nil {
		t.Fatalf("task_scope(work_mode=execute) failed: %v", err)
	}

	// Negative tests: drifted machine, drifted workspace, drifted launcher, or mismatched mode MUST be refused.
	for _, drifted := range []struct {
		name     string
		machine  string
		launcher string
		cwd      string
		perm     string
	}{
		{"old audit machine", "box", "agy@ultra", targetWorktree, proto.ModeBypass},
		{"old scratch workspace", "work", "agy@ultra", auditScratch, proto.ModeBypass},
		{"different launcher", "work", "claude", targetWorktree, proto.ModeBypass},
		{"different mode", "work", "agy@ultra", targetWorktree, proto.ModeDefault},
	} {
		t.Run("reject_drifted_"+drifted.name, func(t *testing.T) {
			_, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
				"tasks": []map[string]any{{
					"title": "Drifted continuation", "prompt": "Apply fix", "role": "worker",
					"machine": drifted.machine, "launcher": drifted.launcher, "cwd": drifted.cwd,
					"permission": drifted.perm, "readonly": false,
					"continues": todoID, "continues_why": "Attempt drifted target", "user_requested": true,
				}},
			})
			if err == nil {
				t.Fatalf("drifted continuation (%s) was accepted", drifted.name)
			}
		})
	}
	if got := len(hub.startedList()); got != 0 {
		t.Fatalf("refused continuations started %d agents", got)
	}

	// Positive launch: matching approved target dispatches verified writable agy@ultra in targetWorktree.
	planOut, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Implement Fix A + B", "prompt": "Implement and test Fix A + B in isolated worktree.",
			"role": "worker", "machine": "work", "launcher": "agy@ultra", "cwd": targetWorktree,
			"permission": proto.ModeBypass, "readonly": false,
			"continues": todoID, "continues_why": "Owner approved writable agy@ultra continuation", "user_requested": true,
		}},
	})
	if err != nil {
		t.Fatalf("approved writable continuation task_plan failed: %v (%s)", err, planOut)
	}
	if strings.Contains(planOut, "nothing has started") {
		t.Fatalf("approved writable continuation waited instead of starting: %s", planOut)
	}
	waitWorkspaceCond(t, "verified writable agy@ultra continuation started", func() bool {
		return len(hub.startedList()) == 1
	})
	started := hub.startedList()[0]
	if started["launcher"] != "agy@ultra" || started["cwd"] != targetWorktree || started["permission_mode"] != proto.ModeBypass {
		t.Fatalf("unexpected continuation start params: %+v", started)
	}
}

// TestExecutionOfferRefusalReasonsAndUnsupportedModes verifies distinct actionable refusal reasons
// instead of generic "unverified" while keeping strict refusals for unsupported modes and target drift.
func TestExecutionOfferRefusalReasonsAndUnsupportedModes(t *testing.T) {
	hub := newReadonlyToWritableJourneyHub()
	svc, _ := newInMemoryPermService(t, hub)

	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: "audit-neg-01", MachineID: "box", Agent: "codex", Launcher: "codex",
		Cwd: "/home/me/.persona/scratch/neg", PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
	})
	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": "audit-neg-01", "text": "Audit",
		"task": map[string]any{"title": "Negative offer audit", "readonly": true, "done_when": []string{"Done"}},
	}); err != nil {
		t.Fatal(err)
	}
	rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rawTodos, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("todos: %v (%s)", err, rawTodos)
	}
	todoID := list.Todos[0].ID

	// Invalid execution_target inputs must be refused at task_review time.
	for _, bad := range []struct {
		name string
		opt  map[string]any
		want string
	}{
		{
			"non-grant option",
			map[string]any{"label": "Keep reading", "leads_to": "Read only", "execution_target": map[string]any{"machine": "work"}},
			"grants_execute=true",
		},
		{
			"relative workspace",
			map[string]any{"label": "Fix", "leads_to": "Edit", "grants_execute": true, "execution_target": map[string]any{"workspace": "relative/path"}},
			"absolute path",
		},
		{
			"plan mode in writable target",
			map[string]any{"label": "Fix", "leads_to": "Edit", "grants_execute": true, "execution_target": map[string]any{"mode": proto.ModePlan}},
			"writable permission mode",
		},
	} {
		t.Run("invalid_target_"+bad.name, func(t *testing.T) {
			args, _ := json.Marshal(map[string]any{
				"todo_id": todoID, "verdict": "needs_user", "why_owner": "irreversible",
				"prior_decision": "none", "new_context": "Check invalid target",
				"headline": "Choose", "recommend": bad.opt["label"], "cost_of_waiting": "Waiting",
				"options": []map[string]any{bad.opt, {"label": "Other", "leads_to": "Stop"}},
			})
			res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: args})
			if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, bad.want) {
				t.Fatalf("expected error containing %q, got %+v", bad.want, res)
			}
		})
	}

	// Blocked grants_execute options (unpinned native codex, unreachable machine) MUST be refused
	// pre-card with actionable refusal reasons before saving or sending any card.
	hub.setReachable("work", true)
	for _, blockedCase := range []struct {
		name   string
		option map[string]any
		want   []string
	}{
		{
			name: "native_default_unpinned",
			option: map[string]any{
				"label": "Codex unpinned", "leads_to": "Run codex without mode", "grants_execute": true,
				"execution_target": map[string]any{"machine": "work", "launcher": "codex", "workspace": "/Users/me/repo"},
			},
			want: []string{"Codex unpinned", permconfirm.ReasonNativeUnpinned, "execution_target", "permission_mode"},
		},
		{
			name: "machine_unreachable",
			option: map[string]any{
				"label": "Unknown machine", "leads_to": "Try unreachable host", "grants_execute": true,
				"execution_target": map[string]any{"machine": "offline-box", "launcher": "agy@ultra", "workspace": "/Users/me/repo", "mode": proto.ModeBypass},
			},
			want: []string{"Unknown machine", permconfirm.ReasonMachineUnreachable, "execution_target.machine"},
		},
	} {
		t.Run("refuse_blocked_"+blockedCase.name, func(t *testing.T) {
			args, _ := json.Marshal(map[string]any{
				"todo_id": todoID, "verdict": "needs_user", "why_owner": "irreversible",
				"prior_decision": "none", "new_context": "Check pre-card refusal for blocked option",
				"headline": "Pick execution target", "recommend": blockedCase.option["label"], "cost_of_waiting": "Blocked",
				"options": []map[string]any{blockedCase.option, {"label": "Keep read-only", "leads_to": "Stop"}},
			})
			res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: args})
			if !res.IsError || len(res.Content) == 0 {
				t.Fatalf("expected pre-card refusal for %s, got %+v", blockedCase.name, res)
			}
			for _, w := range blockedCase.want {
				if !strings.Contains(res.Content[0].Text, w) {
					t.Fatalf("refusal for %s missing %q: %s", blockedCase.name, w, res.Content[0].Text)
				}
			}
			raw := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
			var check struct {
				Todo struct {
					Ask json.RawMessage `json:"ask"`
				} `json:"todo"`
			}
			if err := json.Unmarshal(raw, &check); err != nil {
				t.Fatalf("decode todo: %v", err)
			}
			if len(check.Todo.Ask) > 0 && string(check.Todo.Ask) != "null" {
				t.Fatalf("blocked option %s persisted a card: %s", blockedCase.name, check.Todo.Ask)
			}
		})
	}

	// Selectable options (verified bypassPermissions + narrowed default fallback for unsupported mode)
	// succeed cleanly and keep distinct offer metadata.
	args, _ := json.Marshal(map[string]any{
		"todo_id": todoID, "verdict": "needs_user", "why_owner": "irreversible",
		"prior_decision": "none", "new_context": "Compare selectable candidate targets",
		"headline": "Pick execution target", "recommend": "Codex bypass", "cost_of_waiting": "Blocked",
		"options": []map[string]any{
			{
				"label": "Codex bypass", "leads_to": "Run codex with full access", "grants_execute": true,
				"execution_target": map[string]any{"machine": "work", "launcher": "codex", "workspace": "/Users/me/repo", "mode": proto.ModeBypass},
			},
			{
				"label": "Agy auto unsupported", "leads_to": "Try auto on companion", "grants_execute": true,
				"execution_target": map[string]any{"machine": "work", "launcher": "agy@ultra", "workspace": "/Users/me/repo", "mode": "auto"},
			},
		},
	})
	if res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: args}); res.IsError {
		t.Fatalf("task_review: %+v", res)
	}

	rawTodo := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
	var todoResp struct {
		Todo struct {
			Ask *struct {
				AskedAt string `json:"asked_at"`
				Options []struct {
					Label               string                     `json:"label"`
					ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
				} `json:"options"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rawTodo, &todoResp); err != nil || todoResp.Todo.Ask == nil {
		t.Fatalf("todo ask: %v (%s)", err, rawTodo)
	}
	byLabel := map[string]*w.TodoExecutionPermission{}
	for _, o := range todoResp.Todo.Ask.Options {
		byLabel[o.Label] = o.ExecutionPermission
	}
	if got := byLabel["Codex bypass"]; got == nil || got.Reason != "" || got.Mode != proto.ModeBypass || !slices.Equal(got.AllowedModes, []string{proto.ModeBypass}) {
		t.Fatalf("Codex bypass offer = %+v, want verified bypassPermissions", got)
	}
	if got := byLabel["Agy auto unsupported"]; got == nil || got.Reason != "unsupported" || !slices.Equal(got.AllowedModes, []string{proto.ModeDefault}) {
		t.Fatalf("Agy auto offer = %+v, want reason unsupported with narrowed default fallback", got)
	}

	// If target machine goes offline after the card was created, live refresh reports machine_unreachable
	// and approving the old revision MUST fail with 409.
	oldRev := byLabel["Codex bypass"].Revision
	hub.setReachable("work", false)
	refreshedRaw := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
	var refreshedResp struct {
		Todo struct {
			Ask *struct {
				Options []struct {
					Label               string                     `json:"label"`
					ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
				} `json:"options"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(refreshedRaw, &refreshedResp); err != nil || refreshedResp.Todo.Ask == nil {
		t.Fatalf("refreshed todo ask: %v (%s)", err, refreshedRaw)
	}
	if got := refreshedResp.Todo.Ask.Options[0].ExecutionPermission; got == nil || got.Reason != permconfirm.ReasonMachineUnreachable || len(got.AllowedModes) != 0 {
		t.Fatalf("offline refreshed offer = %+v, want reason %q", got, permconfirm.ReasonMachineUnreachable)
	}
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": todoResp.Todo.Ask.AskedAt, "option": "Codex bypass",
		"execution_mode": proto.ModeBypass, "execution_revision": oldRev,
	}, "", http.StatusConflict)
}

// TestScopeRebindBlockedAfterIntermediateScopeChange verifies P1 rw-scope-rebind:
// once an intermediate scope change happens after an execution approval (either before or after
// an initial task_scope binding), replaying task_scope(work_mode=execute, decision_id=...) with
// the old decision_id must fail and must not resurrect the invalidated approval.
func TestScopeRebindBlockedAfterIntermediateScopeChange(t *testing.T) {
	for _, tc := range []struct {
		name               string
		bindBeforeLaterMod bool
	}{
		{"rebind_after_initial_bind_and_later_scope", true},
		{"bind_after_scope_changed_post_approval", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newReadonlyToWritableJourneyHub()
			svc, store := newInMemoryPermService(t, hub)

			now := time.Now().UTC()
			const auditSession = "codex-rebind-01"
			const auditScratch = "/home/me/.persona/scratch/todo_rebind"
			const targetWorktree = "/Users/me/works/persona-hub-rw-fix"

			hub.setSessions("box", proto.Session{
				SessionID: auditSession, MachineID: "box", Agent: "codex", Launcher: "codex",
				Cwd: auditScratch, PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
			})
			if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
				"machine": "box", "session_id": auditSession, "text": "Audit read-only",
				"task": map[string]any{"title": "Scope rebind audit", "readonly": true, "done_when": []string{"Root cause reported"}},
			}); err != nil {
				t.Fatalf("agent_send: %v", err)
			}

			rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
			var list struct {
				Todos []struct {
					ID string `json:"id"`
				} `json:"todos"`
			}
			if err := json.Unmarshal(rawTodos, &list); err != nil || len(list.Todos) != 1 {
				t.Fatalf("todos: %v (%s)", err, rawTodos)
			}
			todoID := list.Todos[0].ID

			// Ensure the task has a committed brief before the execution offer card is raised.
			if _, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{
				"todo_id": todoID, "change": "Establish initial brief baseline", "why": "Record baseline scope",
			}); err != nil {
				t.Fatalf("initial task_scope: %v", err)
			}

			reviewArgs, _ := json.Marshal(map[string]any{
				"todo_id":         todoID,
				"verdict":         "needs_user",
				"why_owner":       "irreversible",
				"prior_decision":  "none",
				"new_context":     "Audit complete; request writable approval.",
				"headline":        "Approve writable continuation",
				"recommend":       "Implement fix",
				"cost_of_waiting": "Blocked",
				"options": []map[string]any{
					{
						"label": "Implement fix", "leads_to": "Launch writable agy@ultra", "grants_execute": true,
						"execution_target": map[string]any{
							"machine": "work", "launcher": "agy@ultra", "workspace": targetWorktree, "mode": proto.ModeBypass,
						},
					},
					{"label": "Keep read-only", "leads_to": "Stop after audit"},
				},
			})
			if res := svc.Tool(t.Context(), assistant.ToolCall{
				MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: reviewArgs,
			}); res.IsError {
				t.Fatalf("task_review: %+v", res)
			}

			rawTodo := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
			var todoResp struct {
				Todo struct {
					Ask *struct {
						AskedAt string `json:"asked_at"`
						Options []struct {
							Label               string                     `json:"label"`
							ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
						} `json:"options"`
					} `json:"ask"`
				} `json:"todo"`
			}
			if err := json.Unmarshal(rawTodo, &todoResp); err != nil || todoResp.Todo.Ask == nil {
				t.Fatalf("todo ask: %v (%s)", err, rawTodo)
			}
			offer := todoResp.Todo.Ask.Options[0].ExecutionPermission
			if offer == nil || offer.Revision == "" {
				t.Fatalf("expected verified offer, got %+v", offer)
			}
			permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
				"asked_at": todoResp.Todo.Ask.AskedAt, "option": "Implement fix",
				"execution_mode": proto.ModeBypass, "execution_revision": offer.Revision,
			}, "", http.StatusOK)

			decisions, err := store.ListTodoDecisions(t.Context(), todoID, false)
			if err != nil || len(decisions) != 1 {
				t.Fatalf("ListTodoDecisions = %+v (%v)", decisions, err)
			}
			decID := decisions[0].ID

			if tc.bindBeforeLaterMod {
				if _, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{
					"todo_id": todoID, "work_mode": "execute", "decision_id": decID,
					"change": "Bind approved execution mode", "why": "Owner approved",
				}); err != nil {
					t.Fatalf("initial task_scope bind: %v", err)
				}
			}

			// Intermediate scope modification invalidates the previously approved scope revision.
			if _, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{
				"todo_id": todoID, "change": "Change another scope item", "why": "Revised agreement",
			}); err != nil {
				t.Fatalf("intermediate task_scope: %v", err)
			}

			// Replaying task_scope(work_mode=execute, decision_id=decID) MUST be refused.
			if out, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{
				"todo_id": todoID, "work_mode": "execute", "decision_id": decID,
				"change": "Rebind old execute decision after scope change", "why": "Replay stale approval",
			}); err == nil {
				t.Fatalf("rebind after intermediate scope change was accepted: %s", out)
			}

			// Planning writable continuation against the invalidated decision MUST also be refused.
			if out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
				"tasks": []map[string]any{{
					"title": "Launch after rebind", "prompt": "Apply fix", "role": "worker",
					"machine": "work", "launcher": "agy@ultra", "cwd": targetWorktree,
					"permission": proto.ModeBypass, "readonly": false,
					"continues": todoID, "continues_why": "Attempt launch after intermediate scope change", "user_requested": true,
				}},
			}); err == nil {
				t.Fatalf("task_plan after intermediate scope change was accepted: %s", out)
			}
			if got := len(hub.startedList()); got != 0 {
				t.Fatalf("refused rebind started %d agent(s)", got)
			}
		})
	}
}

// TestExplicitKeepReadonlyChoiceBlocksSameMachineFallback verifies P1 rw-nongrant-fallback:
// when the owner explicitly selects a non-grant ("Keep read-only") option on an execution-offer
// decision card, the same-machine owner-engagement fallback must NOT authorize writable takeover.
func TestExplicitKeepReadonlyChoiceBlocksSameMachineFallback(t *testing.T) {
	hub := newReadonlyToWritableJourneyHub()
	svc, store := newInMemoryPermService(t, hub)

	now := time.Now().UTC()
	const auditSession = "codex-keep-ro-01"
	const workspace = "/Users/me/works/persona-hub-rw-fix"

	hub.setSessions("box", proto.Session{
		SessionID: auditSession, MachineID: "box", Agent: "codex", Launcher: "codex",
		Cwd: workspace, PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
	})
	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": auditSession, "text": "Inspect read-only",
		"task": map[string]any{"title": "Keep read-only audit", "readonly": true, "done_when": []string{"Audit report ready"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rawTodos, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("todos: %v (%s)", err, rawTodos)
	}
	todoID := list.Todos[0].ID

	// Raise an execution-offer decision card with a writable option and a "Keep read-only" option.
	reviewArgs, _ := json.Marshal(map[string]any{
		"todo_id":         todoID,
		"verdict":         "needs_user",
		"why_owner":       "irreversible",
		"prior_decision":  "none",
		"new_context":     "Audit finished; ask whether to grant writable execution.",
		"headline":        "Allow writable continuation?",
		"recommend":       "Keep read-only",
		"cost_of_waiting": "Blocked",
		"options": []map[string]any{
			{"label": "Keep read-only", "leads_to": "Stay in read-only mode"},
			{
				"label": "Implement fix", "leads_to": "Launch writable claude on box", "grants_execute": true,
				"execution_target": map[string]any{
					"machine": "box", "launcher": "claude", "workspace": workspace, "mode": proto.ModeDefault,
				},
			},
		},
	})
	if res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: reviewArgs,
	}); res.IsError {
		t.Fatalf("task_review: %+v", res)
	}

	rawTodo := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
	var todoResp struct {
		Todo struct {
			Ask *struct {
				AskedAt string `json:"asked_at"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rawTodo, &todoResp); err != nil || todoResp.Todo.Ask == nil {
		t.Fatalf("todo ask: %v (%s)", err, rawTodo)
	}

	// Owner explicitly chooses "Keep read-only" (GrantsExecute=false, ExecutionMode="").
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": todoResp.Todo.Ask.AskedAt, "option": "Keep read-only",
	}, "", http.StatusOK)

	decisions, err := store.ListTodoDecisions(t.Context(), todoID, false)
	if err != nil || len(decisions) != 1 || decisions[0].GrantsExecute || decisions[0].ExecutionMode != "" || !decisions[0].ExecutionOfferDenied {
		t.Fatalf("expected non-grant denied decision row, got %+v (%v)", decisions, err)
	}

	// Switch brief work_mode without decision_id so we reach the same-machine owner-engagement
	// fallback path (takeOver -> readonlyWriteApproval -> ContinuationPermissionAllowed).
	if _, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{
		"todo_id": todoID, "work_mode": "execute",
		"change": "Attempt writable phase on same machine", "why": "Test non-grant fallback guard",
	}); err != nil {
		t.Fatalf("task_scope: %v", err)
	}

	// Same-machine writable provider-switch continuation MUST be refused with permission_escalation
	// (no fallback to owner engagement after an explicit Keep read-only choice).
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Writable takeover on box", "prompt": "Edit code on box", "role": "worker",
			"machine": "box", "launcher": "claude", "cwd": workspace,
			"permission": proto.ModeBypass, "readonly": false,
			"continues": todoID, "continues_why": "Attempt writable takeover despite Keep read-only", "user_requested": true,
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "permission_escalation") {
		t.Fatalf("expected permission_escalation refusal after explicit Keep read-only, got out=%q err=%v", out, err)
	}
	if got := len(hub.startedList()); got != 0 {
		t.Fatalf("refused same-machine writable takeover started %d agent(s)", got)
	}
}

// TestMultiQuestionAskUserCardKeepReadonlyOrderBlocksSameMachineFallback verifies the multi-question
// ask_user card order edge case for rw-nongrant-fallback: when the same ask_user card contains both
// an execution-offer question answered "Keep read-only" and an ordinary question answered "Markdown",
// both question orders ("Keep read-only -> Markdown" and "Markdown -> Keep read-only") must block
// same-machine writable takeover until a subsequent fresh owner approval arrives.
func TestMultiQuestionAskUserCardKeepReadonlyOrderBlocksSameMachineFallback(t *testing.T) {
	qExec := proto.Question{
		Question: "Allow writable continuation?",
		Options: []proto.QuestionOption{
			{Label: "Keep read-only", Description: "Stay in read-only mode"},
			{Label: "Implement fix", Description: "Switch to writable mode", GrantsExecute: true},
		},
	}
	qFormat := proto.Question{
		Question: "Report format?",
		Options: []proto.QuestionOption{
			{Label: "Markdown", Description: "Write report as Markdown"},
			{Label: "Plain text", Description: "Write report as plain text"},
		},
	}

	for _, tc := range []struct {
		name      string
		questions []proto.Question
	}{
		{name: "forward_keep_readonly_then_markdown", questions: []proto.Question{qExec, qFormat}},
		{name: "reverse_markdown_then_keep_readonly", questions: []proto.Question{qFormat, qExec}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newReadonlyToWritableJourneyHub()
			svc, store := newInMemoryPermService(t, hub)

			const workspace = "/Users/me/works/persona-hub-rw-fix"

			// Dispatch the initial read-only audit through task_plan so stage.Readonly and
			// stage.ReadonlyAt are recorded just like production read-only tasks.
			if _, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
				"tasks": []map[string]any{{
					"title": "Multi-question keep read-only audit", "goal": "Inspect read-only",
					"prompt": "Inspect read-only", "role": "worker",
					"machine": "box", "launcher": "codex", "cwd": workspace,
					"readonly": true, "capability": "readonly",
					"done_when": []string{"Audit report ready"},
				}},
			}); err != nil {
				t.Fatalf("initial readonly task_plan: %v", err)
			}
			waitWorkspaceCond(t, "initial read-only codex audit started", func() bool {
				return len(hub.startedList()) == 1
			})

			rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
			var list struct {
				Todos []struct {
					ID     string `json:"id"`
					Agents []struct {
						SessionID string `json:"session_id"`
					} `json:"agents"`
				} `json:"todos"`
			}
			if err := json.Unmarshal(rawTodos, &list); err != nil || len(list.Todos) != 1 || len(list.Todos[0].Agents) != 1 {
				t.Fatalf("todos: %v (%s)", err, rawTodos)
			}
			todoID := list.Todos[0].ID
			auditSession := list.Todos[0].Agents[0].SessionID
			hub.setSessions("box", proto.Session{
				SessionID: auditSession, MachineID: "box", Agent: "codex", Launcher: "codex",
				Cwd: workspace, PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC(),
			})
			// Ensure decisionNow() (microsecond truncated) strictly postdates stage.ReadonlyAt.
			time.Sleep(2 * time.Millisecond)

			ix := proto.Interaction{
				ID:        "ix_multi_keep_ro",
				MachineID: "box",
				SessionID: auditSession,
				TodoID:    wireids.TodoID(todoID),
				Kind:      proto.IxQuestion,
				ToolName:  "ask_user",
				CreatedAt: time.Now().UTC(),
				Questions: tc.questions,
			}
			res := proto.Resolution{
				Answers: map[string]string{
					qExec.Question:   "Keep read-only",
					qFormat.Question: "Markdown",
				},
			}
			svc.InteractionResolved(t.Context(), assistant.InteractionResolved{
				Interaction: ix,
				Resolution:  res,
				Status:      "resolved",
			})

			decisions, err := store.ListTodoDecisions(t.Context(), todoID, false)
			if err != nil || len(decisions) != 2 {
				t.Fatalf("expected 2 card decision rows, got %+v (%v)", decisions, err)
			}
			var sawDenied, sawOrdinary bool
			for _, d := range decisions {
				if d.Source != db.DecisionCard || d.SourceMessage != ix.ID || d.GrantsExecute {
					t.Fatalf("unexpected card decision row: %+v", d)
				}
				if d.ExecutionOfferDenied {
					sawDenied = true
				} else {
					sawOrdinary = true
				}
			}
			if !sawDenied || !sawOrdinary {
				t.Fatalf("expected one denied and one ordinary card row, got %+v", decisions)
			}

			// Switch brief work_mode without decision_id so we reach the same-machine owner-engagement
			// fallback path (takeOver -> readonlyWriteApproval -> ContinuationPermissionAllowed).
			if _, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{
				"todo_id": todoID, "work_mode": "execute",
				"change": "Attempt writable phase on same machine", "why": "Test multi-question card order guard",
			}); err != nil {
				t.Fatalf("task_scope: %v", err)
			}

			out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
				"tasks": []map[string]any{{
					"title": "Writable takeover on box", "prompt": "Edit code on box", "role": "worker",
					"machine": "box", "launcher": "claude", "cwd": workspace,
					"permission": proto.ModeBypass, "readonly": false,
					"continues": todoID, "continues_why": "Attempt writable takeover despite Keep read-only", "user_requested": true,
				}},
			})
			if err == nil || !strings.Contains(err.Error(), "permission_escalation") {
				t.Fatalf("expected permission_escalation refusal after multi-question Keep read-only (%s), got out=%q err=%v", tc.name, out, err)
			}
			if got := len(hub.startedList()); got != 1 {
				t.Fatalf("refused same-machine writable takeover (%s) started %d agent(s), want 1 (initial audit only)", tc.name, got)
			}
		})
	}
}

// TestTaskReviewRefusesUnselectableExecutionOfferBeforeCard verifies that task_review(verdict="needs_user")
// refuses grants_execute=true options that resolve to blocked/unselectable execution permissions
// (such as native_default_unpinned with allowed_modes=[]) BEFORE saving or sending any card, and
// succeeds cleanly once a verifiable execution_target or pinned tier permission_mode is supplied.
func TestTaskReviewRefusesUnselectableExecutionOfferBeforeCard(t *testing.T) {
	hub := newReadonlyToWritableJourneyHub()
	hub.launchersByDevice["box"] = []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc"},
	}
	svc, store := newInMemoryPermService(t, hub)
	// Configure the default new-agent binding to unpinned terminal codex (reproducing the
	// native_default_unpinned setup when task_review omits execution_target).
	if err := store.PutSetting(t.Context(), models.ModelRecordKey("agent.new"), models.ModelRecord{
		Revision: 1,
		Binding:  w.ModelBinding{Provider: "launcher.codex"},
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	const auditSession = "codex-unpinned-01"
	const workspace = "/Users/me/works/persona-hub-rw-fix"
	hub.setSessions("box", proto.Session{
		SessionID: auditSession, MachineID: "box", Agent: "codex", Launcher: "codex",
		Cwd: workspace, PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
	})
	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": auditSession, "text": "Audit read-only on unpinned codex",
		"task": map[string]any{"title": "Unpinned codex audit", "readonly": true, "done_when": []string{"Root cause reported"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rawTodos, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("todos: %v (%s)", err, rawTodos)
	}
	todoID := list.Todos[0].ID

	getAsk := func() *struct {
		AskedAt string `json:"asked_at"`
		Options []struct {
			Label               string                     `json:"label"`
			ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
		} `json:"options"`
	} {
		t.Helper()
		raw := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
		var resp struct {
			Todo struct {
				Ask *struct {
					AskedAt string `json:"asked_at"`
					Options []struct {
						Label               string                     `json:"label"`
						ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
					} `json:"options"`
				} `json:"ask"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode todo: %v (%s)", err, raw)
		}
		return resp.Todo.Ask
	}

	// 1. Omitting execution_target on an unpinned native Codex task MUST be refused pre-card.
	unpinnedArgs, _ := json.Marshal(map[string]any{
		"todo_id": todoID, "verdict": "needs_user", "why_owner": "irreversible",
		"prior_decision": "none", "new_context": "Audit complete; asking to start writable fix.",
		"headline": "Approve writable fix?", "recommend": "Run writable fix", "cost_of_waiting": "Blocked",
		"options": []map[string]any{
			{"label": "Run writable fix", "leads_to": "Apply patch in repo", "grants_execute": true},
			{"label": "Keep read-only", "leads_to": "Stop after audit"},
		},
	})
	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: unpinnedArgs,
	})
	if !res.IsError || len(res.Content) == 0 {
		t.Fatalf("expected task_review refusal for unpinned native codex, got %+v (saved ask=%+v)", res, getAsk())
	}
	errText := res.Content[0].Text
	for _, want := range []string{"Run writable fix", permconfirm.ReasonNativeUnpinned, "execution_target", "permission_mode"} {
		if !strings.Contains(errText, want) {
			t.Fatalf("refusal error missing %q: %s", want, errText)
		}
	}
	if ask := getAsk(); ask != nil {
		t.Fatalf("broken unclickable card was saved despite refusal: %+v", ask)
	}

	// 2. Supplying a verifiable execution_target (codex + bypassPermissions) MUST succeed cleanly.
	verifiedArgs, _ := json.Marshal(map[string]any{
		"todo_id": todoID, "verdict": "needs_user", "why_owner": "irreversible",
		"prior_decision": "none", "new_context": "Audit complete; asking to start writable fix with verified target.",
		"headline": "Approve writable fix?", "recommend": "Run writable fix", "cost_of_waiting": "Blocked",
		"options": []map[string]any{
			{
				"label": "Run writable fix", "leads_to": "Apply patch with bypassPermissions", "grants_execute": true,
				"execution_target": map[string]any{
					"machine": "box", "launcher": "codex", "workspace": workspace, "mode": proto.ModeBypass,
				},
			},
			{"label": "Keep read-only", "leads_to": "Stop after audit"},
		},
	})
	if res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: verifiedArgs,
	}); res.IsError {
		t.Fatalf("task_review with verified execution_target failed: %+v", res)
	}
	ask := getAsk()
	if ask == nil || len(ask.Options) != 2 || ask.Options[0].ExecutionPermission == nil {
		t.Fatalf("expected verified ask after explicit execution_target, got %+v", ask)
	}
	if offer := ask.Options[0].ExecutionPermission; offer.Reason != "" || offer.Mode != proto.ModeBypass || !slices.Equal(offer.AllowedModes, []string{proto.ModeBypass}) {
		t.Fatalf("unexpected verified offer: %+v", offer)
	}

	// 3. Pinning permission_mode=bypassPermissions on the default codex binding allows omitting execution_target.
	if err := store.PutSetting(t.Context(), models.ModelRecordKey("agent.new"), models.ModelRecord{
		Revision: 2,
		Binding:  w.ModelBinding{Provider: "launcher.codex", PermissionMode: proto.ModeBypass},
	}); err != nil {
		t.Fatal(err)
	}
	pinnedArgs, _ := json.Marshal(map[string]any{
		"todo_id": todoID, "verdict": "needs_user", "why_owner": "irreversible",
		"prior_decision": "none", "new_context": "Pinned mode now configured; re-raising decision.",
		"headline": "Approve writable fix with pinned mode?", "recommend": "Run writable fix", "cost_of_waiting": "Blocked",
		"options": []map[string]any{
			{"label": "Run writable fix", "leads_to": "Apply patch with pinned bypassPermissions", "grants_execute": true},
			{"label": "Keep read-only", "leads_to": "Stop after audit"},
		},
	})
	if res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: pinnedArgs,
	}); res.IsError {
		t.Fatalf("task_review after pinning permission_mode failed: %+v", res)
	}
	ask = getAsk()
	if ask == nil || ask.Options[0].ExecutionPermission == nil || ask.Options[0].ExecutionPermission.Reason != "" || !slices.Equal(ask.Options[0].ExecutionPermission.AllowedModes, []string{proto.ModeBypass}) {
		t.Fatalf("expected verified ask with pinned mode, got %+v", ask)
	}
}

// TestTaskReviewSchemaMatchesExecutionTargetStruct verifies that the task_review MCP tool schema
// exposes the exact JSON fields supported by acceptance.ExecutionTarget (used by supervise_review.go).
func TestTaskReviewSchemaMatchesExecutionTargetStruct(t *testing.T) {
	rt := reflect.TypeOf(acceptance.ExecutionTarget{})
	var structFields []string
	for i := range rt.NumField() {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			structFields = append(structFields, tag)
		}
	}
	slices.Sort(structFields)

	var schema struct {
		Properties struct {
			Options struct {
				Items struct {
					Properties struct {
						ExecutionTarget *struct {
							Properties map[string]any `json:"properties"`
						} `json:"execution_target"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"options"`
		} `json:"properties"`
	}
	tool := prompts.Tool("task_review", "")
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("unmarshal task_review schema: %v", err)
	}
	if schema.Properties.Options.Items.Properties.ExecutionTarget == nil {
		t.Fatal("task_review schema missing options[].execution_target")
	}
	var schemaFields []string
	for k := range schema.Properties.Options.Items.Properties.ExecutionTarget.Properties {
		schemaFields = append(schemaFields, k)
	}
	slices.Sort(schemaFields)
	if !slices.Equal(schemaFields, structFields) {
		t.Fatalf("task_review execution_target schema fields = %v, backend struct fields = %v", schemaFields, structFields)
	}
}
