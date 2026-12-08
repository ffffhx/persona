package tokenuse

import (
	"testing"
	"time"
)

func TestAgyStep(t *testing.T) {
	line := []byte(`{"step_index":4,"status":"DONE","created_at":"2026-12-08T10:15:30.123456Z","model":"gemini-4-neon-high","input_tokens":1200,"cache_read_tokens":8000,"cache_write_tokens":50,"output_tokens":300}`)
	rec, ok := AgyStep(line, "agy-ultra-s1")
	if !ok {
		t.Fatal("expected valid record")
	}
	if rec.Agent != Agy || rec.Session != "agy-ultra-s1" || rec.Model != "gemini-4-neon-high" {
		t.Fatalf("metadata: %+v", rec)
	}
	wantTokens := Tokens{Input: 1200, CacheRead: 8000, CacheWrite: 50, Output: 300}
	if rec.Tokens != wantTokens {
		t.Fatalf("tokens = %+v, want %+v", rec.Tokens, wantTokens)
	}
	if !rec.Time.Equal(time.Date(2026, 12, 8, 10, 15, 30, 123456000, time.UTC)) {
		t.Fatalf("time = %v", rec.Time)
	}
	if rec.Key != "agy-ultra-s1:4:2026-12-08T10:15:30.123456Z" {
		t.Fatalf("key = %q", rec.Key)
	}

	for _, bad := range []string{
		`not json`,
		`{"step_index":1,"status":"RUNNING","created_at":"2026-12-08T10:00:00Z","input_tokens":10}`,
		`{"step_index":1,"status":"DONE","input_tokens":10}`,
		`{"status":"DONE","created_at":"2026-12-08T10:00:00Z","input_tokens":10}`,
		`{"step_index":-1,"status":"DONE","created_at":"2026-12-08T10:00:00Z","input_tokens":10}`,
		`{"step_index":1,"status":"DONE","created_at":"2026-12-08T10:00:00Z"}`,
		`{"step_index":1,"status":"DONE","created_at":"2026-12-08T10:00:00Z","input_tokens":-5}`,
	} {
		if _, ok := AgyStep([]byte(bad), "agy-ultra-s1"); ok {
			t.Fatalf("expected skip for %s", bad)
		}
	}
}
