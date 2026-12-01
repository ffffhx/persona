package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A launcher of the other agent kind picked for a message in an existing conversation is refused with
// launcher_other_kind, not replaced on the node while the app shows the pick (#4662). Same-kind picks, the Main chat
// setting (nothing picked), runtimes and anything unknown go as before.
func TestSendRefusesALauncherOfAnotherAgentKind(t *testing.T) {
	ctx := context.Background()
	s, f := mainChatFixture(t)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw"})
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	f.setSessions("server",
		proto.Session{SessionID: "main", Agent: "codex", Launcher: "cx", Assistant: true},
		proto.Session{SessionID: "claude-side", Agent: "claude", Launcher: "claude", Assistant: true},
		proto.Session{SessionID: "codex-side", Agent: "codex", Launcher: "cx", Assistant: true},
		proto.Session{SessionID: "rt-side", Agent: "agy", Launcher: "agy-rt", Assistant: true})
	send := func(sid, launcher, lang string) (map[string]any, error) {
		p := map[string]any{"text": "hi"}
		if launcher != "" {
			p["launcher"] = launcher
		}
		return s.SendParams(ctx, SendParams{MachineID: "server", SessionID: sid, Lang: lang, Params: p})
	}
	for _, c := range []struct{ sid, launcher, conv, picked string }{
		{"claude-side", "cx", "claude", "codex"},    // a machine's Codex launcher in a Claude conversation
		{"codex-side", "claude", "codex", "claude"}, // plain claude in a Codex one
		{"codex-side", "gw", "codex", "claude"},     // a managed Claude launcher
		{"main", "gw", "codex", "claude"},           // picked in the main chat's chip
	} {
		_, err := send(c.sid, c.launcher, "en")
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != assistantwire.CodeLauncherOtherKind {
			t.Fatalf("%s picked %s: %v", c.sid, c.launcher, err)
		}
		var data map[string]string
		if err := json.Unmarshal(re.Data, &data); err != nil || data["conversation_agent"] != c.conv || data["launcher"] != c.launcher ||
			data["launcher_agent"] != c.picked || data["delivered"] != "none" {
			t.Fatalf("%s picked %s: data %s (%v)", c.sid, c.launcher, re.Data, err)
		}
		if !strings.Contains(re.Message, c.launcher) || !strings.Contains(re.Message, "wasn't sent") {
			t.Fatalf("%s picked %s: message %q", c.sid, c.launcher, re.Message)
		}
	}
	if _, err := send("claude-side", "cx", "zh-Hans"); err == nil || !strings.Contains(err.Error(), "「cx」跑的是 Codex") || !strings.Contains(err.Error(), "跑在 Claude Code 上") {
		t.Fatalf("localized: %v", err)
	}
	for _, c := range []struct{ sid, launcher string }{
		{"claude-side", "gw"},   // same kind
		{"codex-side", "cx"},    // same kind
		{"rt-side", "cx"},       // a runtime's conversation: the node decides
		{"not-listed", "cx"},    // a conversation the machine doesn't list (yet)
		{"main", ""},            // the Main chat setting, nothing picked: the node's swap is the backstop
		{"claude-side", "nope"}, // a launcher the list doesn't have: not refused on a guess
	} {
		p, err := send(c.sid, c.launcher, "en")
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == assistantwire.CodeLauncherOtherKind {
			t.Fatalf("%s with %q refused: %v", c.sid, c.launcher, err)
		}
		if c.launcher == "cx" && c.sid != "not-listed" && (err != nil || p["launcher"] != "cx") {
			t.Fatalf("%s with cx: %v %v", c.sid, p, err)
		}
	}
	f.launcherList = nil // the machine's list can't be read: its Codex alias isn't known to be one
	if _, err := send("claude-side", "cx", "en"); err != nil && strings.Contains(err.Error(), "wasn't sent") && strings.Contains(err.Error(), "Codex") {
		t.Fatalf("refused without the list: %v", err)
	}
}

