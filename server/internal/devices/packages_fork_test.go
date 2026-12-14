package devices

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/update/updatetest"
)

type forkAssetClient map[string][]byte

func (files forkAssetClient) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := files[r.URL.String()]
	if !ok {
		return nil, fmt.Errorf("unexpected release URL %s", r.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func TestForkWindowsNodePackage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("foreign target test uses a cross-compiled stub without version -v")
	}
	const version = "1.2.3"
	const base = "https://github.com/ffffhx/persona/releases/download/v1.2.3/"
	const name = "personad-windows-amd64"
	bin := updatetest.Program(t, "personad", "windows", "amd64")
	site := newFakeRelease(t)
	site.publish(t, version, overlapping(version, 202612010001), false, map[string]string{name: bin})
	manifest, asset := site.files["/"+version+"/manifest.json"], site.files["/"+version+"/"+name+".gz"]
	sums := fmt.Sprintf("%x  latest.json\n%x  %s.gz\n", sha256.Sum256(manifest), sha256.Sum256(asset), name)
	for _, corrupt := range []bool{true, false} {
		t.Run(fmt.Sprintf("corrupt=%v", corrupt), func(t *testing.T) {
			files := forkAssetClient{base + "latest.json": manifest, base + "SHA256SUMS": []byte(sums), base + name + ".gz": asset}
			if corrupt {
				files[base+"SHA256SUMS"] = []byte(fmt.Sprintf("%x  latest.json\n", sha256.Sum256(manifest)))
			}
			d, _, _ := packageDevices(t, version, update.DefaultFeed)
			d.packages.httpClient = func(*url.URL, time.Duration) *http.Client { return &http.Client{Transport: files} }
			ctx := context.Background()
			p, err := d.nodePackageFor(ctx, "windows", "amd64", "")
			if err != nil || p.Version != version || p.Fallback || p.file.Name != name+".gz" {
				t.Fatalf("package: %+v, %v", p, err)
			}
			path, err := d.fetchPackage(ctx, p)
			if corrupt {
				if err == nil || path != "" {
					t.Fatal("accepted unchecked archive")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			want, readErr := os.ReadFile(bin)
			if err != nil || readErr != nil || !bytes.Equal(got, want) {
				t.Fatal("wrong cached executable", err, readErr)
			}
		})
	}
}
