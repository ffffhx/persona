package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The local Persona Messages integration is optional. Its config is read on a
// catalog request, outside the model cache, since route-mode takes effect without
// changing the models a launcher offers. Only the policy leaves the computer.
func (n *Node) assistantQuotaSource(ctx context.Context, launcher string) string {
	data, err := os.ReadFile(filepath.Join(n.home, ".local", "share", "persona-messages-router", "config.json"))
	if err != nil {
		return ""
	}
	var config struct {
		Mode        string `json:"mode"`
		CompanyPort int    `json:"companyPort"`
	}
	if json.Unmarshal(data, &config) != nil || (config.Mode != "company_first" && config.Mode != "personal_only") ||
		config.CompanyPort < 1 || config.CompanyPort > 65535 || config.CompanyPort == 8321 {
		return ""
	}
	var endpoint string
	if managed, ok := n.managedLauncher(launcher); ok {
		endpoint = managedBaseURL(managed)
	} else {
		probe, err := n.keptProbe(ctx, launcher)
		if err != nil || probe.Agent != "claude" {
			return ""
		}
		profile := n.assistantConfigPath(n.checkProfile(ctx, launcher, "", ""))
		endpoint, _ = claudeEndpoint(probe, settingsArg(probe.Args), profile, n.assistantDirOf(".persona/assistant"), n.home)
	}
	return messagesQuotaSource(endpoint, config.Mode, config.CompanyPort)
}

func messagesQuotaSource(endpoint, mode string, companyPort int) string {
	switch strings.TrimRight(endpoint, "/") {
	case "http://127.0.0.1:8321":
		if mode == "personal_only" {
			return "personal"
		}
		return "company_first"
	case "http://127.0.0.1:" + strconv.Itoa(companyPort), "http://127.0.0.1:18446/forward":
		return "company"
	case "https://api.deepseek.com/anthropic":
		return "personal"
	}
	return ""
}
