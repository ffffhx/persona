package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsAgentPaths(t *testing.T) {
	home := filepath.Join(t.TempDir(), "测试 user")
	for _, name := range []string{"USERPROFILE", "HOME", "LOCALAPPDATA", "APPDATA"} {
		t.Setenv(name, home)
	}
	t.Setenv("PERSONA_NODEJS", "")
	write := func(dir, name string) string {
		p := filepath.Join(home, dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("npm", "codex")
	write("npm", "agy.cmd")
	if windowsAgent("codex", nil) != "" || windowsAgent("agy", nil) != "" {
		t.Fatal("unsafe shim")
	}
	if want := write("npm", "codex.cmd"); windowsAgent("codex", nil) != want {
		t.Fatal("missing npm shim")
	}
	if want := write(".codex/bin", "codex.exe"); windowsAgent("codex", nil) != want {
		t.Fatal("prefer native executable")
	}
	if want := write("Volta/bin", "agy.exe"); windowsAgent("agy", nil) != want {
		t.Fatal("missing Volta AGY")
	}
	if windowsAgent("../codex", nil) != "" || !isNodeBinary(filepath.Join(home, "node.exe")) {
		t.Fatal("bad program path")
	}
}
