package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// memConversationTopicStore satisfies conversationTopicStore in memory so conversation-topic
// model-wire tests run without requiring a live Postgres instance.
type memConversationTopicStore struct {
	logicalConversationStore
	mu       sync.Mutex
	logical  *db.LogicalConversation
	snapshot *db.AssistantConversationTopicSnapshot
}

func (m *memConversationTopicStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logical == nil {
		return nil, nil
	}
	copied := *m.logical
	return &copied, nil
}

func (m *memConversationTopicStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}

func (m *memConversationTopicStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}

func (m *memConversationTopicStore) AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshot == nil {
		return nil, nil
	}
	copied := *m.snapshot
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), m.snapshot.Topics...)
	return &copied, nil
}

func (m *memConversationTopicStore) ApplyAssistantConversationTopicsAutomatic(_ context.Context, _ db.AssistantConversationTopicKey, expected int64, board db.AssistantConversationTopicBoardRow, topics []db.AssistantConversationTopicRow, _ ...string) (*db.AssistantConversationTopicSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshot != nil && m.snapshot.Board.Version != expected {
		return nil, db.ErrAssistantConversationTopicVersion
	}
	board.Version = expected + 1
	m.snapshot = &db.AssistantConversationTopicSnapshot{
		Board:  board,
		Topics: append([]db.AssistantConversationTopicRow(nil), topics...),
	}
	copied := *m.snapshot
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), m.snapshot.Topics...)
	return &copied, nil
}

