package node

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func agyRuntimeHello() map[string]any {
	return map[string]any{
		"runtime": agyRuntimeID,
		"name":    "Antigravity",
		"agent":   agyAgent,
		"launchers": []map[string]any{
			{"name": "agy", "agent": agyAgent, "agy_profile_protocol": 1},
			{"name": "agy-ultra", "agent": agyAgent, "assistant": true},
			{"name": "agy-pro", "agent": agyAgent, "assistant": true},
		},
		"caps": map[string]any{
			"start":     true,
			"send":      true,
			"interrupt": true,
			"close":     true,
			"modes":     true,
			"model":     true,
			"assistant": true,
		},
	}
}

func TestStopAndRetireAgyScopedSessionIDs(t *testing.T) {
	const (
		ultraID = "agy-ultra-11111111-2222-4333-8444-555555555555"
		proID   = "agy-pro-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		bareID  = "agy-99999999-8888-4777-8666-555555555555"
	)

	t.Run("listed runtime session returns no_terminal on stop and not_retirable on retire", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rt := dialRuntime(t, n, agyRuntimeHello())
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
			{SessionID: ultraID, Cwd: n.home, Launcher: "agy-ultra", Status: proto.StatusWorking},
			{SessionID: proID, Cwd: n.home, Launcher: "agy-pro", Status: proto.StatusIdle},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "agy runtime rows", func() bool {
			_, _, ok1 := n.runtimes.rowOf(ultraID)
			_, _, ok2 := n.runtimes.rowOf(proID)
			return ok1 && ok2
		})

		for _, id := range []string{ultraID, proID, bareID} {
			if _, err := nodeCall(t, n, "session.stop", map[string]any{"session_id": id}); rpcCode(err) != noTerminal {
				t.Fatalf("session.stop(%s) = %v, want %s", id, err, noTerminal)
			}
			if _, err := nodeCall(t, n, "session.retire", map[string]any{"session_id": id}); rpcCode(err) != notRetirable {
				t.Fatalf("session.retire(%s) = %v, want %s", id, err, notRetirable)
			}
			if _, err := nodeCall(t, n, "session.retire", map[string]any{"session_id": id, "close_terminal": true, "after_exit": true}); rpcCode(err) != notRetirable {
				t.Fatalf("session.retire(close_terminal, %s) = %v, want %s", id, err, notRetirable)
			}
			// Subsequent session.close routes through runtimeFor -> runtimeHandle -> rt.
			if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": id}); err != nil {
				t.Fatalf("session.close(%s) = %v, want nil", id, err)
			}
		}
		if got := len(rt.got("session.close")); got != 3 {
			t.Fatalf("runtime session.close calls = %d, want 3", got)
		}
	})

	t.Run("runtime assistant returns not_retirable on stop", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rt := dialRuntime(t, n, agyRuntimeHello())
		cwd := identity.AssistantDir(n.home)
		n.state.put(ultraID, sessionState{Cwd: cwd, Launcher: "agy-ultra"})
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
			{SessionID: ultraID, Cwd: cwd, Launcher: "agy-ultra", Status: proto.StatusIdle},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "assistant row", func() bool { _, _, ok := n.runtimes.rowOf(ultraID); return ok })

		if _, err := nodeCall(t, n, "session.stop", map[string]any{"session_id": ultraID}); rpcCode(err) != notRetirable {
			t.Fatalf("session.stop(runtime assistant) = %v, want %s", err, notRetirable)
		}
	})

	t.Run("disconnected known runtime returns no_terminal then close fails closed with runtime_away", func(t *testing.T) {
		n, _ := runtimeNode(t)
		n.runtimes.known[proID] = knownSession{runtime: agyRuntimeID, label: "Antigravity", at: time.Now()}
		if _, err := nodeCall(t, n, "session.stop", map[string]any{"session_id": proID}); rpcCode(err) != noTerminal {
			t.Fatalf("session.stop(disconnected known) = %v, want %s", err, noTerminal)
		}
		if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": proID}); rpcCode(err) != "runtime_away" {
			t.Fatalf("session.close(disconnected known) = %v, want runtime_away", err)
		}
	})

	t.Run("pending unlisted runtime fails closed with runtime_away until initial sessions push", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rt := dialRuntime(t, n, agyRuntimeHello())

		if _, err := nodeCall(t, n, "session.stop", map[string]any{"session_id": ultraID}); rpcCode(err) != "runtime_away" {
			t.Fatalf("session.stop before initial runtime.sessions = %v, want runtime_away", err)
		}

		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "initial runtime.sessions", func() bool { return n.runtimes.hasListedRuntimePrefix(ultraID) })

		raw, err := nodeCall(t, n, "session.stop", map[string]any{"session_id": ultraID})
		if err != nil {
			t.Fatalf("session.stop after initial empty list = %v, want nil", err)
		}
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		if out["stopped"] != false {
			t.Fatalf("session.stop result = %v, want stopped=false", out)
		}
	})

	t.Run("unlisted scoped session returns not running and touches no panes", func(t *testing.T) {
		n, f, _ := herdrNode(t)
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		for _, id := range []string{ultraID, proID, bareID} {
			res, err := request(t, n, "session.stop", map[string]any{"session_id": id})
			if err != nil || res["stopped"] != false {
				t.Fatalf("session.stop(%s) = %v, %v; want stopped=false, nil", id, res, err)
			}
			res, err = request(t, n, "session.retire", map[string]any{"session_id": id})
			if err != nil || res["closed"] != false {
				t.Fatalf("session.retire(%s) = %v, %v; want closed=false, nil", id, res, err)
			}
			res, err = request(t, n, "session.retire", map[string]any{"session_id": id, "close_terminal": true, "after_exit": true})
			if err != nil || res["closed"] != false {
				t.Fatalf("session.retire(close_terminal+after_exit, %s) = %v, %v; want closed=false, nil", id, res, err)
			}
		}
		if got := withoutAgentReports(f.trace("pane.send_keys", "tab.close", "pane.close")); len(got) != 0 {
			t.Fatalf("unlisted runtime stop touched terminals: %v", got)
		}
	})

	t.Run("malformed and injection session ids are strictly rejected", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		badIDs := []string{
			"",
			"../etc/passwd",
			"agy-ultra-123/../../etc/passwd",
			`agy-ultra-123\foo`,
			"agy-ultra-123;rm -rf /",
			"agy-ultra-123 with space",
			"-leading-dash",
			"agy-ultra-123\nnewline",
		}
		for _, bad := range badIDs {
			for _, method := range []string{"session.stop", "session.retire"} {
				_, err := request(t, n, method, map[string]any{"session_id": bad})
				if err == nil || !strings.Contains(err.Error(), "invalid session id") {
					t.Fatalf("%s(%q) = %v, want invalid session id", method, bad, err)
				}
			}
		}
	})
}

