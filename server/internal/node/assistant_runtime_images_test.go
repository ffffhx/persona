package node

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAttachRuntimeImagesPersistsAndAppendsTag(t *testing.T) {
	n, _ := testNode(t)
	n.dir = t.TempDir()
	rawBytes := []byte("fake-png-bytes-for-runtime-test")
	img := proto.Image{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(rawBytes)}

	// Text + image: saves under uploads/ and appends <attached_images>.
	got, err := n.attachRuntimeImages("看看这张图", []proto.Image{img})
	if err != nil {
		t.Fatalf("attachRuntimeImages: %v", err)
	}
	if !strings.HasPrefix(got, "看看这张图\n\n<attached_images>\n") || !strings.HasSuffix(got, "\n</attached_images>") {
		t.Fatalf("unexpected attached text: %q", got)
	}
	var savedPath string
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "/") && strings.HasSuffix(l, ".png") {
			savedPath = l
		}
	}
	if savedPath == "" {
		t.Fatalf("missing saved image path in %q", got)
	}
	if !strings.HasPrefix(savedPath, filepath.Join(n.dir, "uploads")) {
		t.Fatalf("saved path %q not under %q", savedPath, filepath.Join(n.dir, "uploads"))
	}
	diskBytes, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatalf("read saved image %q: %v", savedPath, err)
	}
	if string(diskBytes) != string(rawBytes) {
		t.Fatalf("saved bytes = %q, want %q", diskBytes, rawBytes)
	}

	// Image-only send (empty text): still produces non-empty <attached_images> block.
	onlyImg, err := n.attachRuntimeImages("", []proto.Image{img})
	if err != nil {
		t.Fatalf("image-only attachRuntimeImages: %v", err)
	}
	if !strings.Contains(onlyImg, "<attached_images>\n") || !strings.Contains(onlyImg, ".png\n</attached_images>") {
		t.Fatalf("image-only text missing tag: %q", onlyImg)
	}

	// Already tagged: idempotent, does not duplicate.
	again, err := n.attachRuntimeImages(got, []proto.Image{img})
	if err != nil {
		t.Fatalf("idempotent attachRuntimeImages: %v", err)
	}
	if again != got {
		t.Fatalf("duplicated tag: %q != %q", again, got)
	}
}

func TestRuntimeSessionSendWithImagesPersistsAttachedImages(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = t.TempDir()
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["sessions"] = []proto.Session{{SessionID: "session-agent-1", Agent: "dsh", Status: proto.StatusIdle}}
	host := dialRuntime(t, n, hello)
	sid := startedAssistant(t, n, host)

	rawBytes := []byte("png-payload-for-session-send")
	img := proto.Image{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(rawBytes)}

	// 1. Assistant runtime session.send (routes through assistantSendRuntime)
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id":    sid,
		"text":          "主对话发图",
		"images":        []proto.Image{img},
		"client_msg_id": "img-asst-1",
	}); err != nil {
		t.Fatalf("assistant session.send: %v", err)
	}
	// 2. Non-assistant runtime session.send (routes through runtimeHandle)
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id":    "session-agent-1",
		"text":          "检查截图",
		"images":        []proto.Image{img},
		"client_msg_id": "img-agent-1",
	}); err != nil {
		t.Fatalf("agent session.send: %v", err)
	}

	sends := host.got("session.send")
	// sends[0] is the initial "hello" from startedAssistant; sends[1] and sends[2] are our image sends.
	if len(sends) != 3 {
		t.Fatalf("got %d session.send calls, want 3", len(sends))
	}
	for i, raw := range sends[1:] {
		var p struct {
			Text   string        `json:"text"`
			Images []proto.Image `json:"images"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("send[%d] unmarshal: %v", i, err)
		}
		if len(p.Images) != 1 || p.Images[0].Data != img.Data {
			t.Fatalf("send[%d] lost raw images: %+v", i, p.Images)
		}
		if !strings.Contains(p.Text, "<attached_images>\n") || !strings.Contains(p.Text, ".png\n</attached_images>") {
			t.Fatalf("send[%d] missing <attached_images> block in text: %q", i, p.Text)
		}
	}
}
