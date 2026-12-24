package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func makeTestMP4Bytes() []byte {
	// Minimal ISO BMFF ftyp box + mdat payload so Range seeking and sniffing can be verified deterministically.
	var buf bytes.Buffer
	buf.Write([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00, 'i', 's', 'o', 'm', 'm', 'p', '4', '1'})
	buf.WriteString("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ-mp4-video-frame-payload")
	return buf.Bytes()
}

func makeTestWebMBytes() []byte {
	return append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x86, 0x81, 0x01}, []byte("webm-demo-payload")...)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestOutgoingDraftRemoteVideoAndFileStagingRangePreviewAndSend(t *testing.T) {
	s, f, ext := newOutgoingDraftService(t)
	ctx := context.Background()

	mp4Bytes := makeTestMP4Bytes()
	pdfBytes := []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n")
	remoteMP4 := "/Users/owner/Videos/demo-walkthrough.mp4"
	remotePDF := "/Users/owner/Docs/release-notes.pdf"

	f.sessions["mac"] = nil
	f.devices = []Device{{ID: "mac", Home: "/Users/owner", Online: true}}
	f.answerNode("file.chunk", func(machine string, raw json.RawMessage) (any, error) {
		var req proto.FileChunkRequest
		_ = json.Unmarshal(raw, &req)
		if machine != "mac" {
			return nil, os.ErrNotExist
		}
		var data []byte
		var name, mimeType string
		switch req.Path {
		case remoteMP4:
			data, name, mimeType = mp4Bytes, "demo-walkthrough.mp4", "video/mp4"
		case remotePDF:
			data, name, mimeType = pdfBytes, "release-notes.pdf", "application/pdf"
		default:
			return nil, os.ErrNotExist
		}
		if req.Length == 0 {
			return proto.FileChunk{Name: name, Mime: mimeType, Size: int64(len(data)), Revision: "rev1"}, nil
		}
		end := min(int(req.Offset)+req.Length, len(data))
		return proto.FileChunk{Name: name, Mime: mimeType, Size: int64(len(data)), Revision: "rev1", Data: data[req.Offset:end]}, nil
	})

	args, _ := json.Marshal(map[string]any{
		"chat_id":  "oc_video_group",
		"chat":     "Video Review Group",
		"reply_to": "om_root_99",
		"mentions": []any{map[string]any{"id": "3001", "name": "Alice"}},
		"files":    []string{remoteMP4, remotePDF},
		"text":     "@Alice demo recording and notes attached.",
	})
	out, err := s.runTool(ctx, "mac", "main-chat", "inbox_draft", args)
	if err != nil {
		t.Fatalf("inbox_draft with remote video+file: %v", err)
	}
	if !strings.Contains(out, "2 staged file(s)") {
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
	if len(body.Files) != 2 || body.File != body.Files[0].Path {
		t.Fatalf("expected 2 staged files, got file=%q files=%+v", body.File, body.Files)
	}
	mediaDir, _ := s.draftMediaDir()
	vid := body.Files[0]
	if !strings.HasPrefix(vid.Path, mediaDir) || strings.Contains(vid.Path, ".persona") {
		t.Fatalf("staged video must live in draftMediaDir outside .persona: %+v", vid)
	}
	if vid.Kind != "video" || vid.Mime != "video/mp4" || vid.Size != int64(len(mp4Bytes)) || vid.SHA256 != sha256Hex(mp4Bytes) || vid.Name != "demo-walkthrough.mp4" {
		t.Fatalf("unexpected video metadata: %+v", vid)
	}
	doc := body.Files[1]
	if doc.Kind != "file" || doc.Mime != "application/pdf" || doc.Size != int64(len(pdfBytes)) || doc.SHA256 != sha256Hex(pdfBytes) || doc.Name != "release-notes.pdf" {
		t.Fatalf("unexpected pdf metadata: %+v", doc)
	}

	// Full GET on video preview returns 200 inline video/mp4 + Accept-Ranges: bytes (read-only allowed).
	fullReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/file/0", nil)
	fullReq.Header.Set("X-Persona-Role", "read")
	fullRec := httptest.NewRecorder()
	s.ServeHTTP(fullRec, fullReq)
	if fullRec.Code != http.StatusOK || fullRec.Header().Get("Content-Type") != "video/mp4" ||
		!strings.HasPrefix(fullRec.Header().Get("Content-Disposition"), "inline;") ||
		fullRec.Header().Get("Accept-Ranges") != "bytes" ||
		fullRec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!bytes.Equal(fullRec.Body.Bytes(), mp4Bytes) {
		t.Fatalf("full video preview = %d ct=%q disp=%q ar=%q len=%d",
			fullRec.Code, fullRec.Header().Get("Content-Type"), fullRec.Header().Get("Content-Disposition"),
			fullRec.Header().Get("Accept-Ranges"), fullRec.Body.Len())
	}

	// HTTP Range request on video returns 206 Partial Content with exact byte slice for smooth scrubbing.
	rangeReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/file/0", nil)
	rangeReq.Header.Set("Range", "bytes=4-15")
	rangeRec := httptest.NewRecorder()
	s.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("range video preview = %d, want 206", rangeRec.Code)
	}
	if !strings.HasPrefix(rangeRec.Header().Get("Content-Range"), "bytes 4-15/") {
		t.Fatalf("unexpected Content-Range: %q", rangeRec.Header().Get("Content-Range"))
	}
	if !bytes.Equal(rangeRec.Body.Bytes(), mp4Bytes[4:16]) {
		t.Fatalf("range body mismatch: got %q, want %q", rangeRec.Body.Bytes(), mp4Bytes[4:16])
	}

	// Non-video file serves as attachment with application/pdf.
	docReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/file/1", nil)
	docRec := httptest.NewRecorder()
	s.ServeHTTP(docRec, docReq)
	if docRec.Code != http.StatusOK || docRec.Header().Get("Content-Type") != "application/pdf" ||
		!strings.HasPrefix(docRec.Header().Get("Content-Disposition"), "attachment;") ||
		!bytes.Equal(docRec.Body.Bytes(), pdfBytes) {
		t.Fatalf("pdf preview = %d ct=%q disp=%q len=%d",
			docRec.Code, docRec.Header().Get("Content-Type"), docRec.Header().Get("Content-Disposition"), docRec.Body.Len())
	}

	// Out-of-bounds file index returns 404.
	missReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/file/2", nil)
	missRec := httptest.NewRecorder()
	s.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("out-of-bounds file = %d, want 404", missRec.Code)
	}

	// Confirm Send delivers text+mentions first, then video file, then pdf file, preserving reply_to on every call.
	code, resp := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"@Alice demo recording and notes attached."}`)
	if code != http.StatusOK || resp["already"] != false {
		t.Fatalf("send = %d %v", code, resp)
	}
	if len(ext.calls) != 3 {
		t.Fatalf("expected 3 larkx_send calls (text + 2 files), got %d: %+v", len(ext.calls), ext.calls)
	}
	// Call 0: text + mentions + reply_to, no image/file.
	c0 := ext.calls[0].args
	if c0["chat"] != "oc_video_group" || c0["reply_to"] != "om_root_99" || c0["text"] != "@Alice demo recording and notes attached." {
		t.Fatalf("call 0 mismatch: %+v", c0)
	}
	if _, hasFile := c0["file"]; hasFile {
		t.Fatalf("call 0 must not mix file with text: %+v", c0)
	}
	if ms, _ := c0["mentions"].([]any); len(ms) != 1 {
		t.Fatalf("call 0 missing mention: %+v", c0)
	}
	// Call 1: mp4 file only + reply_to, no duplicate text/mentions/image.
	c1 := ext.calls[1].args
	if c1["chat"] != "oc_video_group" || c1["reply_to"] != "om_root_99" || c1["file"] != vid.Path {
		t.Fatalf("call 1 mismatch: %+v", c1)
	}
	for _, forbidden := range []string{"text", "mentions", "image"} {
		if _, ok := c1[forbidden]; ok {
			t.Fatalf("call 1 must omit %q: %+v", forbidden, c1)
		}
	}
	// Call 2: pdf file only + reply_to.
	c2 := ext.calls[2].args
	if c2["chat"] != "oc_video_group" || c2["reply_to"] != "om_root_99" || c2["file"] != doc.Path {
		t.Fatalf("call 2 mismatch: %+v", c2)
	}
	for _, forbidden := range []string{"text", "mentions", "image"} {
		if _, ok := c2[forbidden]; ok {
			t.Fatalf("call 2 must omit %q: %+v", forbidden, c2)
		}
	}
}

func TestOutgoingDraftMixedTextImagesAndFilesCleanOrder(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()
	dir := t.TempDir()

	img1 := filepath.Join(dir, "shot1.png")
	img2 := filepath.Join(dir, "shot2.png")
	vid1 := filepath.Join(dir, "clip.mov")
	zip1 := filepath.Join(dir, "logs.zip")
	_ = os.WriteFile(img1, makeTestPNG(t, 100, 60), 0o600)
	_ = os.WriteFile(img2, makeTestPNG(t, 120, 80), 0o600)
	_ = os.WriteFile(vid1, makeTestMP4Bytes(), 0o600)
	_ = os.WriteFile(zip1, []byte("PK\x03\x04zip-archive-bytes"), 0o600)

	out, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id":  "oc_mixed",
		"reply_to": "om_thread_1",
		"mentions": []any{map[string]any{"id": "5001", "name": "Alice"}},
		"images":   []string{img1, img2},
		"files":    []string{vid1, zip1},
		"text":     "@Alice screenshots, recording, and logs.",
	})
	if err != nil {
		t.Fatalf("inbox_draft mixed: %v", err)
	}
	if !strings.Contains(out, "2 staged image(s)") || !strings.Contains(out, "2 staged file(s)") {
		t.Fatalf("unexpected mixed reply: %q", out)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	card := items[0]
	var body assistantwire.MessageCard
	_ = json.Unmarshal(card.Body, &body)
	if len(body.Images) != 2 || len(body.Files) != 2 || body.Files[0].Kind != "video" || body.Files[0].Mime != "video/quicktime" || body.Files[1].Kind != "file" {
		t.Fatalf("unexpected mixed card attachments: images=%+v files=%+v", body.Images, body.Files)
	}

	code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"@Alice screenshots, recording, and logs."}`)
	if code != http.StatusOK || len(ext.calls) != 4 {
		t.Fatalf("mixed send = %d calls=%d (%+v)", code, len(ext.calls), ext.calls)
	}
	if ext.calls[0].args["text"] != "@Alice screenshots, recording, and logs." || ext.calls[0].args["image"] != body.Images[0].Path || ext.calls[0].args["file"] != nil {
		t.Fatalf("call 0 mismatch: %+v", ext.calls[0].args)
	}
	if ext.calls[1].args["image"] != body.Images[1].Path || ext.calls[1].args["text"] != nil || ext.calls[1].args["file"] != nil {
		t.Fatalf("call 1 mismatch: %+v", ext.calls[1].args)
	}
	if ext.calls[2].args["file"] != body.Files[0].Path || ext.calls[2].args["image"] != nil || ext.calls[2].args["text"] != nil || ext.calls[2].args["reply_to"] != "om_thread_1" {
		t.Fatalf("call 2 mismatch: %+v", ext.calls[2].args)
	}
	if ext.calls[3].args["file"] != body.Files[1].Path || ext.calls[3].args["image"] != nil || ext.calls[3].args["text"] != nil || ext.calls[3].args["reply_to"] != "om_thread_1" {
		t.Fatalf("call 3 mismatch: %+v", ext.calls[3].args)
	}
}

