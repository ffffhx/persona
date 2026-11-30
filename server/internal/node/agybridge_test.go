package node

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/proto"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgyBridgeSupervisesAndYieldsToExternalRuntime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "starts")
	oldFind, oldCmd, oldMin, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeRestartMin, agyBridgeProbeEvery
	t.Cleanup(func() {
		findAgyExecutable, agyBridgeCommand = oldFind, oldCmd
		agyBridgeRestartMin, agyBridgeProbeEvery = oldMin, oldProbe
	})
	agyBridgeRestartMin, agyBridgeProbeEvery = 10*time.Millisecond, 10*time.Millisecond
	var probes atomic.Int32
	findAgyExecutable = func() string {
		probes.Add(1)
		return "/opt/agent/bin/agy"
	}
	agyBridgeCommand = func(ctx context.Context, rh *RuntimeHost, agyBin string) (*exec.Cmd, error) {
		script := fmt.Sprintf("echo %s >> %q; trap 'echo stopped >> %q; exit 0' TERM; while :; do sleep 0.02; done", agyBin, marks, marks)
		return exec.Command("/bin/sh", "-c", script), nil
	}

	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := agyProfileHello(n.home)
	ext := dialRuntime(t, n, hello)

	// While an external agy runtime is connected, the built-in supervisor yields.
	n.runtimeHost.setAgyBridge(true)
	defer n.runtimeHost.setAgyBridge(false)
	waitFor(t, "probed while external agy runtime connected", func() bool { return probes.Load() >= 2 })
	if len(starts(marks)) != 0 {
		t.Fatalf("started while external agy runtime was connected: %v", starts(marks))
	}

	// Once the external runtime leaves, the built-in supervisor starts companion.mjs and stops cleanly.
	_ = ext.conn.Close()
	waitFor(t, "built-in agy companion started", func() bool { return len(starts(marks)) == 1 })
	if got := starts(marks); got[0] != "/opt/agent/bin/agy" {
		t.Fatalf("unexpected agy binary: %v", got)
	}
	n.runtimeHost.setAgyBridge(false)
	if got := starts(marks); len(got) != 2 || got[1] != "stopped" {
		t.Fatalf("companion was not stopped cleanly: %v", got)
	}
}

func TestAgyBridgeJSRuntimeRequiresSQLite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	writeFakeNode := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	noSQLite := writeFakeNode("node-20", "exit 1")
	t.Setenv("PERSONA_NODEJS", noSQLite)
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	if js, err := findAgyJSRuntime(context.Background()); err == nil && js.Path == noSQLite {
		t.Fatalf("accepted Node without node:sqlite: %+v", js)
	}

	withSQLite := writeFakeNode("node-22", "printf 22.14.0")
	t.Setenv("PERSONA_NODEJS", withSQLite)
	js, err := findAgyJSRuntime(context.Background())
	if err != nil || js.Path != withSQLite {
		t.Fatalf("findAgyJSRuntime = %+v, %v; want %s", js, err, withSQLite)
	}
}

