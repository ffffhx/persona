package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type forkTransport func(*http.Request) (*http.Response, error)

func (f forkTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestForkRelease(t *testing.T) {
	for _, v := range []string{"", "https://github.com/NwVerse/persona/releases/latest/download/", "https://github.com/nwverse/persona/releases/download/v0.9.1"} {
		if got := ReleaseURL(Release, v); got != DefaultFeed {
			t.Fatal(got)
		}
	}
	if ReleaseURL(Dev, "") != "" || ReleaseURL(Release, "https://mirror.example/dl") != "https://mirror.example/dl" {
		t.Fatal("lost private source or enabled dev")
	}
	ctx := context.Background()
	files := pinRelease(t, "1.2.3", 202612101200, "fork")
	tag := ForkTag(DefaultFeed, "1.2.3")
	if tag != "https://github.com/ffffhx/persona/releases/download/v1.2.3" {
		t.Fatal(tag)
	}
	manifestSum := fmt.Sprintf("%x  latest.json\r\n", sha256.Sum256(files["latest.json"]))
	artifactSum := fmt.Sprintf("%x *%s\r\n", sha256.Sum256(files[pinName]), pinName)
	sums := manifestSum + artifactSum
	client := &http.Client{Transport: forkTransport(func(r *http.Request) (*http.Response, error) {
		var data []byte
		switch r.URL.String() {
		case DefaultFeed + "/latest.json":
			data = files["latest.json"]
		case tag + "/SHA256SUMS":
			data = []byte(sums)
		case tag + "/" + pinName:
			data = files[pinName]
		default:
			t.Fatalf("unexpected URL %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	rel, err := CheckChannel(ctx, client, DefaultFeed, ChannelStable)
	if err != nil {
		t.Fatal(err)
	}
	m := rel.Manifest
	download := func(dir string) (string, error) {
		return DownloadRelease(ctx, client, DefaultFeed, m, m.Files["linux-amd64"], dir)
	}
	bin, err := download(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(bin); err != nil || string(data) != "fork" {
		t.Fatal(err, string(data))
	}
	for _, bad := range []string{"", manifestSum, artifactSum + artifactSum, strings.Repeat("0", 64) + "  " + pinName} {
		sums = bad
		if _, err := download(t.TempDir()); !IsMismatch(err) {
			t.Fatalf("accepted invalid sums: %v", err)
		}
	}
	sums = artifactSum
	if _, err := Check(ctx, client, DefaultFeed); !IsMismatch(err) {
		t.Fatal("accepted unchecked manifest")
	}
}

func TestRetireExecutable(t *testing.T) {
	for _, failAt := range []int{0, 1, 2, 3} {
		dir := t.TempDir()
		target := filepath.Join(dir, "程序 with spaces.exe")
		stage, old := target+".new", target+".old"
		for file, data := range map[string]string{stage: "new", target: "running"} {
			if err := os.WriteFile(file, []byte(data), 0700); err != nil {
				t.Fatal(err)
			}
		}
		calls := 0
		locked := errors.New("locked")
		move := func(src, dst string) error {
			calls++
			if calls == failAt || (failAt == 3 && calls == 2) {
				return locked
			}
			return os.Rename(src, dst)
		}
		err := RetireExecutable(stage, target, old, move)
		got, _ := os.ReadFile(target)
		saved, _ := os.ReadFile(old)
		if failAt == 0 {
			if err != nil || string(got) != "new" || string(saved) != "running" {
				t.Fatal("bad swap", err)
			}
		} else if !errors.Is(err, locked) || (failAt < 3 && string(got) != "running") || (failAt == 3 && (string(saved) != "running" || !strings.Contains(err.Error(), old))) {
			t.Fatalf("failure %d: target %s, backup %s, error %v", failAt, got, saved, err)
		}
	}
}
