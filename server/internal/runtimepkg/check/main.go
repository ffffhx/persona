// Command check verifies cross-compiled node binaries without executing them.
// Run from server/ with the same Go toolchain used for go generate.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func main() {
	if err := check(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "runtimepkg:", err)
		os.Exit(1)
	}
}

func check(binaries []string) error {
	if len(binaries) == 0 {
		return errors.New("usage: go run ./internal/runtimepkg/check <node binary> ...")
	}
	// Recreate the deterministic index and compressed parts from source.
	// Trusting the working tree's dist would also accept a stale generation.
	dir, err := os.MkdirTemp("", "persona-runtime-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if _, err := runtimepkg.Generate("../integrations", dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, binary := range binaries {
		image, err := os.ReadFile(binary)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				return err
			}
			// go:embed stores each file verbatim, including gzip bytes.
			if !bytes.Contains(image, data) {
				return fmt.Errorf("%s: missing or stale %s (run go generate ./internal/runtimepkg and rebuild)", binary, entry.Name())
			}
		}
	}
	return nil
}
