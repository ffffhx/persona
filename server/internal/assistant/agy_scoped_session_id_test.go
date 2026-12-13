package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestContinuationFallsBackToCloseOnNoTerminalForAgyScopedIDs(t *testing.T) {
	for _, sid := range []string{
		"agy-ultra-11111111-2222-4333-8444-555555555555",
		"agy-pro-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
	} {
		t.Run(sid, func(t *testing.T) {
			e := newThreadEnv(t, nil)
			ctx := context.Background()
			e.f.setSessions("box", proto.Session{
				MachineID: "box", SessionID: sid, Agent: "agy", Launcher: "agy-ultra",
				Cwd: "/code", Status: proto.StatusWorking,
			})
			todo, err := e.s.createTaskTodo(ctx, "Continue AGY task", "Notes", "m1", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := e.s.linkTodoAgent(ctx, todo.ID, "box", sid, "prev", "/code", "agy"); err != nil {
				t.Fatal(err)
			}

			var seq []string
			e.f.answerNode(deviceSessionStop, func(_ string, params json.RawMessage) (any, error) {
				var in struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(params, &in)
				seq = append(seq, deviceSessionStop+":"+in.SessionID)
				return nil, &rpc.Error{Code: "no_terminal", Message: "this session belongs to another tool"}
			})
			e.f.answerNode("session.close", func(_ string, params json.RawMessage) (any, error) {
				var in struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(params, &in)
				seq = append(seq, "session.close:"+in.SessionID)
				return map[string]any{"ok": true}, nil
			})

			if _, err := e.s.toolTaskPlan(ctx, "m1", continuesArgs(todo.ID)); err != nil {
				t.Fatal(err)
			}
			old := waitForReplacedAgent(t, e, todo.ID, sid)
			if old.SessionID != sid || old.ReleasedAt == nil {
				t.Fatalf("old AGY agent not released: %+v", old)
			}
			want := deviceSessionStop + ":" + sid + ",session.close:" + sid
			if got := strings.Join(seq, ","); got != want {
				t.Fatalf("stop/close sequence = %q, want %q", got, want)
			}
		})
	}
}

func TestContinuationFailClosedOnCloseOrNonNoTerminalStopErrors(t *testing.T) {
	const sid = "agy-ultra-11111111-2222-4333-8444-555555555555"

	t.Run("no_terminal followed by close error fails closed", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		ctx := context.Background()
		e.f.setSessions("box", proto.Session{
			MachineID: "box", SessionID: sid, Agent: "agy", Status: proto.StatusWorking,
		})
		putTodo(e.s, Todo{ID: "todo_agy_close_err", Title: "AGY close err", Origin: "m1",
			Agents: []TodoAgent{{MachineID: "box", SessionID: sid}}})

		var seq []string
		e.f.answerNode(deviceSessionStop, func(_ string, _ json.RawMessage) (any, error) {
			seq = append(seq, deviceSessionStop)
			return nil, &rpc.Error{Code: "no_terminal", Message: "no terminal"}
		})
		e.f.answerNode("session.close", func(_ string, _ json.RawMessage) (any, error) {
			seq = append(seq, "session.close")
			return nil, &rpc.Error{Code: "runtime_away", Message: "runtime offline"}
		})

		res, err := e.s.toolTaskPlan(ctx, "m1", continuesArgs("todo_agy_close_err"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res, "runtime offline") {
			t.Fatalf("close error not surfaced: %q", res)
		}
		if len(e.f.starts) != 0 || todoNow(e.s, "todo_agy_close_err").Agents[0].ReleasedAt != nil {
			t.Fatalf("failed close unexpectedly started replacement or released agent")
		}
		if got := strings.Join(seq, ","); got != deviceSessionStop+",session.close" {
			t.Fatalf("sequence = %q, want stop then close", got)
		}
	})

	t.Run("not_stopped does not fall back to session.close", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		ctx := context.Background()
		e.f.setSessions("box", proto.Session{
			MachineID: "box", SessionID: sid, Agent: "agy", Status: proto.StatusWorking,
		})
		putTodo(e.s, Todo{ID: "todo_agy_not_stopped", Title: "AGY not stopped", Origin: "m1",
			Agents: []TodoAgent{{MachineID: "box", SessionID: sid}}})

		var seq []string
		e.f.answerNode(deviceSessionStop, func(_ string, _ json.RawMessage) (any, error) {
			seq = append(seq, deviceSessionStop)
			return nil, &rpc.Error{Code: "not_stopped", Message: "agent did not quit"}
		})
		e.f.answerNode("session.close", func(_ string, _ json.RawMessage) (any, error) {
			seq = append(seq, "session.close")
			return map[string]any{"ok": true}, nil
		})

		res, err := e.s.toolTaskPlan(ctx, "m1", continuesArgs("todo_agy_not_stopped"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res, "agent did not quit") {
			t.Fatalf("not_stopped not surfaced: %q", res)
		}
		if got := strings.Join(seq, ","); got != deviceSessionStop {
			t.Fatalf("sequence = %q, want stop only (no session.close)", got)
		}
	})

	t.Run("unlisted AGY session where stop returns stopped=false proceeds without close", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		ctx := context.Background()
		e.f.setSessions("box") // unlisted on node
		todo, err := e.s.createTaskTodo(ctx, "Unlisted AGY", "Notes", "m1", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgent(ctx, todo.ID, "box", sid, "prev", "/code", "agy"); err != nil {
			t.Fatal(err)
		}

		var seq []string
		e.f.answerNode(deviceSessionStop, func(_ string, _ json.RawMessage) (any, error) {
			seq = append(seq, deviceSessionStop)
			return map[string]any{"stopped": false}, nil
		})
		e.f.answerNode("session.close", func(_ string, _ json.RawMessage) (any, error) {
			seq = append(seq, "session.close")
			return map[string]any{"ok": true}, nil
		})

		if _, err := e.s.toolTaskPlan(ctx, "m1", continuesArgs(todo.ID)); err != nil {
			t.Fatal(err)
		}
		old := waitForReplacedAgent(t, e, todo.ID, sid)
		if old.SessionID != sid || old.ReleasedAt == nil {
			t.Fatalf("unlisted AGY agent not released: %+v", old)
		}
		if got := strings.Join(seq, ","); got != deviceSessionStop {
			t.Fatalf("sequence = %q, want stop only", got)
		}
	})
}

func TestCancelClosesAgyScopedAgentOnNoTerminal(t *testing.T) {
	const sid = "agy-pro-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	ft, row := closeTestService(t, func(r *proto.Session) {
		r.SessionID = sid
		r.Agent = "agy"
		r.Launcher = "agy-pro"
		r.PaneID = ""
	})
	ft.f.setSessions("mac", row)

	var calls []string
	ft.f.answerNode(deviceSessionStop, func(_ string, params json.RawMessage) (any, error) {
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &in)
		calls = append(calls, deviceSessionStop+":"+in.SessionID)
		return nil, &rpc.Error{Code: "no_terminal", Message: "this session belongs to another tool"}
	})
	ft.f.answerNode("session.close", func(_ string, params json.RawMessage) (any, error) {
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &in)
		calls = append(calls, "session.close:"+in.SessionID)
		gone := row
		gone.Status, gone.State = proto.StatusOffline, proto.StateOffline
		ft.d.setSessions("mac", []proto.Session{gone})
		return map[string]any{"ok": true}, nil
	})

	s, ctx := ft.s, context.Background()
	todo, err := s.createTodo(ctx, "Cancel AGY", "Cancel AGY", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "mac", sid, "x", "/code", "agy"); err != nil {
		t.Fatal(err)
	}
	s.stopCancelledAgent(ctx, todo.ID, "mac", sid)

	want := deviceSessionStop + ":" + sid + ",session.close:" + sid
	if got := strings.Join(calls, ","); got != want {
		t.Fatalf("cancel stop/close calls = %q, want %q", got, want)
	}
	if !archivedIDs(t, s)[sid] {
		t.Fatalf("cancelled AGY session %s was not archived", sid)
	}
}

