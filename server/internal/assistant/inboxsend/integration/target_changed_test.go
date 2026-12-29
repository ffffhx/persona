package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
)

// confirmDraft confirms version of id's reply suggestion through the real HTTP route and returns the answer.
func confirmDraft(t *testing.T, s *assistant.Service, id string, version int) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"version": version, "action": "confirm"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+id+"/suggestion", strings.NewReader(string(body)))
	req.Header.Set(assistant.RoleHeader, "full")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("confirm of %s: HTTP %d, body %q: %v", id, rec.Code, rec.Body.String(), err)
	}
	return rec.Code, out
}

// TestTargetChangedRefusalNamesNewerMessages drives a confirmation refused because the chat moved on through the
// real route. The refusal names the messages that came in since the draft, where the item's chain holds them, and
// quotes the latest as written; a moved target with no received batch behind it keeps the plain sentence and names
// nothing; a redraft answers what came in before it, so its own refusal names only what came in after. Nothing is
// sent to the source by a refused confirmation.
func TestTargetChangedRefusalNamesNewerMessages(t *testing.T) {
	hub := &sendHub{}
	st := newSendMemStore()
	t0 := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	draftAt, redraftAt := t0.Add(5*time.Minute), t0.Add(8*time.Minute)
	const sender, first, latest = "Ann", "Can it be Wednesday instead?", "Wednesday noon at the latest."
	received := func(at time.Time, texts ...string) assistant.InboxChainEntry {
		e := assistant.InboxChainEntry{Kind: assistant.ChainReceived, At: at, Text: "New messages", Sender: sender, Count: len(texts)}
		for _, text := range texts {
			e.Messages = append(e.Messages, assistant.InboxChainMessage{Sender: sender, Text: text})
		}
		return e
	}
	drafted := func(at time.Time) assistant.InboxChainEntry {
		return assistant.InboxChainEntry{Kind: assistant.ChainHandling, At: at, Text: "Drafted a reply"}
	}
	// The draft is bound to the target it was written for (SourceOf); the item has moved on to another one.
	seed := func(id string, version int, at time.Time, chain ...assistant.InboxChainEntry) {
		seedSendItem(t, st, &assistant.InboxItem{
			ID: id, Source: "example", Kind: assistant.KindDM, Title: "Example thread", Sender: sender,
			Account: "acc", UpdatedAt: t0.Add(10 * time.Minute), Last: "m9", Tier: assistant.TierAction,
			Connector: &assistant.InboxConnector{Thread: "thread-" + id, CanReply: true},
			Suggestion: &assistant.InboxSuggestion{Version: version, Kind: assistant.SuggestReply, Text: "I can send the estimate Thursday.",
				At: at, SourceOf: "the-target-the-draft-was-written-for"},
			Chain: chain,
		})
	}
	seed("moved", 1, draftAt, received(t0, "When can you send the estimate?"), drafted(draftAt))
	seed("named", 1, draftAt, received(t0, "When can you send the estimate?"), drafted(draftAt), received(t0.Add(6*time.Minute), first, latest))
	seed("redrafted", 2, redraftAt, received(t0, "When can you send the estimate?"), drafted(draftAt),
		received(t0.Add(6*time.Minute), first, latest), drafted(redraftAt), received(t0.Add(9*time.Minute), "Thanks."))
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})

	code, out := confirmDraft(t, s, "moved", 1)
	if _, named := out["newer_messages"]; code != http.StatusConflict || out["code"] != "reply_target_changed" || named {
		t.Fatalf("a moved target the chain holds no newer message of: HTTP %d %v", code, out)
	}
	plain, _ := out["error"].(string)
	if plain == "" {
		t.Fatalf("the plain refusal says nothing: %v", out)
	}

	for range 2 { // the refusal changes nothing, so asking again names the same messages
		code, out = confirmDraft(t, s, "named", 1)
		if code != http.StatusConflict || out["code"] != "reply_target_changed" || out["delivered"] != "none" {
			t.Fatalf("confirm after two new chat messages: HTTP %d %v", code, out)
		}
		newer, _ := out["newer_messages"].([]any)
		if len(newer) != 2 {
			t.Fatalf("newer messages: %v", out["newer_messages"])
		}
		for i, want := range []string{first, latest} {
			if m, _ := newer[i].(map[string]any); m["sender"] != sender || m["text"] != want || m["at"] == nil {
				t.Errorf("newer message %d: %v, want %q", i, newer[i], want)
			}
		}
		// The latest message appears word for word, its closing full stop included.
		if said, _ := out["error"].(string); said == plain || !strings.Contains(said, sender+": "+latest) || strings.Contains(said, first) {
			t.Errorf("the refusal does not name the latest message as written: %q", said)
		}
	}

	code, out = confirmDraft(t, s, "redrafted", 2)
	newer, _ := out["newer_messages"].([]any)
	if code != http.StatusConflict || out["code"] != "reply_target_changed" || len(newer) != 1 {
		t.Fatalf("confirm of the redraft after one more message: HTTP %d %v", code, out)
	}
	if m, _ := newer[0].(map[string]any); m["text"] != "Thanks." {
		t.Errorf("the redraft's refusal names %v, want only the message that came in after it", newer[0])
	}

	if got := hub.calls.Load(); got != 0 {
		t.Fatalf("refused confirmations called the source %d times", got)
	}
}
