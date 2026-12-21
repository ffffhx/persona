package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	s.draftMediaRoot = t.TempDir()
	ext := &fakeOutgoingExt{tools: map[string]bool{"larkx_send": false, "larkx_send_dm": false, "larkx_chats": true}}
	s.SetExtensions(ext)
	return s, f, ext
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 32, G: 128, B: 240, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{R: 255, G: 255, B: 255, A: 255}, color.RGBA{R: 16, G: 120, B: 220, A: 255}}
	frame := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	frame.SetColorIndex(0, 0, 1)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, frame, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestOutgoingDraftCreateEditSendAndIdempotency(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()

	out, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id":   "oc_example_group",
		"chat_name": "Release Group",
		"source":    "larkx",
		"reply_to":  "om_root_123",
		"note":      "Ready for sign-off",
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

	// Connector failure leaves the draft unsent so the user can retry, and preserves the real connector error
	// even under localized zh-Hans requests instead of masking it behind the generic rpc-errors.failed message.
	ext.fail = "图片「Report-A-public.png」没有上传成功（upstream timeout），什么都没有发出，可以重试。"
	failReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", strings.NewReader(`{"text":"@Alice release build is green."}`))
	failReq.Header.Set("Content-Type", "application/json")
	failReq.Header.Set("Accept-Language", "zh-Hans")
	failRec := httptest.NewRecorder()
	s.ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusBadGateway {
		t.Fatalf("failed send = %d, want 502", failRec.Code)
	}
	var failBody map[string]any
	if err := json.Unmarshal(failRec.Body.Bytes(), &failBody); err != nil {
		t.Fatalf("decode failed send body: %v (%s)", err, failRec.Body.String())
	}
	if failBody["code"] != "outgoing_draft_send_failed" || failBody["error"] != ext.fail {
		t.Fatalf("failed send body = %v, want code=outgoing_draft_send_failed and raw connector error preserved", failBody)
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

func TestOutgoingDraftLarkCanonicalNormalization(t *testing.T) {
	f := newFakeHub()
	f.settings = &Settings{MachineID: "mac", Main: "main-chat"}
	s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t)}))
	s.draftMediaRoot = t.TempDir()
	// Connector offers canonical v0.23.0 lark_send / lark_send_dm instead of larkx_*.
	ext := &fakeOutgoingExt{tools: map[string]bool{"lark_send": false, "lark_send_dm": false}}
	s.SetExtensions(ext)
	ctx := context.Background()

	gifPath := filepath.Join(t.TempDir(), "demo.gif")
	if err := os.WriteFile(gifPath, makeTestGIF(t, 160, 90), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_canonical_group",
		"chat":    "Canonical Group",
		"source":  "lark",
		"image":   gifPath,
		"text":    "Canonical lark provider GIF test",
	}); err != nil {
		t.Fatalf("inbox_draft canonical lark: %v", err)
	}
	items, err := s.feedItems(ctx, "main-chat", time.Time{})
	if err != nil || len(items) != 1 {
		t.Fatalf("feedItems = %d, %v", len(items), err)
	}
	var body assistantwire.MessageCard
	_ = json.Unmarshal(items[0].Body, &body)
	if body.Source != "lark" || body.Tool != "lark_send" || len(body.Images) != 1 || body.Images[0].Mime != "image/gif" {
		t.Fatalf("unexpected canonical lark card: %+v", body)
	}

	code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+items[0].ID+"/send", `{"text":"Canonical lark provider GIF test"}`)
	if code != http.StatusOK || len(ext.calls) != 1 || ext.calls[0].name != "lark_send" {
		t.Fatalf("canonical lark send = %d calls=%+v", code, ext.calls)
	}
	if ext.calls[0].args["chat"] != "oc_canonical_group" || ext.calls[0].args["image"] != body.Images[0].Path {
		t.Fatalf("unexpected lark_send args: %+v", ext.calls[0].args)
	}

	// Stored legacy card with tool="larkx_send" also falls back cleanly to lark_send when only lark_send is offered.
	legacy, err := s.appendFeed(ctx, "main-chat", feedMessage, "", MessageCard{
		Source: "larkx",
		Chat:   "Legacy Group",
		ChatID: "oc_legacy_1",
		Tool:   "larkx_send",
		Draft:  "Legacy draft",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, _ = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+legacy.ID+"/send", `{"text":"Legacy draft"}`)
	if code != http.StatusOK || len(ext.calls) != 2 || ext.calls[1].name != "lark_send" || ext.calls[1].args["chat"] != "oc_legacy_1" {
		t.Fatalf("legacy larkx->lark fallback send = %d calls=%+v", code, ext.calls)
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

	t.Run("larkx_send_dm and lark_send_dm map ChatID to user and omit group-only fields", func(t *testing.T) {
		for _, toolName := range []string{"larkx_send_dm", "lark_send_dm"} {
			card := MessageCard{
				Source:   "lark",
				ChatID:   "70123456789",
				ReplyTo:  "om_ignored",
				Tool:     toolName,
				ToolArgs: json.RawMessage(`{"chat_id":"old","image":"/tmp/a.png"}`),
				Draft:    "@Alice hi",
				Mentions: []assistantwire.MessageMention{{ID: "1001", Name: "Alice"}},
			}
			raw, err := outgoingToolArgs(card, "hi there")
			if err != nil {
				t.Fatalf("%s outgoingToolArgs: %v", toolName, err)
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got["user"] != "70123456789" || got["text"] != "hi there" || got["image"] != "/tmp/a.png" {
				t.Fatalf("unexpected %s payload: %+v", toolName, got)
			}
			for _, forbidden := range []string{"chat", "chat_id", "reply_to", "mentions"} {
				if _, ok := got[forbidden]; ok {
					t.Fatalf("%s must not contain %q: %+v", toolName, forbidden, got)
				}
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

func TestOutgoingDraftRemoteNodeImageSyncPreviewAndSend(t *testing.T) {
	s, f, ext := newOutgoingDraftService(t)
	ctx := context.Background()
	pngBytes := makeTestPNG(t, 320, 180)
	remotePath := "/Users/owner/shots/ui-closeup.png"

	f.sessions["mac"] = nil
	f.devices = []Device{{ID: "mac", Home: "/Users/owner", Online: true}}
	f.answerNode("file.chunk", func(machine string, raw json.RawMessage) (any, error) {
		var req proto.FileChunkRequest
		_ = json.Unmarshal(raw, &req)
		if machine != "mac" || req.Path != remotePath {
			return nil, os.ErrNotExist
		}
		if req.Length == 0 {
			return proto.FileChunk{Name: "ui-closeup.png", Mime: "image/png", Size: int64(len(pngBytes)), Revision: "rev1"}, nil
		}
		end := min(int(req.Offset)+req.Length, len(pngBytes))
		return proto.FileChunk{Name: "ui-closeup.png", Mime: "image/png", Size: int64(len(pngBytes)), Revision: "rev1", Data: pngBytes[req.Offset:end]}, nil
	})

	args, _ := json.Marshal(map[string]any{
		"chat_id":  "oc_eval_group",
		"chat":     "Eval V2 Group",
		"reply_to": "om_root_42",
		"mentions": []any{map[string]any{"id": "2001", "name": "Alice"}},
		"image":    remotePath,
		"text":     "@Alice updated screenshot attached.",
	})
	out, err := s.runTool(ctx, "mac", "main-chat", "inbox_draft", args)
	if err != nil {
		t.Fatalf("inbox_draft with remote image: %v", err)
	}
	if !strings.Contains(out, "1 staged image") {
		t.Fatalf("unexpected tool output: %q", out)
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
	if len(body.Images) != 1 || body.Image == "" || body.Image != body.Images[0].Path {
		t.Fatalf("expected 1 staged image, got image=%q images=%+v", body.Image, body.Images)
	}
	img := body.Images[0]
	mediaDir, _ := s.draftMediaDir()
	if img.Path == remotePath || !strings.HasPrefix(img.Path, mediaDir) || strings.Contains(img.Path, ".persona") {
		t.Fatalf("staged image must live in Hub draftMediaRoot outside .persona: %+v", img)
	}
	if img.Mime != "image/png" || img.Width != 320 || img.Height != 180 || img.Size != int64(len(pngBytes)) || img.Name != "ui-closeup.png" {
		t.Fatalf("unexpected staged image metadata: %+v", img)
	}

	// Preview endpoint returns the exact PNG bytes and allows read-only role.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/media/0", nil)
	req.Header.Set("X-Persona-Role", "read")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("media preview = %d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}

	// Out-of-bounds index returns 404.
	missReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/media/1", nil)
	missRec := httptest.NewRecorder()
	s.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("media out-of-bounds = %d, want 404", missRec.Code)
	}

	// Sending passes the Hub-local staged path to larkx_send alongside text, mentions, and reply_to.
	code, resp := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"@Alice updated screenshot attached."}`)
	if code != http.StatusOK || resp["already"] != false {
		t.Fatalf("send = %d %v", code, resp)
	}
	if len(ext.calls) != 1 || ext.calls[0].name != "larkx_send" {
		t.Fatalf("unexpected calls: %+v", ext.calls)
	}
	got := ext.calls[0].args
	if got["chat"] != "oc_eval_group" || got["reply_to"] != "om_root_42" || got["image"] != img.Path || got["text"] != "@Alice updated screenshot attached." {
		t.Fatalf("unexpected larkx_send args: %+v", got)
	}
}

func TestOutgoingDraftMultipleImagesAndErrorHandling(t *testing.T) {
	s, f, ext := newOutgoingDraftService(t)
	ctx := context.Background()

	localDir := t.TempDir()
	img1Path := filepath.Join(localDir, "first.png")
	img2Path := filepath.Join(localDir, "second.png")
	if err := os.WriteFile(img1Path, makeTestPNG(t, 120, 80), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(img2Path, makeTestPNG(t, 200, 100), 0o600); err != nil {
		t.Fatal(err)
	}

	// Oversized image (> 10 MB) from remote node is rejected immediately with a clear error.
	f.sessions["mac"] = nil
	f.devices = []Device{{ID: "mac", Home: "/Users/owner", Online: true}}
	f.answerNode("file.chunk", func(_ string, raw json.RawMessage) (any, error) {
		var req proto.FileChunkRequest
		_ = json.Unmarshal(raw, &req)
		if req.Path == "/Users/owner/huge.png" {
			return proto.FileChunk{Name: "huge.png", Size: (11 << 20), Revision: "r1"}, nil
		}
		return nil, os.ErrNotExist
	})
	bigArgs, _ := json.Marshal(map[string]any{"chat_id": "oc_1", "text": "huge", "image": "/Users/owner/huge.png"})
	if _, err := s.runTool(ctx, "mac", "main-chat", "inbox_draft", bigArgs); err == nil || !strings.Contains(err.Error(), "10 MB") {
		t.Fatalf("expected >10MB error, got %v", err)
	}

	// Non-image file is rejected with format guidance.
	txtPath := filepath.Join(localDir, "fake.png")
	if err := os.WriteFile(txtPath, []byte("not a png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "bad", "image": txtPath}); err == nil || !strings.Contains(err.Error(), "PNG, JPEG, GIF, WebP, or BMP") {
		t.Fatalf("expected format error, got %v", err)
	}

	// Missing file is rejected clearly at creation time.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "missing", "image": filepath.Join(localDir, "nope.png")}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing file error, got %v", err)
	}

	// Multi-image draft dispatches text+img1 first, then img2 alone in the same topic (no duplicate text/mentions).
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id":  "oc_multi",
		"reply_to": "om_root",
		"mentions": []any{map[string]any{"id": "1001", "name": "Alice"}},
		"images":   []string{img1Path, img2Path},
		"text":     "@Alice two close-ups attached.",
	}); err != nil {
		t.Fatalf("multi-image inbox_draft: %v", err)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	card := items[0]
	var body assistantwire.MessageCard
	_ = json.Unmarshal(card.Body, &body)
	if len(body.Images) != 2 {
		t.Fatalf("expected 2 staged images, got %+v", body.Images)
	}
	code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"@Alice two close-ups attached."}`)
	if code != http.StatusOK || len(ext.calls) != 2 {
		t.Fatalf("multi-image send = %d calls=%d", code, len(ext.calls))
	}
	if ext.calls[0].args["text"] != "@Alice two close-ups attached." || ext.calls[0].args["image"] != body.Images[0].Path || ext.calls[0].args["reply_to"] != "om_root" {
		t.Fatalf("first call mismatch: %+v", ext.calls[0].args)
	}
	if _, hasText := ext.calls[1].args["text"]; hasText {
		t.Fatalf("second image call must omit duplicate text: %+v", ext.calls[1].args)
	}
	if _, hasMentions := ext.calls[1].args["mentions"]; hasMentions {
		t.Fatalf("second image call must omit duplicate mentions: %+v", ext.calls[1].args)
	}
	if ext.calls[1].args["chat"] != "oc_multi" || ext.calls[1].args["reply_to"] != "om_root" || ext.calls[1].args["image"] != body.Images[1].Path {
		t.Fatalf("second call mismatch: %+v", ext.calls[1].args)
	}

	// If a staged image disappears before send, POST /send returns HTTP 400 (clear error), NOT 502, and does not call larkx_send.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_vanish",
		"image":   img1Path,
		"text":    "vanishing image test",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ = s.feedItems(ctx, "main-chat", time.Time{})
	vanishCard := items[len(items)-1]
	var vBody assistantwire.MessageCard
	_ = json.Unmarshal(vanishCard.Body, &vBody)
	if err := os.Remove(vBody.Images[0].Path); err != nil {
		t.Fatal(err)
	}
	code, resp := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+vanishCard.ID+"/send", `{"text":"vanishing image test"}`)
	if code != http.StatusBadRequest || !strings.Contains(resp["error"].(string), "not found") || len(ext.calls) != 2 {
		t.Fatalf("missing staged image at send time must return 400 without calling connector: code=%d resp=%v calls=%d", code, resp, len(ext.calls))
	}
}

func TestDraftMediaUploadEndpoint(t *testing.T) {
	s, _, _ := newOutgoingDraftService(t)
	pngBytes := makeTestPNG(t, 64, 64)

	// Read-only role cannot upload.
	roReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/draft-media?name=ro.png", bytes.NewReader(pngBytes))
	roReq.Header.Set("X-Persona-Role", "read")
	roRec := httptest.NewRecorder()
	s.ServeHTTP(roRec, roReq)
	if roRec.Code != http.StatusForbidden {
		t.Fatalf("read-only upload = %d, want 403", roRec.Code)
	}

	// Multipart upload succeeds and returns staged Hub path usable by inbox_draft.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "closeup.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(pngBytes)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/draft-media", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("multipart upload = %d %s", rec.Code, rec.Body.String())
	}
	var uploaded struct {
		Image assistantwire.MessageImage `json:"image"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if uploaded.Image.Path == "" || uploaded.Image.Mime != "image/png" || uploaded.Image.Width != 64 || uploaded.Image.Height != 64 {
		t.Fatalf("unexpected upload response: %+v", uploaded.Image)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_up",
		"image":   uploaded.Image.Path,
		"text":    "Uploaded via HTTP endpoint",
	}); err != nil {
		t.Fatalf("inbox_draft with uploaded path: %v", err)
	}
}
