package node

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProfileUserUploadStatAndChunkSecurity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), cdirs: newClaudeDirs(), codices: newCodexRegistry()}

	const convID = "087ee061-9ad1-4d55-a66e-b2398f87e228"
	profileData := agyProfileData(agyProfileHome(home, "ultra"))
	brainDir := filepath.Join(profileData, "brain")
	convDir := filepath.Join(brainDir, convID)
	uploadDir := filepath.Join(convDir, ".user_uploaded")
	imgPath := filepath.Join(uploadDir, "uploaded_media_1798444728240.jpg")
	imgBytes := []byte("\xff\xd8\xff\xe0test-jpeg-payload")

	writeAgyProfileFixture(t, imgPath, string(imgBytes))
	tokenPath := filepath.Join(profileData, agyProfileToken)
	writeAgyProfileFixture(t, tokenPath, `{"access_token":"secret-token"}`)
	settingsPath := filepath.Join(profileData, "settings.json")
	writeAgyProfileFixture(t, settingsPath, `{"secret":true}`)
	sessionStatePath := filepath.Join(convDir, ".persona-session.json")
	writeAgyProfileFixture(t, sessionStatePath, `{"version":1}`)
	envInUpload := filepath.Join(uploadDir, ".env")
	writeAgyProfileFixture(t, envInUpload, "API_KEY=secret")
	hubJSONInUpload := filepath.Join(uploadDir, "hub.json")
	writeAgyProfileFixture(t, hubJSONInUpload, `{"token":"secret"}`)
	subDir := filepath.Join(uploadDir, "subdir")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. statDetail recognizes the real regular uploaded image and its three ancestor directories.
	if st := n.statDetail(imgPath, ""); st.Kind != "file" || st.Symlink || st.Size != int64(len(imgBytes)) {
		t.Fatalf("statDetail(imgPath) = %+v, want regular file without symlink", st)
	}
	for _, dir := range []string{uploadDir, convDir, brainDir} {
		if st := n.statDetail(dir, ""); st.Kind != "dir" || st.Symlink {
			t.Fatalf("statDetail(%s) = %+v, want non-symlink dir", dir, st)
		}
	}
	if st := n.statDetail(subDir, ""); st.Kind != "dir" || st.Symlink {
		t.Fatalf("statDetail(subDir) = %+v, want dir", st)
	}

	// 2. readFileChunk streams the regular uploaded media file cleanly.
	head, err := n.readFileChunk(proto.FileChunkRequest{Path: imgPath})
	if err != nil || head.Size != int64(len(imgBytes)) {
		t.Fatalf("readFileChunk head = %+v, err=%v", head, err)
	}
	body, err := n.readFileChunk(proto.FileChunkRequest{Path: imgPath, Offset: 0, Length: len(imgBytes), Revision: head.Revision})
	if err != nil || string(body.Data) != string(imgBytes) {
		t.Fatalf("readFileChunk body = %q, err=%v", string(body.Data), err)
	}

	// 3. Generic file.read, fs.list, and credentials/internal files stay strictly off limits.
	if _, err := n.readFile(imgPath, "", 0, false); !errors.Is(err, errOffLimits) {
		t.Fatalf("readFile(imgPath) = %v, want errOffLimits", err)
	}
	if _, err := n.listDir(uploadDir, ""); !errors.Is(err, errOffLimits) {
		t.Fatalf("listDir(uploadDir) = %v, want errOffLimits", err)
	}
	for _, secret := range []string{tokenPath, settingsPath, sessionStatePath, envInUpload, hubJSONInUpload} {
		if st := n.statDetail(secret, ""); st.Kind != "missing" {
			t.Errorf("statDetail(%s) = %+v, want missing", secret, st)
		}
		if _, err := n.readFileChunk(proto.FileChunkRequest{Path: secret}); !errors.Is(err, errOffLimits) {
			t.Errorf("readFileChunk(%s) = %v, want errOffLimits", secret, err)
		}
	}
	if _, err := n.readFileChunk(proto.FileChunkRequest{Path: subDir}); err == nil {
		t.Fatal("readFileChunk(subDir) succeeded for directory")
	}

	// 4. Symlinks anywhere in the managed profile upload tree are detected by statDetail and refused by readFileChunk.
	if runtime.GOOS == "windows" {
		return
	}
	outsideSecret := filepath.Join(home, "outside.txt")
	writeAgyProfileFixture(t, outsideSecret, "private-file")

	fileLink := filepath.Join(uploadDir, "linked.jpg")
	if err := os.Symlink(outsideSecret, fileLink); err != nil {
		t.Skip("symlinks:", err)
	}
	if st := n.statDetail(fileLink, ""); !st.Symlink || st.LinkTarget != "" || st.LinkReal != "" {
		t.Fatalf("statDetail(fileLink) = %+v, want Symlink=true without leaking target", st)
	}
	if _, err := n.readFileChunk(proto.FileChunkRequest{Path: fileLink}); !errors.Is(err, errOffLimits) {
		t.Fatalf("readFileChunk(fileLink) = %v, want errOffLimits", err)
	}

	// Symlinked .user_uploaded directory in another conversation.
	const linkConvID = "22222222-3333-4444-5555-666666666666"
	linkConvDir := filepath.Join(brainDir, linkConvID)
	if err := os.MkdirAll(linkConvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	externalDir := filepath.Join(home, "external-dir")
	writeAgyProfileFixture(t, filepath.Join(externalDir, "shot.jpg"), "stolen")
	if err := os.Symlink(externalDir, filepath.Join(linkConvDir, ".user_uploaded")); err != nil {
		t.Fatal(err)
	}
	throughDirLink := filepath.Join(linkConvDir, ".user_uploaded", "shot.jpg")
	if st := n.statDetail(throughDirLink, ""); !st.Symlink {
		t.Fatalf("statDetail(throughDirLink) = %+v, want Symlink=true", st)
	}
	if _, err := n.readFileChunk(proto.FileChunkRequest{Path: throughDirLink}); !errors.Is(err, errOffLimits) {
		t.Fatalf("readFileChunk(throughDirLink) = %v, want errOffLimits", err)
	}
}