func TestOutgoingDraftFileOnlyAndDMDelivery(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()
	dir := t.TempDir()

	webmPath := filepath.Join(dir, "capture.webm")
	_ = os.WriteFile(webmPath, makeTestWebMBytes(), 0o600)

	// Video-only draft (empty text) succeeds and sends 1 file call.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_vid_only",
		"file":    webmPath,
		"text":    "",
	}); err != nil {
		t.Fatalf("video-only inbox_draft: %v", err)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+items[0].ID+"/send", `{"text":""}`)
	if code != http.StatusOK || len(ext.calls) != 1 || ext.calls[0].args["file"] == nil || ext.calls[0].args["text"] != nil {
		t.Fatalf("video-only send = %d calls=%+v", code, ext.calls)
	}

	// DM draft with text + file uses user field and omits group-only fields.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "70123456789",
		"tool":    "larkx_send_dm",
		"file":    webmPath,
		"text":    "Here is the clip",
	}); err != nil {
		t.Fatalf("dm file inbox_draft: %v", err)
	}
	items, _ = s.feedItems(ctx, "main-chat", time.Time{})
	dmCard := items[1]
	code, _ = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+dmCard.ID+"/send", `{"text":"Here is the clip"}`)
	if code != http.StatusOK || len(ext.calls) != 3 {
		t.Fatalf("dm file send = %d calls=%+v", code, ext.calls)
	}
	if ext.calls[1].name != "larkx_send_dm" || ext.calls[1].args["user"] != "70123456789" || ext.calls[1].args["text"] != "Here is the clip" || ext.calls[1].args["file"] != nil {
		t.Fatalf("dm call 0 mismatch: %+v", ext.calls[1].args)
	}
	if ext.calls[2].name != "larkx_send_dm" || ext.calls[2].args["user"] != "70123456789" || ext.calls[2].args["file"] == nil || ext.calls[2].args["chat"] != nil || ext.calls[2].args["reply_to"] != nil {
		t.Fatalf("dm call 1 mismatch: %+v", ext.calls[2].args)
	}
}

