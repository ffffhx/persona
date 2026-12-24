package assistantwire

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// outgoingDraftRoutes are the standalone outgoing draft send and staged media routes;
// registered via init() to keep bus.go's frozen central list intact.
var outgoingDraftRoutes = []string{
	"POST /api/v1/assistant/feed/{id}/send",
	"GET /api/v1/assistant/feed/{id}/media/{index}",
	"GET /api/v1/assistant/feed/{id}/file/{index}",
	"POST /api/v1/assistant/draft-media",
}

func init() { Routes = append(Routes, outgoingDraftRoutes...) }

// DraftMediaDir returns the canonical Hub-local directory where staged outgoing draft images are stored.
// It intentionally lives under the user's cache directory (never under ~/.persona, ~/.claude, etc.) so
// connectors like larkx_send — which reject paths containing .persona — can safely read staged images,
// and sandboxed connector extensions can mount this single directory read-only at its canonical path.
func DraftMediaDir(root string) (string, error) {
	base := strings.TrimSpace(root)
	if base == "" {
		if cacheDir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheDir) != "" {
			base = filepath.Join(cacheDir, "persona-draft-media")
		} else if home, herr := os.UserHomeDir(); herr == nil && strings.TrimSpace(home) != "" {
			base = filepath.Join(home, ".cache", "persona-draft-media")
		} else {
			return "", fmt.Errorf("resolve draft media dir: %w", err)
		}
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("create draft media dir: %w", err)
	}
	if real, err := filepath.EvalSymlinks(base); err == nil && real != "" {
		return real, nil
	}
	return filepath.Clean(base), nil
}
