package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func agyProfileHello(home string) map[string]any {
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	caps := hello["caps"].(map[string]any)
	caps["models"], caps["check"] = true, true
	var launchers []map[string]any
	for _, name := range []string{"agy", "agy-pro", "agy-ultra"} {
		profile := "pro"
		if name == "agy-ultra" {
			profile = "ultra"
		}
		launchers = append(launchers, map[string]any{"name": name, "agent": "agy", "assistant": true, "agy_profile_protocol": 1, "env": map[string]string{"HOME": filepath.Join(home, ".config", "herdr-app", "data", "antigravity-profiles", profile, "home")}})
	}
	hello["launchers"] = launchers
	return hello
}

// Feed the real discovery parser into the node's normal launcher and assistant paths: installing the plain CLI
// must not turn it into an explicit shell override of its assistant-capable companion (#9181).
func TestAgyCommandOnPathUsesConnectedAssistantRuntime(t *testing.T) {
	for _, override := range []string{"", "function", "alias", "helper"} {
		t.Run("override="+override, func(t *testing.T) {
			parts := []string{"", "", "", "", "", "", "", "/opt/agent/bin/agy", "", ""}
			switch override {
			case "function":
				parts[8] = "agy\n"
			case "alias":
				parts[1] = "agy\x1f/opt/custom/bin/agy\x1f\x1e"
			case "helper":
				parts[0] = "agy https://gateway.example.com custom-model\n"
			}
			ls, _, _, _ := mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
			withShellLaunchers(t) // owns and restores the global discovery cache
			launcherCache.Lock()
			launcherCache.list = ls
			launcherCache.Unlock()
			n, hub := runtimeNode(t)
			assistantHub(hub)
			if n.runtimeOf("agy") != nil {
				t.Fatal("no connected runtime should own the launcher")
			}
			hello := agyProfileHello(n.home)
			host := dialRuntime(t, n, hello)
			host.answer = func(method string, _ json.RawMessage) (any, error) {
				if method == "launchers.models" {
					return proto.LauncherModels{Models: []proto.AgentModel{{ID: "runtime-model"}}}, nil
				}
				if method == "session.start" {
					return map[string]any{"session": map[string]any{"session_id": "agy-assistant-test", "cwd": n.home, "status": "idle"}}, nil
				}
				return map[string]any{"ok": true}, nil
			}
			raw, err := nodeCall(t, n, "launchers.list", map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			var listed struct{ Launchers []proto.Launcher }
			if err := json.Unmarshal(raw, &listed); err != nil {
				t.Fatal(err)
			}
			var picks []proto.Launcher
			for _, l := range listed.Launchers {
				if l.Name == "agy" {
					picks = append(picks, l)
				}
			}
			if len(picks) != 1 {
				t.Fatalf("ambiguous AGY launcher: %+v", picks)
			}
			if !picks[0].Assistant || picks[0].Source != "agy" {
				t.Fatalf("plain CLI shadowed the assistant runtime: %+v", picks[0])
			}
			if agent, err := n.assistantAgent(context.Background(), "agy"); err != nil || agent != assistantOnRuntime {
				t.Fatalf("assistant agent: %s %v", agent, err)
			}
			models, err := nodeCall(t, n, "launchers.models", map[string]any{"name": "agy"})
			if err != nil || !strings.Contains(string(models), `"id":"runtime-model"`) {
				t.Fatalf("runtime model catalog: %s %v", models, err)
			}
			if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy",
				"cwd": filepath.Join(n.home, ".persona", "assistant"), "text": "test task", "model": "runtime-model"}); err != nil {
				t.Fatal(err)
			}
			if len(host.got("session.start")) != 1 || len(host.got("session.send")) != 1 {
				t.Fatal("assistant task did not use the runtime protocol")
			}
			var start map[string]any
			_ = json.Unmarshal(host.got("session.start")[0], &start)
			env, _ := start["env"].(map[string]any)
			if start["assistant"] != true || start["launcher"] != "agy" || start["model"] != "runtime-model" || env["HOME"] != filepath.Join(n.home, ".config", "herdr-app", "data", "antigravity-profiles", "pro", "home") {
				t.Fatalf("assistant settings changed: %+v", start)
			}
			_ = host.conn.Close()
			waitFor(t, "runtime released after disconnect", func() bool { return n.runtimeOf("agy") == nil })
			if n.assistantRuntime("agy") != nil {
				t.Fatal("disconnected runtime remained an assistant launcher")
			}
			raw, err = nodeCall(t, n, "launchers.list", map[string]any{})
			listed.Launchers = nil
			if err != nil || json.Unmarshal(raw, &listed) != nil {
				t.Fatalf("disconnected launcher list: %s %v", raw, err)
			}
			if l := byName(listed.Launchers)["agy"]; l.Name != "" {
				t.Fatalf("offline canonical name offered a fallback: %+v", l)
			}
		})
	}
}

