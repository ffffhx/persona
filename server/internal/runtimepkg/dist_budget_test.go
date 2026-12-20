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
	// Checking admission against the target Pro session adds 56 bytes.
	// The live Pro/Ultra quota sampler, snapshot writer, and silent retry-attempt filtering add 6,182 compressed bytes.
	// Holding .persona-agy.lock with O_CLOEXEC in a wrapper prevents child/daemon FD inheritance across restarts (1,014 bytes).
	// Classifying bare generic HTTP 400 errors as upstream_invalid_argument in integrations/antigravity/lib/errors.js adds 977 compressed bytes.
	// Implementing session.image and structured tool/user media image mapping in integrations/antigravity adds 1,076 compressed bytes.
	// Standard Antigravity CLI fallback (decoupling from herdr-app profiles) in integrations/antigravity/lib/runtime.js adds 758 compressed bytes.
	// Watched AGY retry events, ACP step timestamps and the runtime SDK live notification add 933 compressed bytes (86 already in budget).
	// Passive AGY/runtime-sdk TTFT monitoring and multi-tool parallel batch TTFT tracking add 729 compressed bytes.
	// Passive AGY streaming TPS tracking and 1-to-1 transcript output_tokens enrichment add 895 compressed bytes.
	// AGY session/load deduplication, 120s load timeout, and historical replay suppression add 348 compressed bytes.
	// Bounded cached reconcileNativeCut (skipping running turns and using GetCascadeTrajectorySteps) adds 107 compressed bytes.
	// AGY TPS thinking/streaming alignment guard (tracking hasThought and filtering silent-thinking burst bias) adds 743 compressed bytes.
	// AGY isolated ACP model discovery fallback when `agy models` fails (plus Windows console hiding and auto-update suppression) adds 1,018 compressed bytes.
	// Hiding remaining Windows child consoles and disabling agy auto-updater in ACP runtime adds 71 compressed bytes.
	// Falling back from stale implicit settings.json model defaults (#35333) adds 872 compressed bytes.
	const budget = 166_373 + 3_195 + 477 + 5_109 + 124 + 56 + 3_991 + 2_191 + 1_014 + 977 + 1_076 + 758 + 847 + 729 + 895 + 348 + 107 + 743 + 1_018 + 71 + 872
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