// Antigravity profile sessions (agy-pro vs agy-ultra) bind to their account at session start by session_id prefix and
// cannot switch accounts in place: picking the other AGY profile (or another engine) is refused with launcher_other_kind
// on both SendParams and pickModel, while same-profile picks stay allowed and an unpicked default change stays non-fatal.
func TestSendAndPickRefuseAgyCrossAccountSwitch(t *testing.T) {
	ctx := context.Background()
	s, f := mainChatFixture(t)
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "agy-pro", Agent: "agy", Source: "agy", Assistant: true},
		proto.Launcher{Name: "agy-ultra", Agent: "agy", Source: "agy", Assistant: true},
	)
	const proSID = "agy-pro-11111111-2222-3333-4444-555555555555"
	const ultraSID = "agy-ultra-11111111-2222-3333-4444-555555555555"
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.agy-ultra"})
	setSettings(t, s, func(v *Settings) { v.Main = proSID })
	f.setSessions("server",
		proto.Session{SessionID: proSID, Agent: "agy", Launcher: "agy-pro", Assistant: true},
		proto.Session{SessionID: ultraSID, Agent: "agy", Launcher: "agy-ultra", Assistant: true},
		proto.Session{SessionID: "claude-side", Agent: "claude", Launcher: "claude", Assistant: true},
		proto.Session{SessionID: "codex-side", Agent: "codex", Launcher: "cx", Assistant: true},
	)
	send := func(sid, launcher, lang string) (map[string]any, error) {
		p := map[string]any{"text": "hi"}
		if launcher != "" {
			p["launcher"] = launcher
		}
		return s.SendParams(ctx, SendParams{MachineID: "server", SessionID: sid, Lang: lang, Params: p})
	}
	for _, c := range []struct{ sid, launcher, conv, picked string }{
		{proSID, "agy-ultra", "agy-pro", "agy-ultra"},
		{ultraSID, "agy-pro", "agy-ultra", "agy-pro"},
		{ultraSID, "agy", "agy-ultra", "agy-pro"},
		{proSID, "claude", "agy-pro", "claude"},
		{ultraSID, "cx", "agy-ultra", "codex"},
		{"claude-side", "agy-ultra", "claude", "agy-ultra"},
		{"codex-side", "agy-pro", "codex", "agy-pro"},
	} {
		_, err := send(c.sid, c.launcher, "en")
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != assistantwire.CodeLauncherOtherKind {
			t.Fatalf("send %s picked %s: got %v, want %s", c.sid, c.launcher, err, assistantwire.CodeLauncherOtherKind)
		}
		var data map[string]string
		if err := json.Unmarshal(re.Data, &data); err != nil || data["conversation_agent"] != c.conv || data["launcher"] != c.launcher ||
			data["launcher_agent"] != c.picked || data["delivered"] != "none" {
			t.Fatalf("send %s picked %s: data %s (%v)", c.sid, c.launcher, re.Data, err)
		}
	}
	if _, err := send(proSID, "agy-ultra", "zh-Hans"); err == nil ||
		!strings.Contains(err.Error(), "Antigravity (Ultra)") || !strings.Contains(err.Error(), "Antigravity (Pro)") {
		t.Fatalf("localized AGY refusal: %v", err)
	}
	// Persisting a cross-account model_pick via pickModel is refused with 409 launcher_other_kind as well.
	for _, c := range []struct{ sid, launcher string }{
		{proSID, "agy-ultra"},
		{ultraSID, "agy-pro"},
	} {
		_, err := s.pickModel(ctx, c.sid, "server", proto.ModelPick{Launcher: c.launcher}, "en")
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != assistantwire.CodeLauncherOtherKind {
			t.Fatalf("pickModel %s -> %s: got %v, want %s", c.sid, c.launcher, err, assistantwire.CodeLauncherOtherKind)
		}
	}
	// Same-account picks succeed on both pickModel and SendParams.
	for _, c := range []struct{ sid, launcher string }{
		{proSID, "agy-pro"},
		{ultraSID, "agy-ultra"},
	} {
		if _, err := s.pickModel(ctx, c.sid, "server", proto.ModelPick{Launcher: c.launcher}, "en"); err != nil {
			t.Fatalf("same-account pickModel %s -> %s: %v", c.sid, c.launcher, err)
		}
		if p, err := send(c.sid, c.launcher, "en"); err != nil || p["launcher"] != c.launcher {
			t.Fatalf("same-account send %s -> %s: %v %v", c.sid, c.launcher, p, err)
		}
	}
	// A stale persisted pick for the other account is also refused on sendOnPick.
	if err := s.setModelPick(ctx, proSID, &modelPick{MachineID: "server", Launcher: "agy-ultra"}); err != nil {
		t.Fatal(err)
	}
	if _, err := send(proSID, "", "en"); err == nil {
		t.Fatalf("stale cross-account pick should be refused")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != assistantwire.CodeLauncherOtherKind {
			t.Fatalf("stale cross-account pick: got %v, want %s", err, assistantwire.CodeLauncherOtherKind)
		}
	}
	// Without a pick, a main chat whose global default moved to agy-ultra still sends (node backstop keeps agy-pro).
	if err := s.setModelPick(ctx, proSID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := send(proSID, "", "en"); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == assistantwire.CodeLauncherOtherKind {
			t.Fatalf("unpicked default mismatch refused unexpectedly: %v", err)
		}
	}
}
