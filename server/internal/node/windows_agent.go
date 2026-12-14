package node

import (
	"os"
	"path/filepath"
	"strings"
)

// A logon task may not inherit the interactive shell's npm or Volta PATH.
// Only probe absolute directories. An extensionless npm shim is a shell script.
func windowsAgent(bin string, nodePaths []string) string {
	if bin == "" || filepath.Base(bin) != bin || strings.ContainsAny(bin, "/\\:") {
		return ""
	}
	var dirs []string
	add := func(root string, parts ...string) {
		if filepath.IsAbs(root) {
			dirs = append(dirs, filepath.Join(root, filepath.Join(parts...)))
		}
	}
	home := userHome()
	add(home, ".local", "bin")
	if bin == "codex" {
		add(home, ".codex", "bin")
	}
	if bin == "claude" {
		add(home, ".claude", "local")
	}
	add(os.Getenv("LOCALAPPDATA"), "Volta", "bin")
	add(os.Getenv("APPDATA"), "npm")
	for _, node := range append([]string{os.Getenv("PERSONA_NODEJS")}, nodePaths...) {
		add(filepath.Dir(node))
	}
	suffixes := []string{".exe"}
	if bin != "agy" { // AGY's ACP transport spawns a native executable directly.
		suffixes = append(suffixes, ".cmd", ".bat")
	}
	for _, suffix := range suffixes {
		for _, dir := range dirs {
			path := filepath.Join(dir, bin+suffix)
			if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
				return path
			}
		}
	}
	return ""
}
