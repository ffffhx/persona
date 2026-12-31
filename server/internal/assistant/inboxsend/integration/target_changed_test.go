package integration_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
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

// TestTargetChangedRefusalHoldsBesideTheSendReconfirm puts the two rules that hold a late send side by side: a draft
// that waited past an outward send card's reconfirmation window (cardpolicy.SendReconfirmWindow) while the chat moved
// on. They are separate paths and are checked here as such, not as one flow: the card's rule is asked directly
// (cardpolicy.ValidateSendReconfirm, which the approval flow calls when an answer is claimed), the reply's target
// check through the real inbox route. No card is answered through the approval flow here and no card's Allow reaches
// the inbox route, so this says nothing of the two wired together. What it holds is that neither answer of the card's
// rule changes the route's: while the card still asks for a second confirmation, and once it has one, the reply's own
// confirmation is refused for the moved target with the same code, the message that came in named, nothing sent.
func TestTargetChangedRefusalHoldsBesideTheSendReconfirm(t *testing.T) {
	hub := &sendHub{}
	st := newSendMemStore()
	now := time.Now().UTC().Truncate(time.Second)
	draftAt := now.Add(-cardpolicy.SendReconfirmWindow - 10*time.Minute)
	const sender, since = "Ann", "Hold on, not Thursday."
	seedSendItem(t, st, &assistant.InboxItem{
		ID: "waited", Source: "example", Kind: assistant.KindDM, Title: "Example thread", Sender: sender,
		Account: "acc", UpdatedAt: now.Add(-5 * time.Minute), Last: "m9", Tier: assistant.TierAction,
		Connector: &assistant.InboxConnector{Thread: "thread-waited", CanReply: true},
		Suggestion: &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestReply, Text: "I can send the estimate Thursday.",
			At: draftAt, SourceOf: "the-target-the-draft-was-written-for"},
		Chain: []assistant.InboxChainEntry{
			{Kind: assistant.ChainReceived, At: draftAt.Add(-5 * time.Minute), Text: "New messages", Sender: sender, Count: 1,
				Messages: []assistant.InboxChainMessage{{Sender: sender, Text: "When can you send the estimate?"}}},
			{Kind: assistant.ChainHandling, At: draftAt, Text: "Drafted a reply"},
			{Kind: assistant.ChainReceived, At: now.Add(-5 * time.Minute), Text: "New messages", Sender: sender, Count: 1,
				Messages: []assistant.InboxChainMessage{{Sender: sender, Text: since}}},
		},
	})
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})

	refused := func(when string) { // the reply's confirmation through the route: refused, the new message named, nothing sent
		t.Helper()
		code, out := confirmDraft(t, s, "waited", 1)
		if code != http.StatusConflict || out["code"] != "reply_target_changed" || out["delivered"] != "none" {
			t.Fatalf("%s: confirm of a draft that waited while the chat moved on: HTTP %d %v", when, code, out)
		}
		newer, _ := out["newer_messages"].([]any)
		if len(newer) != 1 {
			t.Fatalf("%s: newer messages: %v, want the one that came in since the draft", when, out["newer_messages"])
		}
		if m, _ := newer[0].(map[string]any); m["sender"] != sender || m["text"] != since {
			t.Errorf("%s: newer message: %v, want %q", when, newer[0], since)
		}
		if got := hub.calls.Load(); got != 0 {
			t.Fatalf("%s: the refused confirmation called the source %d times", when, got)
		}
	}

	// The same send as an outward send card drafted at that moment. One Allow: the card's rule asks for the second
	// confirmation, and the reply's route refuses on its own.
	card, allow := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, CreatedAt: draftAt}, true
	if err := cardpolicy.ValidateSendReconfirm(card, proto.Resolution{Allow: &allow}, now); !errors.Is(err, cardpolicy.ErrSendReconfirmRequired) {
		t.Fatalf("a single Allow of a card drafted past the window: %v, want the reconfirmation asked for", err)
	}
	refused("while the card asks for a second confirmation")

	// The owner's second confirmation satisfies the card's rule; the reply's route refuses as before.
	if err := cardpolicy.ValidateSendReconfirm(card, proto.Resolution{Allow: &allow, AckStale: true}, now); err != nil {
		t.Fatalf("the owner's second confirmation of the card: %v, want it accepted by the card's rule", err)
	}
	refused("after the card's second confirmation")
}
