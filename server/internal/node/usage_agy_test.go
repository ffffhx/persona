package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestAgyMeterRewrittenProfileTranscript(t *testing.T) {
	n, home := testNode(t)
	root := filepath.Join(home, "herdr")
	t.Setenv("HERDR_APP_HOME", root)
	t.Setenv("ANTIGRAVITY_CLI_HOME", filepath.Join(home, "agy"))
	dir := filepath.Join(root, "data", "antigravity-profiles", "pro", "home", ".gemini", "antigravity-cli", "brain", "s1", ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	one := `{"step_index":1,"status":"DONE","created_at":"2026-01-01T10:00:00Z","model":"gemini-4-neon-high","input_tokens":12,"cache_read_tokens":30,"output_tokens":5}`
	two := `{"step_index":2,"status":"DONE","created_at":"2026-01-01T10:01:00Z","input_tokens":7}`
	write("transcript.jsonl", one)
	write("transcript_full.jsonl", one+"\n"+two)
	ctx := context.Background()
	a := &agyUsage{}
	m := newUsageMeter()
	scan := func() {
		for _, r := range a.poll(ctx, n, time.Time{}) {
			if r.Session != "agy-pro-s1" || r.Agent != tokenuse.Agy {
				t.Fatalf("attribution: %+v", r)
			}
			m.add(&usageFile{}, r, time.Time{})
		}
	}
	scan()
	if len(a.poll(ctx, n, time.Time{})) != 0 || len(m.buckets) != 1 {
		t.Fatal("unexpected additional snapshot")
	}
	write("transcript.jsonl", one+"\n"+two)
	scan()
	var total int64
	for _, b := range m.buckets {
		total += b.Input + b.CacheRead + b.Output
	}
	if total != 54 {
		t.Fatalf("tokens after rewrite: %d", total)
	}
	rows, err := a.between(ctx, n, time.Date(2026, 1, 1, 10, 1, 0, 0, time.UTC), time.Now())
	if err != nil || len(rows) != 1 || rows[0].Input != 7 || rows[0].Model != "gemini-4-neon-high" {
		t.Fatalf("backfill: %+v %v", rows, err)
	}
	if got := a.first(ctx, n); !got.Equal(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("first = %v", got)
	}
}

func TestAgyMultiProfileSessionAttribution(t *testing.T) {
	n, home := testNode(t)
	root := filepath.Join(home, "herdr")
	defaultHome := filepath.Join(home, "agy")
	t.Setenv("HERDR_APP_HOME", root)
	t.Setenv("ANTIGRAVITY_CLI_HOME", defaultHome)

	ultraDir := filepath.Join(root, "data", "antigravity-profiles", "ultra", "home", ".gemini", "antigravity-cli", "brain", "u1", ".system_generated", "logs")
	proLegacyDir := filepath.Join(root, "data", "antigravity-profiles", "pro", "home", ".gemini", "antigravity-cli", "brain", "p1", ".system_generated", "logs")
	defaultDir := filepath.Join(defaultHome, "brain", "d1", ".system_generated", "logs")
	for _, dir := range []string{ultraDir, proLegacyDir, defaultDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		line := `{"step_index":1,"status":"DONE","created_at":"2026-01-02T12:00:00Z","model":"gemini-4-neon-high","input_tokens":10,"output_tokens":5}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}
	n.state.put("agy-ultra-u1", sessionState{Launcher: "agy-ultra"})
	n.state.put("agy-p1", sessionState{Launcher: "agy-pro"})

	a := &agyUsage{}
	got := map[string]string{}
	for _, r := range a.poll(context.Background(), n, time.Time{}) {
		st, _ := n.state.get(r.Session)
		got[r.Session] = st.Launcher
	}
	if len(got) != 3 || got["agy-ultra-u1"] != "agy-ultra" || got["agy-p1"] != "agy-pro" || got["agy-d1"] != "" {
		t.Fatalf("multi-profile attribution = %+v", got)
	}
}

func TestAgyStandardRootsAndCheckpointInheritance(t *testing.T) {
	n, home := testNode(t)
	// Simulate a standard Antigravity CLI user without any herdr-app directory.
	t.Setenv("HERDR_APP_HOME", filepath.Join(home, "nonexistent-herdr"))
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	t.Setenv("ANTIGRAVITY_CLI_HOME", "")
	customAgy := filepath.Join(home, "custom-agy-home")
	t.Setenv("ANTIGRAVITY_HOME", customAgy)

	stdLogs := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "std1", ".system_generated", "logs")
	envLogs := filepath.Join(customAgy, "antigravity-cli", "brain", "env1", ".system_generated", "logs")
	for _, dir := range []string{stdLogs, envLogs} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Leading checkpoint before model step + trailing checkpoint after model step.
	stdTranscript := `{"step_index":1,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-01-03T10:00:00Z","input_tokens":500}` + "\n" +
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-03T10:01:00Z","model":"gemini-4-neon-high","input_tokens":100,"output_tokens":50}` + "\n" +
		`{"step_index":3,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-01-03T10:02:00Z","input_tokens":521000}` + "\n"
	if err := os.WriteFile(filepath.Join(stdLogs, "transcript.jsonl"), []byte("\ufeff"+strings.ReplaceAll(stdTranscript, "\n", "\r\n")), 0600); err != nil {
		t.Fatal(err)
	}
	envTranscript := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-03T11:00:00Z","model":"gemini-4-carbon-high","input_tokens":200,"output_tokens":40}` + "\n"
	if err := os.WriteFile(filepath.Join(envLogs, "transcript.jsonl"), []byte(envTranscript), 0600); err != nil {
		t.Fatal(err)
	}

	a := &agyUsage{}
	recs := a.poll(context.Background(), n, time.Time{})
	if len(recs) != 4 {
		t.Fatalf("expected 4 records across standard and ANTIGRAVITY_HOME roots, got %d: %+v", len(recs), recs)
	}
	bySession := map[string][]tokenuse.Record{}
	for _, r := range recs {
		bySession[r.Session] = append(bySession[r.Session], r)
	}
	if len(bySession["agy-std1"]) != 3 || len(bySession["agy-env1"]) != 1 {
		t.Fatalf("unexpected session grouping: %+v", bySession)
	}
	for _, r := range bySession["agy-std1"] {
		if r.Model != "gemini-4-neon-high" {
			t.Fatalf("expected checkpoint steps to inherit gemini-4-neon-high, got %+v", r)
		}
	}
	if bySession["agy-env1"][0].Model != "gemini-4-carbon-high" {
		t.Fatalf("expected env1 model gemini-4-carbon-high, got %+v", bySession["agy-env1"][0])
	}
}
