package attachments

import (
	"context"
	"errors"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the attachments' Host over platformtest's base: "server" is the one computer the fleet lists (while
// listed is set), "laptop" is another id of it (one it absorbed), every other machine id names a computer of its own,
// and every upload is kept whole.
type fakeHost struct {
	*platformtest.FakeBase
	home, dataDir string
	listed        bool
	physMachine   string
	physSession   string

	mu      sync.Mutex
	uploads []upload
}

// upload is one UploadBytesInto call, as it was made.
type upload struct {
	machine, name string
	data          []byte
	dest          string
}

func (h *fakeHost) Machine(id string) (home, dataDir string, ok bool) {
	if (id != "server" && (h.physMachine == "" || id != h.physMachine)) || !h.listed {
		return "", "", false
	}
	return h.home, h.dataDir, true
}

func (h *fakeHost) PhysicalCaller(_ context.Context, from, self string) (string, string) {
	pm, ps := from, self
	if h.physMachine != "" {
		pm = h.physMachine
	}
	if h.physSession != "" {
		ps = h.physSession
	}
	return pm, ps
}

func (h *fakeHost) SameMachine(a, b string) bool {
	return a == b || a == "server" && b == "laptop" || a == "laptop" && b == "server"
}

func (h *fakeHost) UploadBytesInto(_ context.Context, machine, name string, data []byte, dest string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.uploads = append(h.uploads, upload{machine: machine, name: name, data: slices.Clone(data), dest: dest})
	return "/home/me/.persona/uploads/terminal/2026-11-09/ab12-" + name, nil
}

// The rules read the computer's home and data directory through the Host, and what the user said through one
// session.items call, made only when a path is not where the user's files land.
func TestCheckReadsTheComputerAndWhatTheUserSaid(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	var asked []any
	base.HandleCalls(func(_ context.Context, device, method string, params any) (any, error) {
		if device != "server" || method != assistantwire.DeviceSessionItems {
			return nil, errors.New("unexpected call " + device + " " + method)
		}
		asked = append(asked, params)
		return map[string]any{"items": []proto.Item{
			{Role: "user", Kind: proto.KindText, Text: "see ~/docs/a.pdf"},
			{Role: "assistant", Kind: proto.KindText, Text: "and /tmp/b.txt"},
		}}, nil
	})
	h := &fakeHost{FakeBase: base, home: "/home/me", listed: true}
	c := New(h)

	got, err := c.Check(ctx, "server", "conv1", []string{"/home/me/.persona/uploads/2026-11-09/a.png"})
	if err != nil || !slices.Equal(got, []string{"/home/me/.persona/uploads/2026-11-09/a.png"}) || len(asked) != 0 {
		t.Fatalf("an upload under <home>/.persona: %q, %v, %d reads", got, err, len(asked))
	}
	got, err = c.Check(ctx, "server", "conv1", []string{"~/docs/a.pdf"})
	if err != nil || !slices.Equal(got, []string{"/home/me/docs/a.pdf"}) {
		t.Fatalf("a path the user wrote: %q, %v", got, err)
	}
	want := []any{map[string]any{"session_id": "conv1", "turns": 40, "lazy_images": true}}
	if !reflect.DeepEqual(asked, want) {
		t.Fatalf("session.items asked %#v, want %#v", asked, want)
	}
	if _, err := c.Check(ctx, "server", "conv1", []string{"/tmp/b.txt"}); err == nil ||
		!strings.Contains(err.Error(), "not one the user gave you") {
		t.Fatalf("a path only the assistant wrote: %v", err)
	}

	h.dataDir = "/data/persona"
	if _, err := c.Check(ctx, "server", "conv1", []string{"/data/persona/uploads/x.png"}); err != nil {
		t.Fatalf("an upload under the node's data directory: %v", err)
	}
	if _, err := c.Check(ctx, "server", "conv1", []string{"/home/me/.persona/uploads/2026-11-09/a.png"}); err == nil {
		t.Fatal("<home>/.persona/uploads is not the uploads of a node with a data directory of its own")
	}

	h.listed = false
	if _, err := c.Check(ctx, "server", "conv1", []string{"/data/persona/uploads/x.png"}); err == nil {
		t.Fatal("a computer the fleet does not list has no uploads directory")
	}
	if got, err := c.Check(ctx, "server", "conv1", []string{"~/docs/a.pdf"}); err != nil || !slices.Equal(got, []string{"~/docs/a.pdf"}) {
		t.Fatalf("without a home ~ stays as written: %q, %v", got, err)
	}
}

// What the user said cannot be read: nothing they wrote is taken, and the log says why.
func TestCheckWithoutTheUsersMessages(t *testing.T) {
	base := platformtest.NewBase(t)
	base.HandleCalls(func(context.Context, string, string, any) (any, error) { return nil, errors.New("offline") })
	c := New(&fakeHost{FakeBase: base, home: "/home/me", listed: true})
	if _, err := c.Check(context.Background(), "server", "conv1", []string{"/tmp/a.txt"}); err == nil {
		t.Fatal("a path was taken with no message read")
	}
	if logs := base.Logs(); !slices.Equal(logs, []string{"attachments: read conv1 on server: offline"}) {
		t.Fatalf("logs %q", logs)
	}
}

// On another computer each file is read with file.chunk on the assistant's and uploaded whole into the agent's
// uploads/terminal; a path named twice goes once, and one that cannot be read is named as missing, in the user's
// language. On the same computer, under its own id or another, nothing is read or copied.
func TestHandCopiesToAnotherComputer(t *testing.T) {
	ctx := context.Background()
	files := map[string][]byte{"/x/conv1/images/1.png": []byte("png-bytes"), "/tmp/n.txt": []byte("SECRET")}
	base := platformtest.NewBase(t)
	calls := 0
	base.HandleCalls(func(_ context.Context, device, method string, params any) (any, error) {
		calls++
		req, _ := params.(proto.FileChunkRequest)
		data, ok := files[req.Path]
		if device != "server" || method != "file.chunk" || !ok {
			return nil, errors.New("no such file")
		}
		out := proto.FileChunk{Path: req.Path, Name: path.Base(req.Path), Size: int64(len(data)), Revision: "r1"}
		if req.Length > 0 {
			out.Data = data[req.Offset:min(int64(len(data)), req.Offset+int64(req.Length))]
		}
		return out, nil
	})
	base.SetHello(assistantwire.Hello{Locale: "en"})
	h := &fakeHost{FakeBase: base}
	c := New(h)

	got := c.Hand(ctx, "server", "box", []string{"/x/conv1/images/1.png", "/tmp/n.txt", "/tmp/gone.txt"}, []string{"/tmp/n.txt"})
	const at = "/home/me/.persona/uploads/terminal/2026-11-09/ab12-"
	if !got.Copied || !slices.Equal(got.Pictures, []string{at + "1.png"}) || !slices.Equal(got.Files, []string{at + "n.txt"}) ||
		!slices.Equal(got.Missing, []string{"/tmp/gone.txt (no such file)"}) {
		t.Fatalf("handed %+v", got)
	}
	wantUploads := []upload{
		{machine: "box", name: "1.png", data: []byte("png-bytes"), dest: "terminal"},
		{machine: "box", name: "n.txt", data: []byte("SECRET"), dest: "terminal"},
	}
	if !reflect.DeepEqual(h.uploads, wantUploads) {
		t.Fatalf("uploads %+v, want %+v", h.uploads, wantUploads)
	}
	if text := With("read /tmp/n.txt", got); !strings.HasPrefix(text, "read "+at+"n.txt\n\n") {
		t.Fatalf("the text names the copy: %q", text)
	}

	for _, to := range []string{"server", "laptop"} {
		calls, h.uploads = 0, nil
		same := c.Hand(ctx, "server", to, []string{"/tmp/n.txt", "/x/conv1/images/1.png"}, []string{"/tmp/other.txt"})
		if same.Copied || calls != 0 || len(h.uploads) != 0 || !slices.Equal(same.Files, []string{"/tmp/n.txt"}) ||
			!slices.Equal(same.Pictures, []string{"/x/conv1/images/1.png"}) || len(same.Missing) != 0 {
			t.Fatalf("on the same computer as %s: %+v, %d calls, uploads %+v", to, same, calls, h.uploads)
		}
	}
}

func TestCheckAgyUploadedMediaVerifiesRegularFileAndRejectsSymlinksAndDirs(t *testing.T) {
	const (
		convID      = "087ee061-9ad1-4d55-a66e-b2398f87e228"
		otherConvID = "11111111-2222-3333-4444-555555555555"
		managedPath = "/Users/alice/.persona/agy-profiles/ultra/home/.gemini/antigravity-cli/brain/" + convID + "/.user_uploaded/uploaded_media_1798444728240.jpg"
		stdPath     = "/Users/alice/.gemini/antigravity-cli/brain/" + convID + "/.user_uploaded/uploaded_media_2.png"
		otherPath   = "/Users/alice/.gemini/antigravity-cli/brain/" + otherConvID + "/.user_uploaded/uploaded_media_3.jpg"
	)

	makeValidStats := func(paths []string) map[string]any {
		stats := make([]map[string]any, len(paths))
		for i, p := range paths {
			kind := "dir"
			if i == 0 {
				kind = "file"
			}
			stats[i] = map[string]any{"path": p, "kind": kind, "symlink": false}
		}
		return map[string]any{"stats": stats}
	}

	t.Run("allows verified regular uploaded file in current conversation and caches stat", func(t *testing.T) {
		base := platformtest.NewBase(t)
		statCalls := 0
		base.HandleCalls(func(_ context.Context, device, method string, params any) (any, error) {
			if device != "server" || method != "fs.stat" {
				return nil, errors.New("unexpected call " + device + " " + method)
			}
			statCalls++
			m := params.(map[string]any)
			if detail, _ := m["detail"].(bool); !detail {
				t.Fatalf("expected fs.stat detail=true, got %#v", m)
			}
			paths := m["paths"].([]string)
			if len(paths) != 4 || paths[0] != managedPath {
				t.Fatalf("unexpected fs.stat paths: %#v", paths)
			}
			return makeValidStats(paths), nil
		})
		c := New(&fakeHost{FakeBase: base, home: "/Users/alice", listed: true})
		got, err := c.Check(context.Background(), "server", "agy-"+convID, []string{managedPath})
		if err != nil || !slices.Equal(got, []string{managedPath}) || statCalls != 1 {
			t.Fatalf("Check = %q, err=%v, statCalls=%d", got, err, statCalls)
		}
		mentioned := c.Mentioned(context.Background(), "server", "agy-"+convID, "Look at "+managedPath, nil)
		if !slices.Equal(mentioned, []string{managedPath}) {
			t.Fatalf("Mentioned = %q, want [%s]", mentioned, managedPath)
		}
	})

	t.Run("logical conversation resolves physical machine and session", func(t *testing.T) {
		base := platformtest.NewBase(t)
		var statDevice string
		base.HandleCalls(func(_ context.Context, device, method string, params any) (any, error) {
			if method != "fs.stat" {
				return nil, errors.New("unexpected call " + method)
			}
			statDevice = device
			paths := params.(map[string]any)["paths"].([]string)
			return makeValidStats(paths), nil
		})
		h := &fakeHost{FakeBase: base, home: "/Users/alice", listed: true, physMachine: "mac-phys", physSession: "agy-" + convID}
		c := New(h)
		got, err := c.Check(context.Background(), "devbox-logical", "logical-conv", []string{stdPath})
		if err != nil || !slices.Equal(got, []string{stdPath}) || statDevice != "mac-phys" {
			t.Fatalf("logical Check = %q, err=%v, statDevice=%q", got, err, statDevice)
		}
	})

	rejectCases := []struct {
		name string
		resp func(paths []string) (any, error)
	}{
		{
			name: "file is symlink",
			resp: func(paths []string) (any, error) {
				out := makeValidStats(paths)
				out["stats"].([]map[string]any)[0]["symlink"] = true
				return out, nil
			},
		},
		{
			name: "upload dir is symlink",
			resp: func(paths []string) (any, error) {
				out := makeValidStats(paths)
				out["stats"].([]map[string]any)[1]["symlink"] = true
				return out, nil
			},
		},
		{
			name: "conversation dir is symlink",
			resp: func(paths []string) (any, error) {
				out := makeValidStats(paths)
				out["stats"].([]map[string]any)[2]["symlink"] = true
				return out, nil
			},
		},
		{
			name: "brain dir is symlink",
			resp: func(paths []string) (any, error) {
				out := makeValidStats(paths)
				out["stats"].([]map[string]any)[3]["symlink"] = true
				return out, nil
			},
		},
		{
			name: "file is directory",
			resp: func(paths []string) (any, error) {
				out := makeValidStats(paths)
				out["stats"].([]map[string]any)[0]["kind"] = "dir"
				return out, nil
			},
		},
		{
			name: "file is missing",
			resp: func(paths []string) (any, error) {
				out := makeValidStats(paths)
				out["stats"].([]map[string]any)[0]["kind"] = "missing"
				return out, nil
			},
		},
		{
			name: "fs.stat RPC error fails closed",
			resp: func([]string) (any, error) {
				return nil, errors.New("offline")
			},
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			base.HandleCalls(func(_ context.Context, _ string, method string, params any) (any, error) {
				if method == assistantwire.DeviceSessionItems {
					return map[string]any{"items": []proto.Item{}}, nil
				}
				if method == "fs.stat" {
					return tc.resp(params.(map[string]any)["paths"].([]string))
				}
				return nil, errors.New("unexpected " + method)
			})
			c := New(&fakeHost{FakeBase: base, home: "/Users/alice", listed: true})
			if _, err := c.Check(context.Background(), "server", "agy-"+convID, []string{stdPath}); err == nil ||
				!strings.Contains(err.Error(), "not one the user gave you") {
				t.Fatalf("%s: expected rejection, got %v", tc.name, err)
			}
		})
	}

	t.Run("cross-conversation upload is rejected without calling fs.stat", func(t *testing.T) {
		base := platformtest.NewBase(t)
		base.HandleCalls(func(_ context.Context, _ string, method string, _ any) (any, error) {
			if method == assistantwire.DeviceSessionItems {
				return map[string]any{"items": []proto.Item{}}, nil
			}
			return nil, errors.New("unexpected call " + method)
		})
		c := New(&fakeHost{FakeBase: base, home: "/Users/alice", listed: true})
		if _, err := c.Check(context.Background(), "server", "agy-"+convID, []string{otherPath}); err == nil ||
			!strings.Contains(err.Error(), "not one the user gave you") {
			t.Fatalf("cross-conversation upload: got %v", err)
		}
	})
}