func TestAgyProfileDispatch(t *testing.T) {
	withShellLaunchers(t, "claude", "codex", "traexcc")
	n, _ := runtimeNode(t)
	root := filepath.Join(n.home, ".config", "herdr-app", "data", "antigravity-profiles")
	pro, ultra := filepath.Join(root, "pro", "home"), filepath.Join(root, "ultra", "home")
	host := dialRuntime(t, n, agyProfileHello(n.home))
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		return map[string]any{"session": map[string]any{"session_id": "agy-task", "cwd": n.home, "status": "idle"}}, nil
	}
	n.setManaged([]proto.ManagedLauncher{{Name: "agy", Agent: "agy", Env: "HOME=" + ultra}, {Name: "agy-pro", Agent: "agy", Env: "HOME=" + ultra}, {Name: "agy-ultra", Agent: "agy", Env: "HOME=" + pro}, {Name: "account", Agent: "agy", Env: "OTHER=value\nexport HOME='~/.config/herdr-app/data/antigravity-profiles/ultra/home'"}})
	for _, method := range []string{"session.start", "session.start.work"} {
		for _, tt := range []struct{ name, want string }{{"", pro}, {"agy", pro}, {"agy-pro", pro}, {"agy-ultra", ultra}, {"account", ultra}} {
			args := map[string]string{"agent_type": "agy", "cwd": n.home}
			if tt.name != "" {
				args["launcher"] = tt.name
			}
			if _, err := nodeCall(t, n, method, args); err != nil {
				t.Fatalf("%s %q: %v", method, tt.name, err)
			}
			starts := host.got("session.start")
			var result struct{ Env map[string]string }
			if err := json.Unmarshal(starts[len(starts)-1], &result); err != nil || len(result.Env) != 1 || result.Env["HOME"] != tt.want {
				t.Fatalf("%s %q: env %v, err %v", method, tt.name, result.Env, err)
			}
		}
	}
	for _, name := range []string{"claude", "codex", "traexcc"} {
		if h, _ := n.startRuntime(name); h != nil {
			t.Errorf("%s was routed to a runtime despite its terminal launcher", name)
		}
	}
}

func TestAgyDefaultRefusesMissingOrLegacyCompanion(t *testing.T) {
	withShellLaunchers(t)
	n, _ := runtimeNode(t)
	args := map[string]string{"agent_type": "agy", "cwd": n.home}
	if _, err := nodeCall(t, n, "session.start", args); err == nil {
		t.Fatal("started with no profile runtime")
	}
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	raw, _ := json.Marshal(hello)
	if _, err := n.runtimeHost.request(t.Context(), &runtimeConn{}, "runtime.hello", raw); err == nil || !strings.Contains(err.Error(), "agy_profiles_v1") {
		t.Fatalf("legacy handshake: %v", err)
	}
	args["launcher"] = "agy"
	if _, err := nodeCall(t, n, "session.start", args); err == nil {
		t.Fatal("started on a runtime that inherits the companion HOME")
	}
}

