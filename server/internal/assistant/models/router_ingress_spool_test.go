package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type routerSpoolCountingHost struct {
	Host
	startCalls atomic.Int32
	gate       chan struct{}
	settings   SettingsView
}

func (h *routerSpoolCountingHost) StartEventWrite(write func()) {
	h.startCalls.Add(1)
	go func() {
		if h.gate != nil {
			<-h.gate
		}
		write()
	}()
}

func (h *routerSpoolCountingHost) Canonical(machine string) string {
	return strings.TrimSpace(machine)
}

func (h *routerSpoolCountingHost) SameMachine(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

func (h *routerSpoolCountingHost) Settings(context.Context) SettingsView {
	return h.settings
}

func setupRouterSpoolTest(t *testing.T) (string, chan struct{}) {
	t.Helper()
	resetRouterIngressSpoolForTest()
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	prevOverride := routerIngressSpoolPathOverride
	prevAllow := routerIngressSpoolAllowTestEnv
	prevHook := routerIngressSpoolOnWrite
	prevClock := routerIngressSpoolClock
	written := make(chan struct{}, 32)
	routerIngressSpoolPathOverride = ""
	routerIngressSpoolAllowTestEnv = true
	routerIngressSpoolOnWrite = func() {
		select {
		case written <- struct{}{}:
		default:
		}
	}
	routerIngressSpoolClock = func() time.Time {
		return time.Date(2026, 12, 26, 6, 0, 0, 123_000_000, time.UTC)
	}
	t.Cleanup(func() {
		routerIngressSpoolPathOverride = prevOverride
		routerIngressSpoolAllowTestEnv = prevAllow
		routerIngressSpoolOnWrite = prevHook
		routerIngressSpoolClock = prevClock
		resetRouterIngressSpoolForTest()
	})
	return filepath.Join(home, "telemetry", "router-ingress.jsonl"), written
}

func waitSpoolWrites(t *testing.T, ch <-chan struct{}, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for router ingress spool write %d/%d", i+1, n)
		}
	}
}

func TestRouterIngressSpoolOffByDefaultWritesNothingAndSpawnsNoGoroutine(t *testing.T) {
	spoolPath, _ := setupRouterSpoolTest(t)
	host := &routerSpoolCountingHost{
		settings: SettingsView{main: "conv-main", mainRouteMachine: "devbox"},
	}
	comp := New(host)

	for _, val := range []string{"", "0", "false", "FALSE", "off", "yes"} {
		t.Setenv(routerShadowLogEnv, val)
		if RouterShadowLogEnabled() {
			t.Fatalf("expected RouterShadowLogEnabled()==false for %q", val)
		}
		comp.RecordRouterIngressSend(
			context.Background(),
			assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-main", Human: true},
			"msg-off-"+val,
			"hello world",
			map[string]any{"launcher": "claude", "model": "claude-opus-4"},
			proto.Session{SessionID: "conv-main"},
			true,
			"",
			false,
		)
		comp.RecordRouterIngressStart(
			assistantwire.StartParams{Text: "first turn", Main: true},
			proto.Session{SessionID: "conv-new", MachineID: "devbox", Launcher: "claude", Model: "claude-opus-4"},
			"first turn",
			"",
			false,
		)
	}

	if got := host.startCalls.Load(); got != 0 {
		t.Fatalf("expected 0 background goroutines when disabled, got %d", got)
	}
	if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
		t.Fatalf("expected no spool file when disabled, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Dir(spoolPath)); !os.IsNotExist(err) {
		t.Fatalf("expected no telemetry directory created when disabled, stat err=%v", err)
	}
}

