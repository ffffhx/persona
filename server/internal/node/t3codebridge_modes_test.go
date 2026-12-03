package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// t3codeStartRow starts a thread through b with params (a first message "go" unless they carry one) and answers its
// session's row.
func t3codeStartRow(t *testing.T, b *t3codeBridge, params map[string]any) (map[string]any, error) {
	t.Helper()
	if _, ok := params["prompt"]; !ok {
		params["prompt"] = "go"
	}
	raw, _ := json.Marshal(params)
	res, err := b.request(context.Background(), "session.start", raw)
	if err != nil {
		return nil, err
	}
	row, _ := res.(map[string]any)["session"].(map[string]any)
	return row, nil
}

// The thinking effort picked in New Agent goes to T3 Code as the model's thinking option, on `t3 thread start
// --option` (no mode picked) and on t3_thread_launch's modelSelection.options (a mode picked): the level picked when the
// model takes it, else the nearest below, else the lowest above; a model with no thinking option starts at its default.
func TestT3CodeStartsWithTheEffortPicked(t *testing.T) {
	cases := []struct {
		name     string
		params   map[string]any
		want     string         // f.launches
		effort   string         // the row's effort
		defaults map[string]any // f.defaults; nil: proj-2's codex/gpt-5-mini
	}{
		{"Claude at the level picked", map[string]any{"cwd": "/code/demo", "launcher": "claude", "effort": "xhigh"},
			"cli claudeAgent/claude-sonnet effort=xhigh full-access/default", "xhigh", nil},
		{"Codex's option, its lowest above minimal", map[string]any{"cwd": "/code/demo", "launcher": "codex", "effort": "minimal"},
			"cli codex/gpt-5 reasoningEffort=low full-access/default", "low", nil},
		{"a model whose top level is below the one picked: its nearest below",
			map[string]any{"cwd": "/code/demo", "launcher": "claude", "model": "claude-opus", "effort": "max"},
			"cli claudeAgent/claude-opus effort=high full-access/default", "high", nil},
		{"a model left out of the short list: its options from search",
			map[string]any{"cwd": "/code/demo", "launcher": "claude", "model": "claude-haiku", "effort": "xhigh"},
			"cli claudeAgent/claude-haiku effort=high full-access/default", "high", nil},
		{"a model with no thinking option: its default", map[string]any{"cwd": "/code/demo", "launcher": "codex", "model": "gpt-5-mini", "effort": "high"},
			"cli codex/gpt-5-mini - full-access/default", "", nil},
		{"an effort with nothing else picked, in a project with a default model: that model, at the level picked",
			map[string]any{"cwd": "/code/demo", "effort": "medium"},
			"cli claudeAgent/claude-opus effort=medium full-access/default", "medium",
			map[string]any{"proj-1": map[string]any{"instanceId": "claudeAgent", "model": "claude-opus"}}},
		{"with a mode picked: on t3_thread_launch's modelSelection.options",
			map[string]any{"cwd": "/code/demo", "launcher": "claude", "effort": "max", "permission_mode": "default"},
			"mcp claudeAgent/claude-sonnet effort=max approval-required/default", "max", nil},
		{"with a picture: on t3_thread_launch's modelSelection.options",
			map[string]any{"cwd": "/code/demo", "launcher": "codex", "effort": "high",
				"images": []map[string]any{{"mime": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))}}},
			"full codex/gpt-5 reasoningEffort=high full-access/default", "high", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeT3Code(t)
			useFakeT3Code(t, f)
			f.defaults = c.defaults
			b := t3codeTestBridge(t, f)
			row, err := t3codeStartRow(t, b, c.params)
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			if got, _ := row["effort"].(string); got != c.effort {
				t.Errorf("row effort = %q, want %q", got, c.effort)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !slices.Equal(f.launches, []string{c.want}) {
				t.Errorf("launches = %q, want %q", f.launches, c.want)
			}
		})
	}
}

