package node

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsCompanionPipe(t *testing.T) {
	node, err := exec.LookPath("node.exe")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rh := NewRuntimeHost("test", filepath.Join(t.TempDir(), "runtime.sock"))
	if err := rh.listenCompanions(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rh.companionPath, `\\.\pipe\persona-runtime-`) || filepath.Base(rh.path) != "runtime.sock" {
		t.Fatal("wrong companion endpoint")
	}
	cmd := exec.CommandContext(ctx, node, "-e", `const c = require('net').connect(process.argv[1]); c.on('connect', () => c.destroy())`, rh.companionPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}
