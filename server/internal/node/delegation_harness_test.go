package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDelegationHarnessConfigDefaultsAndOverrides(t *testing.T) {
	dir := t.TempDir()

	// Missing config file uses default-on policy.
	cfg := LoadDelegationHarnessConfig(dir, func(string) string { return "" })
	if !cfg.Enabled || cfg.MaxLocalReads != 3 || cfg.MaxTurnDurationMs != 25000 || !cfg.ExemptSkillAndMcpReads || cfg.MaxExemptReads != 12 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	// Config file overrides defaults cleanly.
	cfgFile := filepath.Join(dir, delegationHarnessConfigFile)
	if err := os.WriteFile(cfgFile, []byte(`{"enabled":false,"max_local_reads":5,"max_turn_duration_ms":30000,"exempt_skill_and_mcp_reads":false,"max_exempt_reads":20,"extra_blocked_tools":["run_workflow"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = LoadDelegationHarnessConfig(dir, func(string) string { return "" })
	if cfg.Enabled || cfg.MaxLocalReads != 5 || cfg.MaxTurnDurationMs != 30000 || cfg.ExemptSkillAndMcpReads || cfg.MaxExemptReads != 20 || len(cfg.ExtraBlockedTools) != 1 || cfg.ExtraBlockedTools[0] != "run_workflow" {
		t.Fatalf("config file overrides not applied: %+v", cfg)
	}

	// Environment variables take precedence over config file.
	env := map[string]string{
		delegationHarnessEnabledEnv:     "1",
		delegationHarnessMaxReadsEnv:    "2",
		delegationHarnessMaxDurationEnv: "15000",
		delegationHarnessExemptReadsEnv: "true",
		delegationHarnessMaxExemptEnv:   "8",
	}
	cfg = LoadDelegationHarnessConfig(dir, func(k string) string { return env[k] })
	if !cfg.Enabled || cfg.MaxLocalReads != 2 || cfg.MaxTurnDurationMs != 15000 || !cfg.ExemptSkillAndMcpReads || cfg.MaxExemptReads != 8 {
		t.Fatalf("env overrides not applied: %+v", cfg)
	}

	// Malformed JSON falls back safely to defaults instead of panicking or failing.
	if err := os.WriteFile(cfgFile, []byte(`{not valid json`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = LoadDelegationHarnessConfig(dir, func(string) string { return "" })
	if !cfg.Enabled || cfg.MaxLocalReads != 3 {
		t.Fatalf("malformed json should fall back to defaults: %+v", cfg)
	}
}

func TestApplyRuntimeDelegationHarnessMainVsWorkerProtection(t *testing.T) {
	t.Setenv(delegationHarnessEnabledEnv, "")
	dir := t.TempDir()
	n := &Node{dir: dir}

	// Branch A: Main assistant receives is_main=true + delegation_harness config.
	mainParams := map[string]any{"assistant": true}
	n.applyRuntimeDelegationHarness(mainParams, true)
	if got, ok := mainParams["is_main"].(bool); !ok || !got {
		t.Fatalf("main params is_main = %#v, want true", mainParams["is_main"])
	}
	hCfg, ok := mainParams["delegation_harness"].(DelegationHarnessConfig)
	if !ok || !hCfg.Enabled || hCfg.MaxLocalReads != 3 || hCfg.MaxTurnDurationMs != 25000 {
		t.Fatalf("main params delegation_harness = %#v, want enabled default config", mainParams["delegation_harness"])
	}

	// Branch B (Fix A, Protect B): Non-main (background listener, inbox, guest, worker) receives is_main=false and NO harness config.
	nonMainParams := map[string]any{"assistant": true, "delegation_harness": hCfg}
	n.applyRuntimeDelegationHarness(nonMainParams, false)
	if got, ok := nonMainParams["is_main"].(bool); !ok || got {
		t.Fatalf("non-main params is_main = %#v, want false", nonMainParams["is_main"])
	}
	if _, exists := nonMainParams["delegation_harness"]; exists {
		t.Fatalf("non-main params must not retain delegation_harness: %#v", nonMainParams)
	}
}