func TestOutgoingDraftFileSecurityRejections(t *testing.T) {
	s, f, _ := newOutgoingDraftService(t)
	ctx := context.Background()
	dir := t.TempDir()

	validFile := filepath.Join(dir, "ok.mp4")
	_ = os.WriteFile(validFile, makeTestMP4Bytes(), 0o600)

	// 1. Symlink rejected.
	symPath := filepath.Join(dir, "link.mp4")
	if err := os.Symlink(validFile, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "file": symPath}); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("expected symlink rejection, got %v", err)
	}

	// 2. Symlinked parent directory pointing into a sensitive .ssh directory rejected.
	sshDir := filepath.Join(dir, ".ssh")
	_ = os.MkdirAll(sshDir, 0o700)
	_ = os.WriteFile(filepath.Join(sshDir, "safe-looking.txt"), []byte("secret"), 0o600)
	sneakyLink := filepath.Join(dir, "innocent")
	_ = os.Symlink(sshDir, sneakyLink)
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "file": filepath.Join(sneakyLink, "safe-looking.txt")}); err == nil || !strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("expected symlinked sensitive parent rejection, got %v", err)
	}

	// 3. Directory rejected.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "file": dir}); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("expected directory rejection, got %v", err)
	}

	// 4. Empty file rejected.
	emptyPath := filepath.Join(dir, "empty.mp4")
	_ = os.WriteFile(emptyPath, nil, 0o600)
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "file": emptyPath}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected empty file rejection, got %v", err)
	}

	// 5. >30 MB file rejected (remote node and local).
	f.sessions["mac"] = nil
	f.devices = []Device{{ID: "mac", Home: "/Users/owner", Online: true}}
	f.answerNode("file.chunk", func(_ string, raw json.RawMessage) (any, error) {
		var req proto.FileChunkRequest
		_ = json.Unmarshal(raw, &req)
		if req.Path == "/Users/owner/huge.mp4" {
			return proto.FileChunk{Name: "huge.mp4", Size: (31 << 20), Revision: "r1"}, nil
		}
		return nil, os.ErrNotExist
	})
	bigArgs, _ := json.Marshal(map[string]any{"chat_id": "oc_1", "text": "x", "file": "/Users/owner/huge.mp4"})
	if _, err := s.runTool(ctx, "mac", "main-chat", "inbox_draft", bigArgs); err == nil || !strings.Contains(err.Error(), "30 MB") {
		t.Fatalf("expected >30 MB remote file rejection, got %v", err)
	}
	hugeLocal := filepath.Join(dir, "huge-local.bin")
	if hf, err := os.Create(hugeLocal); err == nil {
		_ = hf.Truncate((30 << 20) + 1)
		_ = hf.Close()
	}
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "file": hugeLocal}); err == nil || !strings.Contains(err.Error(), "30 MB") {
		t.Fatalf("expected >30 MB local file rejection, got %v", err)
	}

	// 6. Sensitive paths rejected before reading (for both file and image!).
	sensitivePaths := []string{
		"/Users/owner/.ssh/id_ed25519",
		"~/.ssh/id_rsa",
		"/Users/owner/project/.env",
		"/Users/owner/project/.env.production",
		"/Users/owner/certs/server.pem",
		"/Users/owner/certs/private.key",
		"/Users/owner/certs/bundle.p12",
		"/Users/owner/.persona/hub.json",
		"~/.persona/data/secret.txt",
		"/Users/owner/.aws/credentials",
		"/etc/passwd",
		"/tmp/safe/../../etc/passwd",
	}
	for _, sp := range sensitivePaths {
		if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "file": sp}); err == nil {
			t.Fatalf("sensitive file path %q MUST be rejected", sp)
		}
		if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "image": sp}); err == nil {
			t.Fatalf("sensitive image path %q MUST be rejected", sp)
		}
	}

	// 7. Relative path rejected.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "file": "relative/clip.mp4"}); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("expected relative path rejection, got %v", err)
	}

	// 8. More than 5 files rejected.
	sixFiles := make([]string, 6)
	for i := range sixFiles {
		p := filepath.Join(dir, "f"+string(rune('a'+i))+".txt")
		_ = os.WriteFile(p, []byte("hello"), 0o600)
		sixFiles[i] = p
	}
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"chat_id": "oc_1", "text": "x", "files": sixFiles}); err == nil || !strings.Contains(err.Error(), "at most 5 files") {
		t.Fatalf("expected >5 files rejection, got %v", err)
	}

	// 9. file/files and replace_draft_id rejected on non-standalone inbox reply drafts.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"text": "x", "file": validFile}); err == nil || !strings.Contains(err.Error(), "standalone") {
		t.Fatalf("expected non-standalone file rejection, got %v", err)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{"text": "x", "replace_draft_id": "draft_1"}); err == nil || !strings.Contains(err.Error(), "standalone") {
		t.Fatalf("expected non-standalone replace_draft_id rejection, got %v", err)
	}
}