func TestLauncherModesAgyScopedSessionIDs(t *testing.T) {
	const (
		ultraID = "agy-ultra-11111111-2222-4333-8444-555555555555"
		proID   = "agy-pro-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)

	t.Run("same launcher forwards mode/effort/model to runtime without invalid session id", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rt := dialRuntime(t, n, agyRuntimeHello())
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
			{SessionID: ultraID, Cwd: n.home, Launcher: "agy-ultra", Status: proto.StatusIdle},
			{SessionID: proID, Cwd: n.home, Launcher: "agy-pro", Status: proto.StatusIdle},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "agy runtime rows", func() bool {
			_, _, ok1 := n.runtimes.rowOf(ultraID)
			_, _, ok2 := n.runtimes.rowOf(proID)
			return ok1 && ok2
		})

		// Echoing own launcher with mode/effort reaches runtime session.modes.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": ultraID, "launcher": "agy-ultra", "from": "agy-ultra",
			"permission_mode": "acceptEdits", "effort": "high",
		}); err != nil {
			t.Fatalf("session.modes same launcher with mode/effort = %v", err)
		}
		if got := len(rt.got("session.modes")); got != 1 {
			t.Fatalf("runtime session.modes calls = %d, want 1", got)
		}

		// Echoing own launcher alone succeeds cleanly without hitting runtime.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": proID, "launcher": "agy-pro",
		}); err != nil {
			t.Fatalf("session.modes same launcher only = %v", err)
		}
		if got := len(rt.got("session.modes")); got != 1 {
			t.Fatalf("runtime session.modes calls = %d, want still 1", got)
		}

		// Switching to another launcher is refused cleanly as switch_unsupported (not invalid session id).
		_, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": ultraID, "launcher": "agy-pro", "from": "agy-ultra",
			"permission_mode": "plan",
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeSwitchUnsupported {
			t.Fatalf("session.modes switch launcher = %v, want %s", err, proto.CodeSwitchUnsupported)
		}
		if got := len(rt.got("session.modes")); got != 1 {
			t.Fatalf("runtime session.modes called on launcher switch: %d", got)
		}

		// Stale from is refused as switch_stale.
		_, err = nodeCall(t, n, "session.modes", map[string]any{
			"session_id": ultraID, "launcher": "agy-ultra", "from": "agy-pro",
			"permission_mode": "plan",
		})
		if !errors.As(err, &re) || re.Code != proto.CodeSwitchStale {
			t.Fatalf("session.modes stale from = %v, want %s", err, proto.CodeSwitchStale)
		}

		// Direct switchSession call also classifies runtime session as switch_unsupported (not invalid session id).
		_, _, _, err = n.switchSession(t.Context(), ultraID, false)
		if !errors.As(err, &re) || re.Code != proto.CodeSwitchUnsupported {
			t.Fatalf("switchSession(ultraID) = %v, want %s", err, proto.CodeSwitchUnsupported)
		}
	})

	t.Run("runtime assistant scoped session updates modes when echoing own launcher", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rt := dialRuntime(t, n, agyRuntimeHello())
		cwd := identity.AssistantDir(n.home)
		n.state.put(ultraID, sessionState{Cwd: cwd, Launcher: "agy-ultra", AppMode: "default"})
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
			{SessionID: ultraID, Cwd: cwd, Launcher: "agy-ultra", Status: proto.StatusIdle},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "assistant row", func() bool { _, _, ok := n.runtimes.rowOf(ultraID); return ok })

		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": ultraID, "launcher": "agy-ultra", "permission_mode": "acceptEdits", "effort": "medium",
		}); err != nil {
			t.Fatalf("assistant session.modes = %v", err)
		}
		st, _ := n.state.get(ultraID)
		if st.AppMode != "acceptEdits" || st.AppEffort != "medium" {
			t.Fatalf("assistant saved modes = (%q, %q), want (acceptEdits, medium)", st.AppMode, st.AppEffort)
		}
		if got := len(rt.got("session.modes")); got != 1 {
			t.Fatalf("runtime session.modes calls = %d, want 1", got)
		}

		_, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": ultraID, "launcher": "agy-pro",
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeSwitchUnsupported {
			t.Fatalf("assistant switch launcher = %v, want %s", err, proto.CodeSwitchUnsupported)
		}
	})

	t.Run("unknown own launcher compares with from and unlisted returns modes_not_running", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rt := dialRuntime(t, n, agyRuntimeHello())
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
			{SessionID: proID, Cwd: n.home, Status: proto.StatusIdle},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "pro row", func() bool { _, _, ok := n.runtimes.rowOf(proID); return ok })

		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": proID, "launcher": "agy-pro", "from": "agy-pro", "permission_mode": "plan",
		}); err != nil {
			t.Fatalf("unknown own launcher matching from = %v", err)
		}
		_, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": proID, "launcher": "agy-ultra", "from": "agy-pro", "permission_mode": "plan",
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeSwitchUnsupported {
			t.Fatalf("unknown own launcher differing from = %v, want %s", err, proto.CodeSwitchUnsupported)
		}

		// Unlisted scoped ID returns modes_not_running instead of invalid session id.
		_, err = nodeCall(t, n, "session.modes", map[string]any{
			"session_id": ultraID, "launcher": "agy-ultra", "permission_mode": "plan",
		})
		if !errors.As(err, &re) || re.Code != proto.CodeModesNotRunning {
			t.Fatalf("unlisted scoped id session.modes = %v, want %s", err, proto.CodeModesNotRunning)
		}
	})

	t.Run("malformed ids still rejected in launcherModes and switchSession", func(t *testing.T) {
		n, _ := runtimeNode(t)
		for _, bad := range []string{"", "../etc/passwd", "agy-ultra-1/2", "agy-ultra-1;id", "bad id"} {
			_, err := nodeCall(t, n, "session.modes", map[string]any{
				"session_id": bad, "launcher": "agy-ultra", "permission_mode": "plan",
			})
			if err == nil || !strings.Contains(err.Error(), "invalid session id") {
				t.Fatalf("session.modes(%q) = %v, want invalid session id", bad, err)
			}
			_, _, _, err = n.switchSession(t.Context(), bad, false)
			if err == nil || !strings.Contains(err.Error(), "invalid session id") {
				t.Fatalf("switchSession(%q) = %v, want invalid session id", bad, err)
			}
		}
	})
}