func TestNonAgyRuntimeStartKeepsLauncherEnvironmentPrivate(t *testing.T) {
	withShellLaunchers(t)
	n, _ := runtimeNode(t)
	hello := dshHello()
	names := []string{"claude", "codex", "traexcc"}
	var defs []map[string]any
	for _, name := range names {
		defs = append(defs, map[string]any{"name": name, "env": map[string]string{"HOME": "/unused"}})
	}
	hello["launchers"] = defs
	rt := dialRuntime(t, n, hello)
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		return map[string]any{"session": map[string]any{"session_id": "session-normal", "cwd": n.home, "status": "idle"}}, nil
	}
	for _, name := range names {
		if _, err := nodeCall(t, n, "session.start", map[string]string{"launcher": name, "cwd": n.home}); err != nil {
			t.Fatal(err)
		}
		starts := rt.got("session.start")
		var params map[string]any
		if err := json.Unmarshal(starts[len(starts)-1], &params); err != nil || params["launcher"] != name || params["env"] != nil {
			t.Fatalf("unexpected %s start: %v (%v)", name, params, err)
		}
	}
}

func TestAgyManagedProbesAndStartsUseSameAccount(t *testing.T) {
	withShellLaunchers(t)
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	root := filepath.Join(n.home, ".config", "herdr-app", "data", "antigravity-profiles")
	rt.answer = func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			Launcher string
			Env      map[string]string
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		profile := filepath.Base(filepath.Dir(p.Env["HOME"]))
		if p.Launcher != "managed" || p.Env["HOME"] != filepath.Join(root, profile, "home") {
			return nil, fmt.Errorf("wrong profile payload: %s", raw)
		}
		switch method {
		case "launchers.models":
			return proto.LauncherModels{Models: []proto.AgentModel{{ID: profile}}}, nil
		case "launchers.check":
			return proto.LauncherCheck{OK: profile == "pro", Model: profile}, nil
		case "session.start":
			return map[string]any{"session": map[string]any{"session_id": "agy-" + profile + "-task", "cwd": n.home, "status": "idle"}}, nil
		}
		return nil, fmt.Errorf("unexpected call %s", method)
	}
	for _, p := range []string{"ultra", "pro"} {
		n.setManaged([]proto.ManagedLauncher{{Name: "managed", Agent: "agy", Env: "HOME=" + filepath.Join(root, p, "home")}})
		for _, purpose := range []string{"assistant", ""} {
			args := map[string]any{"name": "managed", "purpose": purpose, "refresh": true}
			models, err := nodeCall(t, n, "launchers.models", args)
			var catalog proto.LauncherModels
			if err != nil || json.Unmarshal(models, &catalog) != nil || len(catalog.Models) != 1 || catalog.Models[0].ID != p {
				t.Fatalf("models %s: %s %v", p, models, err)
			}
			raw, err := nodeCall(t, n, "launchers.check", args)
			var check proto.LauncherCheck
			if err != nil || json.Unmarshal(raw, &check) != nil || check.Model != p || check.Profile != p || check.OK != (p == "pro") {
				t.Fatalf("check %s: %s %v", p, raw, err)
			}
		}
		res, err := nodeCall(t, n, "session.start", map[string]string{"launcher": "managed", "cwd": n.home})
		if err != nil || !strings.Contains(string(res), "agy-"+p+"-task") {
			t.Fatalf("start %s: %s %v", p, res, err)
		}
	}
}

func TestAgyCatalogReplacementBeforeStartRPC(t *testing.T) {
	withShellLaunchers(t)
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	for _, change := range []string{"removed", "rebound", "different agent"} {
		t.Run(change, func(t *testing.T) {
			m := proto.ManagedLauncher{Name: "team", Agent: "agy", Env: "HOME=~/.config/herdr-app/data/antigravity-profiles/ultra/home"}
			n.setCatalog([]proto.ManagedLauncher{m})
			ctx := n.withAgyDispatch(t.Context(), m.Name)
			chosen, _ := n.startRuntimeIn(ctx, m.Name)
			if chosen == nil {
				t.Fatal("fixture did not select AGY")
			}
			switch change {
			case "removed":
				n.setCatalog(nil)
			case "rebound":
				m.Env = "HOME=~/.config/herdr-app/data/antigravity-profiles/pro/home"
				n.setCatalog([]proto.ManagedLauncher{m})
			case "different agent":
				m.Agent = "codex"
				n.setManaged([]proto.ManagedLauncher{m})
			}
			_, _, err := n.runtimeStartOn(ctx, chosen, runtimeStartParams{Launcher: m.Name, Cwd: n.home})
			if err == nil || !strings.Contains(err.Error(), "retry") || len(rt.got("session.start")) != 0 {
				t.Fatalf("changed launcher dispatched: %v", err)
			}
		})
	}
}

