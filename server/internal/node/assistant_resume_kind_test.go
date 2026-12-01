package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	claudeKindLauncher = "ccx_kind"
	codexKindLauncher  = "cx_kind"
	claudeConversation = "5d0c1a52-3f0e-4b8a-9a51-6f2b7c9e0d14"
)

// probedLaunchers answers the launcher probe for these names (agent by name) for the test's length.
func probedLaunchers(t *testing.T, agents map[string]string) {
	t.Helper()
	probeCache.Lock()
	for name, agent := range agents {
		probeCache.at[name], probeCache.got[name] = time.Now(), proto.LauncherDetail{Agent: agent}
	}
	probeCache.Unlock()
	t.Cleanup(func() {
		probeCache.Lock()
		for name := range agents {
			delete(probeCache.at, name)
			delete(probeCache.got, name)
		}
		probeCache.Unlock()
	})
}

// kindTestNode is a node with a Codex thread (testThread) and a Claude transcript (claudeConversation) on disk.
func kindTestNode(t *testing.T) *Node {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n := codexTestNode(t)
	probedLaunchers(t, map[string]string{claudeKindLauncher: "claude", codexKindLauncher: "codex", "codex": "codex"})
	rollouts := filepath.Join(n.home, ".codex", "sessions", "2026", "11", "05")
	projects := filepath.Join(n.home, ".claude", "projects", "-assistant")
	for _, d := range []string{rollouts, projects} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rollout := filepath.Join(rollouts, "rollout-2026-11-05T19-12-28-"+testThread+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"`+testThread+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projects, claudeConversation+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return n
}

// A conversation resumes on the kind of agent it was started on, whatever kind the launcher asked for runs: the
// main conversation follows "Model Settings › Main Chat" on every message, and a Codex main conversation with the setting moved
// to a Claude launcher failed every message on `claude --resume <thread>` (2026-11-05).
func TestAssistantResumeLauncherKeepsTheConversationsAgent(t *testing.T) {
	n := kindTestNode(t)
	for _, c := range []struct {
		name, id, asked, own string
		want                 string
		switched             bool
	}{
		{"codex thread, claude launcher asked: its own codex launcher", testThread, claudeKindLauncher, codexKindLauncher, codexKindLauncher, true},
		{"codex thread whose own was overwritten by a failed start: plain codex", testThread, claudeKindLauncher, claudeKindLauncher, "codex", true},
		{"codex thread, nothing remembered: plain codex", testThread, "claude", "", "codex", true},
		{"codex thread, another codex launcher: as asked", testThread, "codex", codexKindLauncher, "codex", false},
		{"claude transcript, codex launcher asked: its own claude launcher", claudeConversation, codexKindLauncher, claudeKindLauncher, claudeKindLauncher, true},
		{"claude transcript, nothing remembered: plain claude", claudeConversation, codexKindLauncher, "", "claude", true},
		{"claude transcript, another claude launcher: as asked", claudeConversation, claudeKindLauncher, "claude", claudeKindLauncher, false},
		{"no transcript yet: as asked", "8f7e6d5c-4b3a-4291-8f7e-6d5c4b3a2910", codexKindLauncher, claudeKindLauncher, codexKindLauncher, false},
		{"no launcher asked: its own as before", testThread, "", claudeKindLauncher, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, switched := n.assistantResumeLauncher(context.Background(), c.id, c.asked, sessionState{Launcher: c.own})
			if got != c.want || switched != c.switched {
				t.Fatalf("assistantResumeLauncher = %q, %v; want %q, %v", got, switched, c.want, c.switched)
			}
		})
	}
}

