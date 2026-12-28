package supervisepure

import (
	"errors"
	"fmt"
	"strings"
)

// UnwrapSingleCodeFence removes at most one complete outer ```json ... ``` or ``` ... ```
// markdown fence from an already whitespace-trimmed string. Rejects preamble/trailing junk,
// unknown fence languages, and nested/multiple fenced blocks.
func UnwrapSingleCodeFence(s string) (string, error) {
	if !strings.HasPrefix(s, "```") {
		return s, nil
	}
	firstNL := strings.IndexByte(s, '\n')
	if firstNL < 0 {
		return "", errors.New("drift check: malformed code fence")
	}
	lang := strings.TrimSpace(s[3:firstNL])
	if lang != "" && !strings.EqualFold(lang, "json") {
		return "", fmt.Errorf("drift check: unexpected code fence language %q", lang)
	}
	rest := s[firstNL+1:]
	if !strings.HasSuffix(rest, "```") {
		return "", errors.New("drift check: unclosed code fence or trailing text")
	}
	inner := strings.TrimSpace(rest[:len(rest)-3])
	if strings.Contains(inner, "```") {
		return "", errors.New("drift check: nested or multiple code fences")
	}
	return inner, nil
}