func TestAgyBareSessionAfterNodeRestart(t *testing.T) {
	n, _ := runtimeNode(t)
	dialRuntime(t, n, agyProfileHello(n.home))
	id := "agy-11111111-2222-3333-4444-555555555555"
	owner, _, ok := n.runtimes.belongs(id)
	if !ok || owner == nil || owner.id() != agyRuntimeID {
		t.Fatal("unlisted historical ID never reaches ownership verification")
	}
	if _, _, ok := n.runtimes.belongs("agy-other-plugin"); ok {
		t.Fatal("claimed unrelated ID")
	}
}

func TestAgyFailureCarriesDispatchedProfile(t *testing.T) {
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	m := proto.ManagedLauncher{Name: "team", Agent: "agy", Env: "HOME=~/.config/herdr-app/data/antigravity-profiles/ultra/home"}
	n.setManaged([]proto.ManagedLauncher{m})
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			m.Env = "HOME=~/.config/herdr-app/data/antigravity-profiles/pro/home"
			n.setManaged([]proto.ManagedLauncher{m})
			return nil, &rpc.Error{Code: "account_unavailable", Message: "fixture", Data: json.RawMessage(`{"detail":"original"}`)}
		}
		return map[string]any{}, nil
	}
	_, err := nodeCall(t, n, "session.start", map[string]any{"launcher": "team", "cwd": n.home})
	var re *rpc.Error
	var d map[string]string
	if !errors.As(err, &re) || json.Unmarshal(re.Data, &d) != nil || d["agy_profile"] != "ultra" || d["detail"] != "original" || re.Code != "account_unavailable" {
		t.Fatalf("failure metadata = %v (%v)", d, err)
	}
}

func TestAgyPullChangedDuringDispatch(t *testing.T) {
	n, hub := runtimeNode(t)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	m := proto.ManagedLauncher{Name: "team", Agent: "agy", Withheld: true, Delivery: proto.DeliveryOnDemand, Rev: "ultra-revision"}
	n.setCatalog([]proto.ManagedLauncher{m})
	rt.answer = func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"session": map[string]any{"session_id": "agy-pro-retry", "cwd": n.home, "status": "idle"}}, nil
	}
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method != "launchers.pull" {
			return nil, nil, false
		}
		latest := m
		latest.Withheld = false
		latest.Rev = "pro-revision"
		latest.Env = "HOME=~/.config/herdr-app/data/antigravity-profiles/pro/home"
		return map[string]any{"launcher": latest}, nil, true
	}
	hub.mu.Unlock()
	_, err := nodeCall(t, n, "session.start", map[string]any{"launcher": "team", "cwd": n.home})
	if err == nil || !strings.Contains(err.Error(), "retry") || len(rt.got("session.start")) != 0 {
		t.Fatalf("stale pull: starts=%d error=%v", len(rt.got("session.start")), err)
	}
	if got, _ := n.managedLauncher("team"); !got.Withheld {
		t.Fatal("cached a different revision")
	}
	t.Logf("rejected stale pull: starts=0; %v", err)
	current := m
	current.Rev = "pro-revision"
	n.setCatalog([]proto.ManagedLauncher{current})
	_, err = nodeCall(t, n, "session.start", map[string]any{"launcher": "team", "cwd": n.home})
	starts := rt.got("session.start")
	var req struct{ Env map[string]string }
	if err != nil || len(starts) != 1 || json.Unmarshal(starts[0], &req) != nil || proto.AgyHomeProfile(req.Env["HOME"]) != "pro" {
		t.Fatalf("fresh retry: starts=%d env=%v err=%v", len(starts), req.Env, err)
	}

}