func TestRouterIngressSpoolOptInNonBlockingSchemaAndPermissions(t *testing.T) {
	spoolPath, written := setupRouterSpoolTest(t)
	gate := make(chan struct{})
	host := &routerSpoolCountingHost{
		gate:     gate,
		settings: SettingsView{main: "conv-main", mainRouteMachine: "devbox"},
	}
	comp := New(host)

	for i, envVal := range []string{"1", "true", "TRUE"} {
		t.Setenv(routerShadowLogEnv, envVal)
		if !RouterShadowLogEnabled() {
			t.Fatalf("expected RouterShadowLogEnabled()==true for %q", envVal)
		}
		if i > 0 {
			continue
		}
		// Prove RecordRouterIngressSend returns immediately even while background write is gated.
		rawText := "  Please summarize today's standup notes  "
		comp.RecordRouterIngressSend(
			context.Background(),
			assistantwire.SendParams{
				MachineID:      "devbox",
				SessionID:      "conv-main",
				Human:          true,
				OriginDeviceID: wireids.DeviceID("dev_ios_1"),
				ClientPlatform: "ios-app",
			},
			"msg-1",
			rawText,
			map[string]any{"launcher": "claude", "model": "claude-opus-4"},
			proto.Session{SessionID: "conv-main"},
			true,
			"",
			false,
		)
		if host.startCalls.Load() != 1 {
			t.Fatalf("expected 1 async write scheduled, got %d", host.startCalls.Load())
		}
		if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
			t.Fatalf("expected file write to be asynchronous (gated), stat err=%v", err)
		}
		close(gate)
		waitSpoolWrites(t, written, 1)

		st, err := os.Stat(spoolPath)
		if err != nil {
			t.Fatalf("stat spool: %v", err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected 0600 file permissions, got %04o", perm)
		}

		raw, err := os.ReadFile(spoolPath)
		if err != nil {
			t.Fatalf("read spool: %v", err)
		}
		line := strings.TrimSpace(string(raw))

		var rawMap map[string]any
		if err := json.Unmarshal([]byte(line), &rawMap); err != nil {
			t.Fatalf("decode raw map: %v", err)
		}
		requiredKeys := []string{
			"schema_version", "ts_ms", "turn_id", "conversation_id", "space_id",
			"machine_id", "source", "is_main_chat", "launcher", "model",
			"text_sha256_prefix", "text", "recent_turns",
		}
		for _, k := range requiredKeys {
			if _, ok := rawMap[k]; !ok {
				t.Fatalf("missing required JSON key %q in %s", k, line)
			}
		}

		var rec routerIngressRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode typed record: %v", err)
		}
		wantTrimmed := strings.TrimSpace(rawText)
		sum := sha256.Sum256([]byte(wantTrimmed))
		wantHash := hex.EncodeToString(sum[:])[:12]

		if rec.SchemaVersion != 1 ||
			rec.TSMS != routerIngressSpoolClock().UTC().UnixMilli() ||
			rec.TurnID != "msg-1" ||
			rec.ConversationID != "conv-main" ||
			rec.SpaceID != "" ||
			rec.MachineID != "devbox" ||
			rec.Source != "app" ||
			!rec.IsMainChat ||
			rec.Launcher != "claude" ||
			rec.Model != "claude-opus-4" ||
			rec.TextSHA256Prefix != wantHash ||
			rec.Text != wantTrimmed ||
			rec.RecentTurns == nil || len(rec.RecentTurns) != 0 {
			t.Fatalf("unexpected record: %+v", rec)
		}
	}
}