func TestTaskSpawnCleanupFallsBackToCloseOnNoTerminalForAgyScopedChild(t *testing.T) {
	const childID = "agy-ultra-99999999-8888-4777-8666-555555555555"
	s, f, todo := spawnFixture(t, "agy-ultra", "acceptEdits")
	f.launcherList = []proto.Launcher{{Name: "agy-ultra", Agent: "agy"}}
	ctx := context.Background()

	var cleanup []string
	f.onStart = func(_ *fakeHub, _ map[string]any) {
		// Simulate caller task closing while child start is in flight so linking fails and triggers cleanup.
		s.todos.mu.Lock()
		if cur, ok := s.todos.todos[todo.ID]; ok {
			cur.Supervision = nil
			s.todos.todos[todo.ID] = cur
		}
		s.todos.mu.Unlock()
	}
	f.startReply = func(_ map[string]any, sess *proto.Session) *proto.StartInstead {
		sess.SessionID = childID
		sess.Agent = "agy"
		return nil
	}
	f.answerNode(deviceSessionStop, func(_ string, params json.RawMessage) (any, error) {
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &in)
		cleanup = append(cleanup, deviceSessionStop+":"+in.SessionID)
		return nil, &rpc.Error{Code: "no_terminal", Message: "this session belongs to another tool"}
	})
	f.answerNode("session.close", func(_ string, params json.RawMessage) (any, error) {
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &in)
		cleanup = append(cleanup, "session.close:"+in.SessionID)
		return map[string]any{"ok": true}, nil
	})

	res := s.mcpCall(ctx, "box", "s1", "task_spawn", json.RawMessage(spawnArgs), false)
	if !res.IsError {
		t.Fatalf("expected spawn link failure error, got: %+v", res)
	}
	want := deviceSessionStop + ":" + childID + ",session.close:" + childID
	if got := strings.Join(cleanup, ","); got != want {
		t.Fatalf("spawn cleanup calls = %q, want %q (res=%s)", got, want, res.Content[0].Text)
	}
	if !strings.Contains(res.Content[0].Text, "stop result: <nil>") {
		t.Fatalf("expected clean close stop result, got: %s", res.Content[0].Text)
	}
}

func waitForReplacedAgent(t *testing.T, e *threadEnv, todoID, oldSID string) TodoAgent {
	t.Helper()
	var old TodoAgent
	waitFor(t, "a new agent replacing "+oldSID+" on "+todoID, func() bool {
		fresh := false
		for _, a := range todoNow(e.s, todoID).Agents {
			if a.SessionID == oldSID {
				old = a
			} else if a.ReleasedAt == nil && a.DismissedAt == nil {
				fresh = true
			}
		}
		return fresh
	})
	return old
}