func TestAgyWithheldSnapshotRequiresOriginalCatalog(t *testing.T) {
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	for _, rev := range []string{"", "fixture-revision"} {
		old := proto.ManagedLauncher{Name: "team", Agent: "agy", Withheld: true, Rev: rev, Delivery: proto.DeliveryOnDemand}
		n.setCatalog([]proto.ManagedLauncher{old})
		ctx := n.withAgyDispatch(t.Context(), "team")
		chosen, _ := n.startRuntimeIn(ctx, "team")
		entry := old
		entry.Env = "HOME=~/.config/herdr-app/data/antigravity-profiles/pro/home"
		n.setManaged([]proto.ManagedLauncher{entry})
		_, _, err := n.runtimeStartOn(ctx, chosen, runtimeStartParams{Launcher: "team", Cwd: n.home})
		if err == nil || !strings.Contains(err.Error(), "retry") || len(rt.got("session.start")) != 0 {
			t.Fatalf("replaced catalog revision %q: starts=%d err=%v", rev, len(rt.got("session.start")), err)
		}
	}
}

func TestAgyManagedNameOnPaseo(t *testing.T) {
	for _, sameKind := range []bool{false, true} {
		for _, online := range []bool{false, true} {
			t.Run(fmt.Sprintf("same_kind_%t/local_online_%t", sameKind, online), func(t *testing.T) {
				n, _ := runtimeNode(t)
				if err := n.useEngine(t.Context(), proto.EnginePaseo); err != nil {
					t.Fatal(err)
				}
				hello := paseoEngineHello()
				hello["caps"].(map[string]any)["same_kind"] = sameKind
				host := dialRuntime(t, n, hello)
				if online {
					dialRuntime(t, n, agyProfileHello(n.home))
				}
				const name = "paseo-claude"
				n.setManaged([]proto.ManagedLauncher{{Name: name, Agent: "agy", Model: "local-only", Env: "HOME=~/.config/herdr-app/data/antigravity-profiles/ultra/home"}})
				if !online && sameKind {
					n.setCatalog([]proto.ManagedLauncher{{Name: name, Agent: "agy", Withheld: true, Rev: "fixture", Delivery: proto.DeliveryOnDemand}})
				}
				if sameKind {
					raw, err := nodeCall(t, n, "launchers.list", map[string]any{"host": proto.EnginePaseo})
					var list struct{ Launchers []proto.Launcher }
					if err != nil || json.Unmarshal(raw, &list) != nil || !slices.ContainsFunc(list.Launchers, func(l proto.Launcher) bool { return l.Name == name && l.Source == "paseo" }) {
						t.Fatalf("picker lacks Paseo provider: %s %v", raw, err)
					}
				}
				host.answer = func(method string, _ json.RawMessage) (any, error) {
					return map[string]any{"session": map[string]any{"session_id": "paseo-managed", "status": "idle", "cwd": "/w"}}, nil
				}
				_, err := nodeCall(t, n, "session.start", map[string]any{"launcher": name, "cwd": "/w"})
				starts := host.got("session.start")
				if err != nil || len(starts) != 1 {
					t.Fatalf("Paseo starts=%d error=%v", len(starts), err)
				}
				var p map[string]any
				if err := json.Unmarshal(starts[0], &p); err != nil || p["launcher"] != name || p["model"] != nil || p["env"] != nil || p["shell_launcher"] != nil {
					t.Fatalf("Paseo RPC = %v", p)
				}
				if h := n.runtimeOfIn(n.withAgyDispatch(t.Context(), name), name); h == nil || h.id() != "paseo" {
					t.Fatal("picker and start disagree on provider")
				}
			})
		}
	}
}

