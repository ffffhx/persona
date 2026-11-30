package runtimepkg

import (
	"os"
	"testing"
)

// TestDistBudget bounds what personad, persona-node and persona-manager embed of the runtime packages: every file
// Generate writes from integrations/. Measured 161,129 B on 2026-11-17 for the DSH, pi, Antigravity and Paseo runtimes
// and the Claude Code plugin (#9799); the budget is that plus the 5,244 B of headroom main had. Raise it only for code a
// runtime needs, never to embed the packages raw again.
func TestDistBudget(t *testing.T) {
	// The AGY profile dispatcher and its filesystem identity, ownership and handshake checks add 3,195 compressed bytes.
	// AGY protection for session starts, sends, checks and model discovery adds 477 compressed bytes.
	// The opt-in Pro owner, slot admission and recovery ledger add 5,109 compressed bytes to AGY alone.
	// Cold recovery of idle Pro sessions, including their recorded activity time, adds 124 bytes.
	// Per-session review, guarded cancellation and recovery cards add 1,678 compressed bytes.
	// Binding review to native turn evidence, one-use cards and confirmed archive receipts adds 1,999 bytes.
	const budget = 166_373 + 3_195 + 477 + 5_109 + 124 + 1_678 + 1_999
	_, out := generateIntegrations(t)
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(0)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().IsRegular() {
			size += info.Size()
		}
	}
	if size > budget {
		t.Fatalf("generated runtime packages are %d bytes, over the budget of %d", size, budget)
	}
	t.Logf("generated runtime packages: %d bytes (budget %d)", size, budget)
}
