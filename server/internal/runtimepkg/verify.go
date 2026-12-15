package runtimepkg

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// VerifyEmbedded checks the candidate itself before a node update. Load would
// allow an override on the installing machine to conceal a broken build.
func VerifyEmbedded() error {
	if err := embeddedDist.verify(); err != nil {
		return fmt.Errorf("incomplete embedded runtimes (run go generate ./internal/runtimepkg before building): %w", err)
	}
	return nil
}

func (d *dist) verify() error {
	d.once.Do(d.readIndex)
	if d.err != nil {
		return d.err
	}
	if len(d.pkgs) == 0 {
		return fmt.Errorf("missing or empty %s", indexFile)
	}
	for name, patterns := range allPackages() {
		p, err := d.load(name)
		if err != nil {
			return err
		}
		if p == nil {
			return fmt.Errorf("missing package %s", name)
		}
		// Each archive is named after the hash of its unpacked files.
		for _, group := range byDirectory(p.Files) {
			if !slices.Contains(d.pkgs[name].parts, group.filename()) {
				return fmt.Errorf("package %s: wrong contents for %s", name, group.dir)
			}
		}
		// Even a valid archive can be the wrong part, e.g. only the
		// shared SDK remains in the Antigravity entry.
		for _, pattern := range patterns {
			if !slices.ContainsFunc(p.Files, func(f File) bool {
				if dir, ok := strings.CutSuffix(pattern, "/**"); ok {
					return strings.HasPrefix(f.Path, dir+"/")
				}
				match, _ := path.Match(pattern, f.Path)
				return match
			}) {
				return fmt.Errorf("package %s lacks %s", name, pattern)
			}
		}
	}
	return nil
}