func TestAgyProtectedStartRefusalOnNodeRoutes(t *testing.T) {
	const message = "Ultra 正在保护期，暂时不接任务"
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return nil, &rpc.Error{Code: "agy_profile_protected", Message: message}
		}
		return map[string]any{}, nil
	}
	for _, method := range []string{"session.start", "session.start.work", "assistant.send"} {
		t.Run(method, func(t *testing.T) {
			_, err := nodeCall(t, n, method, map[string]string{
				"agent_type": "agy", "launcher": "agy-ultra", "cwd": cwd, "text": "fixture",
			})
			var refusal *rpc.Error
			if !errors.As(err, &refusal) || refusal.Code != "agy_profile_protected" || refusal.Message != message {
				t.Fatalf("refusal: %+v", err)
			}
		})
	}
	if calls := rt.got("session.send"); len(calls) != 0 {
		t.Fatalf("sent a message after refusing the start: %s", calls)
	}
}

func TestAgyProtectionReachesNodeCaller(t *testing.T) {
	const message = "Ultra 正在保护期，暂时不接任务"
	const sid = "agy-ultra-11111111-2222-3333-4444-555555555555"
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": proto.Session{SessionID: sid, Status: proto.StatusIdle, Cwd: n.home}}, nil
		case "session.send", "launchers.check":
			return nil, &rpc.Error{Code: proto.CodeAgyProfileProtected, Message: message}
		}
		return nil, fmt.Errorf("unexpected runtime call %s", method)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := hub.nodePeer.Call(ctx, "session.start", map[string]string{"launcher": "agy-ultra", "cwd": n.home}, nil); err != nil {
		t.Fatal(err)
	}
	err := hub.nodePeer.Call(ctx, "session.send", map[string]string{"session_id": sid, "text": "continue"}, nil)
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != proto.CodeAgyProfileProtected || refusal.Message != message {
		t.Fatalf("session.send refusal: %+v", err)
	}
	for _, purpose := range []string{"", "assistant"} {
		var check proto.LauncherCheck
		err := hub.nodePeer.Call(ctx, "launchers.check", map[string]string{"name": "agy-ultra", "purpose": purpose}, &check)
		if err != nil || check.OK || check.Profile != "ultra" || check.Error != message || check.ErrorCode != proto.CodeAgyProfileProtected {
			t.Fatalf("launchers.check (%q): %+v, %v", purpose, check, err)
		}
	}
	if len(rt.got("session.start")) != 1 || len(rt.got("session.send")) != 1 || len(rt.got("launchers.check")) != 2 {
		t.Fatalf("unexpected follow-up calls: %v", rt.calls)
	}
}

func TestAgyStandardSingleLauncherFallback(t *testing.T) {
	withShellLaunchers(t)
	n, _ := runtimeNode(t)
	hello := map[string]any{
		"runtime":  "agy",
		"name":     "Antigravity",
		"agent":    "agy",
		"version":  "0.2.0",
		"launcher": "agy",
		"launchers": []map[string]any{{
			"name":                 "agy",
			"agent":                "agy",
			"assistant":            true,
			"agy_profile_protocol": 1,
			"env":                  map[string]string{"HOME": n.home},
		}},
		"caps": map[string]any{"start": true, "check": true},
	}
	rt := dialRuntime(t, n, hello)
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": proto.Session{SessionID: "agy-11111111-2222-3333-4444-555555555555", Status: proto.StatusIdle, Cwd: n.home}}, nil
		case "launchers.check":
			return proto.LauncherCheck{OK: true, Agent: "agy"}, nil
		}
		return map[string]any{}, nil
	}
	if _, err := nodeCall(t, n, "session.start", map[string]any{"launcher": "agy", "cwd": n.home}); err != nil {
		t.Fatalf("standard agy start failed: %v", err)
	}
	starts := rt.got("session.start")
	var req struct {
		Launcher string            `json:"launcher"`
		Env      map[string]string `json:"env"`
	}
	if len(starts) != 1 || json.Unmarshal(starts[0], &req) != nil || req.Launcher != "agy" || req.Env["HOME"] != n.home {
		t.Fatalf("unexpected standard agy start payload: %+v (%s)", req, string(starts[0]))
	}
}
