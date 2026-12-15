package runtimepkg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyEmbedded(t *testing.T) {
	_, dir := generateIntegrations(t)
	// An override must never repair a release at preflight time.
	t.Setenv(OverrideEnv, t.TempDir())
	original := embeddedDist
	t.Cleanup(func() { embeddedDist = original })
	reset := func() { embeddedDist = &dist{fsys: os.DirFS(dir), root: "."} }
	reset()
	if err := VerifyEmbedded(); err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(dir, indexFile)
	data := mustRead(t, file)
	const agy = "persona-antigravity-runtime"
	for _, tc := range []struct {
		name   string
		change func(map[string][]string)
	}{
		{"missing runtime", func(index map[string][]string) { delete(index, agy) }},
		{"missing asset", func(index map[string][]string) { delete(index, ClaudeCodePlugin) }},
		{"empty entry", func(index map[string][]string) { index[agy] = nil }},
		{"SDK only", func(index map[string][]string) { index[agy] = index[agy][1:] }},
		{"missing SDK", func(index map[string][]string) { index[agy] = index[agy][:1] }},
		{"wrong runtime", func(index map[string][]string) { index[agy] = index["persona-pi-runtime"] }},
		{"missing archive", func(index map[string][]string) { index[agy][0] = "missing.tar.gz" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var index map[string][]string
			if err := json.Unmarshal(data, &index); err != nil {
				t.Fatal(err)
			}
			tc.change(index)
			b, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, b, 0600); err != nil {
				t.Fatal(err)
			}
			reset()
			if err := VerifyEmbedded(); err == nil || !strings.Contains(err.Error(), "go generate") {
				t.Fatalf("expected actionable failure, got %v", err)
			}
		})
	}
	// A replacement can be valid gzip and still have different contents.
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	var index map[string][]string
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(dir, index[agy][0])
	changed := mustRead(t, filepath.Join(dir, index["persona-pi-runtime"][0]))
	if err := os.WriteFile(part, changed, 0600); err != nil {
		t.Fatal(err)
	}
	reset()
	if err := VerifyEmbedded(); err == nil || !strings.Contains(err.Error(), "wrong contents") {
		t.Fatalf("accepted renamed part: %v", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	reset()
	if err := VerifyEmbedded(); err == nil {
		t.Fatal("accepted a build without an index")
	}
}
