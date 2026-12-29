package extmgr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestWebBundleProtectedCopyValidation(t *testing.T) {
	var uses webBundleUses
	lease := &WebBundleLease{ctx: t.Context()}
	for _, raw := range []string{`null`, `{}`, `{"value":""}`, `{"value":"x","clear_after_seconds":0}`,
		`{"value":"x","clear_after_seconds":4}`, `{"value":"x","clear_after_seconds":301}`, `{"value":"x","clear_after_seconds":null}`,
		`{"value":"` + strings.Repeat("é", 2049) + `"}`, `{"value":"code","label":"the code"}`, `{"value":"code","toast":"code"}`} {
		if uses.storeCopy(lease, []byte(raw)) != nil {
			t.Fatal("accepted invalid clipboard content")
		}
	}
	for _, raw := range []string{`{"value":"` + strings.Repeat("é", 2048) + `","clear_after_seconds":5}`, `{"value":"x","clear_after_seconds":300}`} {
		ref := uses.storeCopy(lease, []byte(raw))
		if ref == nil || ref.ClearAfterSeconds != 5 && ref.ClearAfterSeconds != 300 {
			t.Fatal("valid clipboard boundary refused")
		}
	}
	uses.cancel("")
	var manager Manager
	result, raw, err := manager.decodeUIActionResult(nil, extension.UIParams{}, json.RawMessage(`{"protected_copy":{"value":"test"}}`))
	if err == nil || raw != nil || result.ProtectedCopy != nil {
		t.Fatal("protected copy escaped through a declarative action")
	}
}

func TestWebBundleCopyBindingAndConcurrentConsumption(t *testing.T) {
	var uses webBundleUses
	lease := &WebBundleLease{ctx: t.Context()}
	ref := uses.storeCopy(lease, []byte(`{"value":"fixture"}`))
	for _, change := range []func(*extwire.WebBundleUse){
		func(use *extwire.WebBundleUse) { use.Identity.Owner = "other" },
		func(use *extwire.WebBundleUse) { use.Identity.Manager = "other" },
		func(use *extwire.WebBundleUse) { use.Identity.ExtensionID = "other" },
		func(use *extwire.WebBundleUse) { use.Identity.PageID = "other" },
		func(use *extwire.WebBundleUse) { use.Identity.InstallID = "other" },
		func(use *extwire.WebBundleUse) { use.GrantID = "other" },
		func(use *extwire.WebBundleUse) { use.Digest = "other" },
		func(use *extwire.WebBundleUse) { use.ActivationID = "other" },
		func(use *extwire.WebBundleUse) { use.PageRevision = "other" },
		func(use *extwire.WebBundleUse) { use.BackendArtifactDigest = "other" },
	} {
		other := *lease
		change(&other.use)
		if _, ok := uses.takeCopy(&other, ref.Ref); ok {
			t.Fatal("copy crossed an instance boundary")
		}
	}
	buffer := uses.copies[ref.Ref].value
	var group sync.WaitGroup
	var success atomic.Int32
	for range 32 {
		group.Go(func() {
			if result, ok := uses.takeCopy(lease, ref.Ref); ok && result.Text == "fixture" && result.Sensitive {
				success.Add(1)
			}
		})
	}
	group.Wait()
	if success.Load() != 1 || len(uses.copies) != 0 || !bytes.Equal(buffer, make([]byte, len(buffer))) {
		t.Fatal("expected one successful read and a wiped buffer")
	}
}

func TestWebBundleCopyExpiryAndRevocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := Manager{extensions: &extensions{reg: &extension.Registry{}}}
		uses := &manager.webBundleUses
		lease := &WebBundleLease{ctx: t.Context()}
		lease.use.Identity.ExtensionID = "fixture"
		lease.use.GrantID = "first"
		raw := []byte(`{"value":"example"}`)
		ref := uses.storeCopy(lease, raw)
		buffer := uses.copies[ref.Ref].value
		for range webBundleCopyLimit - 1 {
			if uses.storeCopy(lease, raw) == nil {
				t.Fatal("premature capacity limit")
			}
		}
		if uses.storeCopy(lease, raw) != nil || time.Until(ref.ExpiresAt) != 30*time.Second {
			t.Fatal("capacity or expiry limit not enforced")
		}
		<-time.After(webBundleCopyTTL)
		synctest.Wait()
		if len(uses.copies) != 0 || !bytes.Equal(buffer, make([]byte, len(buffer))) {
			t.Fatal("expired copies were retained without a read")
		}
		first := uses.storeCopy(lease, raw)
		buffer = uses.copies[first.Ref].value
		lease.use.GrantID = "second"
		second := uses.storeCopy(lease, raw)
		uses.cancel("first")
		if len(uses.copies) != 1 || !bytes.Equal(buffer, make([]byte, len(buffer))) {
			t.Fatal("revocation did not erase only the affected grant")
		}
		buffer = uses.copies[second.Ref].value
		manager.webBundleInstallationChanged(t.Context(), "fixture", false)
		if len(uses.copies) != 0 || !bytes.Equal(buffer, make([]byte, len(buffer))) {
			t.Fatal("installation change left a readable copy")
		}
		lease.ctx, lease.cancel = context.WithCancel(t.Context())
		uses.active = map[*WebBundleLease]struct{}{lease: {}}
		uses.cancel(lease.use.GrantID)
		if uses.storeCopy(lease, raw) != nil {
			t.Fatal("late reply after revocation created a reference")
		}
	})
}

type noopHost struct{}

func (noopHost) Call(context.Context, string, any, any) error { return nil }
func (noopHost) Notify(string, any) error                     { return nil }

func TestWebBundleOwnerSecondCheckFailureCancelsExtensionLeases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script backend fixture")
	}
	dir := t.TempDir()
	const entry = "<main>Example</main>"
	write := func(rel, content string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("web/privileged/page/index.html", entry, 0o600)
	write("bin/backend", "#!/bin/sh\nexit 0\n", 0o700)
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":"fixture-second-check","name":"Fixture","version":"1.0.0",
		"engines":{"plugin_protocol":1},"runtime":{"command":{%q:"bin/backend"}},"activation_events":["on_startup"],"clients":["web"],
		"contributes":{"ui":[{"id":"page","title":"Page","placement":"extension_page","clients":["web"],
		"web_bundle":{"tier":"privileged","entry":"index.html","allowed_actions":["solve"],"files":[
		{"path":"index.html","sha256":"%x","bytes":%d}]}}]}}`,
		runtime.GOOS+"-"+runtime.GOARCH, sha256.Sum256([]byte(entry)), len(entry))
	write(extension.ManifestFile, manifest, 0o600)

	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if _, err := reg.AddDevContext(t.Context(), dir, nil, nil); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{
		opts:       Options{Hub: noopHost{}},
		extensions: &extensions{reg: reg},
	}
	// Replace binary on disk once before webBundleOwner, and replace it again inside OnChange
	// right after ReconcileWebBundleBackend finishes so the second on-disk verification check fails.
	write("bin/backend", "#!/bin/sh\n# drift 1\nexit 0\n", 0o700)
	reg.OnChange = func(c extension.Change) {
		if c.ID == "fixture-second-check" {
			write("bin/backend", "#!/bin/sh\n# drift 2 before second check\nexit 0\n", 0o700)
		}
	}

	leaseCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease := &WebBundleLease{manager: manager, ctx: leaseCtx, cancel: cancel}
	lease.use.Identity.ExtensionID = "fixture-second-check"
	lease.use.GrantID = "grant-1"
	manager.webBundleUses.active = map[*WebBundleLease]struct{}{lease: {}}
	if manager.webBundleUses.storeCopy(lease, []byte(`{"value":"secret-code"}`)) == nil {
		t.Fatal("failed to seed protected copy")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/fixture-second-check/-/web-bundles/page", nil)
	req.SetPathValue("id", "fixture-second-check")
	req.SetPathValue("page", "page")
	req.Header.Set(extwire.HeaderWebBundleOwnerProof, "proof")
	w := httptest.NewRecorder()
	manager.webBundleOwner(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), extwire.CodeWebBundleStale) {
		t.Fatalf("second-check failure must return 409 web_bundle_stale: %d %s", w.Code, w.Body.String())
	}
	if leaseCtx.Err() == nil {
		t.Fatal("second-check failure must cancel active extension leases via cancelExtension")
	}
	if len(manager.webBundleUses.active) != 0 || len(manager.webBundleUses.copies) != 0 {
		t.Fatalf("second-check failure left active leases or copies: active=%d copies=%d",
			len(manager.webBundleUses.active), len(manager.webBundleUses.copies))
	}
}
