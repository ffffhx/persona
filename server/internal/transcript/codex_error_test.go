package transcript

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// What failed a Codex turn, in a rollout's words (snake_case) and an app-server's (camelCase), sorted into worth a
// "Continue" or the user's to fix (#2185).
func TestCodexTurnError(t *testing.T) {
	for _, tc := range []struct {
		name, raw, text, kind string
	}{
		{"none", ``, "", ""},
		{"null", `null`, "", ""},
		{"rollout 503 (Codex 0.166, measured)",
			`{"message":"unexpected status 503 Service Unavailable: upstream overloaded","codex_error_info":{"http_connection_failed":{"http_status_code":503}}}`,
			"unexpected status 503 Service Unavailable: upstream overloaded", proto.TurnErrorTransient},
		{"rollout 429", `{"message":"m","codex_error_info":{"http_connection_failed":{"http_status_code":429}}}`, "m", proto.TurnErrorTransient},
		{"rollout 401", `{"message":"m","codex_error_info":{"http_connection_failed":{"http_status_code":401}}}`, "m", proto.TurnErrorUser},
		{"rollout 400", `{"message":"m","codex_error_info":{"response_stream_connection_failed":{"http_status_code":400}}}`, "m", proto.TurnErrorUser},
		{"stream lost, no status", `{"message":"stream disconnected before completion","codex_error_info":{"response_stream_disconnected":{"http_status_code":null}}}`,
			"stream disconnected before completion", proto.TurnErrorTransient},
		{"retries used up on 502", `{"message":"m","codex_error_info":{"response_too_many_failed_attempts":{"http_status_code":502}}}`, "m", proto.TurnErrorTransient},
		{"overloaded by name", `{"message":"m","codex_error_info":"server_overloaded"}`, "m", proto.TurnErrorTransient},
		{"rate limit", `{"message":"m","codex_error_info":"rate_limit_exceeded"}`, "m", proto.TurnErrorTransient},
		{"usage limit", `{"message":"You've hit your usage limit.","codex_error_info":"usage_limit_exceeded"}`, "You've hit your usage limit.", proto.TurnErrorUsageLimit},
		{"usage limit, app-server", `{"message":"m","codexErrorInfo":"usageLimitExceeded"}`, "m", proto.TurnErrorUsageLimit},
		{"usage limit reached", `{"message":"m","codex_error_info":"usage_limit_reached"}`, "m", proto.TurnErrorUsageLimit},
		{"context window", `{"message":"m","codex_error_info":"context_window_exceeded"}`, "m", proto.TurnErrorUser},
		{"a kind newer Codex adds", `{"message":"m","codex_error_info":"brand_new_kind"}`, "m", proto.TurnErrorUser},
		{"other: the text decides", `{"message":"m","codex_error_info":"other"}`, "m", ""},
		{"no kind", `{"message":"m"}`, "m", ""},
		{"app-server 503", `{"message":"m","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":503}},"additionalDetails":null}`, "m", proto.TurnErrorTransient},
		{"app-server unauthorized", `{"message":"m","codexErrorInfo":"unauthorized"}`, "m", proto.TurnErrorUser},
		{"app-server overloaded", `{"message":"m","codexErrorInfo":"serverOverloaded"}`, "m", proto.TurnErrorTransient},
		{"no message", `{"codex_error_info":"server_overloaded"}`, CodexTurnFailed, proto.TurnErrorTransient},
		{"just a message", `"boom"`, "boom", ""},
		{"not an object", `[1]`, CodexTurnFailed, ""},
		{"Team Plan transient 698020001 with other info",
			`{"message":"{\"error\":{\"code\":\"698020001\",\"message\":\"GPT Responses API request failed\",\"type\":\"invalid_request_error\"}}","codex_error_info":"other"}`,
			`{"error":{"code":"698020001","message":"GPT Responses API request failed","type":"invalid_request_error"}}`,
			proto.TurnErrorTransient},
		{"Team Plan transient 698020001 with HTTP 400 info",
			`{"message":"{\"error\":{\"code\":\"698020001\",\"message\":\"GPT Responses API request failed\",\"type\":\"invalid_request_error\"}}","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":400}}}`,
			`{"error":{"code":"698020001","message":"GPT Responses API request failed","type":"invalid_request_error"}}`,
			proto.TurnErrorTransient},
		{"non-698020001 HTTP 400 remains user error",
			`{"message":"{\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"too long\",\"type\":\"invalid_request_error\"}}","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":400}}}`,
			`{"error":{"code":"context_length_exceeded","message":"too long","type":"invalid_request_error"}}`,
			proto.TurnErrorUser},
	} {
		text, kind := CodexTurnError(json.RawMessage(tc.raw))
		if text != tc.text || kind != tc.kind {
			t.Errorf("%s: CodexTurnError(%s) = %q, %q; want %q, %q", tc.name, tc.raw, text, kind, tc.text, tc.kind)
		}
	}
	if _, kind, ms := CodexTurnErrorRecovery(json.RawMessage(`{"message":"{\"error\":{\"code\":\"698020001\",\"message\":\"GPT Responses API request failed\",\"type\":\"invalid_request_error\"}}","codex_error_info":"other"}`)); kind != proto.TurnErrorTransient || !ms {
		t.Fatalf("698020001 recovery classification = (%q, %v), want (%q, true)", kind, ms, proto.TurnErrorTransient)
	}
	if _, kind, ms := CodexTurnErrorRecovery(json.RawMessage(`{"message":"{\"error\":{\"code\":\"698020002\",\"message\":\"bad request\",\"type\":\"invalid_request_error\"}}","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":400}}}`)); kind != proto.TurnErrorUser || ms {
		t.Fatalf("non-698020001 400 recovery classification = (%q, %v), want (%q, false)", kind, ms, proto.TurnErrorUser)
	}
}