func TestRouterIngressSpoolSkipsPrivateAndIsolatedSpaces(t *testing.T) {
	spoolPath, written := setupRouterSpoolTest(t)
	t.Setenv(routerShadowLogEnv, "1")
	host := &routerSpoolCountingHost{
		settings: SettingsView{main: "conv-main", mainRouteMachine: "devbox"},
	}
	comp := New(host)

	// 1. Health space by name (even if spaceBlocked is mistakenly false)
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-h1", Human: true},
		"msg-h1", "sensitive blood test results", map[string]any{"launcher": "claude"},
		proto.Session{SessionID: "conv-h1", Space: "health"}, true, "health", false,
	)
	// 2. Uppercase HEALTH space
	comp.RecordRouterIngressStart(
		assistantwire.StartParams{Text: "my prescription list", Space: "HEALTH"},
		proto.Session{SessionID: "conv-h2", MachineID: "devbox", Space: "HEALTH"},
		"my prescription list", "HEALTH", false,
	)
	// 3. Private space name
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-p1", Human: true},
		"msg-p1", "personal diary entry", map[string]any{"launcher": "claude"},
		proto.Session{SessionID: "conv-p1", Space: "qa-private"}, true, "qa-private", false,
	)
	// 4. Isolated/restricted track flagged by TrackPolicy (spaceBlocked=true)
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-f1", Human: true},
		"msg-f1", "tax return numbers", map[string]any{"launcher": "claude"},
		proto.Session{SessionID: "conv-f1", Space: "finance"}, true, "finance", true,
	)
	// 5. Hidden directory session flagged by spaceBlocked=true even with empty spaceID
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-hidden", Human: true},
		"msg-hidden", "secret hidden dir message", map[string]any{"launcher": "claude"},
		proto.Session{SessionID: "conv-hidden"}, true, "", true,
	)
	// 6. Unresolved session (sessKnown=false): must fail closed so hidden-directory sessions never leak.
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-unresolved", Human: true},
		"msg-unresolved", "cannot verify directory privacy", map[string]any{"launcher": "claude"},
		proto.Session{}, false, "", false,
	)

	if got := host.startCalls.Load(); got != 0 {
		t.Fatalf("expected 0 writes scheduled for private/isolated/unresolved sessions, got %d", got)
	}
	if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
		t.Fatalf("expected no spool file after only private/isolated/unresolved turns, err=%v", err)
	}

	// Follow with one ordinary turn to confirm the spool works and contains zero private leakage.
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-main", Human: true},
		"msg-ok", "ordinary planning message", map[string]any{"launcher": "claude", "model": "claude-opus-4"},
		proto.Session{SessionID: "conv-main"}, true, "", false,
	)
	waitSpoolWrites(t, written, 1)

	raw, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	content := string(raw)
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 ordinary record, got %d: %s", len(lines), content)
	}
	for _, forbidden := range []string{"blood test", "prescription", "diary", "tax return", "secret hidden", "health", "qa-private", "finance"} {
		if strings.Contains(strings.ToLower(content), forbidden) {
			t.Fatalf("spool leaked private/isolated content %q: %s", forbidden, content)
		}
	}
}