func (m *memConversationTopicStore) ApplyAssistantConversationTopicUserAdd(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

func (m *memConversationTopicStore) ApplyAssistantConversationTopicUserPatch(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

func (m *memConversationTopicStore) MarkAssistantConversationTopicsStale(context.Context, db.AssistantConversationTopicKey, int64, time.Time) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

// TestGPTMessagesDisableThinkingSucceedsForAgentTitleAndConversationTopics verifies that when kb
// uses a non-Claude model (gpt-6-astra) behind an Anthropic-compatible Messages gateway that rejects
// thinking.disabled with HTTP 400, both agent.title and conversation topics succeed without sending
// thinking.disabled.
func TestGPTMessagesDisableThinkingSucceedsForAgentTitleAndConversationTopics(t *testing.T) {
	const unsupportedNone = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`

	for _, tc := range []struct {
		name           string
		models         []proto.ProviderModel
		wantEffortSent string // expected output_config.effort, or "" if omitted
	}{
		{
			name: "with catalog efforts uses lowest supported effort",
			models: []proto.ProviderModel{{
				ID:      "gpt-6-astra",
				Efforts: []string{"low", "medium", "high", "xhigh", "max"},
			}},
			wantEffortSent: "low",
		},
		{
			name:           "without catalog efforts omits thinking and output_config",
			models:         nil,
			wantEffortSent: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu     sync.Mutex
				bodies []map[string]any
			)
			replyText := "Fix Login Crash"
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				mu.Lock()
				bodies = append(bodies, body)
				text := replyText
				mu.Unlock()
				if body["thinking"] != nil {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, unsupportedNone)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"content":     []any{map[string]any{"type": "text", "text": text}},
					"stop_reason": "end_turn",
				})
			}))
			defer gateway.Close()

			s, mux := launcherTestService(t)
			saved, _ := json.Marshal(map[string]any{
				"name":     "compat-gw",
				"kind":     "api",
				"api":      "messages",
				"base_url": gateway.URL,
				"model":    "gpt-6-astra",
				"api_key":  fakeKey,
				"models":   tc.models,
			})
			if code, raw := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(saved)); code != http.StatusOK {
				t.Fatalf("create provider: %d %s", code, raw)
			}
			if r := modelRequest(s, http.MethodPatch, "kb", `{"revision":0,"provider":"launcher.compat-gw","model":"gpt-6-astra"}`); r.Code != http.StatusOK {
				t.Fatalf("bind kb: %d %s", r.Code, r.Body.String())
			}

			// 1. agent.title inherits kb and passes DisableThinking: true.
			gotTitle := s.tabNameWithTimeout(context.Background(), "fix the login crash on startup", 5*time.Second)
			if gotTitle != "fix-login-crash" {
				t.Fatalf("agent.title = %q, want fix-login-crash", gotTitle)
			}

			// 2. conversation topics uses kb directly and passes DisableThinking: true + BoundOutput: true.
			mu.Lock()
			replyText = `{"goal":"Ship release","topics":[{"id":"t1","title":"Pick release date","status":"needs_action","source_item_id":"m1"}]}`
			mu.Unlock()

			fh := s.hub.(*fakeHub)
			rt := &historyRuntime{
				history: "h1",
				items:   []proto.Item{{ID: "item-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Pick the release date"}},
			}
			fh.answerNode(DeviceSessionItems, rt.page)
			var logical db.LogicalConversation
			if err := json.Unmarshal([]byte(`{"machine_id":"server","session_id":"side-chat","history":"h1","epoch":1,"projection_version":1,"segments":[{"id":"seg-1","ordinal":1,"machine_id":"server","session_id":"side-chat","engine":"claude","source_history":"h1","state":"active"}]}`), &logical); err != nil {
				t.Fatal(err)
			}
			topicStore := &memConversationTopicStore{logical: &logical}
			resolved := conversationTopicResolved{
				key: db.AssistantConversationTopicKey{
					MachineID:             "server",
					LogicalConversationID: "conv-gpt-1",
				},
				logical: &logical,
				store:   topicStore,
			}
			if err := s.organizeConversationTopics(context.Background(), resolved); err != nil {
				t.Fatalf("organizeConversationTopics: %v", err)
			}
			snap, err := topicStore.AssistantConversationTopics(context.Background(), resolved.key)
			if err != nil || snap == nil || snap.Board.Freshness != "fresh" || snap.Board.Goal != "Ship release" || len(snap.Topics) != 1 {
				t.Fatalf("conversation topics board = %+v, err=%v; want fresh board with 1 topic", snap, err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 2 {
				t.Fatalf("gateway requests = %d, want 2 (1 for agent.title + 1 for conversation topics): %v", len(bodies), bodies)
			}
			for i, b := range bodies {
				if _, hasThinking := b["thinking"]; hasThinking {
					t.Fatalf("request %d sent thinking to gpt-6-astra: %v", i+1, b)
				}
				oc, _ := b["output_config"].(map[string]any)
				if tc.wantEffortSent == "" {
					if oc != nil {
						t.Fatalf("request %d unexpectedly sent output_config: %v", i+1, b)
					}
				} else if oc == nil || oc["effort"] != tc.wantEffortSent {
					t.Fatalf("request %d output_config = %v, want effort=%q", i+1, oc, tc.wantEffortSent)
				}
			}
		})
	}
}

func TestPurposeCircuitLastFailureIncludesSanitizedGatewayMessage(t *testing.T) {
	t.Run("structured JSON error.message is appended and clipped to 120 chars with secrets redacted", func(t *testing.T) {
		longMsg := "Unsupported value: 'none' is not supported with Bearer secret-tok-123 and sk-proj-abc999999999 and the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    "invalid_request_error",
					"message": longMsg,
				},
			})
		}))
		defer srv.Close()

		_, callErr := ai.New(ai.Config{API: "messages", BaseURL: srv.URL, APIKey: "top-secret-key", Model: "gpt-6-astra"}).Chat(context.Background(), ai.Request{
			Messages:  []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
			MaxTokens: 32,
		})
		if callErr == nil {
			t.Fatal("expected HTTP 400 error")
		}

		var book purposeHealthBook
		key := purposeHealthKey{Purpose: "kb", Provider: "launcher.gw", Model: "gpt-6-astra"}
		book.record(key, callErr, false, 0, false, nil)
		snap := book.purposeSnapshot(key.Purpose, key.Provider, key.Model)
		if snap == nil {
			t.Fatal("missing purpose snapshot")
		}
		if !strings.HasPrefix(snap.LastFailure, "ai: HTTP 400 invalid_request_error: ") {
			t.Fatalf("LastFailure = %q, want LogReason prefix followed by gateway error.message summary", snap.LastFailure)
		}
		summary := strings.TrimPrefix(snap.LastFailure, "ai: HTTP 400 invalid_request_error: ")
		if len([]rune(summary)) > 120 {
			t.Fatalf("gateway summary length = %d runes, want <= 120: %q", len([]rune(summary)), summary)
		}
		if strings.Contains(summary, "secret-tok-123") || strings.Contains(summary, "sk-proj-abc") || strings.Contains(summary, "top-secret-key") {
			t.Fatalf("LastFailure leaked credential: %q", snap.LastFailure)
		}
		if !strings.Contains(summary, "Unsupported value: 'none'") {
			t.Fatalf("LastFailure missing actionable gateway message: %q", snap.LastFailure)
		}
	})

	t.Run("plain non-JSON response body is never stored in LastFailure (#18514)", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprint(w, "private-provider-token private-instruction")
		}))
		defer srv.Close()

		_, callErr := ai.New(ai.Config{API: "messages", BaseURL: srv.URL, APIKey: "k", Model: "gpt-6-astra"}).Chat(context.Background(), ai.Request{
			Messages:  []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
			MaxTokens: 32,
		})
		var book purposeHealthBook
		key := purposeHealthKey{Purpose: "kb", Provider: "launcher.gw", Model: "gpt-6-astra"}
		book.record(key, callErr, false, 0, false, nil)
		snap := book.purposeSnapshot(key.Purpose, key.Provider, key.Model)
		if snap == nil || snap.LastFailure != "ai: HTTP 502" {
			t.Fatalf("plain-body LastFailure = %+v, want exactly 'ai: HTTP 502'", snap)
		}
	})
}

func TestMessagesEffortUsesDeclaredModelCapabilities(t *testing.T) {
	s, mux := launcherTestService(t)
	var body map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"pong"}]}`))
	}))
	defer gateway.Close()

	saved, _ := json.Marshal(map[string]any{
		"name": "msg-caps", "kind": "api", "api": "messages", "base_url": gateway.URL, "model": "gpt-6-astra", "api_key": fakeKey,
		"models": []proto.ProviderModel{
			{ID: "gpt-6-astra", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
			{ID: "gpt-no-effort", NoEffort: true},
			{ID: "gpt-mid-only", Efforts: []string{"medium", "high"}},
			{ID: "claude-haiku-5-5", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
		},
	})
	if code, raw := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(saved)); code != http.StatusOK {
		t.Fatal(raw)
	}

	for _, tc := range []struct {
		name             string
		model            string
		effort           string
		wantResolved     string
		wantThinking     string
		wantOutputEffort string
	}{
		{name: "gpt-6-astra off picks lowest effort", model: "gpt-6-astra", effort: "off", wantResolved: "low", wantOutputEffort: "low"},
		{name: "gpt-mid-only off picks medium", model: "gpt-mid-only", effort: "off", wantResolved: "medium", wantOutputEffort: "medium"},
		{name: "gpt-mid-only excludes unsupported low", model: "gpt-mid-only", effort: "low", wantResolved: ""},
		{name: "gpt-no-effort suppresses high", model: "gpt-no-effort", effort: "high", wantResolved: ""},
		{name: "gpt-no-effort suppresses off", model: "gpt-no-effort", effort: "off", wantResolved: ""},
		{name: "claude-haiku-5-5 keeps off thinking.disabled", model: "claude-haiku-5-5", effort: "off", wantResolved: "off", wantThinking: "disabled"},
		{name: "unlisted non-claude omits thinking on off", model: "gpt-unlisted", effort: "off", wantResolved: "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := s.apiConfig(context.Background(), ModelBinding{Provider: "launcher.msg-caps", Model: tc.model, Effort: tc.effort})
			if err != nil || cfg.ReasoningEffort != tc.wantResolved {
				t.Fatalf("apiConfig ReasoningEffort = %q, err=%v; want %q", cfg.ReasoningEffort, err, tc.wantResolved)
			}
			effort := tc.effort
			out := s.providerTest(context.Background(), probeInput{Name: "msg-caps", Model: tc.model, Effort: &effort})
			if out["ok"] != true {
				t.Fatalf("providerTest failed: %v", out)
			}
			if tc.wantThinking == "" {
				if _, ok := body["thinking"]; ok {
					t.Fatalf("unexpected thinking field: %v", body)
				}
			} else if th, _ := body["thinking"].(map[string]any); th["type"] != tc.wantThinking {
				t.Fatalf("thinking = %v, want type=%q", body["thinking"], tc.wantThinking)
			}
			if tc.wantOutputEffort == "" {
				if _, ok := body["output_config"]; ok {
					t.Fatalf("unexpected output_config field: %v", body)
				}
			} else if oc, _ := body["output_config"].(map[string]any); oc["effort"] != tc.wantOutputEffort {
				t.Fatalf("output_config = %v, want effort=%q", body["output_config"], tc.wantOutputEffort)
			}
		})
	}
}