// The rollout's latest turn says it failed until a turn starts again; one the user stopped is no failure.
func TestCodexRolloutTurnError(t *testing.T) {
	failed := `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1",` +
		`"last_agent_message":null,"error":{"message":"unexpected status 503","codex_error_info":{"http_connection_failed":{"http_status_code":503}}}}}`
	var m Meta
	for i, line := range []string{
		`{"timestamp":"2026-01-01T00:00:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		failed,
	} {
		items := ParseLine(i, []byte(line), &m)
		if i == 1 {
			if len(items) != 1 || items[0].Role != "assistant" || items[0].Kind != proto.KindText || !items[0].IsError || items[0].Text != "API Error: unexpected status 503" {
				t.Fatalf("failed task_complete items = %+v", items)
			}
		}
	}
	if m.TurnError != "unexpected status 503" || m.TurnErrorKind != proto.TurnErrorTransient || !m.TurnClosed {
		t.Fatalf("failed turn: %q, %q, closed %v", m.TurnError, m.TurnErrorKind, m.TurnClosed)
	}
	failedWithDuration := `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","duration_ms":2500,` +
		`"error":{"message":"API Error: 502 bad gateway","codex_error_info":{"http_connection_failed":{"http_status_code":502}}}}}`
	var dm Meta
	ParseLine(1, []byte(`{"timestamp":"2026-01-01T00:00:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`), &dm)
	ditems := ParseLine(2, []byte(failedWithDuration), &dm)
	if len(ditems) != 2 || ditems[0].Text != "API Error: 502 bad gateway" || !ditems[0].IsError || ditems[1].Kind != "turn_duration" || ditems[0].ID == ditems[1].ID {
		t.Fatalf("failed task_complete with duration items = %+v", ditems)
	}
	ParseLine(3, []byte(`{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}`), &m)
	if m.TurnError != "" || m.TurnErrorKind != "" {
		t.Fatalf("next turn started: %q, %q", m.TurnError, m.TurnErrorKind)
	}
	okItems := ParseLine(4, []byte(`{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t2","error":null}}`), &m)
	if len(okItems) != 0 {
		t.Fatalf("completed turn emitted unexpected items: %+v", okItems)
	}
	if m.TurnError != "" {
		t.Fatalf("turn ended well: %q", m.TurnError)
	}
	ParseLine(5, []byte(failed), &m)
	ParseLine(6, []byte(`{"timestamp":"2026-01-01T00:00:04Z","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t3"}}`), &m)
	if m.TurnError != "" {
		t.Fatalf("stopped by the user: %q", m.TurnError)
	}

	for _, tc := range []struct {
		in, want string
	}{
		{"You've hit your usage limit.", "API Error: You've hit your usage limit."},
		{"Login expired · Please run /login", "API Error: Login expired · Please run /login"},
		{"API Error: 502 bad gateway", "API Error: 502 bad gateway"},
		{"API 错误：Overloaded", "API 错误：Overloaded"},
		{"Invalid API key · Fix external API key", "API Error: Invalid API key · Fix external API key"},
		{"This conversation was compacted natively by acct@example.com; the compaction is sealed to that account", "This conversation was compacted natively by acct@example.com; the compaction is sealed to that account"},
	} {
		if got := formatCodexTurnError(tc.in); got != tc.want {
			t.Fatalf("formatCodexTurnError(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