// Exercise the node's normal session.start path and the shipped companion on a private
// Unix socket. The only substituted program is the native ACP fixture.
func TestAgyProSharedCompanionDispatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Pro rollout")
	}
	js, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node with sqlite required for the companion")
	}
	if err = exec.Command(js, "-e", "require('node:sqlite')").Run(); err != nil {
		t.Skip("node:sqlite unavailable")
	}
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	root := filepath.Join(n.home, ".config/herdr-app/data/antigravity-profiles/pro/home/.gemini/antigravity-cli")
	if err = os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, ".persona-pro-slots.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../../../integrations/antigravity")
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(n.home, "fake-agy")
	if err = os.WriteFile(fake, []byte(fmt.Sprintf("#!/bin/sh\nexec %q %q \"$@\"\n", js, filepath.Join(source, "test/fake-acp-slots.mjs"))), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(js, filepath.Join(source, "companion.mjs"), "--socket", n.runtimeSock, "--agy-bin", fake, "--parent-stdin", "--no-update")
	cmd.Env = []string{"HOME=" + n.home, "PATH=" + os.Getenv("PATH")}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = cmd.Wait() })
	waitFor(t, "isolated Pro companion", func() bool { return n.runtimeOf("agy") != nil })
	raw, err := nodeCall(t, n, "launchers.list", map[string]any{})
	var picker struct{ Launchers []proto.Launcher }
	if err != nil || json.Unmarshal(raw, &picker) != nil {
		t.Fatalf("launcher inventory: %s, %v", raw, err)
	}
	for _, name := range []string{"agy", "agy-pro", "agy-ultra"} {
		got := byName(picker.Launchers)[name]
		if got.Name != name || got.AgySharedSessions != (name != "agy-ultra") {
			t.Fatalf("wrong rollout advertisement: %+v", got)
		}
	}

	start := func(name, job string) error {
		_, err := nodeCall(t, n, "session.start", map[string]string{"launcher": name, "prompt": job + " 1600", "cwd": n.home, "agy_request_id": job})
		return err
	}
	finished := func(want int) bool {
		b, _ := os.ReadFile(filepath.Join(root, "jobs"))
		return strings.Count(string(b), `"event":"end"`) == want
	}
	before := time.Now()
	if err := start("agy", "solo"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "solo completion", func() bool { return finished(1) })
	solo := time.Since(before)
	before = time.Now()
	results := make(chan error, 2)
	go func() { results <- start("agy", "parallel-a") }()
	go func() { results <- start("agy-pro", "parallel-b") }()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "parallel completion", func() bool { return finished(3) })
	pair := time.Since(before)
	if pair > solo*12/10 {
		t.Fatalf("pair %v exceeded 1.2 x solo %v", pair, solo)
	}
	audit, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(audit), `"method":"initialize"`) != 1 || strings.Count(string(audit), `"method":"session/new"`) != 3 {
		t.Fatalf("unexpected native lifecycle: %s", audit)
	}
	if err := start("agy-pro", "parallel-a"); err != nil {
		t.Fatal(err)
	}
	audit, err = os.ReadFile(filepath.Join(root, "calls"))
	if err != nil || strings.Count(string(audit), `"method":"session/new"`) != 3 {
		t.Fatal("node lost the start idempotency key")
	}
	t.Logf("node RPC submission through command completion: single=%v pair=%v", solo, pair)

	t.Run("archive waits for the target cancellation receipt", func(t *testing.T) {
		var result struct{ Session proto.Session }
		raw, err := nodeCall(t, n, "session.start", map[string]string{"launcher": "agy-pro", "prompt": "archive-job 15000", "cwd": n.home, "agy_request_id": "archive"})
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Session.SessionID == "" {
			t.Fatalf("start: %s, %v", raw, err)
		}
		id := result.Session.SessionID
		// Archive on the start reply, before waiting for any inventory push.
		raw, err = nodeCall(t, n, "session.archive", map[string]string{"session_id": id})
		var receipt nativeArchiveResult
		if err != nil || json.Unmarshal(raw, &receipt) != nil || !receipt.Settled {
			t.Fatalf("archive immediately after start: %s, %v", raw, err)
		}
		query := `const db = new (require("node:sqlite").DatabaseSync)(process.argv[1], {readOnly:true});
const row = db.prepare("SELECT state,evidence FROM turns WHERE raw=? AND request='archive'").get(process.argv[2]);
console.log(row.state, JSON.parse(row.evidence).outcome);`
		got, err := exec.Command(js, "-e", query, filepath.Join(root, ".persona-pro-sessions.sqlite"), strings.TrimPrefix(id, "agy-pro-")).Output()
		if err != nil || strings.TrimSpace(string(got)) != "settled cancelled" {
			t.Fatalf("archived turn: %s, %v", got, err)
		}
		// Retry after an acknowledgement was lost. The now idle owner has no new turn to cancel.
		for _, method := range []string{"session.archive", "session.unarchive"} {
			raw, err = nodeCall(t, n, method, map[string]string{"session_id": id})
			if err != nil || json.Unmarshal(raw, &receipt) != nil || !receipt.Settled {
				t.Fatalf("%s on settled owner: %s, %v", method, raw, err)
			}
		}
	})

	t.Run("crash recovery question reaches the hub and its answer consumes the original request", func(t *testing.T) {
		asked := make(chan proto.Interaction, 1)
		reply := make(chan struct{})
		defer close(reply)
		hub.mu.Lock()
		hub.resolve = func(ix proto.Interaction) proto.Resolution {
			select {
			case asked <- ix:
			default:
			}
			<-reply
			if len(ix.Questions) != 1 {
				return proto.Resolution{Dismiss: true}
			}
			return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "已核对，未执行"}}
		}
		hub.mu.Unlock()

		params := map[string]string{"launcher": "agy-pro", "prompt": "crash-before-tool", "cwd": n.home, "agy_request_id": "crashed"}
		raw, err := nodeCall(t, n, "session.start", params)
		var original struct{ Session proto.Session }
		if err != nil || json.Unmarshal(raw, &original) != nil || original.Session.SessionID == "" {
			t.Fatalf("start: %s, %v", raw, err)
		}
		select {
		case ix := <-asked:
			if ix.Kind != proto.IxQuestion || ix.ID == "" || ix.SessionID != original.Session.SessionID || len(ix.Questions) != 1 {
				t.Fatalf("unexpected recovery interaction: %+v", ix)
			}
			opts := ix.Questions[0].Options
			if len(opts) != 2 || opts[0].Label != "已核对，未执行" || opts[1].Label != "已执行" {
				t.Fatalf("unexpected recovery choices: %+v", opts)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("hub did not receive a recovery card")
		}
		reply <- struct{}{}
		waitFor(t, "original start key adopted after the card answer", func() bool {
			raw, err := nodeCall(t, n, "session.start", params)
			var retry struct{ Session proto.Session }
			return err == nil && json.Unmarshal(raw, &retry) == nil && retry.Session.SessionID == original.Session.SessionID
		})
		rawID := strings.TrimPrefix(original.Session.SessionID, "agy-pro-")
		audit, err := os.ReadFile(filepath.Join(root, "calls"))
		if err != nil || strings.Count(string(audit), `"method":"session/prompt","raw":"`+rawID+`"`) != 1 {
			t.Fatalf("expected a single original prompt: %v, %s", err, audit)
		}
	})
}
