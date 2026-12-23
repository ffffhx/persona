package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

const (
	delegationHarnessConfigFile      = "main-assistant-harness.json"
	delegationHarnessEnabledEnv      = "PERSONA_MAIN_ASSISTANT_HARNESS"
	delegationHarnessMaxReadsEnv     = "PERSONA_MAIN_ASSISTANT_MAX_LOCAL_READS"
	delegationHarnessMaxDurationEnv  = "PERSONA_MAIN_ASSISTANT_MAX_TURN_DURATION_MS"
	delegationHarnessExemptReadsEnv  = "PERSONA_MAIN_ASSISTANT_EXEMPT_SKILL_MCP"
	delegationHarnessMaxExemptEnv    = "PERSONA_MAIN_ASSISTANT_MAX_EXEMPT_READS"
	defaultHarnessMaxLocalReads      = 3
	defaultHarnessMaxTurnDurationMs  = 25000
	defaultHarnessMaxExemptReads     = 12
)

// DelegationHarnessConfig configures the Main Assistant Delegation Harness
// enforced by the Antigravity runtime and PreToolUse hook for main-assistant
// sessions only (worker Agents and background/side conversations are unaffected).
type DelegationHarnessConfig struct {
	Enabled                bool     `json:"enabled"`
	MaxLocalReads          int      `json:"max_local_reads"`
	MaxTurnDurationMs      int      `json:"max_turn_duration_ms"`
	ExemptSkillAndMcpReads bool     `json:"exempt_skill_and_mcp_reads"`
	MaxExemptReads         int      `json:"max_exempt_reads"`
	ExtraBlockedTools      []string `json:"extra_blocked_tools,omitempty"`
	ExtraAllowedTools      []string `json:"extra_allowed_tools,omitempty"`
}

// DefaultDelegationHarnessConfig returns the default-on harness policy.
func DefaultDelegationHarnessConfig() DelegationHarnessConfig {
	return DelegationHarnessConfig{
		Enabled:                true,
		MaxLocalReads:          defaultHarnessMaxLocalReads,
		MaxTurnDurationMs:      defaultHarnessMaxTurnDurationMs,
		ExemptSkillAndMcpReads: true,
		MaxExemptReads:         defaultHarnessMaxExemptReads,
	}
}

type delegationHarnessFilePayload struct {
	Enabled                *bool    `json:"enabled"`
	MaxLocalReads          *int     `json:"max_local_reads"`
	MaxTurnDurationMs      *int     `json:"max_turn_duration_ms"`
	ExemptSkillAndMcpReads *bool    `json:"exempt_skill_and_mcp_reads"`
	MaxExemptReads         *int     `json:"max_exempt_reads"`
	ExtraBlockedTools      []string `json:"extra_blocked_tools"`
	ExtraAllowedTools      []string `json:"extra_allowed_tools"`
}

// LoadDelegationHarnessConfig reads <personaDir>/main-assistant-harness.json (if present)
// and applies environment overrides. Missing or invalid files fall back safely to defaults.
func LoadDelegationHarnessConfig(personaDir string, getenv func(string) string) DelegationHarnessConfig {
	cfg := DefaultDelegationHarnessConfig()
	if personaDir != "" {
		if raw, err := os.ReadFile(filepath.Join(personaDir, delegationHarnessConfigFile)); err == nil {
			var parsed delegationHarnessFilePayload
			if json.Unmarshal(raw, &parsed) == nil {
				if parsed.Enabled != nil {
					cfg.Enabled = *parsed.Enabled
				}
				if parsed.MaxLocalReads != nil && *parsed.MaxLocalReads > 0 {
					cfg.MaxLocalReads = *parsed.MaxLocalReads
				}
				if parsed.MaxTurnDurationMs != nil && *parsed.MaxTurnDurationMs > 0 {
					cfg.MaxTurnDurationMs = *parsed.MaxTurnDurationMs
				}
				if parsed.ExemptSkillAndMcpReads != nil {
					cfg.ExemptSkillAndMcpReads = *parsed.ExemptSkillAndMcpReads
				}
				if parsed.MaxExemptReads != nil && *parsed.MaxExemptReads > 0 {
					cfg.MaxExemptReads = *parsed.MaxExemptReads
				}
				if len(parsed.ExtraBlockedTools) > 0 {
					cfg.ExtraBlockedTools = append([]string(nil), parsed.ExtraBlockedTools...)
				}
				if len(parsed.ExtraAllowedTools) > 0 {
					cfg.ExtraAllowedTools = append([]string(nil), parsed.ExtraAllowedTools...)
				}
			}
		}
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if v, ok := parseHarnessBool(getenv(delegationHarnessEnabledEnv)); ok {
		cfg.Enabled = v
	}
	if n, ok := parseHarnessPosInt(getenv(delegationHarnessMaxReadsEnv)); ok {
		cfg.MaxLocalReads = n
	}
	if n, ok := parseHarnessPosInt(getenv(delegationHarnessMaxDurationEnv)); ok {
		cfg.MaxTurnDurationMs = n
	}
	if v, ok := parseHarnessBool(getenv(delegationHarnessExemptReadsEnv)); ok {
		cfg.ExemptSkillAndMcpReads = v
	}
	if n, ok := parseHarnessPosInt(getenv(delegationHarnessMaxExemptEnv)); ok {
		cfg.MaxExemptReads = n
	}
	return cfg
}

func parseHarnessBool(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "yes":
		return true, true
	case "0", "false", "off", "no":
		return false, true
	default:
		return false, false
	}
}

func parseHarnessPosInt(raw string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// applyRuntimeDelegationHarness marks main-assistant sessions vs non-main/worker
// sessions on Antigravity runtime RPC payloads (session.start, session.send, session.modes).
func (n *Node) applyRuntimeDelegationHarness(params map[string]any, isMain bool) {
	if params == nil {
		return
	}
	params["is_main"] = isMain
	if !isMain {
		delete(params, "delegation_harness")
		return
	}
	dir := ""
	if n != nil {
		dir = n.dir
	}
	params["delegation_harness"] = LoadDelegationHarnessConfig(dir, os.Getenv)
}

func (n *Node) applySendDelegationHarness(req *agentexec.SendRequest, isMain bool) {
	if req == nil {
		return
	}
	v := isMain
	req.IsMain = &v
	if !isMain {
		req.DelegationHarness = nil
		return
	}
	dir := ""
	if n != nil {
		dir = n.dir
	}
	req.DelegationHarness = LoadDelegationHarnessConfig(dir, os.Getenv)
}
