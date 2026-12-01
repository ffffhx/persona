package node

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMessagesQuotaSource(t *testing.T) {
	for _, tc := range []struct{ name, endpoint, mode, want string }{
		{"router", "http://127.0.0.1:8321", "company_first", "company_first"},
		{"forced personal", "http://127.0.0.1:8321/", "personal_only", "personal"},
		{"XCC", "http://127.0.0.1:8317", "personal_only", "company"},
		{"Flux", "http://127.0.0.1:18446/forward", "company_first", "company"},
		{"direct", "https://api.deepseek.com/anthropic/", "company_first", "personal"},
		{"different gateway", "https://other.example/anthropic", "company_first", ""},
		{"different path", "http://127.0.0.1:18446/unrelated", "company_first", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := messagesQuotaSource(tc.endpoint, tc.mode, 8317); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLauncherModelsQuotaSourceFollowsAssistantProfileAndRouterMode(t *testing.T) {
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home, n.dir = home, filepath.Join(home, ".persona")
	config := filepath.Join(home, ".local", "share", "persona-messages-router", "config.json")
	profile := filepath.Join(n.dir, "profiles", "mine", "settings.json")
	writeFile(t, profile, `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8321"}}`)
	read := func(purpose, want string) {
		t.Helper()
		res, err := n.launcherModels(withLauncherPurpose(context.Background(), purpose), "mine", "claude", false)
		if err != nil || res.QuotaSource != want {
			t.Fatalf("purpose %q: got %q, error %v, want %q", purpose, res.QuotaSource, err, want)
		}
	}
	read("assistant", "")
	writeFile(t, config, `{"mode":"company_first","companyPort":8317}`)
	read("assistant", "company_first")
	read("", "")
	writeFile(t, config, `{"mode":"personal_only","companyPort":8317}`)
	read("assistant", "personal")
	writeFile(t, profile, `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8317"}}`)
	read("assistant", "company")
	writeFile(t, config, `{}`)
	read("assistant", "")
}
