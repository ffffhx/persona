package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeOutgoingExt struct {
	ExtensionTools
	tools map[string]bool // tool name -> readOnly
	calls []struct {
		name string
		args map[string]any
	}
	fail string
}

func (f *fakeOutgoingExt) ConnectorTool(name string) bool {
	_, ok := f.tools[name]
	return ok
}

func (f *fakeOutgoingExt) ToolAccess(name string) (known, readOnly bool) {
	ro, ok := f.tools[name]
	return ok, ro
}

func (f *fakeOutgoingExt) RunConnectorAction(_ context.Context, name string, args json.RawMessage) (proto.ToolResult, bool) {
	if _, ok := f.tools[name]; !ok {
		return proto.ToolResult{}, false
	}
	var parsed map[string]any
	_ = json.Unmarshal(args, &parsed)
	f.calls = append(f.calls, struct {
		name string
		args map[string]any
	}{name: name, args: parsed})
	if f.fail != "" {
		return proto.TextResult(f.fail, true), true
	}
	return proto.TextResult(`{"ok":true}`, false), true
}

func newOutgoingDraftService(t *testing.T) (*Service, *fakeHub, *fakeOutgoingExt) {
	t.Helper()
	f := newFakeHub()
	f.settings = &Settings{MachineID: "mac", Main: "main-chat"}
	s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t)}))
	ext := &fakeOutgoingExt{tools: map[string]bool{"larkx_send": false, "larkx_chats": true}}
	s.SetExtensions(ext)
	return s, f, ext
}

func TestOutgoingDraftCreateEditSendAndIdempotency(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()

	out, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id":  "oc_example_group",
		"chat":     "Release Group",
		"source":   "larkx",
		"reply_to": "om_root_123",
		"note":     "Ready for sign-off",
		"mentions": []any{
			map[string]any{"id": "1001", "name": "Alice"},
			map[string]any{"user_id": "1002", "name": "@Bob"},
		},
		"text": "@Alice @Bob release build is green.",
	})
	if err != nil {
		t.Fatalf("inbox_draft: %v", err)
	}
	if !strings.Contains(out, "Needs you") || len(ext.calls) != 0 {
		t.Fatalf("draft must wait in Needs you without auto-sending: out=%q calls=%d", out, len(ext.calls))
	}

	items, err := s.feedItems(ctx, "main-chat", time.Time{})
	if err != nil || len(items) != 1 {
		t.Fatalf("feedItems = %d, %v", len(items), err)
	}
	card := items[0]
	var body assistantwire.MessageCard
	if err := json.Unmarshal(card.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Source != "larkx" || body.Tool != "larkx_send" || body.Chat != "Release Group" || body.ChatID != "oc_example_group" || body.ReplyTo != "om_root_123" || body.Note != "Ready for sign-off" {
		t.Fatalf("unexpected card body: %+v", body)
	}
	if len(body.Mentions) != 2 || body.Mentions[0] != (assistantwire.MessageMention{ID: "1001", Name: "Alice"}) || body.Mentions[1] != (assistantwire.MessageMention{ID: "1002", Name: "Bob"}) {
		t.Fatalf("unexpected mentions: %+v", body.Mentions)
	}

	// Read-only role cannot send.
	roReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", strings.NewReader(`{"text":"@Alice hi"}`))
	roReq.Header.Set("X-Persona-Role", "read")
	roRec := httptest.NewRecorder()
	s.ServeHTTP(roRec, roReq)
	if roRec.Code != http.StatusForbidden || len(ext.calls) != 0 {
		t.Fatalf("read-only send = %d, calls = %d", roRec.Code, len(ext.calls))
	}

	// Placeholder text is refused before dispatch.
	if code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"ETA 【time】"}`); code != http.StatusBadRequest || len(ext.calls) != 0 {
		t.Fatalf("placeholder send = %d, calls = %d", code, len(ext.calls))
	}

	// Connector failure leaves the draft unsent so the user can retry.
	ext.fail = "temporary network error"
	if code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"@Alice release build is green."}`); code != http.StatusBadGateway {
		t.Fatalf("failed send = %d, want 502", code)
	}
	if len(ext.calls) != 1 {
		t.Fatalf("calls after first attempt = %d", len(ext.calls))
	}
	items, _ = s.feedItems(ctx, "main-chat", time.Time{})
	if cardSentAt(items[0]) != nil {
		t.Fatalf("failed send must not mark card sent")
	}

	// Retry with edited text removing @Bob: larkx_send receives edited text and only @Alice mention.
	ext.fail = ""
	code, resp := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"@Alice release build is green and verified."}`)
	if code != http.StatusOK || resp["already"] != false {
		t.Fatalf("send = %d %v", code, resp)
	}
	if len(ext.calls) != 2 || ext.calls[1].name != "larkx_send" {
		t.Fatalf("unexpected connector calls: %+v", ext.calls)
	}
	sentArgs := ext.calls[1].args
	if _, hasChatID := sentArgs["chat_id"]; hasChatID {
		t.Fatalf("larkx_send must not receive deprecated chat_id: %+v", sentArgs)
	}
	if sentArgs["chat"] != "oc_example_group" || sentArgs["reply_to"] != "om_root_123" || sentArgs["text"] != "@Alice release build is green and verified." {
		t.Fatalf("unexpected larkx_send args: %+v", sentArgs)
	}
	rawMentions, _ := sentArgs["mentions"].([]any)
	if len(rawMentions) != 1 {
		t.Fatalf("removed @Bob should be pruned from mentions, got %+v", rawMentions)
	}
	m0 := rawMentions[0].(map[string]any)
	if len(m0) != 2 || m0["id"] != "1001" || m0["name"] != "Alice" {
		t.Fatalf("remaining mention = %+v", m0)
	}

	// Second send is idempotent and never calls larkx_send again.
	code, resp = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"@Alice duplicate"}`)
	if code != http.StatusOK || resp["already"] != true || len(ext.calls) != 2 {
		t.Fatalf("idempotent send = %d %v calls=%d", code, resp, len(ext.calls))
	}
}