func TestModelProbeReportsRuntimeEffortEncodingWhileKeepingDiagnosticOff(t *testing.T) {
	var body map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"ok"}]}`))
	}))
	defer gateway.Close()

	s, mux := launcherTestService(t)
	saved, _ := json.Marshal(map[string]any{
		"name": "managed", "kind": "api", "api": "messages", "base_url": gateway.URL, "model": "gpt-6-astra", "api_key": fakeKey,
		"models": []proto.ProviderModel{
			{ID: "gpt-6-astra", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
			{ID: "gpt-no-effort", NoEffort: true},
		},
	})
	if code, raw := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(saved)); code != http.StatusOK {
		t.Fatal(raw)
	}

	for _, tc := range []struct {
		model               string
		wantRuntimeEncoding string
	}{
		{"gpt-6-astra", "output_config.effort=low"},
		{"gpt-no-effort", "omitted"},
		{"gpt-unlisted", "omitted"},
		{"claude-haiku-5-5", "thinking.type=disabled"},
		{"claude-sonnet-5-5", "thinking.type=between_tools,output_config.effort=low"},
		{"claude-opus-5-5", "output_config.effort=low"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			args := fmt.Sprintf(`{"provider":"managed","model":%q,"effort":"off","samples":[{"user":"ping"}]}`, tc.model)
			out, _ := runModelProbeTest(t, s, args)
			if len(out.Results) != 1 || !out.Results[0].OK {
				t.Fatalf("model_probe result = %+v", out)
			}
			// Diagnostic semantics preserved: Messages effort="off" always sends thinking.type=disabled on the wire.
			if thinking, _ := body["thinking"].(map[string]any); thinking["type"] != "disabled" {
				t.Fatalf("model_probe wire body did not send thinking.disabled: %v", body)
			}
			if out.RuntimeEffortEncoding != tc.wantRuntimeEncoding {
				t.Fatalf("RuntimeEffortEncoding = %q, want %q", out.RuntimeEffortEncoding, tc.wantRuntimeEncoding)
			}
		})
	}
}

func TestMessagesProbeEffortRejectionRetryAndCache(t *testing.T) {
	const unsupportedNone = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`
	var requests []map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests = append(requests, body)
		if body["thinking"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, unsupportedNone)
			return
		}
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"pong"}]}`))
	}))
	defer gateway.Close()

	s, _ := launcherTestService(t)
	for range 2 {
		effort := "off"
		out := s.providerTest(context.Background(), probeInput{BaseURL: gateway.URL, APIKey: fakeKey, Model: "claude-haiku-5-5", API: "messages", Effort: &effort})
		if out["ok"] != true || out["effort"] != "" {
			t.Fatalf("degraded messages probe = %v, want ok=true effort=\"\"", out)
		}
	}
	effort := "high"
	out := s.providerTest(context.Background(), probeInput{BaseURL: gateway.URL, APIKey: fakeKey, Model: "claude-haiku-5-5", API: "messages", Effort: &effort})
	if out["ok"] != true || out["effort"] != "high" {
		t.Fatalf("explicit high probe = %v, want ok=true effort=high", out)
	}
	if len(requests) != 4 || requests[0]["thinking"] == nil {
		t.Fatalf("probe requests = %v, want 4 with thinking only on attempt 1", requests)
	}
	for _, i := range []int{1, 2} {
		if _, ok := requests[i]["thinking"]; ok {
			t.Fatalf("probe request %d unexpectedly sent thinking: %v", i+1, requests[i])
		}
	}
	if oc, _ := requests[3]["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Fatalf("explicit high probe lost output_config: %v", requests[3])
	}
}
