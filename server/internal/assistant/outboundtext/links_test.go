package outboundtext

import (
	"net/url"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestSameWebURLAndFeishuDocLink(t *testing.T) {
	if !SameWebURL("HTTPS://Example.COM/todos/t1/", "https://example.com/todos/t1") {
		t.Fatal("expected normalized web URLs to match")
	}
	if SameWebURL("https://example.com/todos/t1", "https://example.com/todos/t2") {
		t.Fatal("expected distinct paths not to match")
	}
	if !FeishuDocLink("team.feishu.cn", "/docx/doxcn123") || !FeishuDocLink("org.larkoffice.com", "/wiki/wk123") {
		t.Fatal("expected Feishu/Lark doc links to match")
	}
	if FeishuDocLink("example.com", "/docx/doxcn123") {
		t.Fatal("expected non-Feishu host not to match")
	}
	namer := LinkNamer(i18n.En, "https://hub.example.com")
	u, _ := url.Parse("https://team.feishu.cn/docx/doxcn123")
	if got := namer(u); got == "" {
		t.Fatal("expected non-empty Feishu doc button label")
	}
}

// The hub's own public_url wins over the manager's copy, which may be older (#36081); the copy serves an older hub.
func TestWebBasePrefersTheHubsOwn(t *testing.T) {
	for _, c := range []struct{ hub, own, want string }{
		{" https://hub.example.com:18662/ ", "http://127.0.0.1:18660", "https://hub.example.com:18662"},
		{"", " http://hub.example:18660/ ", "http://hub.example:18660"},
		{" ", "", ""},
	} {
		if got := WebBase(c.hub, c.own); got != c.want {
			t.Errorf("WebBase(%q, %q) = %q, want %q", c.hub, c.own, got, c.want)
		}
	}
}

// A card carries only an http(s) address with a host and no whitespace in it; anything else is refused as it is, not
// trimmed or repaired.
func TestCardLink(t *testing.T) {
	for _, web := range []string{"https://hub.example.com/todos/t1", "http://127.0.0.1:18660/s/mac/s1?at=item-9", "https://hub.example.com"} {
		if u, ok := CardLink(web); !ok || u == nil || u.String() != web {
			t.Errorf("CardLink(%q) = %v, %v; want the address parsed", web, u, ok)
		}
	}
	for _, web := range []string{
		"", " https://hub.example.com", "https://hub.example.com/a b", "https://hub.example.com/a\nb", "https://hub.example.com\t",
		"persona://open/todos/t1", "ftp://hub.example.com/file", "/todos/t1", "hub.example.com/todos/t1", "https://", "https:///todos/t1", "http://[::1",
	} {
		if u, ok := CardLink(web); ok || u != nil {
			t.Errorf("CardLink(%q) = %v, %v; want it refused", web, u, ok)
		}
	}
}