func TestRouterIngressSpoolUTF8RuneTruncationAndRecentTurns(t *testing.T) {
	spoolPath, written := setupRouterSpoolTest(t)
	t.Setenv(routerShadowLogEnv, "1")
	host := &routerSpoolCountingHost{
		settings: SettingsView{main: "conv-utf8", mainRouteMachine: "devbox"},
	}
	comp := New(host)

	// Build a >1024-rune multi-byte UTF-8 string (3000 bytes, 1200 runes).
	longText := "  " + strings.Repeat("你好🚀", 400) + "  "
	trimmedLong := strings.TrimSpace(longText)
	if utf8.RuneCountInString(trimmedLong) != 1200 {
		t.Fatalf("unexpected rune count: %d", utf8.RuneCountInString(trimmedLong))
	}
	wantSum := sha256.Sum256([]byte(trimmedLong))
	wantHash := hex.EncodeToString(wantSum[:])[:12]

	turn2Text := strings.Repeat("项目进度", 100) // 400 runes (>256)
	turn3Text := "第三轮短消息"
	turn4Text := "第四轮短消息"

	comp.RecordRouterIngress("t1", "conv-utf8", "", "devbox", "app", true, "claude", "m1", longText, nil, false)
	comp.RecordRouterIngress("t2", "conv-utf8", "", "devbox", "app", true, "claude", "m1", turn2Text, nil, false)
	comp.RecordRouterIngress("t3", "conv-utf8", "", "devbox", "app", true, "claude", "m1", turn3Text, nil, false)
	comp.RecordRouterIngress("t4", "conv-utf8", "", "devbox", "app", true, "claude", "m1", turn4Text, nil, false)
	waitSpoolWrites(t, written, 4)

	raw, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 records, got %d", len(lines))
	}
	recsByTurn := map[string]routerIngressRecord{}
	for _, line := range lines {
		var rec routerIngressRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		recsByTurn[rec.TurnID] = rec
	}

	r1 := recsByTurn["t1"]
	if !utf8.ValidString(r1.Text) || utf8.RuneCountInString(r1.Text) != 1024 {
		t.Fatalf("turn 1 text truncation invalid: valid=%v runes=%d", utf8.ValidString(r1.Text), utf8.RuneCountInString(r1.Text))
	}
	if r1.TextSHA256Prefix != wantHash {
		t.Fatalf("turn 1 hash mismatch: got %q want %q (must hash full trimmed text)", r1.TextSHA256Prefix, wantHash)
	}
	if len(r1.RecentTurns) != 0 {
		t.Fatalf("turn 1 expected 0 recent_turns, got %d", len(r1.RecentTurns))
	}

	r2 := recsByTurn["t2"]
	if len(r2.RecentTurns) != 1 || !utf8.ValidString(r2.RecentTurns[0].Text) || utf8.RuneCountInString(r2.RecentTurns[0].Text) != 256 {
		t.Fatalf("turn 2 expected 1 recent_turn truncated to 256 runes, got %+v", r2.RecentTurns)
	}

	r4 := recsByTurn["t4"]
	if len(r4.RecentTurns) != 2 {
		t.Fatalf("turn 4 expected 2 recent_turns, got %d: %+v", len(r4.RecentTurns), r4.RecentTurns)
	}
	if utf8.RuneCountInString(r4.RecentTurns[0].Text) != 256 || !utf8.ValidString(r4.RecentTurns[0].Text) {
		t.Fatalf("turn 4 recent[0] should be turn 2 truncated to 256 runes, got runes=%d", utf8.RuneCountInString(r4.RecentTurns[0].Text))
	}
	if r4.RecentTurns[1].Role != "user" || r4.RecentTurns[1].Text != turn3Text {
		t.Fatalf("turn 4 recent[1] should be turn 3, got %+v", r4.RecentTurns[1])
	}
}