// Sent with a Codex launcher, a Claude conversation is resumed by Claude Code (`--resume <id>`) without the model
// picked for the other launcher, instead of a Codex thread/resume of an id Codex never had.
func TestAssistantSendResumesAClaudeConversationOnClaude(t *testing.T) {
	argv := filepath.Join(t.TempDir(), "argv")
	fakeClaudeHome(t, "printf '%s\\n' \"$@\" > "+argv+"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := kindTestNode(t)
	withFakeHub(t, n)
	n.state.put(claudeConversation, sessionState{Launcher: "claude", Cwd: t.TempDir()})
	id, err := n.assistantSend(context.Background(), claudeConversation, "", codexKindLauncher, "hello", nil, "", "",
		modelExecution{Model: "gpt-model", Fingerprint: "codex-binding"})
	if err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	args := string(raw)
	if !strings.Contains(args, "--resume\n"+claudeConversation+"\n") {
		t.Fatalf("not resumed by claude: %q", args)
	}
	if strings.Contains(args, "gpt-model") {
		t.Fatalf("started with the other launcher's model: %q", args)
	}
	if st, _ := n.state.get(claudeConversation); st.Launcher != "claude" {
		t.Fatalf("its launcher is now %q", st.Launcher)
	}
}

// Sent with a Claude launcher, a Codex thread never goes to claude (it answered "No conversation found" and the
// message was lost every time).
func TestAssistantSendNeverResumesACodexThreadOnClaude(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	fakeClaudeHome(t, "touch "+ran+"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := kindTestNode(t)
	withFakeHub(t, n)
	n.state.put(testThread, sessionState{Launcher: "claude", Cwd: t.TempDir()})
	// There is no codex on this PATH: the start fails, but as Codex's.
	if id, err := n.assistantSend(context.Background(), testThread, "", "claude", "hello", nil, "", ""); err == nil {
		n.stopAssistant(id)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a Codex thread was resumed by claude")
	}
}

// Antigravity profile sessions (agy-pro vs agy-ultra) share one runtime connection, so assistantResumeLauncher must
// distinguish their profile bindings and never overwrite st.Launcher or leak the other profile's model on send.
func TestAssistantResumeLauncherKeepsAgyProfile(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	rt := dialRuntime(t, n, agyProfileHello(n.home))
	const proSID = "agy-pro-11111111-2222-3333-4444-555555555555"
	const ultraSID = "agy-ultra-11111111-2222-3333-4444-555555555555"
	dir := identity.AssistantDir(n.home)
	n.state.put(proSID, sessionState{Launcher: "agy-pro", Cwd: dir})
	n.state.put(ultraSID, sessionState{Launcher: "agy-ultra", Cwd: dir})
	for _, c := range []struct {
		name, id, asked, own string
		want                 string
		switched             bool
	}{
		{"pro session asked ultra: keeps agy-pro", proSID, "agy-ultra", "agy-pro", "agy-pro", true},
		{"ultra session asked pro: keeps agy-ultra", ultraSID, "agy-pro", "agy-ultra", "agy-ultra", true},
		{"ultra session asked bare agy: keeps agy-ultra", ultraSID, "agy", "agy-ultra", "agy-ultra", true},
		{"pro session with corrupted stored launcher: recovers agy-pro", proSID, "agy-ultra", "agy-ultra", "agy-pro", true},
		{"pro session asked claude: keeps agy-pro", proSID, "claude", "agy-pro", "agy-pro", true},
		{"pro session asked agy-pro: unchanged", proSID, "agy-pro", "agy-pro", "agy-pro", false},
		{"ultra session asked agy-ultra: unchanged", ultraSID, "agy-ultra", "agy-ultra", "agy-ultra", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, switched := n.assistantResumeLauncher(context.Background(), c.id, c.asked, sessionState{Launcher: c.own, Cwd: dir})
			if got != c.want || switched != c.switched {
				t.Fatalf("assistantResumeLauncher = %q, %v; want %q, %v", got, switched, c.want, c.switched)
			}
		})
	}

	// End-to-end node send: sending an agy-ultra default+model to an existing agy-pro session drops the ultra model
	// and keeps st.Launcher as agy-pro instead of silently overwriting it to agy-ultra.
	var gotSend map[string]any
	rt.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			_ = json.Unmarshal(raw, &gotSend)
		}
		return map[string]bool{"ok": true}, nil
	}
	if _, err := n.assistantSend(context.Background(), proSID, dir, "agy-ultra", "hello", nil, "", "",
		modelExecution{Model: "ultra-only-model", Fingerprint: "ultra-binding"}); err != nil {
		t.Fatalf("assistantSend on pro session: %v", err)
	}
	if gotSend["model"] != nil && gotSend["model"] != "" {
		t.Fatalf("ultra model leaked to pro session: %v", gotSend)
	}
	if st, _ := n.state.get(proSID); st.Launcher != "agy-pro" {
		t.Fatalf("st.Launcher overwritten to %q, want agy-pro", st.Launcher)
	}

	// Direct assistantSendRuntime call with mismatched profile is refused as defense in depth.
	if _, err := n.assistantSendRuntime(context.Background(), n.assistantRuntime("agy-ultra"), proSID, dir, "agy-ultra", "hi", nil, ""); err == nil {
		t.Fatalf("expected direct cross-profile assistantSendRuntime to fail")
	}
}