// The permission mode picked in New Agent is the mode the thread runs in, never a broader one: T3 Code's runtime and
// interaction modes of the same reach, launched with the bridge's own session when that is approval-required and with a
// full-access session signed in for the start (and revoked) when it is broader; a provider that does not run it runs
// the broadest it has below it and the row says so; one with none below it is refused and nothing starts. No mode
// picked keeps T3 Code's default (`t3 thread start`).
func TestT3CodeStartsInThePermissionModePicked(t *testing.T) {
	cases := []struct {
		name     string
		launcher string
		mode     string
		want     string // f.launches, "" when refused
		rowMode  string // the row's permission_mode
	}{
		{"no mode picked: T3 Code's default, shown once T3 Code lists the thread", "claude", "",
			"cli claudeAgent/claude-sonnet - full-access/default", ""},
		{"Ask First: approval-required, on the bridge's session", "claude", proto.ModeDefault,
			"mcp claudeAgent/claude-sonnet - approval-required/default", proto.ModeDefault},
		{"Auto-Edit: auto-accept-edits", "claude", "acceptEdits", "full claudeAgent/claude-sonnet - auto-accept-edits/default", "acceptEdits"},
		{"Auto: auto", "codex", "auto", "full codex/gpt-5 - auto/default", "auto"},
		{"Allow Everything: full access", "codex", proto.ModeBypass, "full codex/gpt-5 - full-access/default", proto.ModeBypass},
		{"Plan Only: plan, asking before every change", "claude", proto.ModePlan,
			"mcp claudeAgent/claude-sonnet - approval-required/plan", proto.ModePlan},
		{"a provider without auto-accept-edits: the narrower mode it has", "claude-relay", "acceptEdits",
			"mcp claude-relay/claude-opus - approval-required/default", proto.ModeDefault},
		{"a mode T3 Code has no equal of: refused", "claude", "dontAsk", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeT3Code(t)
			useFakeT3Code(t, f)
			b := t3codeTestBridge(t, f)
			params := map[string]any{"cwd": "/code/demo", "launcher": c.launcher}
			if c.mode != "" {
				params["permission_mode"] = c.mode
			}
			row, err := t3codeStartRow(t, b, params)
			f.mu.Lock()
			defer f.mu.Unlock()
			if c.want == "" {
				var re *rpc.Error
				if !errors.As(err, &re) || len(f.launches) != 0 {
					t.Fatalf("err = %v, launches = %q: want a refusal and nothing started", err, f.launches)
				}
				return
			}
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			if !slices.Equal(f.launches, []string{c.want}) {
				t.Fatalf("launches = %q, want %q", f.launches, c.want)
			}
			if got, _ := row["permission_mode"].(string); got != c.rowMode {
				t.Errorf("row permission_mode = %q, want %q", got, c.rowMode)
			}
			if asked, ok := t3codeModes[c.mode]; ok { // never broader than asked
				ran := strings.Split(strings.Fields(c.want)[3], "/")
				if t3codeModeRank(ran[0]) > t3codeModeRank(asked[0]) || (asked[1] == "plan" && ran[1] != "plan") {
					t.Errorf("ran in %s, broader than %s/%s", strings.Fields(c.want)[3], asked[0], asked[1])
				}
			}
			if len(f.full) != 0 {
				t.Errorf("full-access sessions left: %d", len(f.full))
			}
		})
	}

	// A provider that runs only modes broader than the one picked: refused, both when the session would open and with a
	// first message, and nothing starts.
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	f.providers = t3codeFakeProviders()
	f.providers[0]["runtimeModes"] = []string{"full-access"}
	b := t3codeTestBridge(t, f)
	for _, prompt := range []string{"", "go"} {
		_, err := t3codeStartRow(t, b, map[string]any{"cwd": "/code/demo", "launcher": "codex", "permission_mode": proto.ModeDefault,
			"prompt": prompt})
		var re *rpc.Error
		if !errors.As(err, &re) || !strings.Contains(re.Message, "full-access") {
			t.Errorf("prompt %q: err = %v, want a refusal naming the modes it has", prompt, err)
		}
	}
	b.mu.Lock()
	waiting := len(b.waiting)
	b.mu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if waiting != 0 || len(f.launches) != 0 {
		t.Errorf("waiting sessions = %d, launches = %q: want none", waiting, f.launches)
	}
}

// New Agent on a computer whose engine is T3 Code, through the node: the session that waits for its first message shows
// the agent, model, effort and mode its thread will start with (it showed Codex whatever was picked), and the first
// message starts the thread with that effort and mode, after which the row shows the thread as T3 Code lists it, with
// the effort Persona started it with.
func TestT3CodeWaitingSessionShowsWhatItWillStartWith(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	f.startID = "thr-new"
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "T3 Code threads listed", func() bool { return listed(t, n)["t3code-thr-1"].SessionID != "" })

	start := func(params map[string]any) proto.Session {
		t.Helper()
		raw, err := nodeCall(t, n, "session.start", params)
		if err != nil {
			t.Fatalf("start %v: %v", params, err)
		}
		var started struct {
			Session proto.Session `json:"session"`
		}
		_ = json.Unmarshal(raw, &started)
		return started.Session
	}
	shows := func(what string, s proto.Session, agent, model, effort, mode string) {
		t.Helper()
		if s.Agent != agent || s.Model != model || s.Effort != effort || s.PermissionMode != mode {
			t.Errorf("%s: agent %q model %q effort %q mode %q, want %q %q %q %q", what, s.Agent, s.Model, s.Effort,
				s.PermissionMode, agent, model, effort, mode)
		}
	}

	s := start(map[string]any{"cwd": "/code/demo/src", "launcher": "claude", "effort": "xhigh", "permission_mode": proto.ModeDefault})
	sid := s.SessionID
	shows("the start's answer", s, "claude", "claude-sonnet", "xhigh", proto.ModeDefault)
	waitFor(t, "the waiting session listed", func() bool { return listed(t, n)[sid].SessionID == sid })
	shows("the waiting session's row", listed(t, n)[sid], "claude", "claude-sonnet", "xhigh", proto.ModeDefault)

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "Hello T3", "client_msg_id": "first-1"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	launches := slices.Clone(f.launches)
	f.threads = append(t3codeFakeThreads(), map[string]any{"threadId": t3codeFakeLaunched, "projectId": "proj-1", "title": "Hello T3",
		"status": "running", "providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "approval-required",
		"interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
	f.mu.Unlock()
	if want := []string{"mcp claudeAgent/claude-sonnet effort=xhigh approval-required/default"}; !slices.Equal(launches, want) {
		t.Fatalf("launches = %q, want %q", launches, want)
	}
	waitFor(t, "the thread under the waiting session's id", func() bool { return listed(t, n)[sid].Title == "Hello T3" })
	shows("the started thread's row", listed(t, n)[sid], "claude", "claude-sonnet", "xhigh", proto.ModeDefault)

	// Codex with an effort and no mode: the waiting row says Codex, and `t3 thread start` takes the effort.
	s = start(map[string]any{"cwd": "/code/demo", "launcher": "codex", "effort": "high"})
	shows("a Codex start's answer", s, "codex", "gpt-5", "high", "")
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": "Hi codex", "client_msg_id": "first-2"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.launches) != 2 || f.launches[1] != "cli codex/gpt-5 reasoningEffort=high full-access/default" {
		t.Errorf("launches = %q", f.launches)
	}
}
