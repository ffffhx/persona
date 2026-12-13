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

func TestAgyParserCheckpointInheritsSessionModel(t *testing.T) {
	p := AgyParser("agy-ultra-s1")
	lines := []struct {
		raw       string
		wantOK    bool
		wantModel string
		wantIn    int64
	}{
		// Non-DONE or zero-token step still primes the session model.
		{
			raw:    `{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-12-13T10:00:00Z","model":"gemini-4-neon-high"}`,
			wantOK: false,
		},
		// SYSTEM CHECKPOINT (auto context compaction) omits "model" and inherits the active model.
		{
			raw:       `{"step_index":2,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-12-13T10:01:00Z","input_tokens":521000,"output_tokens":12000}`,
			wantOK:    true,
			wantModel: "gemini-4-neon-high",
			wantIn:    521000,
		},
		// Mid-session model switch updates the inherited model for subsequent checkpoints.
		{
			raw:       `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-13T10:02:00Z","model":"gemini-4-carbon-high","input_tokens":1000,"output_tokens":200}`,
			wantOK:    true,
			wantModel: "gemini-4-carbon-high",
			wantIn:    1000,
		},
		{
			raw:       `{"step_index":4,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-12-13T10:03:00Z","model":"  ","input_tokens":519000,"output_tokens":8000}`,
			wantOK:    true,
			wantModel: "gemini-4-carbon-high",
			wantIn:    519000,
		},
	}

	for i, tc := range lines {
		rec, ok := p.Line([]byte(tc.raw))
		if ok != tc.wantOK {
			t.Fatalf("case %d: ok=%v want %v", i, ok, tc.wantOK)
		}
		if !ok {
			continue
		}
		if rec.Model != tc.wantModel || rec.Tokens.Input != tc.wantIn {
			t.Fatalf("case %d: got model=%q in=%d, want model=%q in=%d", i, rec.Model, rec.Tokens.Input, tc.wantModel, tc.wantIn)
		}
	}

	// Without any prior model in the session, parser does not fabricate a name.
	fresh := AgyParser("agy-s2")
	rec, ok := fresh.Line([]byte(`{"step_index":1,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-12-13T10:05:00Z","input_tokens":100}`))
	if !ok || rec.Model != "" {
		t.Fatalf("without prior model: ok=%v model=%q", ok, rec.Model)
	}
}