func TestOutgoingDraftSHA256TamperDetectionBeforePreviewAndSend(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()
	dir := t.TempDir()

	imgPath := filepath.Join(dir, "snap.png")
	vidPath := filepath.Join(dir, "demo.mp4")
	_ = os.WriteFile(imgPath, makeTestPNG(t, 64, 64), 0o600)
	_ = os.WriteFile(vidPath, makeTestMP4Bytes(), 0o600)

	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_tamper",
		"image":   imgPath,
		"file":    vidPath,
		"text":    "Tamper check",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	card := items[0]
	var body assistantwire.MessageCard
	_ = json.Unmarshal(card.Body, &body)
	if body.Images[0].SHA256 == "" || body.Files[0].SHA256 == "" {
		t.Fatalf("expected recorded SHA-256 digests: img=%q file=%q", body.Images[0].SHA256, body.Files[0].SHA256)
	}

	// Tamper with staged video bytes on disk -> preview returns 404, send returns 400 without calling connector.
	if err := os.WriteFile(body.Files[0].Path, append(makeTestMP4Bytes(), 'X'), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/file/0", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("tampered file preview = %d, want 404", rec.Code)
	}
	code, resp := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"Tamper check"}`)
	if code != http.StatusBadRequest || !strings.Contains(resp["error"].(string), "SHA-256 mismatch") || len(ext.calls) != 0 {
		t.Fatalf("tampered file send = %d %v calls=%d", code, resp, len(ext.calls))
	}

	// Restore video and tamper with staged image bytes -> image preview 404 and send 400 without calling connector.
	_ = os.WriteFile(body.Files[0].Path, makeTestMP4Bytes(), 0o600)
	_ = os.WriteFile(body.Images[0].Path, makeTestPNG(t, 65, 65), 0o600)
	imgRec := httptest.NewRecorder()
	s.ServeHTTP(imgRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+card.ID+"/media/0", nil))
	if imgRec.Code != http.StatusNotFound {
		t.Fatalf("tampered image preview = %d, want 404", imgRec.Code)
	}
	code, resp = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"Tamper check"}`)
	if code != http.StatusBadRequest || !strings.Contains(resp["error"].(string), "SHA-256 mismatch") || len(ext.calls) != 0 {
		t.Fatalf("tampered image send = %d %v calls=%d", code, resp, len(ext.calls))
	}
}

