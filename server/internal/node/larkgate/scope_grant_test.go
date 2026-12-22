package larkgate

import (
	"slices"
	"strings"
	"testing"
)

func TestScopeGrantCommandReadsOnlyPlainScopeRequests(t *testing.T) {
	for command, want := range map[string][]string{
		`lark-cli auth login --scope "im:chat:read docs:document.content:read"`:   {"im:chat:read", "docs:document.content:read"},
		`lark-cli auth login --scope=im:chat:read,im:chat:read --no-wait --json`:  {"im:chat:read"},
		`lark-cli --profile work auth login --json --scope 'offline_access' 2>&1`: {"offline_access"},
		`lark-cli --profile=work auth login --scope im:message.send_as_user`:      {"im:message.send_as_user"},
	} {
		if got, ok := ScopeGrantCommand(command, "work"); !ok || !slices.Equal(got, want) {
			t.Errorf("%s = %v, %v; want %v", command, got, ok, want)
		}
	}
}

// Signing in, signing out, switching accounts, and any command that does more than ask for named scopes, stay refused.
func TestScopeGrantLeavesSignInSignOutAndAccountSwitchRefused(t *testing.T) {
	for _, command := range []string{
		"lark-cli auth login",
		"lark-cli auth login --recommend",
		"lark-cli auth login --domain all",
		"lark-cli auth login --domain im --scope im:chat:read",
		"lark-cli auth login --exclude im:chat:read --scope im:chat:read",
		"lark-cli auth login --device-code abc",
		"lark-cli auth login --scope im:chat:read --device-code abc",
		"lark-cli auth login --scope ''",
		"lark-cli auth login --scope im:chat:read --scope drive:drive",
		"lark-cli auth logout",
		"lark-cli auth logout --scope im:chat:read",
		"lark-cli --profile other auth login --scope im:chat:read",
		"lark-cli --profile= auth login --scope im:chat:read",
		"lark-cli auth login --scope im:chat:read --profile other",
	} {
		if scopes, ok := ScopeGrantCommand(command, "work"); ok {
			t.Errorf("%s was read as a scope request: %v", command, scopes)
		}
		if _, deny, ok := ParseLarkCLI(strings.Fields(command)[1:], nil, false); ok || deny == "" {
			t.Errorf("%s is no longer refused", command)
		}
	}
	for _, command := range []string{
		"LARKSUITE_CLI_PROFILE=other lark-cli auth login --scope im:chat:read",
		"lark-cli auth login --scope im:chat:read; lark-cli auth logout",
		"lark-cli auth login --scope im:chat:read && echo done",
		"lark-cli auth login --scope im:chat:read | cat",
		"lark-cli auth login --scope im:chat:read &",
		"lark-cli auth login --scope im:chat:read > /tmp/out",
		`lark-cli auth login --scope "$SCOPE"`,
		"lark-cli auth login --scope $(cat scopes)",
		"lark-cli auth login --scope im:*",
		"bash -c 'lark-cli auth login --scope im:chat:read'",
	} {
		if scopes, ok := ScopeGrantCommand(command, "work"); ok {
			t.Errorf("%s was read as a scope request: %v", command, scopes)
		}
	}
	if _, ok := ScopeGrantCommand("lark-cli --profile other auth login --scope im:chat:read", ""); ok {
		t.Error("a profile was accepted where none is configured")
	}
}
