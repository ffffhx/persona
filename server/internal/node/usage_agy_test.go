package node

import (
	"context"
	"os"
	"path/filepath"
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
	if err != nil || len(rows) != 1 || rows[0].Input != 7 {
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