func TestOutgoingDraftDismissUndoAndMultipleDrafts(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()

	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_group_1",
		"chat":    "Group 1",
		"text":    "First draft",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	card1 := items[0]

	// Dismiss without a TodoID succeeds and prevents subsequent send.
	code, resp := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card1.ID+"/dismiss", `{"draft":"First draft"}`)
	if code != http.StatusOK || resp["dismissal_id"] == "" {
		t.Fatalf("dismiss = %d %v", code, resp)
	}
	dismissalID := resp["dismissal_id"].(string)

	code, resp = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card1.ID+"/send", `{"text":"First draft"}`)
	if code != http.StatusConflict || resp["code"] != "task_draft_dismissed" || len(ext.calls) != 0 {
		t.Fatalf("send after dismiss = %d %v calls=%d", code, resp, len(ext.calls))
	}

	// Creating another standalone draft after dismissing the first is NOT suppressed.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_group_2",
		"chat":    "Group 2",
		"text":    "Second draft",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ = s.feedItems(ctx, "main-chat", time.Time{})
	if len(items) != 2 {
		t.Fatalf("expected 2 standalone drafts, got %d", len(items))
	}

	// Undo dismiss restores card1 so it can be sent.
	code, _ = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card1.ID+"/undo-dismiss", `{"dismissal_id":"`+dismissalID+`"}`)
	if code != http.StatusOK {
		t.Fatalf("undo-dismiss = %d", code)
	}
	code, _ = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card1.ID+"/send", `{"text":"First draft"}`)
	if code != http.StatusOK || len(ext.calls) != 1 {
		t.Fatalf("send after undo = %d calls=%d", code, len(ext.calls))
	}
}

func TestOutgoingDraftGuards(t *testing.T) {
	s, _, _ := newOutgoingDraftService(t)

	// Read-only connector tool is refused.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_group_1",
		"tool":    "larkx_chats",
		"text":    "Hello",
	}); err == nil || !strings.Contains(err.Error(), "not a sendable connector action") {
		t.Fatalf("expected read-only tool refusal, got %v", err)
	}

	// Unknown / non-connector tool is refused.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"tool": "computer_click",
		"text": "Hello",
	}); err == nil || !strings.Contains(err.Error(), "not a sendable connector action") {
		t.Fatalf("expected non-connector tool refusal, got %v", err)
	}

	// Placeholders are refused at draft creation time.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_group_1",
		"text":    "Will deploy at 【time】",
	}); err == nil || !strings.Contains(err.Error(), "fill in") {
		t.Fatalf("expected placeholder refusal, got %v", err)
	}
}