func TestDraftMediaFileUploadAndSafeMime(t *testing.T) {
	s, _, _ := newOutgoingDraftService(t)
	ctx := context.Background()

	// Multipart upload with ?kind=file stages an HTML file safely (served as attachment + application/octet-stream).
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "report.html")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("<html><script>alert(1)</script></html>"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/draft-media?kind=file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("file upload = %d %s", rec.Code, rec.Body.String())
	}
	var uploaded struct {
		File assistantwire.MessageFile `json:"file"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if uploaded.File.Path == "" || uploaded.File.SHA256 == "" || uploaded.File.Mime != "application/octet-stream" || uploaded.File.Kind != "file" {
		t.Fatalf("unexpected uploaded file: %+v", uploaded.File)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_html",
		"file":    uploaded.File.Path,
		"text":    "HTML export",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	getRec := httptest.NewRecorder()
	s.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/feed/"+items[0].ID+"/file/0", nil))
	if getRec.Code != http.StatusOK || getRec.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(getRec.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("unsafe html must download as octet-stream attachment: code=%d ct=%q disp=%q",
			getRec.Code, getRec.Header().Get("Content-Type"), getRec.Header().Get("Content-Disposition"))
	}
}

func TestOutgoingDraftWithdrawLifecycleAndGuards(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()

	// Verify inbox_draft_withdraw is advertised in Service.Tools(ctx).
	var advertised []string
	for _, tool := range s.Tools(ctx) {
		advertised = append(advertised, tool.Name)
	}
	if !slices.Contains(advertised, "inbox_draft_withdraw") {
		t.Fatalf("inbox_draft_withdraw missing from Service.Tools(): %v", advertised)
	}

	// Create open outgoing draft.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_withdraw_1",
		"chat":    "Ops Group",
		"text":    "Old status update",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	card := items[0]

	// Another conversation cannot withdraw this draft.
	if _, err := runTool(s, "other-chat", "inbox_draft_withdraw", map[string]any{
		"draft_id": card.ID,
		"reason":   "hijack attempt",
	}); err == nil || !strings.Contains(err.Error(), "another conversation") {
		t.Fatalf("expected cross-conversation refusal, got %v", err)
	}

	// Originating conversation withdraws via public Tool() entry point.
	res := s.Tool(ctx, ToolCall{
		Name:      "inbox_draft_withdraw",
		MachineID: "mac",
		SessionID: "main-chat",
		Arguments: json.RawMessage(`{"draft_id":"` + card.ID + `","reason":"Superseded by latest build"}`),
	})
	if res.IsError || !strings.Contains(toolResultText(res), "Withdrew outgoing draft") {
		t.Fatalf("inbox_draft_withdraw failed: %+v", res)
	}

	// Verify persisted audit trail + immediate dismissal markers.
	updated, err := s.feedItem(ctx, card.ID)
	if err != nil || updated == nil {
		t.Fatalf("feedItem after withdraw: %v", err)
	}
	var body assistantwire.MessageCard
	_ = json.Unmarshal(updated.Body, &body)
	if body.WithdrawnAt == nil || body.WithdrawnReason != "Superseded by latest build" || body.DismissedAt == nil || !strings.HasPrefix(body.DismissalID, "wdr_") {
		t.Fatalf("unexpected withdrawn card body: %+v", body)
	}

	// Withdrawn draft cannot be sent (409) and cannot be resurrected via undo-dismiss (409).
	code, resp := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/send", `{"text":"Old status update"}`)
	if code != http.StatusConflict || resp["code"] != "task_draft_dismissed" || len(ext.calls) != 0 {
		t.Fatalf("send after withdraw = %d %v calls=%d", code, resp, len(ext.calls))
	}
	code, _ = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+card.ID+"/undo-dismiss", `{"dismissal_id":"`+body.DismissalID+`"}`)
	if code != http.StatusConflict {
		t.Fatalf("undo-dismiss on withdrawn draft = %d, want 409", code)
	}

	// Repeat withdrawal is idempotent.
	out, err := runTool(s, "main-chat", "inbox_draft_withdraw", map[string]any{"draft_id": card.ID})
	if err != nil || !strings.Contains(out, "already withdrawn") {
		t.Fatalf("idempotent withdraw = %q, %v", out, err)
	}

	// Sent draft CANNOT be withdrawn.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_sent_1",
		"text":    "Already sent message",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ = s.feedItems(ctx, "main-chat", time.Time{})
	sentCard := items[1]
	code, _ = inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+sentCard.ID+"/send", `{"text":"Already sent message"}`)
	if code != http.StatusOK {
		t.Fatalf("send sentCard = %d", code)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft_withdraw", map[string]any{"draft_id": sentCard.ID}); err == nil || !strings.Contains(err.Error(), "already sent") {
		t.Fatalf("expected already-sent withdrawal refusal, got %v", err)
	}

	// Non-outgoing inbox reply draft (TodoID != "") CANNOT be withdrawn.
	inboxReply, err := s.appendFeed(ctx, "main-chat", feedMessage, "inbox_item_1", MessageCard{
		TodoID: "todo_1",
		Source: "mail",
		Chat:   "Inbox Thread",
		Draft:  "Reply text",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft_withdraw", map[string]any{"draft_id": inboxReply.ID}); err == nil || !strings.Contains(err.Error(), "not a standalone outgoing draft") {
		t.Fatalf("expected non-outgoing refusal, got %v", err)
	}

	// Non-message feed item CANNOT be withdrawn.
	nonDraft, err := s.appendFeed(ctx, "main-chat", "notice", "", map[string]any{"text": "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(s, "main-chat", "inbox_draft_withdraw", map[string]any{"draft_id": nonDraft.ID}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected non-message refusal, got %v", err)
	}
}

func TestOutgoingDraftReplaceDraftIDAtomicityAndGuards(t *testing.T) {
	s, _, ext := newOutgoingDraftService(t)
	ctx := context.Background()
	dir := t.TempDir()
	vidPath := filepath.Join(dir, "fixed.mp4")
	_ = os.WriteFile(vidPath, makeTestMP4Bytes(), 0o600)

	// Create v1 draft.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id": "oc_replace",
		"chat":    "Design Review",
		"text":    "v1 draft with typo",
	}); err != nil {
		t.Fatal(err)
	}
	items, _ := s.feedItems(ctx, "main-chat", time.Time{})
	v1 := items[0]

	// If replacement fails attachment validation, v1 MUST remain open and untouched.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id":          "oc_replace",
		"text":             "v2 broken file",
		"file":             "/Users/owner/.ssh/id_ed25519",
		"replace_draft_id": v1.ID,
	}); err == nil {
		t.Fatal("expected sensitive file error during replace")
	}
	v1Check, _ := s.feedItem(ctx, v1.ID)
	if cardWithdrawnAt(*v1Check) != nil || cardDismissalID(*v1Check) != "" {
		t.Fatalf("failed replace must leave v1 open: %s", string(v1Check.Body))
	}

	// Valid replacement creates v2 and immediately withdraws v1 with superseded_by audit link.
	out, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id":          "oc_replace",
		"chat":             "Design Review",
		"text":             "v2 draft with demo recording",
		"file":             vidPath,
		"replace_draft_id": v1.ID,
		"replace_reason":   "Attached crisp MP4 recording",
	})
	if err != nil {
		t.Fatalf("replace inbox_draft: %v", err)
	}
	if !strings.Contains(out, "replaced "+v1.ID) {
		t.Fatalf("unexpected replace reply: %q", out)
	}
	items, _ = s.feedItems(ctx, "main-chat", time.Time{})
	if len(items) != 2 {
		t.Fatalf("expected 2 feed items (superseded v1 + open v2), got %d", len(items))
	}
	v1After, v2 := items[0], items[1]
	var v1Body assistantwire.MessageCard
	_ = json.Unmarshal(v1After.Body, &v1Body)
	if v1Body.WithdrawnAt == nil || v1Body.SupersededBy != v2.ID || v1Body.WithdrawnReason != "Attached crisp MP4 recording" || v1Body.DismissedAt == nil {
		t.Fatalf("unexpected v1 audit fields after replace: %+v", v1Body)
	}

	// v1 cannot be sent (409), v2 sends cleanly (text + mp4).
	if code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+v1.ID+"/send", `{"text":"v1"}`); code != http.StatusConflict {
		t.Fatalf("sending superseded v1 = %d, want 409", code)
	}
	if code, _ := inboxCall(t, s, http.MethodPost, "/api/v1/assistant/feed/"+v2.ID+"/send", `{"text":"v2 draft with demo recording"}`); code != http.StatusOK || len(ext.calls) != 2 {
		t.Fatalf("sending replacement v2 = %d calls=%d", code, len(ext.calls))
	}

	// Trying to replace already-sent v2 fails fast and creates NO third draft.
	if _, err := runTool(s, "main-chat", "inbox_draft", map[string]any{
		"chat_id":          "oc_replace",
		"text":             "v3 too late",
		"replace_draft_id": v2.ID,
	}); err == nil || !strings.Contains(err.Error(), "already sent") {
		t.Fatalf("expected refusal when replacing already-sent draft, got %v", err)
	}
	items, _ = s.feedItems(ctx, "main-chat", time.Time{})
	if len(items) != 2 {
		t.Fatalf("failed replace of sent draft must not append a new draft, got %d items", len(items))
	}
}