func TestRouterIngressSpoolRotatesAt4MiB(t *testing.T) {
	spoolPath, written := setupRouterSpoolTest(t)
	t.Setenv(routerShadowLogEnv, "1")

	if err := os.MkdirAll(filepath.Dir(spoolPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seed := make([]byte, routerIngressSpoolMaxBytes)
	for i := range seed {
		seed[i] = 'a'
	}
	if err := os.WriteFile(spoolPath, seed, 0o600); err != nil {
		t.Fatalf("seed 4MiB file: %v", err)
	}

	host := &routerSpoolCountingHost{}
	comp := New(host)
	comp.RecordRouterIngress("rot-1", "conv-rot", "", "devbox", "web", true, "claude", "m1", "trigger rotation", nil, false)
	waitSpoolWrites(t, written, 1)

	rotated, err := os.Stat(spoolPath + ".1")
	if err != nil {
		t.Fatalf("expected rotated .1 file: %v", err)
	}
	if rotated.Size() != routerIngressSpoolMaxBytes {
		t.Fatalf("expected rotated .1 size %d, got %d", routerIngressSpoolMaxBytes, rotated.Size())
	}

	activeStat, err := os.Stat(spoolPath)
	if err != nil {
		t.Fatalf("stat active spool: %v", err)
	}
	if activeStat.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on rotated fresh spool, got %04o", activeStat.Mode().Perm())
	}
	activeRaw, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read active spool: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(activeRaw)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"turn_id":"rot-1"`) {
		t.Fatalf("expected single new record after rotation, got: %s", string(activeRaw))
	}
}

func TestRouterIngressSpoolDeduplicatesSameTurnNoDoubleWrite(t *testing.T) {
	spoolPath, written := setupRouterSpoolTest(t)
	t.Setenv(routerShadowLogEnv, "1")
	host := &routerSpoolCountingHost{
		settings: SettingsView{main: "conv-dedup", mainRouteMachine: "devbox"},
	}
	comp := New(host)

	// Simulate concurrent duplicate sends for the same (conversation_id, turn_id).
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			comp.RecordRouterIngressSend(
				context.Background(),
				assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-dedup", ChannelOwner: true},
				"feishu-om_dup_1",
				"check deployment status",
				map[string]any{"launcher": "claude", "model": "claude-opus-4"},
				proto.Session{SessionID: "conv-dedup"},
				true,
				"",
				false,
			)
		}()
	}
	wg.Wait()

	// Send one distinct follow-up turn to confirm no duplicate polluted recent_turns.
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-dedup", ChannelOwner: true},
		"feishu-om_dup_2",
		"follow up message",
		map[string]any{"launcher": "claude", "model": "claude-opus-4"},
		proto.Session{SessionID: "conv-dedup"},
		true,
		"",
		false,
	)
	waitSpoolWrites(t, written, 2)

	if got := host.startCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 scheduled writes (deduped), got %d", got)
	}
	raw, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines (no double-write), got %d: %s", len(lines), string(raw))
	}
	for _, line := range lines {
		var rec routerIngressRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if rec.Source != "feishu" {
			t.Fatalf("expected feishu source, got %q", rec.Source)
		}
		if rec.TurnID == "feishu-om_dup_2" && len(rec.RecentTurns) != 1 {
			t.Fatalf("expected exactly 1 recent turn (no duplicate entry), got %+v", rec.RecentTurns)
		}
	}
}

func TestRouterIngressSpoolStartAndSendSourceMapping(t *testing.T) {
	spoolPath, written := setupRouterSpoolTest(t)
	t.Setenv(routerShadowLogEnv, "1")
	host := &routerSpoolCountingHost{
		settings: SettingsView{main: "conv-main", mainRouteMachine: "devbox"},
	}
	comp := New(host)

	// Start from Feishu channel (new main chat)
	comp.RecordRouterIngressStart(
		assistantwire.StartParams{Origin: "channel", OriginRef: "feishu", Main: true, Text: "hi from feishu"},
		proto.Session{SessionID: "conv-feishu-start", MachineID: "devbox", Launcher: "claude", Model: "m-feishu"},
		"hi from feishu", "", false,
	)
	// Start from generic plugin channel
	comp.RecordRouterIngressStart(
		assistantwire.StartParams{Origin: "channel", OriginRef: "telegram", Text: "hi from telegram"},
		proto.Session{SessionID: "conv-tg-start", MachineID: "devbox", Launcher: "claude", Model: "m-tg"},
		"hi from telegram", "", false,
	)
	// Start from web client using realistic dev_* credential ID + authenticated ClientPlatform
	comp.RecordRouterIngressStart(
		assistantwire.StartParams{Origin: "user", OriginDeviceID: wireids.DeviceID("dev_a1b2c3"), ClientPlatform: "web", Text: "hi from web"},
		proto.Session{SessionID: "conv-web-start", MachineID: "devbox", Launcher: "codex", Model: "m-web"},
		"hi from web", "work", false,
	)
	// Send from web client using realistic dev_* credential ID + authenticated ClientPlatform
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-web-send", Human: true, OriginDeviceID: wireids.DeviceID("dev_d4e5f6"), ClientPlatform: "web"},
		"web-msg-1", "follow up from browser", map[string]any{"launcher": "codex", "model": "m-web"},
		proto.Session{SessionID: "conv-web-send"}, true, "work", false,
	)
	// Send from native iOS app must stay "app" even if device ID starts with "web"
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-ios-send", Human: true, OriginDeviceID: wireids.DeviceID("web-lookalike"), ClientPlatform: "ios-app"},
		"ios-msg-1", "hi from ios", map[string]any{"launcher": "claude", "model": "m-ios"},
		proto.Session{SessionID: "conv-ios-send"}, true, "", false,
	)
	// Internal origin (inbox/task) must be skipped
	comp.RecordRouterIngressStart(
		assistantwire.StartParams{Origin: "inbox", Text: "internal triage"},
		proto.Session{SessionID: "conv-inbox", MachineID: "devbox"},
		"internal triage", "", false,
	)
	// Send from plugin channel (non-feishu)
	comp.RecordRouterIngressSend(
		context.Background(),
		assistantwire.SendParams{MachineID: "devbox", SessionID: "conv-other", ChannelOwner: true},
		"telegram-42", "channel reply", map[string]any{"launcher": "claude", "model": "m-ch"},
		proto.Session{SessionID: "conv-other"}, true, "work", false,
	)
	waitSpoolWrites(t, written, 6)

	raw, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 records (inbox skipped), got %d: %s", len(lines), string(raw))
	}
	byConv := map[string]routerIngressRecord{}
	for _, line := range lines {
		var rec routerIngressRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode: %v", err)
		}
		byConv[rec.ConversationID] = rec
	}
	if r := byConv["conv-feishu-start"]; r.Source != "feishu" || !r.IsMainChat || r.TurnID != "start:conv-feishu-start" {
		t.Fatalf("unexpected feishu start record: %+v", r)
	}
	if r := byConv["conv-tg-start"]; r.Source != "channel" || r.IsMainChat {
		t.Fatalf("unexpected telegram start record: %+v", r)
	}
	if r := byConv["conv-web-start"]; r.Source != "web" || r.SpaceID != "work" || r.Launcher != "codex" {
		t.Fatalf("unexpected web start record: %+v", r)
	}
	if r := byConv["conv-web-send"]; r.Source != "web" || r.TurnID != "web-msg-1" {
		t.Fatalf("unexpected web send record: %+v", r)
	}
	if r := byConv["conv-ios-send"]; r.Source != "app" || r.TurnID != "ios-msg-1" {
		t.Fatalf("unexpected ios send record: %+v", r)
	}
	if r := byConv["conv-other"]; r.Source != "channel" || r.IsMainChat || r.TurnID != "telegram-42" || r.SpaceID != "work" {
		t.Fatalf("unexpected channel send record: %+v", r)
	}
	if _, leaked := byConv["conv-inbox"]; leaked {
		t.Fatalf("expected internal inbox origin to be skipped")
	}
}

func TestRouterIngressSpoolExplicitRecentTurnsSanitized(t *testing.T) {
	spoolPath, written := setupRouterSpoolTest(t)
	t.Setenv(routerShadowLogEnv, "1")
	host := &routerSpoolCountingHost{}
	comp := New(host)

	explicit := [][2]string{
		{"user", "oldest dropped"},
		{"assistant", strings.Repeat("回复", 200)},
		{"user", "  latest context  "},
	}
	comp.RecordRouterIngress("exp-1", "conv-exp", "", "devbox", "app", true, "claude", "m1", "current msg", explicit, false)
	waitSpoolWrites(t, written, 1)

	raw, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	var rec routerIngressRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &rec); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(rec.RecentTurns) != 2 {
		t.Fatalf("expected 2 recent_turns, got %d: %+v", len(rec.RecentTurns), rec.RecentTurns)
	}
	if rec.RecentTurns[0].Role != "assistant" || utf8.RuneCountInString(rec.RecentTurns[0].Text) != 256 {
		t.Fatalf("unexpected recent[0]: %+v", rec.RecentTurns[0])
	}
	if rec.RecentTurns[1].Role != "user" || rec.RecentTurns[1].Text != "latest context" {
		t.Fatalf("unexpected recent[1]: %+v", rec.RecentTurns[1])
	}
	_ = fmt.Sprintf("verified %s", rec.TurnID)
}