func TestOutgoingToolArgsMapping(t *testing.T) {
	t.Run("larkx_send aligns chat, text, reply_to, mentions and strips chat_id", func(t *testing.T) {
		card := MessageCard{
			Source:   "larkx",
			ChatID:   "7599000111222",
			ReplyTo:  "om_topic_root",
			Tool:     "larkx_send",
			ToolArgs: json.RawMessage(`{"chat_id":"stale_id","image":"/tmp/snap.png"}`),
			Draft:    "@Alice @Bob @NoID deploy done",
			Mentions: []assistantwire.MessageMention{
				{ID: "1001", Name: "Alice"},
				{ID: "1002", Name: "Bob"},
				{ID: "", Name: "NoID"},
			},
		}
		raw, err := outgoingToolArgs(card, "@Alice @NoID deploy done")
		if err != nil {
			t.Fatalf("outgoingToolArgs: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if _, hasChatID := got["chat_id"]; hasChatID {
			t.Fatalf("larkx_send payload must not contain chat_id: %+v", got)
		}
		if got["chat"] != "7599000111222" || got["text"] != "@Alice @NoID deploy done" || got["reply_to"] != "om_topic_root" || got["image"] != "/tmp/snap.png" {
			t.Fatalf("unexpected larkx_send payload: %+v", got)
		}
		mentions, ok := got["mentions"].([]any)
		if !ok || len(mentions) != 1 {
			t.Fatalf("expected 1 valid mention, got %+v", got["mentions"])
		}
		m0 := mentions[0].(map[string]any)
		if len(m0) != 2 || m0["id"] != "1001" || m0["name"] != "Alice" {
			t.Fatalf("unexpected mention entry: %+v", m0)
		}
	})

	t.Run("larkx_send promotes legacy tool_args chat_id and clears mentions when all removed", func(t *testing.T) {
		card := MessageCard{
			Source:   "larkx",
			Tool:     "larkx_send",
			ToolArgs: json.RawMessage(`{"chat_id":"oc_from_args","mentions":[{"id":"1001","name":"Alice"}]}`),
			Draft:    "@Alice hello",
			Mentions: []assistantwire.MessageMention{{ID: "1001", Name: "Alice"}},
		}
		raw, err := outgoingToolArgs(card, "hello everyone")
		if err != nil {
			t.Fatalf("outgoingToolArgs: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got["chat"] != "oc_from_args" {
			t.Fatalf("expected promoted chat, got %+v", got)
		}
		if _, hasChatID := got["chat_id"]; hasChatID {
			t.Fatalf("legacy chat_id must be removed: %+v", got)
		}
		if _, hasMentions := got["mentions"]; hasMentions {
			t.Fatalf("stale mentions must be cleared when no @name remains: %+v", got)
		}
	})

	t.Run("larkx_send_dm maps ChatID to user and omits group-only fields", func(t *testing.T) {
		card := MessageCard{
			Source:   "larkx",
			ChatID:   "70123456789",
			ReplyTo:  "om_ignored",
			Tool:     "larkx_send_dm",
			ToolArgs: json.RawMessage(`{"chat_id":"old","image":"/tmp/a.png"}`),
			Draft:    "@Alice hi",
			Mentions: []assistantwire.MessageMention{{ID: "1001", Name: "Alice"}},
		}
		raw, err := outgoingToolArgs(card, "hi there")
		if err != nil {
			t.Fatalf("outgoingToolArgs: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got["user"] != "70123456789" || got["text"] != "hi there" || got["image"] != "/tmp/a.png" {
			t.Fatalf("unexpected larkx_send_dm payload: %+v", got)
		}
		for _, forbidden := range []string{"chat", "chat_id", "reply_to", "mentions"} {
			if _, ok := got[forbidden]; ok {
				t.Fatalf("larkx_send_dm must not contain %q: %+v", forbidden, got)
			}
		}
	})

	t.Run("mail_send maps text and in_reply_to without chat_id or mentions", func(t *testing.T) {
		card := MessageCard{
			Source:   "mail",
			ChatID:   "thread_1",
			ReplyTo:  "<msg-1@example.com>",
			Tool:     "mail_send",
			ToolArgs: json.RawMessage(`{"account_id":"acc_1","to":[{"email":"a@example.com"}],"subject":"Status"}`),
			Draft:    "Draft body",
		}
		raw, err := outgoingToolArgs(card, "Final body")
		if err != nil {
			t.Fatalf("outgoingToolArgs: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got["account_id"] != "acc_1" || got["subject"] != "Status" || got["text"] != "Final body" || got["in_reply_to"] != "<msg-1@example.com>" {
			t.Fatalf("unexpected mail_send payload: %+v", got)
		}
		for _, forbidden := range []string{"chat", "chat_id", "reply_to", "mentions"} {
			if _, ok := got[forbidden]; ok {
				t.Fatalf("mail_send must not contain %q: %+v", forbidden, got)
			}
		}
	})

	t.Run("github_comment maps text into body without chat fields", func(t *testing.T) {
		card := MessageCard{
			Source:   "github",
			ChatID:   "owner/repo#42",
			Tool:     "github_comment",
			ToolArgs: json.RawMessage(`{"repo":"owner/repo","number":42}`),
			Draft:    "LGTM",
		}
		raw, err := outgoingToolArgs(card, "LGTM, merging now")
		if err != nil {
			t.Fatalf("outgoingToolArgs: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got["repo"] != "owner/repo" || got["number"] != float64(42) || got["body"] != "LGTM, merging now" {
			t.Fatalf("unexpected github_comment payload: %+v", got)
		}
		for _, forbidden := range []string{"text", "chat", "chat_id", "reply_to", "mentions"} {
			if _, ok := got[forbidden]; ok {
				t.Fatalf("github_comment must not contain %q: %+v", forbidden, got)
			}
		}
	})
}
