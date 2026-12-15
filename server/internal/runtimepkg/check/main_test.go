package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func TestCheckBinaries(t *testing.T) {
	t.Chdir("../../..")
	dir := t.TempDir()
	if _, err := runtimepkg.Generate("../integrations", dir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var good, stale []byte
	for _, entry := range entries {
		part, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		good = append(good, part...)
		if strings.HasPrefix(entry.Name(), "antigravity-") {
			part[len(part)/2] ^= 1
		}
		stale = append(stale, part...)
	}
	write := func(name string, data []byte) string {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	binary := write("complete", good)
	if err := check([]string{binary}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{write("empty", nil), write("stale", stale)} {
		if err := check([]string{binary, bad}); err == nil || !strings.Contains(err.Error(), bad) {
			t.Fatalf("expected rejection identifying %s, got %v", bad, err)
		}
	}
}
